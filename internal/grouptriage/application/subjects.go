package application

// The subjects of a group (group-operations F5). Order of checks, the same as the reply obligations: who is asking -> is the company's group_case_subjects switch on -> may they
// (service.update to change evidence) -> is the conversation visible to them and a group -> is the occurrence one of THIS conversation -> the command. The tenant is ALWAYS the
// TenantContext's. The subject is the occurrence (servicectx owns its states, responsible, reopening and history); here live its evidence and the SLA indicator.

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	auditports "github.com/omnira/omnira/internal/audit/ports"
	"github.com/omnira/omnira/internal/grouptriage/domain"
	"github.com/omnira/omnira/internal/platform/opsmetrics"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// SubjectStore is the persistence of the subjects (adapters.Store).
type SubjectStore interface {
	SubjectsEnabled(ctx context.Context, tenant uuid.UUID) (bool, error)
	HasPermission(ctx context.Context, tenant, user uuid.UUID, key string) (bool, error)
	IsGroup(ctx context.Context, tenant, conversation uuid.UUID) (bool, error)
	// CaseStatusInConversation: the occurrence as the caller sees it AND tied to the conversation (not found otherwise: another company, another conversation, no access).
	CaseStatusInConversation(ctx context.Context, tenant, conversation, caseID uuid.UUID) (string, error)
	ListSubjects(ctx context.Context, tenant, conversation uuid.UUID, status string, caseID *uuid.UUID, limit int) ([]*domain.Subject, error)
	SubjectsOfMessage(ctx context.Context, tenant, conversation, message uuid.UUID) ([]*domain.Subject, error)
	ListEvidence(ctx context.Context, tenant, caseID uuid.UUID) ([]*domain.Evidence, error)
	AddEvidence(ctx context.Context, tenant, caseID, message uuid.UUID, relation domain.Relation) (*domain.Evidence, bool, error)
	RemoveEvidence(ctx context.Context, tenant, caseID, message uuid.UUID) error
	SLAPolicy(ctx context.Context, tenant, queue uuid.UUID) (*domain.Policy, error)
	// DueAfter counts a target from an instant on the queue's calendar (business) or the wall clock; ErrCalendarUnavailable when the calendar is not readable by the caller.
	DueAfter(ctx context.Context, tenant, conversation, queue uuid.UUID, from time.Time, d time.Duration, business bool) (time.Time, error)
}

// CaseOpener opens the occurrence of a NEW subject of a group, tied directly to the group conversation (no service session: the lifecycle policy refuses sessions in a group), through
// the service module, with the permissions of the person who is asking (service.create and group.read, asked of the database). The key makes a repeated command return the same
// occurrence (replay=true).
type CaseOpener interface {
	OpenGroupCase(ctx context.Context, title string, conversation uuid.UUID, idempotencyKey string) (caseID uuid.UUID, replay bool, err error)
}

// CreateSubjectInput is the "new subject" command of a group (B1).
type CreateSubjectInput struct {
	Title string
	// OriginMessageID is the message that started the demand (the SLA counts from it); optional. EvidenceMessageIDs are further messages that sustain it (up to 50).
	OriginMessageID    *uuid.UUID
	EvidenceMessageIDs []uuid.UUID
	IdempotencyKey     string
}

const maxCreateEvidence = 50

// ErrCalendarUnavailable: the calendar that would count the target cannot be read by the caller (not a fault: the demand shows no SLA instead of a wrong one).
var ErrCalendarUnavailable = errors.New("the calendar of the queue is not readable")

// Audit actions of the subjects (ids and enums only).
const (
	ActionEvidenceAdded   auditdomain.AuditAction = "group.case_evidence_added"
	ActionEvidenceRemoved auditdomain.AuditAction = "group.case_evidence_removed"
	ActionSubjectCreated  auditdomain.AuditAction = "group.subject_created"
)

var subjectCommands = opsmetrics.NewCounter("omnira_group_case_subject_commands_total", "Group subject commands that succeeded, by command", "command", "evidence_add", "evidence_remove", "subject_create", "subject_create_replay")
var subjectRefusals = opsmetrics.NewCounter("omnira_group_case_subject_refused_total", "Group subject commands refused, by reason", "reason",
	"disabled", "forbidden", "not_found", "not_group", "invalid_state", "invalid", "unavailable")

// SubjectCommands reads the success counter of a command (tests).
func SubjectCommands(command string) uint64 { return subjectCommands.Value(command) }

type SubjectService struct {
	store  SubjectStore
	audit  auditports.AuditEventRepository
	now    func() time.Time
	opener CaseOpener
}

// WithCaseOpener enables the "new subject" command (without it CreateSubject answers domain.ErrCaseOpenerUnavailable, 503).
func (s *SubjectService) WithCaseOpener(o CaseOpener) *SubjectService { s.opener = o; return s }

func NewSubjectService(store SubjectStore, audit auditports.AuditEventRepository) *SubjectService {
	return &SubjectService{store: store, audit: audit, now: func() time.Time { return time.Now().UTC() }}
}

// WithClock injects the clock the SLA indicator reads (tests).
func (s *SubjectService) WithClock(now func() time.Time) *SubjectService { s.now = now; return s }

func subjectRefuse(reason string, err error) error { subjectRefusals.Inc(reason); return err }

func (s *SubjectService) note(err error) error {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		subjectRefusals.Inc("not_found")
	case errors.Is(err, domain.ErrInvalidState):
		subjectRefusals.Inc("invalid_state")
	case errors.Is(err, domain.ErrInvalid):
		subjectRefusals.Inc("invalid")
	case errors.Is(err, domain.ErrForbidden):
		subjectRefusals.Inc("forbidden")
	}
	return err
}

// gate runs the checks common to every command and read of a group's subjects.
func (s *SubjectService) gate(ctx context.Context, tc *tenancydomain.TenantContext, conversation uuid.UUID, write bool) error {
	if write {
		return s.gatePerm(ctx, tc, conversation, "service.update")
	}
	return s.gatePerm(ctx, tc, conversation, "")
}

// gatePerm is gate with the permission the command asks ("" for a read).
func (s *SubjectService) gatePerm(ctx context.Context, tc *tenancydomain.TenantContext, conversation uuid.UUID, permission string) error {
	if tc == nil || tc.TenantID == uuid.Nil || tc.ActorID == uuid.Nil {
		return subjectRefuse("forbidden", domain.ErrForbidden)
	}
	on, err := s.store.SubjectsEnabled(ctx, tc.TenantID)
	if err != nil {
		return err
	}
	if !on {
		return subjectRefuse("disabled", domain.ErrSubjectsDisabled)
	}
	if permission != "" {
		ok, err := s.store.HasPermission(ctx, tc.TenantID, tc.ActorID, permission)
		if err != nil {
			return err
		}
		if !ok {
			return subjectRefuse("forbidden", domain.ErrForbidden)
		}
	}
	isGroup, err := s.store.IsGroup(ctx, tc.TenantID, conversation)
	if err != nil {
		return s.note(err)
	}
	if !isGroup {
		return subjectRefuse("not_group", domain.ErrNotGroup)
	}
	return nil
}

func (s *SubjectService) record(ctx context.Context, tc *tenancydomain.TenantContext, action auditdomain.AuditAction, conversation, caseID, message uuid.UUID, relation domain.Relation, command string) {
	subjectCommands.Inc(command)
	if s.audit == nil {
		return
	}
	// the actor is the REAL person (a Hub agent included); the conversation is the audited resource, the occurrence and the message ids in the metadata
	if ev, err := auditdomain.NewAuditEvent(tc.TenantID, tc.ActorID, action, auditdomain.ResourceConversation, conversation, auditdomain.OutcomeSuccess, uuid.Nil); err == nil {
		ev.SetMetadata("service_case_id", caseID.String())
		if message != uuid.Nil {
			ev.SetMetadata("message_id", message.String())
		}
		if relation != "" {
			ev.SetMetadata("relation", string(relation))
		}
		_ = s.audit.Store(ctx, ev)
	}
}

// List returns the subjects (occurrences) of a group conversation with their SLA indicator. status: working (default) | all | open | investigating | waiting | resolved | closed | cancelled.
func (s *SubjectService) List(ctx context.Context, tc *tenancydomain.TenantContext, conversation uuid.UUID, status string) ([]*domain.Subject, error) {
	switch status {
	case "", "working", "all", "open", "investigating", "waiting", "resolved", "closed", "cancelled":
	default:
		return nil, subjectRefuse("invalid", domain.ErrInvalid)
	}
	if status == "" {
		status = "working"
	}
	if err := s.gate(ctx, tc, conversation, false); err != nil {
		return nil, err
	}
	items, err := s.store.ListSubjects(ctx, tc.TenantID, conversation, status, nil, 100)
	if err != nil {
		return nil, s.note(err)
	}
	return items, s.withSLA(ctx, tc.TenantID, conversation, items)
}

// Get returns one subject of the conversation, with its evidence.
func (s *SubjectService) Get(ctx context.Context, tc *tenancydomain.TenantContext, conversation, caseID uuid.UUID) (*domain.Subject, []*domain.Evidence, error) {
	if err := s.gate(ctx, tc, conversation, false); err != nil {
		return nil, nil, err
	}
	items, err := s.store.ListSubjects(ctx, tc.TenantID, conversation, "all", &caseID, 1)
	if err != nil {
		return nil, nil, s.note(err)
	}
	if len(items) == 0 {
		return nil, nil, subjectRefuse("not_found", domain.ErrNotFound)
	}
	if err := s.withSLA(ctx, tc.TenantID, conversation, items); err != nil {
		return nil, nil, err
	}
	ev, err := s.store.ListEvidence(ctx, tc.TenantID, caseID)
	return items[0], ev, s.note(err)
}

// OfMessage returns the subjects a message sustains (a message can feed several).
func (s *SubjectService) OfMessage(ctx context.Context, tc *tenancydomain.TenantContext, conversation, message uuid.UUID) ([]*domain.Subject, error) {
	if err := s.gate(ctx, tc, conversation, false); err != nil {
		return nil, err
	}
	items, err := s.store.SubjectsOfMessage(ctx, tc.TenantID, conversation, message)
	if err != nil {
		return nil, s.note(err)
	}
	return items, s.withSLA(ctx, tc.TenantID, conversation, items)
}

// Evidence lists the messages tied to a subject of the conversation (oldest first).
func (s *SubjectService) Evidence(ctx context.Context, tc *tenancydomain.TenantContext, conversation, caseID uuid.UUID) ([]*domain.Evidence, error) {
	if err := s.gate(ctx, tc, conversation, false); err != nil {
		return nil, err
	}
	if _, err := s.store.CaseStatusInConversation(ctx, tc.TenantID, conversation, caseID); err != nil {
		return nil, s.note(err)
	}
	out, err := s.store.ListEvidence(ctx, tc.TenantID, caseID)
	return out, s.note(err)
}

// AddEvidence ties a message of this conversation to a subject of this conversation. Idempotent per (subject, message): created=false returns the existing link. The database
// refuses a message of another conversation or company, a private note and a final subject (invalid).
func (s *SubjectService) AddEvidence(ctx context.Context, tc *tenancydomain.TenantContext, conversation, caseID, message uuid.UUID, relation domain.Relation) (*domain.Evidence, bool, error) {
	if relation == "" {
		relation = domain.RelationEvidence
	}
	if message == uuid.Nil || !relation.Valid() {
		return nil, false, subjectRefuse("invalid", domain.ErrInvalid)
	}
	if err := s.gate(ctx, tc, conversation, true); err != nil {
		return nil, false, err
	}
	status, err := s.store.CaseStatusInConversation(ctx, tc.TenantID, conversation, caseID)
	if err != nil {
		return nil, false, s.note(err)
	}
	if status == "closed" || status == "cancelled" {
		return nil, false, subjectRefuse("invalid_state", domain.ErrInvalidState)
	}
	ev, created, err := s.store.AddEvidence(ctx, tc.TenantID, caseID, message, relation)
	if err != nil {
		return nil, false, s.note(err)
	}
	if created {
		s.record(ctx, tc, ActionEvidenceAdded, conversation, caseID, message, ev.Relation, "evidence_add")
	}
	return ev, created, nil
}

// RemoveEvidence unties a message from a subject. The message of origin cannot be removed (the SLA counts from it); a final subject is not edited.
func (s *SubjectService) RemoveEvidence(ctx context.Context, tc *tenancydomain.TenantContext, conversation, caseID, message uuid.UUID) error {
	if err := s.gate(ctx, tc, conversation, true); err != nil {
		return err
	}
	status, err := s.store.CaseStatusInConversation(ctx, tc.TenantID, conversation, caseID)
	if err != nil {
		return s.note(err)
	}
	if status == "closed" || status == "cancelled" {
		return subjectRefuse("invalid_state", domain.ErrInvalidState)
	}
	if err := s.store.RemoveEvidence(ctx, tc.TenantID, caseID, message); err != nil {
		return s.note(err)
	}
	s.record(ctx, tc, ActionEvidenceRemoved, conversation, caseID, message, "", "evidence_remove")
	return nil
}

// withSLA fills the SLA indicator of each subject: a target from the ORIGIN (the origin message's time, else the occurrence's opening) on the calendar of the demand's queue, by
// the policy of that queue. No policy, no queue or no calendar to count on: state none, never an invented target. Policies are read once per queue.
func (s *SubjectService) withSLA(ctx context.Context, tenant, conversation uuid.UUID, items []*domain.Subject) error {
	now := s.now()
	policies := map[uuid.UUID]*domain.Policy{}
	for _, it := range items {
		it.SLA = domain.SLA{State: domain.SLANone}
		if it.Status == "cancelled" {
			it.SLA.Reason = "cancelled"
			continue
		}
		queue := it.AssignedTeamID
		if queue == nil {
			queue = it.ConversationQ
		}
		if queue == nil {
			it.SLA.Reason = "no_queue"
			continue
		}
		pol, seen := policies[*queue]
		if !seen {
			var err error
			if pol, err = s.store.SLAPolicy(ctx, tenant, *queue); err != nil {
				return err
			}
			policies[*queue] = pol
		}
		if pol == nil {
			it.SLA.Reason = "no_policy"
			continue
		}
		origin, source := it.OpenedAt, "opened_at"
		if it.OriginMessageAt != nil {
			origin, source = *it.OriginMessageAt, "message"
		}
		business := pol.Counting == "business"
		total := time.Duration(pol.Seconds) * time.Second
		due, err := s.store.DueAfter(ctx, tenant, conversation, *queue, origin, total, business)
		if err == nil {
			var risk time.Time
			if risk, err = s.store.DueAfter(ctx, tenant, conversation, *queue, origin, total*time.Duration(pol.RiskPercent)/100, business); err == nil {
				q := *queue
				it.SLA = domain.SLA{State: domain.Evaluate(it.Status, it.ResolvedAt, now, due, risk), DueAt: &due, RiskAt: &risk, OriginAt: &origin, OriginSource: source,
					BudgetSeconds: pol.Seconds, Counting: pol.Counting, QueueID: &q}
				continue
			}
		}
		if errors.Is(err, ErrCalendarUnavailable) {
			it.SLA.Reason = "calendar_unavailable"
			continue
		}
		return err
	}
	return nil
}

// CreateSubject opens a NEW subject (occurrence) of a group WITHOUT a service session (B1): tied directly to the group conversation, optionally with the message of origin and more
// evidence. Order of checks: who is asking -> group_case_subjects on -> service.create (and service.update when evidence is given: the evidence table asks it of the database) ->
// the conversation is a group the caller can read -> the occurrence is opened by the service module (its own checks, idempotency, audit and events) -> the evidence. The whole
// command is atomic (a refused message leaves no occurrence behind). created=false is an idempotent replay of the same key: the existing subject, nothing written again.
func (s *SubjectService) CreateSubject(ctx context.Context, tc *tenancydomain.TenantContext, conversation uuid.UUID, in CreateSubjectInput) (*domain.Subject, bool, error) {
	title := strings.TrimSpace(in.Title)
	if n := len([]rune(title)); n < 1 || n > 200 || strings.ContainsAny(title, "\n\r") {
		return nil, false, subjectRefuse("invalid", domain.ErrInvalid)
	}
	evidence := make([]uuid.UUID, 0, len(in.EvidenceMessageIDs))
	seen := map[uuid.UUID]bool{}
	if in.OriginMessageID != nil {
		if *in.OriginMessageID == uuid.Nil {
			return nil, false, subjectRefuse("invalid", domain.ErrInvalid)
		}
		seen[*in.OriginMessageID] = true
	}
	for _, m := range in.EvidenceMessageIDs {
		if m == uuid.Nil {
			return nil, false, subjectRefuse("invalid", domain.ErrInvalid)
		}
		if !seen[m] {
			seen[m] = true
			evidence = append(evidence, m)
		}
	}
	if len(evidence) > maxCreateEvidence {
		return nil, false, subjectRefuse("invalid", domain.ErrInvalid)
	}
	if err := s.gatePerm(ctx, tc, conversation, "service.create"); err != nil {
		return nil, false, err
	}
	if in.OriginMessageID != nil || len(evidence) > 0 {
		ok, err := s.store.HasPermission(ctx, tc.TenantID, tc.ActorID, "service.update")
		if err != nil {
			return nil, false, err
		}
		if !ok {
			return nil, false, subjectRefuse("forbidden", domain.ErrForbidden)
		}
	}
	if s.opener == nil {
		return nil, false, subjectRefuse("unavailable", domain.ErrCaseOpenerUnavailable)
	}
	var caseID uuid.UUID
	var replay bool
	run := func(ctx context.Context) error {
		var err error
		if caseID, replay, err = s.opener.OpenGroupCase(ctx, title, conversation, in.IdempotencyKey); err != nil {
			return err
		}
		if replay {
			return nil
		}
		if in.OriginMessageID != nil {
			if _, _, err := s.store.AddEvidence(ctx, tc.TenantID, caseID, *in.OriginMessageID, domain.RelationOrigin); err != nil {
				return err
			}
		}
		for _, m := range evidence {
			if _, _, err := s.store.AddEvidence(ctx, tc.TenantID, caseID, m, domain.RelationEvidence); err != nil {
				return err
			}
		}
		return nil
	}
	var err error
	if a, ok := s.store.(interface {
		Atomic(ctx context.Context, fn func(ctx context.Context) error) error
	}); ok {
		err = a.Atomic(ctx, run)
	} else {
		err = run(ctx)
	}
	if err != nil {
		return nil, false, s.note(err)
	}
	items, err := s.store.ListSubjects(ctx, tc.TenantID, conversation, "all", &caseID, 1)
	if err != nil {
		return nil, false, s.note(err)
	}
	if len(items) == 0 {
		return nil, false, subjectRefuse("not_found", domain.ErrNotFound)
	}
	if err := s.withSLA(ctx, tc.TenantID, conversation, items); err != nil {
		return nil, false, err
	}
	if replay {
		subjectCommands.Inc("subject_create_replay")
		return items[0], false, nil
	}
	s.record(ctx, tc, ActionSubjectCreated, conversation, caseID, uuid.Nil, "", "subject_create")
	return items[0], true, nil
}
