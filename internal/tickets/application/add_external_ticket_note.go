package application

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	auditports "github.com/omnira/omnira/internal/audit/ports"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	ticketsdomain "github.com/omnira/omnira/internal/tickets/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
	"github.com/omnira/omnira/internal/tool/connectors"
)

// PermissionTicketNote: no new key. Writing to a ticket is what ticket.update already means (a Hub agent needs it in the contract's ceiling and in the grant).
const PermissionTicketNote = PermissionTicketUpdate

var (
	ErrNoteInvalid             = errors.New("tickets: the note is empty, too long or not plain text")
	ErrNoteIdempotencyMismatch = errors.New("tickets: Idempotency-Key was already used with a different note")
	ErrNoteNotSupported        = errors.New("tickets: this ticketing provider does not accept notes")
	ErrInvalidNoteCommand      = errors.New("tickets: tenant, conversation, actor, note and idempotency key are required")
)

// NoteOutcome is the provider-neutral result of an AddExternalTicketNote call. Every branch that reached a durable state returns a Result with err == nil.
type NoteOutcome string

const (
	// NoteSent: this call sent the note and the CRM confirmed it (it returned the follow-up id).
	NoteSent NoteOutcome = "sent"
	// NoteReplaySent: the same key had already been confirmed; nothing was sent now.
	NoteReplaySent NoteOutcome = "replay_sent"
	// NoteRejected: the CRM refused the note (invalid, credential, no such ticket). Nothing was written; FailureCode says which.
	NoteRejected NoteOutcome = "rejected"
	// NoteUncertain: the note may or may not be in the CRM. Never sent again by the application; a person checks the ticket first.
	NoteUncertain NoteOutcome = "uncertain"
	// NoteInProgress: the same key is still being sent by another request.
	NoteInProgress NoteOutcome = "in_progress"
	// NoteDuplicate: the same text was sent to this ticket moments ago under another key (a second click, another tab): not sent again.
	NoteDuplicate NoteOutcome = "duplicate"
)

type AddExternalTicketNoteCommand struct {
	TenantID       uuid.UUID
	ConversationID uuid.UUID
	ActorUserID    uuid.UUID
	Content        string
	Private        bool
	IdempotencyKey string
}

type NoteResult struct {
	Outcome          NoteOutcome
	AttemptID        uuid.UUID
	AttemptState     ticketsdomain.AttemptState
	LocalTicketID    uuid.UUID
	Provider         string
	ExternalTicketID string
	FollowupID       string
	Private          bool
	ContentChars     int
	FailureCode      string
}

type AddExternalTicketNoteService struct {
	perms        ports.PermissionChecker
	conversation ports.ConversationAuthorizer
	attempts     ports.NoteAttemptStore
	localTickets ports.LocalTicketStore
	runtime      ports.TicketingRuntimeResolver
	audit        auditports.AuditEventRepository
}

func NewAddExternalTicketNoteService(perms ports.PermissionChecker, conversation ports.ConversationAuthorizer, attempts ports.NoteAttemptStore, localTickets ports.LocalTicketStore, runtime ports.TicketingRuntimeResolver, audit auditports.AuditEventRepository) *AddExternalTicketNoteService {
	return &AddExternalTicketNoteService{perms: perms, conversation: conversation, attempts: attempts, localTickets: localTickets, runtime: runtime, audit: audit}
}

// noteRequestHash fingerprints the effective note: tenant, local ticket, provider, external ticket, visibility and the (trimmed) text. The actor is NOT in it,
// like the other attempt hashes: a colleague sending the same text is the same note, not a different one.
func noteRequestHash(tenantID, localTicketID uuid.UUID, provider, externalTicketID string, private bool, content string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{tenantID.String(), localTicketID.String(), provider, externalTicketID, strconv.FormatBool(private), content}, "\n")))
	return hex.EncodeToString(sum[:])
}

// isDefinitiveNoteRejection: the provider refused the request, so the note was not written. Anything else (WRITE_OUTCOME_UNKNOWN, PROVIDER_UNAVAILABLE,
// UNKNOWN_PROVIDER_ERROR such as a redirect) may have been written and is uncertain.
func isDefinitiveNoteRejection(code connectors.TicketingErrorCode) bool {
	switch code {
	case connectors.TicketingValidationError, connectors.TicketingUnauthorized, connectors.TicketingNotFound, connectors.TicketingNotMigrated:
		return true
	}
	return false
}

// AddExternalTicketNote registers a note on the EXTERNAL (CRM) ticket of a conversation. It is the sibling of UpdateExternalTicketStatus and reuses its whole
// door: the same key (ticket.update, so a Hub agent needs it in the grant), the same ownership of the conversation (the assignee, or conversation.manage), the
// same ticket (the conversation's active ticket, never one named by the caller), the same per-tenant runtime. What differs is what is written: the CRM documents
// no idempotency for a note, so
//   - one attempt row is recorded BEFORE the request leaves (and the audit, with no text) and exactly one request is made, never repeated;
//   - a result that does not prove the note was NOT written (timeout, transport error after sending, 5xx/429, an unreadable 2xx, a redirect) is UNCERTAIN: the
//     application never sends it again by itself and tells the person to check the ticket in the CRM first;
//   - the same Idempotency-Key is a replay (it answers what happened, it never sends); the same text to the same ticket under another key right after a
//     confirmed one is refused as a duplicate.
func (s *AddExternalTicketNoteService) AddExternalTicketNote(ctx context.Context, cmd AddExternalTicketNoteCommand) (*NoteResult, error) {
	if cmd.TenantID == uuid.Nil || cmd.ConversationID == uuid.Nil || cmd.ActorUserID == uuid.Nil || strings.TrimSpace(cmd.Content) == "" {
		return nil, ErrInvalidNoteCommand
	}
	if !idempotencyKeyPattern.MatchString(cmd.IdempotencyKey) {
		return nil, ErrInvalidIdempotencyKey
	}
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil || tc.TenantID != cmd.TenantID || tc.ActorID != cmd.ActorUserID || !servesTickets(tc) {
		return nil, ErrForbidden
	}
	// Authorization BEFORE anything durable or provider-facing, in the order of the status change.
	canWrite, err := s.perms.HasPermission(ctx, cmd.ActorUserID, PermissionTicketNote)
	if err != nil {
		return nil, err
	}
	if !canWrite {
		return nil, ErrForbidden
	}
	assignedTo, found, err := s.conversation.LoadAssignment(ctx, cmd.ConversationID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrConversationNotFound
	}
	if assignedTo == nil {
		return nil, ErrUnassigned
	}
	if *assignedTo != cmd.ActorUserID {
		canManage, err := s.perms.HasPermission(ctx, cmd.ActorUserID, PermissionConversationManage)
		if err != nil {
			return nil, err
		}
		if !canManage {
			return nil, ErrNotAssignedToYou
		}
	}
	content, err := connectors.ValidateTicketNote(cmd.Content)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNoteInvalid, err)
	}

	ticket, err := s.localTickets.FindActiveByConversation(ctx, cmd.ConversationID)
	if err != nil {
		return nil, err
	}
	if ticket == nil {
		return nil, ErrNoActiveTicket
	}
	hasProvider := ticket.Provider != nil && strings.TrimSpace(*ticket.Provider) != ""
	hasExternalID := ticket.ExternalTicketID != nil && strings.TrimSpace(*ticket.ExternalTicketID) != ""
	if hasProvider != hasExternalID {
		return nil, ErrInconsistentExternalLink
	}
	if !hasProvider {
		return nil, ErrTicketNotLinked
	}
	rt, err := s.runtime.Resolve(ctx, cmd.TenantID)
	if err != nil {
		return nil, err
	}
	if rt.TicketingConnector.Name() != *ticket.Provider {
		return nil, ErrProviderMismatch
	}
	noter, ok := rt.TicketingConnector.(connectors.TicketNoter)
	if !ok {
		return nil, ErrNoteNotSupported
	}

	chars := utf8.RuneCountInString(content)
	hash := noteRequestHash(cmd.TenantID, ticket.ID, *ticket.Provider, *ticket.ExternalTicketID, cmd.Private, content)
	attempt, outcome, err := s.attempts.Acquire(ctx, ports.AcquireNoteAttemptCommand{
		LocalTicketID: ticket.ID, ConversationID: cmd.ConversationID, ActorUserID: cmd.ActorUserID, IdempotencyKey: cmd.IdempotencyKey, RequestHash: hash,
		ContentChars: chars, Private: cmd.Private, Provider: *ticket.Provider, ExternalTicketID: *ticket.ExternalTicketID,
	})
	if err != nil {
		return nil, err
	}
	switch outcome {
	case ports.AcquireIdempotencyMismatch:
		return nil, ErrNoteIdempotencyMismatch
	case ports.AcquireBlockedByUnresolvedOperation:
		return resultOf(NoteDuplicate, attempt), nil
	case ports.AcquireExistingSameIntent:
		return replayNote(attempt), nil
	case ports.AcquireAcquired:
	default:
		return nil, fmt.Errorf("tickets: unknown acquire outcome %q", outcome)
	}

	// No audit, no send: the record of who sends what (sizes and ids, never the text) is written before the request leaves, in the same transaction.
	if err := s.auditSubmitted(ctx, cmd, ticket, attempt, chars); err != nil {
		return nil, err
	}

	res, sendErr := noter.AddTicketNote(ctx, attempt.ExternalTicketID, content, cmd.Private)
	if sendErr != nil {
		code := connectors.TicketingErrorCodeOf(sendErr)
		if isDefinitiveNoteRejection(code) {
			marked, err := s.attempts.MarkConfirmedFailure(ctx, attempt.ID, string(code))
			if err != nil {
				return s.uncertain(attempt, "RECORD_FAILED"), fmt.Errorf("tickets: note refused by the provider but the attempt could not be recorded: %w", err)
			}
			r := resultOf(NoteRejected, marked)
			r.FailureCode = string(code)
			return r, nil
		}
		marked, err := s.attempts.MarkOutcomeUnknown(ctx, attempt.ID, string(code))
		if err != nil {
			return s.uncertain(attempt, string(code)), fmt.Errorf("tickets: note outcome unknown and the attempt could not be recorded: %w", err)
		}
		r := resultOf(NoteUncertain, marked)
		r.FailureCode = string(code)
		return r, nil
	}
	if res == nil || res.ExternalTicketID != attempt.ExternalTicketID || strings.TrimSpace(res.FollowupID) == "" {
		// a success answer that does not name the ticket we wrote to, or carries no follow-up: not trusted, not repeated
		marked, err := s.attempts.MarkOutcomeUnknown(ctx, attempt.ID, string(connectors.TicketingWriteOutcomeUnknown))
		if err != nil {
			return s.uncertain(attempt, "RECORD_FAILED"), fmt.Errorf("tickets: note answer unusable and the attempt could not be recorded: %w", err)
		}
		r := resultOf(NoteUncertain, marked)
		r.FailureCode = string(connectors.TicketingWriteOutcomeUnknown)
		return r, nil
	}
	confirmed, err := s.attempts.MarkConfirmedSuccess(ctx, attempt.ID, res.FollowupID)
	if err != nil {
		// the CRM has the note, OMNIRA could not record it: never send again; the request fails loudly (and the person is told to check, not to retry)
		r := resultOf(NoteUncertain, attempt)
		r.FailureCode = "RECORD_FAILED"
		return r, fmt.Errorf("tickets: note confirmed by the provider but could not be durably recorded: %w", err)
	}
	return resultOf(NoteSent, confirmed), nil
}

func (s *AddExternalTicketNoteService) uncertain(a *ticketsdomain.ExternalNoteAttempt, code string) *NoteResult {
	r := resultOf(NoteUncertain, a)
	r.FailureCode = code
	return r
}

func resultOf(o NoteOutcome, a *ticketsdomain.ExternalNoteAttempt) *NoteResult {
	r := &NoteResult{Outcome: o, AttemptID: a.ID, AttemptState: a.State, LocalTicketID: a.LocalTicketID, Provider: a.Provider, ExternalTicketID: a.ExternalTicketID,
		Private: a.Private, ContentChars: a.ContentChars}
	if a.FollowupID != nil {
		r.FollowupID = *a.FollowupID
	}
	if a.FailureCode != nil {
		r.FailureCode = *a.FailureCode
	}
	return r
}

// replayNote answers what the attempt's own state says; it never sends.
func replayNote(a *ticketsdomain.ExternalNoteAttempt) *NoteResult {
	switch a.State {
	case ticketsdomain.AttemptConfirmedSuccess:
		return resultOf(NoteReplaySent, a)
	case ticketsdomain.AttemptConfirmedFailure:
		return resultOf(NoteRejected, a)
	case ticketsdomain.AttemptInFlight:
		return resultOf(NoteInProgress, a)
	default: // outcome_unknown
		return resultOf(NoteUncertain, a)
	}
}

func (s *AddExternalTicketNoteService) auditSubmitted(ctx context.Context, cmd AddExternalTicketNoteCommand, t *ticketsdomain.Ticket, a *ticketsdomain.ExternalNoteAttempt, chars int) error {
	ev, err := auditdomain.NewAuditEvent(cmd.TenantID, cmd.ActorUserID, auditdomain.ActionTicketNoteSubmitted, auditdomain.ResourceTicketNoteAttempt, a.ID, auditdomain.OutcomeSuccess, uuid.Nil)
	if err != nil {
		return err
	}
	ev.SetMetadata("local_ticket_id", t.ID.String())
	ev.SetMetadata("conversation_id", cmd.ConversationID.String())
	ev.SetMetadata("provider", a.Provider)
	ev.SetMetadata("external_ticket_id", a.ExternalTicketID)
	ev.SetMetadata("content_chars", chars)
	ev.SetMetadata("private", cmd.Private)
	if err := s.audit.Store(ctx, ev); err != nil {
		log.Printf("tickets: note audit failed (attempt=%s): %v", a.ID, err)
		return fmt.Errorf("tickets: note audit: %w", err)
	}
	return nil
}
