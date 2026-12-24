// Package application: the commands of the group reply obligations. Order of checks (the same for every command): who is asking (a real person, directly or through a Hub
// delegation) -> is the company's switch on -> may they triage (service.create, asked of the database) -> is the conversation visible to them and a group -> the command.
// The tenant is ALWAYS the TenantContext's, never a value of the payload.
package application

import (
	"context"
	"errors"

	"github.com/google/uuid"
	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	auditports "github.com/omnira/omnira/internal/audit/ports"
	"github.com/omnira/omnira/internal/grouptriage/domain"
	"github.com/omnira/omnira/internal/platform/opsmetrics"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// Store is the persistence the commands need (adapters.Store).
type Store interface {
	Enabled(ctx context.Context, tenant uuid.UUID) (bool, error)
	HasPermission(ctx context.Context, tenant, user uuid.UUID, key string) (bool, error)
	IsGroup(ctx context.Context, tenant, conversation uuid.UUID) (bool, error)
	MessageInConversation(ctx context.Context, tenant, conversation, message uuid.UUID) error
	ServiceCaseVisible(ctx context.Context, tenant, id uuid.UUID) error
	TopicVisible(ctx context.Context, tenant, id uuid.UUID) error
	Create(ctx context.Context, n NewObligation) (*domain.Obligation, bool, error)
	Get(ctx context.Context, tenant, conversation, id uuid.UUID) (*domain.Obligation, error)
	List(ctx context.Context, tenant, conversation uuid.UUID, status string) ([]*domain.Obligation, error)
	Transition(ctx context.Context, tenant, conversation, id uuid.UUID, version int, to domain.Status, from []domain.Status, note *string) (*domain.Obligation, error)
	Update(ctx context.Context, tenant, conversation, id uuid.UUID, version int, p domain.Patch) (*domain.Obligation, error)
}

// NewObligation mirrors adapters.NewObligation (kept here so the service does not import its adapter).
type NewObligation struct {
	Tenant, Conversation, OriginMessage uuid.UUID
	ServiceCase, Topic, Assignee        *uuid.UUID
	Note                                *string
}

// Audit actions of this module (ids and enums only in the metadata, never a message text).
const (
	ActionCreated   auditdomain.AuditAction = "group.reply_obligation_created"
	ActionResolved  auditdomain.AuditAction = "group.reply_obligation_resolved"
	ActionDismissed auditdomain.AuditAction = "group.reply_obligation_dismissed"
	ActionReopened  auditdomain.AuditAction = "group.reply_obligation_reopened"
	ActionUpdated   auditdomain.AuditAction = "group.reply_obligation_updated"
)

var commands = opsmetrics.NewCounter("omnira_group_reply_obligation_commands_total", "Group reply obligation commands that succeeded, by command", "command", "create", "resolve", "dismiss", "reopen", "update")
var refusals = opsmetrics.NewCounter("omnira_group_reply_obligation_refused_total", "Group reply obligation commands refused, by reason", "reason",
	"disabled", "forbidden", "not_found", "not_group", "version_conflict", "invalid_state", "invalid")

// Commands reads the success counter of a command (tests).
func Commands(c domain.Command) uint64 { return commands.Value(string(c)) }

type Service struct {
	store Store
	audit auditports.AuditEventRepository
}

func NewService(store Store, audit auditports.AuditEventRepository) *Service {
	return &Service{store: store, audit: audit}
}

// gate runs the checks common to every command (and to the list, which needs no service.create).
func (s *Service) gate(ctx context.Context, tc *tenancydomain.TenantContext, conversation uuid.UUID, write bool) error {
	if tc == nil || tc.TenantID == uuid.Nil || tc.ActorID == uuid.Nil {
		return refuse("forbidden", domain.ErrForbidden)
	}
	on, err := s.store.Enabled(ctx, tc.TenantID)
	if err != nil {
		return err
	}
	if !on {
		return refuse("disabled", domain.ErrDisabled)
	}
	if write {
		ok, err := s.store.HasPermission(ctx, tc.TenantID, tc.ActorID, "service.create")
		if err != nil {
			return err
		}
		if !ok {
			return refuse("forbidden", domain.ErrForbidden)
		}
	}
	isGroup, err := s.store.IsGroup(ctx, tc.TenantID, conversation)
	if err != nil {
		return s.note(err)
	}
	if !isGroup {
		return refuse("not_group", domain.ErrNotGroup)
	}
	return nil
}

func refuse(reason string, err error) error { refusals.Inc(reason); return err }

// note counts the domain refusals that come from the store.
func (s *Service) note(err error) error {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		refusals.Inc("not_found")
	case errors.Is(err, domain.ErrVersionConflict):
		refusals.Inc("version_conflict")
	case errors.Is(err, domain.ErrInvalidState):
		refusals.Inc("invalid_state")
	case errors.Is(err, domain.ErrInvalid):
		refusals.Inc("invalid")
	case errors.Is(err, domain.ErrForbidden):
		refusals.Inc("forbidden")
	}
	return err
}

func (s *Service) record(ctx context.Context, tc *tenancydomain.TenantContext, action auditdomain.AuditAction, o *domain.Obligation, cmd domain.Command) {
	commands.Inc(string(cmd))
	if s.audit == nil || o == nil {
		return
	}
	// the actor is the REAL person (a Hub agent included); the conversation is the audited resource, the obligation an id in the metadata
	if ev, err := auditdomain.NewAuditEvent(tc.TenantID, tc.ActorID, action, auditdomain.ResourceConversation, o.ConversationID, auditdomain.OutcomeSuccess, uuid.Nil); err == nil {
		ev.SetMetadata("obligation_id", o.ID.String())
		ev.SetMetadata("status", string(o.Status))
		ev.SetMetadata("version", o.Version)
		if o.OriginMessageID != nil {
			ev.SetMetadata("origin_message_id", o.OriginMessageID.String())
		}
		_ = s.audit.Store(ctx, ev)
	}
}

// CreateInput is the manual triage "this message needs an answer".
type CreateInput struct {
	OriginMessageID uuid.UUID
	ServiceCaseID   *uuid.UUID
	TopicThreadID   *uuid.UUID
	AssignedUserID  *uuid.UUID
	Note            *string
}

// Create marks the message as needing an answer. Idempotent per message: a second call returns the open obligation (created=false).
func (s *Service) Create(ctx context.Context, tc *tenancydomain.TenantContext, conversation uuid.UUID, in CreateInput) (*domain.Obligation, bool, error) {
	if err := s.gate(ctx, tc, conversation, true); err != nil {
		return nil, false, err
	}
	if in.OriginMessageID == uuid.Nil {
		return nil, false, refuse("invalid", domain.ErrInvalid)
	}
	if err := s.store.MessageInConversation(ctx, tc.TenantID, conversation, in.OriginMessageID); err != nil {
		return nil, false, s.note(err)
	}
	if err := s.checkRefs(ctx, tc, in.ServiceCaseID, in.TopicThreadID); err != nil {
		return nil, false, err
	}
	if err := s.checkAssignee(ctx, tc, in.AssignedUserID); err != nil {
		return nil, false, err
	}
	o, created, err := s.store.Create(ctx, NewObligation{Tenant: tc.TenantID, Conversation: conversation, OriginMessage: in.OriginMessageID,
		ServiceCase: in.ServiceCaseID, Topic: in.TopicThreadID, Assignee: in.AssignedUserID, Note: in.Note})
	if err != nil {
		return nil, false, s.note(err)
	}
	if created {
		s.record(ctx, tc, ActionCreated, o, domain.CmdCreate)
	}
	return o, created, nil
}

func (s *Service) checkRefs(ctx context.Context, tc *tenancydomain.TenantContext, caseID, topic *uuid.UUID) error {
	if caseID != nil {
		if err := s.store.ServiceCaseVisible(ctx, tc.TenantID, *caseID); err != nil {
			if errors.Is(err, domain.ErrNotFound) {
				return refuse("invalid", domain.ErrInvalid)
			}
			return err
		}
	}
	if topic != nil {
		if err := s.store.TopicVisible(ctx, tc.TenantID, *topic); err != nil {
			if errors.Is(err, domain.ErrNotFound) {
				return refuse("invalid", domain.ErrInvalid)
			}
			return err
		}
	}
	return nil
}

// checkAssignee: assigning to yourself needs only service.create; assigning to somebody else needs service.assign.
func (s *Service) checkAssignee(ctx context.Context, tc *tenancydomain.TenantContext, assignee *uuid.UUID) error {
	if assignee == nil || *assignee == tc.ActorID {
		return nil
	}
	ok, err := s.store.HasPermission(ctx, tc.TenantID, tc.ActorID, "service.assign")
	if err != nil {
		return err
	}
	if !ok {
		return refuse("forbidden", domain.ErrForbidden)
	}
	return nil
}

// Status runs resolve | dismiss | reopen at the version the caller read.
func (s *Service) Status(ctx context.Context, tc *tenancydomain.TenantContext, conversation, id uuid.UUID, cmd domain.Command, version int, note *string) (*domain.Obligation, error) {
	to, from, ok := cmd.Target()
	if !ok || version < 1 {
		return nil, refuse("invalid", domain.ErrInvalid)
	}
	if err := s.gate(ctx, tc, conversation, true); err != nil {
		return nil, err
	}
	o, err := s.store.Transition(ctx, tc.TenantID, conversation, id, version, to, from, note)
	if err != nil {
		return nil, s.note(err)
	}
	action := map[domain.Command]auditdomain.AuditAction{domain.CmdResolve: ActionResolved, domain.CmdDismiss: ActionDismissed, domain.CmdReopen: ActionReopened}[cmd]
	s.record(ctx, tc, action, o, cmd)
	return o, nil
}

// Update changes the occurrence / topic link, the assignee or the note at the version the caller read.
func (s *Service) Update(ctx context.Context, tc *tenancydomain.TenantContext, conversation, id uuid.UUID, version int, p domain.Patch) (*domain.Obligation, error) {
	if version < 1 || p.Empty() {
		return nil, refuse("invalid", domain.ErrInvalid)
	}
	if err := s.gate(ctx, tc, conversation, true); err != nil {
		return nil, err
	}
	if p.ServiceCaseSet {
		if err := s.checkRefs(ctx, tc, p.ServiceCaseID, nil); err != nil {
			return nil, err
		}
	}
	if p.TopicThreadSet {
		if err := s.checkRefs(ctx, tc, nil, p.TopicThreadID); err != nil {
			return nil, err
		}
	}
	if p.AssigneeSet {
		if err := s.checkAssignee(ctx, tc, p.AssignedUserID); err != nil {
			return nil, err
		}
	}
	o, err := s.store.Update(ctx, tc.TenantID, conversation, id, version, p)
	if err != nil {
		return nil, s.note(err)
	}
	s.record(ctx, tc, ActionUpdated, o, domain.CmdUpdate)
	return o, nil
}

// List returns the obligations of a group conversation (status "", "all", open, resolved or dismissed). Anyone who may read the conversation may read them.
func (s *Service) List(ctx context.Context, tc *tenancydomain.TenantContext, conversation uuid.UUID, status string) ([]*domain.Obligation, error) {
	switch status {
	case "", "all", "open", "resolved", "dismissed":
	default:
		return nil, refuse("invalid", domain.ErrInvalid)
	}
	if err := s.gate(ctx, tc, conversation, false); err != nil {
		return nil, err
	}
	out, err := s.store.List(ctx, tc.TenantID, conversation, status)
	return out, s.note(err)
}
