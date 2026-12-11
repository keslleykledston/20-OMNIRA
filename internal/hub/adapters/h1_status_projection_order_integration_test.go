package adapters_test

// H1 (Codex HIGH): the confirmation of a status attempt (MarkConfirmedSuccess) is committed BEFORE its local projection, and from that moment the attempt no longer
// blocks another one (the exclusion index only covers in_flight and outcome_unknown). A second change could then update the CRM and project its newer status before
// the first one resumed, and the first one wrote its old snapshot over the new one: both "synced", the local status different from the CRM's.
// The projection of an attempt must never overwrite the projection of a LATER attempt of the same ticket.

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	channelcrypto "github.com/omnira/omnira/internal/channels/adapters/crypto"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
)

// pausingSettle pauses ONE call of the settle runner just before its n-th database session opens (the first session of a status change is the confirmation, the
// second is the projection), so that the first attempt stays between "confirmed" and "projected" while another one runs completely.
func pausingSettle(inner ticketsapplication.SettleRunner, n int, entered, release chan struct{}) ticketsapplication.SettleRunner {
	var mu sync.Mutex
	calls := 0
	return func(ctx context.Context, tenant uuid.UUID, fn func(context.Context) error) error {
		mu.Lock()
		calls++
		pause := calls == n
		mu.Unlock()
		if pause {
			entered <- struct{}{}
			<-release
		}
		return inner(ctx, tenant, fn)
	}
}

func (e *r9Env) statusService() *ticketsapplication.UpdateExternalTicketStatusService {
	w, p := e.w, e.small
	cipher, err := channelcrypto.NewAESGCM([]byte(erpCipherKey))
	w.must(err)
	resolver := ticketsadapters.NewK3GTicketingRuntimeResolver(p, channeladapters.NewPostgresChannelConnectionRepository(p), channeladapters.NewPostgresCredentialStore(p, cipher)).WithNet(w.testCRMNet())
	return ticketsapplication.NewUpdateExternalTicketStatusService(channeladapters.NewPostgresPermissionChecker(p), ticketsadapters.NewConversationAuthorizer(p),
		ticketsadapters.NewStatusMutationAttemptStore(p), ticketsadapters.NewLocalTicketStore(p), resolver)
}

func TestH1AnOlderStatusProjectionNeverOverwritesALaterOne(t *testing.T) {
	t.Run("confirmed by the CRM's answer", func(t *testing.T) { h1OlderProjection(t, false) })
	// the ambiguous write (unreadable answer) confirmed by the single read-back: the same confirm -> project gap, through reconcileAmbiguous
	t.Run("reconciled after an unreadable answer", func(t *testing.T) { h1OlderProjection(t, true) })
}

func h1OlderProjection(t *testing.T, ambiguous bool) {
	e := newR9Env(t)
	svc := e.statusService()
	a := e.member()
	act, settle, ctx := e.shortRuns(a.user)
	conv := e.conv(a.user, e.ext())
	tenant := e.w.tenant["A"]
	cmd := func(target string) ticketsapplication.UpdateExternalTicketStatusCommand {
		return ticketsapplication.UpdateExternalTicketStatusCommand{TenantID: tenant, ConversationID: conv, ActorUserID: a.user, TargetStatus: target, IdempotencyKey: e.key()}
	}

	// attempt 1 (status 2): the CRM answered, the confirmation is committed, and it stops right before its projection
	entered, release := make(chan struct{}, 1), make(chan struct{})
	first := cmd("2")
	pauseAt := 2 // settle sessions of attempt 1: confirmation, then projection
	if ambiguous {
		e.crm.mode("status", "badbody") // the write is applied but the answer is unreadable: outcome_unknown, then the read-back (the fixture reads status 2)
		pauseAt = 3                     // marked unknown, confirmed by the read-back, then projected
	}
	type answer struct {
		res *ticketsapplication.StatusResult
		err error
	}
	firstDone := make(chan answer, 1)
	go func() {
		res, err := svc.UpdateExternalTicketStatusShort(ctx, act, pausingSettle(settle, pauseAt, entered, release), first)
		firstDone <- answer{res, err}
	}()
	select {
	case <-entered:
	case <-time.After(20 * time.Second):
		t.Fatal("the first change never reached its projection")
	}
	var state string
	var synced bool
	e.w.must(e.w.owner.QueryRow(e.w.ctx, `SELECT state, projection_synced_at IS NOT NULL FROM ticket_external_status_attempts WHERE tenant_id = $1 AND idempotency_key = $2`, tenant, first.IdempotencyKey).Scan(&state, &synced))
	if state != "confirmed_success" || synced {
		t.Fatalf("setup: attempt 1 = %s / synced=%v, want confirmed_success and not projected", state, synced)
	}

	e.crm.mode("status", "")
	// attempt 2 (status 4) starts AFTER the first one was confirmed: nothing blocks it, it updates the CRM and projects completely
	second, err := svc.UpdateExternalTicketStatusShort(ctx, act, settle, cmd("4"))
	if err != nil || second.Outcome != ticketsapplication.OutcomeStatusUpdated {
		t.Fatalf("the second change = %+v / %v, want updated", second, err)
	}
	if got := e.w.ownerOne(`SELECT external_status FROM tickets WHERE conversation_id = $1`, conv); got != "4" {
		t.Fatalf("setup: after the second change the projection = %q, want 4", got)
	}

	// attempt 1 resumes with its old snapshot
	close(release)
	var r answer
	select {
	case r = <-firstDone:
	case <-time.After(20 * time.Second):
		t.Fatal("the first change never finished")
	}
	wantOutcome := ticketsapplication.OutcomeStatusUpdated
	if ambiguous {
		wantOutcome = ticketsapplication.OutcomeStatusReconciledSuccess
	}
	if r.err != nil || r.res == nil || r.res.Outcome != wantOutcome {
		t.Fatalf("the first change = %+v / %v, want %s (the CRM did apply it)", r.res, r.err, wantOutcome)
	}
	if got := e.w.ownerOne(`SELECT external_status FROM tickets WHERE conversation_id = $1`, conv); got != "4" {
		t.Errorf("local status = %q after the older attempt resumed, want 4 (the CRM's last write)", got)
	}
	if e.crm.n("status") != 2 {
		t.Errorf("CRM status calls = %d, want 2", e.crm.n("status"))
	}
	// the older attempt stays confirmed, and its replay (same key) answers from the row without a new write or a rewrite of the newer status
	if res, err := svc.UpdateExternalTicketStatusShort(ctx, act, settle, first); err != nil || res.Outcome != ticketsapplication.OutcomeStatusReplaySuccess {
		t.Fatalf("replay of the older key = %+v / %v, want replay_success", res, err)
	}
	if got := e.w.ownerOne(`SELECT external_status FROM tickets WHERE conversation_id = $1`, conv); got != "4" {
		t.Errorf("local status = %q after the replay of the older key, want 4", got)
	}
	if e.crm.n("status") != 2 {
		t.Errorf("CRM status calls after the replay = %d, want 2", e.crm.n("status"))
	}
	e.nothingHeld("after the interleaving")
}
