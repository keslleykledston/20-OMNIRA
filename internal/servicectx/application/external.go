package application

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/servicectx/domain"
	"github.com/omnira/omnira/internal/servicectx/ports"
)

// Audit actions for the external side.
const (
	ActionExternalLinked    = "external_record.linked"
	ActionExternalUnlinked  = "external_record.unlinked"
	ActionExternalStatus    = "external_record.status_changed"
	ActionExternalRequested = "external_request.created"
	ActionExternalRequest   = "external_request.state_changed"
	ResourceExternalRecord  = "external_record"
	ResourceExternalRequest = "external_request"
)

// WithExternal installs the external side: the repository and the resolver of the company's gateways (nil resolver = no integration is configured).
func (s *Service) WithExternal(r ports.ExternalRepository, g ports.GatewayResolver) *Service {
	s.ext = r
	if g != nil {
		s.gateways = g
	}
	return s
}

// WithExternalTimings bounds a call to the ERP.
func (s *Service) WithExternalTimings(callTimeout time.Duration) *Service {
	if callTimeout > 0 {
		s.gatewayTO = callTimeout
	}
	return s
}

func (s *Service) external() error {
	if s.ext == nil {
		return domain.ErrNotConfigured
	}
	return nil
}

// targetLinks proves the target exists and is visible to the caller and returns the ids the history of the link belongs to.
func (s *Service) targetLinks(ctx context.Context, sessionID, caseID, taskID *uuid.UUID) (links, error) {
	switch {
	case sessionID != nil:
		sess, err := s.repo.GetSession(ctx, *sessionID)
		if err != nil {
			return links{}, err
		}
		return links{session: &sess.ID, conv: sess.ConversationID, contact: sess.ContactID, customer: sess.CustomerID}, nil
	case caseID != nil:
		cs, err := s.cases.GetCase(ctx, *caseID)
		if err != nil {
			return links{}, err
		}
		return caseLinks(cs), nil
	case taskID != nil:
		t, err := s.tasks.GetTask(ctx, *taskID)
		if err != nil {
			return links{}, err
		}
		return taskLinks(t), nil
	}
	return links{}, domain.Invalid("a target is required")
}

// gatewayCall bounds a call to the ERP. It does not stop when the caller goes away: a write may already be on its way, and its outcome must still be written.
func (s *Service) gatewayCall(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), s.gatewayTO)
}

// readSnapshot asks the ERP for a record. A failure is classified; "the ERP did not answer" is an error, never a missing record.
func (s *Service) readSnapshot(ctx context.Context, gw ports.ServiceOrderGateway, externalType, externalID string) (*domain.Snapshot, error) {
	callCtx, cancel := s.gatewayCall(ctx)
	defer cancel()
	snap, err := safeGet(callCtx, gw, externalType, externalID)
	if err != nil {
		switch kind, _ := ports.KindOf(err); kind {
		case ports.GatewayNotFound:
			return nil, domain.Invalid("the external system has no such record")
		case ports.GatewayNotSupported:
			return nil, domain.ErrNotConfigured
		case ports.GatewayRejected:
			return nil, domain.Invalid("the external system refused the lookup")
		default:
			return nil, domain.ErrExternalUnavailable
		}
	}
	clean, err := snap.Clean()
	if err != nil {
		return nil, domain.ErrExternalUnavailable
	}
	return &clean, nil
}

func safeGet(ctx context.Context, gw ports.ServiceOrderGateway, t, id string) (snap *domain.Snapshot, err error) {
	defer func() {
		if r := recover(); r != nil {
			snap, err = nil, &ports.GatewayError{Kind: ports.GatewayUnknown, Class: "panic"}
		}
	}()
	return gw.Get(ctx, t, id)
}

// recordFromSnapshot builds the projection of a record the ERP just confirmed.
func recordFromSnapshot(tenant, integration uuid.UUID, system string, snap domain.Snapshot, by *uuid.UUID, now time.Time) *domain.ExternalRecord {
	return &domain.ExternalRecord{
		ID: uuid.New(), TenantID: tenant, IntegrationID: integration, ExternalSystem: system, ExternalType: snap.ExternalType, ExternalID: snap.ExternalID,
		DisplayRef: snap.DisplayRef, ExternalStatus: snap.ExternalStatus, StatusClass: snap.StatusClass, SyncState: domain.SyncSynced,
		SourceUpdatedAt: snap.UpdatedAt, LastSyncedAt: &now, CreatedBy: by, Version: 1, CreatedAt: now, UpdatedAt: now,
	}
}

// LinkResult tells what a link call did.
type LinkResult struct {
	Record        *domain.ExternalRecord
	Link          *domain.ExternalLink
	LinkCreated   bool
	RecordCreated bool
}

// LinkExternalRecord ties a record the ERP already has to a session, a case or a task. The ERP must confirm the record exists (this module never invents one) and the
// projection is refreshed from what it says. Linking twice is not an error: the link that stands is returned.
func (s *Service) LinkExternalRecord(ctx context.Context, raw domain.LinkInput) (LinkResult, error) {
	c, err := s.who(ctx)
	if err != nil {
		return LinkResult{}, err
	}
	in, err := raw.Normalize()
	if err != nil {
		return LinkResult{}, err
	}
	if err := s.allow(ctx, c, PermLinkExternal); err != nil {
		return LinkResult{}, err
	}
	if err := s.external(); err != nil {
		return LinkResult{}, err
	}
	system, ok, err := s.ext.IntegrationSystem(ctx, in.IntegrationID)
	if err != nil {
		return LinkResult{}, err
	}
	if !ok {
		return LinkResult{}, domain.Invalid("integration_id is not an integration of this company")
	}
	l, err := s.targetLinks(ctx, in.SessionID, in.CaseID, in.TaskID)
	if err != nil {
		return LinkResult{}, err
	}
	gw, err := s.gateways.Resolve(ctx, c.tc.TenantID, in.IntegrationID)
	if err != nil {
		return LinkResult{}, err
	}
	snap, err := s.readSnapshot(ctx, gw, in.ExternalType, in.ExternalID)
	if err != nil {
		return LinkResult{}, err
	}
	if snap.ExternalType != in.ExternalType || snap.ExternalID != in.ExternalID {
		return LinkResult{}, domain.Invalid("the external system answered with another record")
	}
	now, err := s.repo.Now(ctx)
	if err != nil {
		return LinkResult{}, err
	}
	rec, created, err := s.ext.InsertRecord(ctx, recordFromSnapshot(c.tc.TenantID, in.IntegrationID, system, *snap, c.actorID(), now))
	if err != nil {
		return LinkResult{}, err
	}
	if !created {
		if rec, err = s.refreshProjection(ctx, c, rec, *snap, now, l); err != nil {
			return LinkResult{}, err
		}
	}
	link := &domain.ExternalLink{ID: uuid.New(), TenantID: c.tc.TenantID, ExternalRecordID: rec.ID, SessionID: in.SessionID, CaseID: in.CaseID, TaskID: in.TaskID, LinkedBy: c.actorID(), LinkedAt: now}
	linkCreated, existing, err := s.ext.InsertLink(ctx, link)
	if err != nil {
		return LinkResult{}, err
	}
	if !linkCreated {
		return LinkResult{Record: rec, Link: existing, RecordCreated: created}, nil
	}
	if err := s.emitFor(ctx, c, domain.EvExternalLinked, "external_record", rec.ID, now, l,
		map[string]any{"external_type": rec.ExternalType, "status_class": string(rec.StatusClass), "record_created": created}, ""); err != nil {
		return LinkResult{}, err
	}
	s.record(ctx, c, ActionExternalLinked, ResourceExternalRecord, rec.ID, map[string]any{"external_type": rec.ExternalType, "record_created": created})
	s.metrics.Inc("service_external_links_total", "linked")
	return LinkResult{Record: rec, Link: link, LinkCreated: true, RecordCreated: created}, nil
}

// refreshProjection applies a snapshot to a record that already stood and writes the status-change fact when the status moved.
func (s *Service) refreshProjection(ctx context.Context, c caller, rec *domain.ExternalRecord, snap domain.Snapshot, now time.Time, _ links) (*domain.ExternalRecord, error) {
	before := rec.StatusClass
	applied, changed, after, err := s.ext.ApplySnapshot(ctx, rec.ID, snap, now)
	if err != nil {
		return nil, err
	}
	if !applied {
		s.metrics.Inc("service_external_updates_total", "out_of_order")
		return after, nil
	}
	if changed {
		payload := map[string]any{"external_type": rec.ExternalType, "from": string(before), "to": string(after.StatusClass)}
		// the change is told where the people look: on the timeline of every session, case or task the record is linked to
		active, err := s.ext.ActiveLinks(ctx, rec.ID)
		if err != nil {
			return nil, err
		}
		told := 0
		for _, lk := range active {
			tl, err := s.targetLinks(ctx, lk.SessionID, lk.CaseID, lk.TaskID)
			if err != nil {
				continue // a target the caller cannot see is not told by this caller (a system session sees all)
			}
			if err := s.emitFor(ctx, c, domain.EvExternalStatusChanged, "external_record", rec.ID, now, tl, payload, ""); err != nil {
				return nil, err
			}
			told++
		}
		if told == 0 {
			if err := s.emitFor(ctx, c, domain.EvExternalStatusChanged, "external_record", rec.ID, now, links{}, payload, ""); err != nil {
				return nil, err
			}
		}
		s.record(ctx, c, ActionExternalStatus, ResourceExternalRecord, rec.ID, map[string]any{"from": string(before), "to": string(after.StatusClass)})
		s.metrics.Inc("service_external_updates_total", "status_changed")
	}
	return after, nil
}

// UnlinkExternalRecord ends a link (the link stays as history). Idempotent.
func (s *Service) UnlinkExternalRecord(ctx context.Context, linkID uuid.UUID) (*domain.ExternalLink, error) {
	c, err := s.who(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.allow(ctx, c, PermLinkExternal); err != nil {
		return nil, err
	}
	if err := s.external(); err != nil {
		return nil, err
	}
	l, err := s.ext.GetLink(ctx, linkID)
	if err != nil {
		return nil, err
	}
	if l.UnlinkedAt != nil {
		return l, nil
	}
	at, err := s.repo.Now(ctx)
	if err != nil {
		return nil, err
	}
	done, err := s.ext.Unlink(ctx, linkID, c.actorID(), at)
	if err != nil {
		return nil, err
	}
	if done {
		tl, err := s.targetLinks(ctx, l.SessionID, l.CaseID, l.TaskID)
		if err != nil {
			return nil, err
		}
		if err := s.emitFor(ctx, c, domain.EvExternalUnlinked, "external_record", l.ExternalRecordID, at, tl, map[string]any{}, ""); err != nil {
			return nil, err
		}
		s.record(ctx, c, ActionExternalUnlinked, ResourceExternalRecord, l.ExternalRecordID, nil)
	}
	return s.ext.GetLink(ctx, linkID)
}

func (s *Service) GetExternalRecord(ctx context.Context, id uuid.UUID) (*domain.ExternalRecord, error) {
	c, err := s.who(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.allow(ctx, c, PermRead); err != nil {
		return nil, err
	}
	if err := s.external(); err != nil {
		return nil, err
	}
	return s.ext.GetRecord(ctx, id)
}

func (s *Service) ListExternalRecords(ctx context.Context, f ports.RecordFilter) ([]domain.ExternalRecord, string, error) {
	c, err := s.who(ctx)
	if err != nil {
		return nil, "", err
	}
	if err := s.allow(ctx, c, PermRead); err != nil {
		return nil, "", err
	}
	if err := s.external(); err != nil {
		return nil, "", err
	}
	if f.StatusClass != "" && !f.StatusClass.Valid() {
		return nil, "", domain.Invalid("status_class")
	}
	if f.Limit <= 0 || f.Limit > 100 {
		f.Limit = 50
	}
	return s.ext.ListRecords(ctx, f)
}

// RefreshExternalRecord asks the ERP again and updates the projection. An ERP that does not answer leaves the record as it was (marked stale) and says so; an
// ERP that no longer knows the record marks it as a conflict, it does not delete anything.
func (s *Service) RefreshExternalRecord(ctx context.Context, id uuid.UUID) (*domain.ExternalRecord, error) {
	c, err := s.who(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.allow(ctx, c, PermLinkExternal); err != nil {
		return nil, err
	}
	if err := s.external(); err != nil {
		return nil, err
	}
	rec, err := s.ext.GetRecord(ctx, id)
	if err != nil {
		return nil, err
	}
	gw, err := s.gateways.Resolve(ctx, c.tc.TenantID, rec.IntegrationID)
	if err != nil {
		return nil, err
	}
	callCtx, cancel := s.gatewayCall(ctx)
	snap, gerr := safeGet(callCtx, gw, rec.ExternalType, rec.ExternalID)
	cancel()
	now, err := s.repo.Now(ctx)
	if err != nil {
		return nil, err
	}
	if gerr != nil {
		kind, _ := ports.KindOf(gerr)
		switch kind {
		case ports.GatewayNotFound:
			if err := s.ext.MarkSync(ctx, rec.ID, domain.SyncConflict, now); err != nil {
				return nil, err
			}
			return s.ext.GetRecord(ctx, id)
		default:
			if err := s.ext.MarkSync(ctx, rec.ID, domain.SyncStale, now); err != nil {
				return nil, err
			}
			return s.ext.GetRecord(ctx, id)
		}
	}
	clean, err := snap.Clean()
	if err != nil || clean.ExternalType != rec.ExternalType || clean.ExternalID != rec.ExternalID {
		if err := s.ext.MarkSync(ctx, rec.ID, domain.SyncError, now); err != nil {
			return nil, err
		}
		return s.ext.GetRecord(ctx, id)
	}
	return s.refreshProjection(ctx, c, rec, clean, now, links{})
}

// ExternalUpdate is a change the ERP pushed (a webhook delivery already authenticated and resolved to a company by the integration layer).
type ExternalUpdate struct {
	IntegrationID uuid.UUID
	DeliveryID    string
	Snapshot      domain.Snapshot
}

// UpdateResult says what an inbound update did.
type UpdateResult struct {
	Applied    bool
	Duplicate  bool
	OutOfOrder bool
	Unknown    bool // no record of this company matches: the module does not create records from a push
}

// ApplyExternalUpdate applies a delivery from the ERP. Idempotent by delivery id (the same delivery twice changes nothing), safe against out-of-order delivery (an
// older provider timestamp never rolls the projection back), and it never creates a record: link first. Only a system session (the integration layer, which
// resolved the company from the stored integration and verified the delivery) may call it.
func (s *Service) ApplyExternalUpdate(ctx context.Context, in ExternalUpdate) (UpdateResult, error) {
	c, err := s.who(ctx)
	if err != nil {
		return UpdateResult{}, err
	}
	if !c.system {
		return UpdateResult{}, domain.ErrForbidden
	}
	if err := s.external(); err != nil {
		return UpdateResult{}, err
	}
	delivery := strings.TrimSpace(in.DeliveryID)
	if in.IntegrationID == uuid.Nil || len(delivery) < 8 || len(delivery) > 72 || !domain.ValidIdempotencyKey(delivery) {
		return UpdateResult{}, domain.Invalid("integration_id and a delivery id of 8-72 characters are required")
	}
	snap, err := in.Snapshot.Clean()
	if err != nil {
		return UpdateResult{}, err
	}
	c.kind = domain.ActorIntegration
	key := "ext:" + in.IntegrationID.String() + ":" + delivery
	hash := domain.Fingerprint("ext-update", snap.ExternalType, snap.ExternalID, snap.ExternalStatus, string(snap.StatusClass), snap.DisplayRef, timeKey(snap.UpdatedAt))
	rec, err := s.replay(ctx, ports.ScopeExternalUpd, key, hash)
	if err != nil {
		return UpdateResult{}, err
	}
	if rec != nil {
		return UpdateResult{Duplicate: true}, nil
	}
	known, err := s.ext.FindRecord(ctx, in.IntegrationID, snap.ExternalType, snap.ExternalID)
	if err != nil {
		return UpdateResult{}, err
	}
	if known == nil {
		return UpdateResult{Unknown: true}, nil
	}
	now, err := s.repo.Now(ctx)
	if err != nil {
		return UpdateResult{}, err
	}
	before := known.Version
	after, err := s.refreshProjection(ctx, c, known, snap, now, links{})
	if err != nil {
		return UpdateResult{}, err
	}
	if err := s.remember(ctx, ports.ScopeExternalUpd, key, hash, known.ID); err != nil {
		return UpdateResult{}, err
	}
	applied := after.Version != before
	return UpdateResult{Applied: applied, OutOfOrder: !applied}, nil
}

func timeKey(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.UTC().Format(time.RFC3339Nano)
}
