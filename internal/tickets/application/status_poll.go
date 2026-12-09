package application

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/tickets/ports"
	"github.com/omnira/omnira/internal/tool/connectors"
)

// StatusPoller brings the CRM's status of linked tickets into OMNIRA when the CRM has no webhook (K3G has none: K3G-CRM-INTEGRATION.md). It only
// READS the provider (GetTicket), never writes to it; a change updates the projection and records a status event the conversation timeline shows
// the agent. Each tenant is polled with ITS OWN credential (the runtime resolver, in a system session of that tenant), never another's.
type StatusPoller struct {
	store   ports.StatusPollStore
	runtime ports.TicketingRuntimeResolver
	// platform runs fn in a platform session (to list due tickets of every tenant); tenant runs fn in a system session of one tenant.
	platform func(ctx context.Context, fn func(context.Context) error) error
	tenant   func(ctx context.Context, tenantID uuid.UUID, fn func(context.Context) error) error
	// ClosedCodes are provider status codes that need no more polling (K3G 5 Resolvido, 6 Encerrado).
	ClosedCodes []string
	MinAge      time.Duration
	Batch       int
	now         func() time.Time
}

func NewStatusPoller(store ports.StatusPollStore, runtime ports.TicketingRuntimeResolver,
	platform func(context.Context, func(context.Context) error) error,
	tenant func(context.Context, uuid.UUID, func(context.Context) error) error) *StatusPoller {
	return &StatusPoller{store: store, runtime: runtime, platform: platform, tenant: tenant,
		ClosedCodes: []string{"5", "6"}, MinAge: 5 * time.Minute, Batch: 50, now: func() time.Time { return time.Now().UTC() }}
}

// PollResult counts one tick (for logs and tests).
type PollResult struct{ Checked, Changed, Failed int }

// Tick looks at one batch. A tenant whose CRM does not answer is skipped (its tickets stay as they were, and are retried next tick); nothing here
// can affect messaging or attendance.
func (p *StatusPoller) Tick(ctx context.Context) PollResult {
	var res PollResult
	var due []ports.DueLinkedTicket
	if err := p.platform(ctx, func(c context.Context) (err error) {
		due, err = p.store.DueLinkedTickets(c, p.ClosedCodes, p.MinAge, p.Batch)
		return err
	}); err != nil {
		log.Printf("ticket status poll: list due: %s", errorCode(err))
		return res
	}
	byTenant := map[uuid.UUID][]uuid.UUID{}
	var order []uuid.UUID
	for _, d := range due {
		if _, ok := byTenant[d.TenantID]; !ok {
			order = append(order, d.TenantID)
		}
		byTenant[d.TenantID] = append(byTenant[d.TenantID], d.TicketID)
	}
	for _, tenantID := range order {
		err := p.tenant(ctx, tenantID, func(c context.Context) error {
			rt, err := p.runtime.Resolve(c, tenantID)
			if err != nil {
				// not configured any more, or a broken credential: nothing to poll, and every ticket of the tenant backs off
				res.Failed += len(byTenant[tenantID])
				for _, id := range byTenant[tenantID] {
					p.backOff(c, tenantID, id)
				}
				return nil
			}
			for _, id := range byTenant[tenantID] {
				changed, err := p.pollOne(c, rt.TicketingConnector, id)
				res.Checked++
				if err != nil {
					res.Failed++
					// the provider's code only, never the text of its answer (Codex review LOW)
					log.Printf("ticket status poll: tenant=%s ticket=%s: %s", tenantID, id, errorCode(err))
					p.backOff(c, tenantID, id)
					continue
				}
				if changed {
					res.Changed++
				}
			}
			return nil
		})
		if err != nil {
			// the tenant's session could not be opened: its tickets back off too (in the platform session), so they never take every batch
			// (Codex review round 2 MEDIUM)
			log.Printf("ticket status poll: tenant=%s: %s", tenantID, errorCode(err))
			res.Failed += len(byTenant[tenantID])
			if berr := p.platform(ctx, func(c context.Context) error {
				return p.store.BackOffTickets(c, tenantID, byTenant[tenantID], p.now())
			}); berr != nil {
				log.Printf("ticket status poll: tenant=%s: backoff not recorded: %s", tenantID, errorCode(berr))
			}
		}
	}
	return res
}

func (p *StatusPoller) pollOne(ctx context.Context, conn connectors.TicketingConnector, id uuid.UUID) (bool, error) {
	t, err := p.store.GetLinkedTicket(ctx, id)
	if err != nil || t == nil || t.Provider == nil || t.ExternalTicketID == nil {
		return false, err
	}
	if *t.Provider != conn.Name() {
		return false, ErrProviderMismatch // never ask another provider than the one that holds the link
	}
	snap, err := conn.GetTicket(ctx, *t.ExternalTicketID)
	now := p.now()
	if err != nil {
		return false, err // unknown/unavailable/not found: the projection stays as it was
	}
	if snap.ExternalID != *t.ExternalTicketID {
		return false, ErrExternalIDMismatch
	}
	prev := ""
	if t.ExternalStatus != nil {
		prev = *t.ExternalStatus
	}
	if snap.ExternalStatus == prev {
		return false, p.store.TouchSynced(ctx, id, now)
	}
	if err := p.store.EnrichExternalProjection(ctx, id, *t.Provider, *t.ExternalTicketID, snap.ExternalStatus, snap.ExternalStatusLabel, now); err != nil {
		return false, err
	}
	if err := p.store.RecordExternalStatusChange(ctx, t, snap.ExternalStatus, snap.ExternalStatusLabel, "poll", now); err != nil {
		return false, err
	}
	return true, p.store.TouchSynced(ctx, id, now) // clears the backoff
}

// backOff records a failed read; a failure to record it is logged and the ticket simply stays due.
func (p *StatusPoller) backOff(ctx context.Context, tenantID, id uuid.UUID) {
	if err := p.store.MarkPollFailed(ctx, id, p.now()); err != nil {
		log.Printf("ticket status poll: tenant=%s ticket=%s: backoff not recorded: %s", tenantID, id, errorCode(err))
	}
}

// errorCode is what a log line may say about a failure: the provider-neutral code of a ticketing error, the resolution code, or the error's type.
// Never the error's text: a provider's answer can echo what it was sent (Codex review LOW).
func errorCode(err error) string {
	if err == nil {
		return "ok"
	}
	if code := connectors.TicketingErrorCodeOf(err); code != "" {
		return string(code)
	}
	var re *ports.ResolutionError
	if errors.As(err, &re) {
		return string(re.Code)
	}
	return fmt.Sprintf("%T", err)
}

// Run ticks every interval until ctx ends.
func (p *StatusPoller) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if r := p.Tick(ctx); r.Checked > 0 || r.Failed > 0 {
				log.Printf("ticket status poll: checked=%d changed=%d failed=%d", r.Checked, r.Changed, r.Failed)
			}
		}
	}
}
