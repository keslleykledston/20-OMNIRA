package application

// The decisions of a person about the copilot's suggestions of a group (group-operations F7). Order of checks, the same as the other group commands: who is asking -> is the company's
// group_copilot_subjects switch on -> may they (service.update) -> is the conversation visible to them and a group -> the suggestion is of THIS conversation and still `proposed` ->
// the state it stood on is still the current one (else it becomes `superseded` and nothing is applied: a person's earlier decision always wins) -> the existing command runs with
// the permissions of the person who accepted. The AI has no door here: nothing in this file runs on a model's answer.

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	auditports "github.com/omnira/omnira/internal/audit/ports"
	"github.com/omnira/omnira/internal/grouptriage/domain"
	"github.com/omnira/omnira/internal/platform/opsmetrics"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// CopilotStore is the persistence of the suggestions (adapters.Store).
type CopilotStore interface {
	CopilotEnabled(ctx context.Context, tenant uuid.UUID) (bool, error)
	HasPermission(ctx context.Context, tenant, user uuid.UUID, key string) (bool, error)
	IsGroup(ctx context.Context, tenant, conversation uuid.UUID) (bool, error)
	ListSuggestions(ctx context.Context, tenant, conversation uuid.UUID, status string) ([]*domain.Suggestion, error)
	// GetSuggestion reads one suggestion of the conversation; forUpdate locks it (two decisions on the same suggestion are serialized).
	GetSuggestion(ctx context.Context, tenant, conversation, id uuid.UUID, forUpdate bool) (*domain.Suggestion, error)
	// CurrentStateHash is the hash of the state the suggestion stands on NOW (its subject and its cited messages), read under the caller's own rules.
	CurrentStateHash(ctx context.Context, tenant, conversation uuid.UUID, s *domain.Suggestion) (string, error)
	// Decide moves a PROPOSED suggestion to accepted | rejected | superseded (domain.ErrInvalidState when it is not proposed any more).
	Decide(ctx context.Context, tenant, conversation, id uuid.UUID, to string, reason *string, ref map[string]any, supersededReason string) (*domain.Suggestion, error)
	// ConversationSession is a service session of the conversation (the active one first), or nil.
	ConversationSession(ctx context.Context, tenant, conversation uuid.UUID) (*uuid.UUID, error)
	// Atomic runs fn so that a failure leaves nothing behind (a savepoint of the request transaction).
	Atomic(ctx context.Context, fn func(ctx context.Context) error) error
}

// CaseOpener opens the occurrence of a NEW subject through the service module, under the session of the person who accepted (their service.create); the key makes a repeated
// acceptance return the same occurrence.
type CaseOpener interface {
	OpenCase(ctx context.Context, title string, sessionID uuid.UUID, idempotencyKey string) (uuid.UUID, error)
}

const (
	ActionCopilotAccepted   auditdomain.AuditAction = "group.copilot_suggestion_accepted"
	ActionCopilotRejected   auditdomain.AuditAction = "group.copilot_suggestion_rejected"
	ActionCopilotSuperseded auditdomain.AuditAction = "group.copilot_suggestion_superseded"
)

var copilotCommands = opsmetrics.NewCounter("omnira_group_copilot_decisions_total", "Group copilot suggestions decided by people, by command", "command", "accept", "reject", "superseded")
var copilotRefusals = opsmetrics.NewCounter("omnira_group_copilot_decision_refused_total", "Group copilot decisions refused, by reason", "reason",
	"disabled", "forbidden", "not_found", "not_group", "invalid_state", "invalid", "needs_session")

// CopilotService is the accept / reject / list of the suggestions.
type CopilotService struct {
	store       CopilotStore
	subjects    *SubjectService
	obligations *Service
	opener      CaseOpener
	audit       auditports.AuditEventRepository
}

func NewCopilotService(store CopilotStore, subjects *SubjectService, obligations *Service, audit auditports.AuditEventRepository) *CopilotService {
	return &CopilotService{store: store, subjects: subjects, obligations: obligations, audit: audit}
}

// WithCaseOpener enables accepting `new_subject` (without it the suggestion answers 409 needs_session).
func (s *CopilotService) WithCaseOpener(o CaseOpener) *CopilotService { s.opener = o; return s }

func copilotRefuse(reason string, err error) error { copilotRefusals.Inc(reason); return err }

func (s *CopilotService) note(err error) error {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		copilotRefusals.Inc("not_found")
	case errors.Is(err, domain.ErrInvalidState):
		copilotRefusals.Inc("invalid_state")
	case errors.Is(err, domain.ErrInvalid):
		copilotRefusals.Inc("invalid")
	case errors.Is(err, domain.ErrForbidden), errors.Is(err, domain.ErrDisabled), errors.Is(err, domain.ErrSubjectsDisabled):
		copilotRefusals.Inc("forbidden")
	}
	return err
}

func (s *CopilotService) gate(ctx context.Context, tc *tenancydomain.TenantContext, conversation uuid.UUID, write bool) error {
	if tc == nil || tc.TenantID == uuid.Nil || tc.ActorID == uuid.Nil {
		return copilotRefuse("forbidden", domain.ErrForbidden)
	}
	on, err := s.store.CopilotEnabled(ctx, tc.TenantID)
	if err != nil {
		return err
	}
	if !on {
		return copilotRefuse("disabled", domain.ErrCopilotDisabled)
	}
	if write {
		ok, err := s.store.HasPermission(ctx, tc.TenantID, tc.ActorID, "service.update")
		if err != nil {
			return err
		}
		if !ok {
			return copilotRefuse("forbidden", domain.ErrForbidden)
		}
	}
	isGroup, err := s.store.IsGroup(ctx, tc.TenantID, conversation)
	if err != nil {
		return s.note(err)
	}
	if !isGroup {
		return copilotRefuse("not_group", domain.ErrNotGroup)
	}
	return nil
}

func (s *CopilotService) record(ctx context.Context, tc *tenancydomain.TenantContext, action auditdomain.AuditAction, sg *domain.Suggestion, command string) {
	copilotCommands.Inc(command)
	if s.audit == nil || sg == nil {
		return
	}
	// the actor is the REAL person; ids and enums only (never the text of a message or of a draft)
	if ev, err := auditdomain.NewAuditEvent(tc.TenantID, tc.ActorID, action, auditdomain.ResourceConversation, sg.ConversationID, auditdomain.OutcomeSuccess, uuid.Nil); err == nil {
		ev.SetMetadata("suggestion_id", sg.ID.String())
		ev.SetMetadata("kind", sg.Kind)
		ev.SetMetadata("status", sg.Status)
		_ = s.audit.Store(ctx, ev)
	}
}

// List returns the suggestions of a group conversation (status: proposed (default) | accepted | rejected | superseded | expired | all), newest first.
func (s *CopilotService) List(ctx context.Context, tc *tenancydomain.TenantContext, conversation uuid.UUID, status string) ([]*domain.Suggestion, error) {
	switch status {
	case "":
		status = domain.SuggProposed
	case "all", domain.SuggProposed, domain.SuggAccepted, domain.SuggRejected, domain.SuggSuperseded, domain.SuggExpired:
	default:
		return nil, copilotRefuse("invalid", domain.ErrInvalid)
	}
	if err := s.gate(ctx, tc, conversation, false); err != nil {
		return nil, err
	}
	out, err := s.store.ListSuggestions(ctx, tc.TenantID, conversation, status)
	return out, s.note(err)
}

// AcceptResult is what accepting produced: what was written (ids), or the text of a draft.
type AcceptResult struct {
	Suggestion *domain.Suggestion `json:"suggestion"`
	// Applied lists what was done with the person's own permissions: tied message ids, the obligation, the new occurrence.
	Applied map[string]any `json:"applied"`
	// Draft is set only for the drafts: the text goes to the composer / the ERP preview of F6 for the person to review; nothing was sent.
	Draft *Draft `json:"draft,omitempty"`
}

// Draft is the text a draft suggestion hands back.
type Draft struct {
	Kind             string     `json:"kind"`
	Text             string     `json:"text"`
	ServiceCaseID    *uuid.UUID `json:"service_case_id,omitempty"`
	ExternalTicketID *string    `json:"external_ticket_id,omitempty"`
}

// Accept applies a suggestion with the permissions of tc's person.
func (s *CopilotService) Accept(ctx context.Context, tc *tenancydomain.TenantContext, conversation, id uuid.UUID) (*AcceptResult, error) {
	if err := s.gate(ctx, tc, conversation, true); err != nil {
		return nil, err
	}
	sg, err := s.store.GetSuggestion(ctx, tc.TenantID, conversation, id, true)
	if err != nil {
		return nil, s.note(err)
	}
	if sg.Status != domain.SuggProposed {
		return nil, copilotRefuse("invalid_state", domain.ErrInvalidState)
	}
	// revalidate: a decision of a person after the model read the state (a subject resolved, an obligation closed, a message already tied) wins; the suggestion is retired, not applied
	cur, err := s.store.CurrentStateHash(ctx, tc.TenantID, conversation, sg)
	if err != nil {
		return nil, s.note(err)
	}
	if cur != sg.BasedOnStateHash {
		out, derr := s.store.Decide(ctx, tc.TenantID, conversation, id, domain.SuggSuperseded, nil, nil, "state_changed")
		if derr != nil {
			return nil, s.note(derr)
		}
		s.record(ctx, tc, ActionCopilotSuperseded, out, "superseded")
		return nil, domain.ErrSuperseded
	}
	res := &AcceptResult{Applied: map[string]any{}}
	if domain.IsDraftKind(sg.Kind) {
		if sg.Text == nil {
			return nil, copilotRefuse("invalid", domain.ErrInvalid)
		}
		res.Draft = &Draft{Kind: sg.Kind, Text: *sg.Text, ServiceCaseID: sg.ServiceCaseID, ExternalTicketID: sg.ExternalTicketID}
	} else if err := s.store.Atomic(ctx, func(actx context.Context) error { return s.apply(actx, tc, conversation, sg, res) }); err != nil {
		return nil, err
	}
	out, err := s.store.Decide(ctx, tc.TenantID, conversation, id, domain.SuggAccepted, nil, res.Applied, "")
	if err != nil {
		return nil, s.note(err)
	}
	res.Suggestion = out
	s.record(ctx, tc, ActionCopilotAccepted, out, "accept")
	return res, nil
}

// apply runs the existing commands, each with its own checks and the caller's permissions (a refusal aborts the whole acceptance: nothing stays half done).
func (s *CopilotService) apply(ctx context.Context, tc *tenancydomain.TenantContext, conversation uuid.UUID, sg *domain.Suggestion, res *AcceptResult) error {
	switch sg.Kind {
	case domain.SuggAssignMessage:
		if sg.ServiceCaseID == nil {
			return copilotRefuse("invalid", domain.ErrInvalid)
		}
		var tied []string
		for _, m := range sg.EvidenceMessageIDs {
			if _, _, err := s.subjects.AddEvidence(ctx, tc, conversation, *sg.ServiceCaseID, m, domain.RelationEvidence); err != nil {
				return err
			}
			tied = append(tied, m.String())
		}
		res.Applied["service_case_id"], res.Applied["message_ids"] = sg.ServiceCaseID.String(), tied
	case domain.SuggReplyObligation:
		if len(sg.EvidenceMessageIDs) == 0 {
			return copilotRefuse("invalid", domain.ErrInvalid)
		}
		o, _, err := s.obligations.Create(ctx, tc, conversation, CreateInput{OriginMessageID: sg.EvidenceMessageIDs[0], ServiceCaseID: sg.ServiceCaseID})
		if err != nil {
			return err
		}
		res.Applied["obligation_id"], res.Applied["message_id"] = o.ID.String(), sg.EvidenceMessageIDs[0].String()
	case domain.SuggNewSubject:
		if sg.Title == nil || len(sg.EvidenceMessageIDs) == 0 {
			return copilotRefuse("invalid", domain.ErrInvalid)
		}
		if s.opener == nil {
			return copilotRefuse("needs_session", domain.ErrNeedsSession)
		}
		session, err := s.store.ConversationSession(ctx, tc.TenantID, conversation)
		if err != nil {
			return s.note(err)
		}
		if session == nil {
			return copilotRefuse("needs_session", domain.ErrNeedsSession)
		}
		caseID, err := s.opener.OpenCase(ctx, *sg.Title, *session, "gcs:"+sg.ID.String())
		if err != nil {
			return err
		}
		var tied []string
		for i, m := range sg.EvidenceMessageIDs {
			rel := domain.RelationEvidence
			if i == 0 {
				rel = domain.RelationOrigin
			}
			if _, _, err := s.subjects.AddEvidence(ctx, tc, conversation, caseID, m, rel); err != nil {
				return err
			}
			tied = append(tied, m.String())
		}
		res.Applied["service_case_id"], res.Applied["message_ids"] = caseID.String(), tied
	default:
		return copilotRefuse("invalid", domain.ErrInvalid)
	}
	return nil
}

// Reject retires a proposed suggestion with the reason the person gave (required, up to 300 characters). It changes nothing else.
func (s *CopilotService) Reject(ctx context.Context, tc *tenancydomain.TenantContext, conversation, id uuid.UUID, reason string) (*domain.Suggestion, error) {
	reason = strings.TrimSpace(reason)
	if n := len([]rune(reason)); n < 1 || n > 300 {
		return nil, copilotRefuse("invalid", domain.ErrInvalid)
	}
	if err := s.gate(ctx, tc, conversation, true); err != nil {
		return nil, err
	}
	if _, err := s.store.GetSuggestion(ctx, tc.TenantID, conversation, id, true); err != nil {
		return nil, s.note(err)
	}
	out, err := s.store.Decide(ctx, tc.TenantID, conversation, id, domain.SuggRejected, &reason, nil, "")
	if err != nil {
		return nil, s.note(err)
	}
	s.record(ctx, tc, ActionCopilotRejected, out, "reject")
	return out, nil
}
