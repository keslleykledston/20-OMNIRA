package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
	ticketsports "github.com/omnira/omnira/internal/tickets/ports"
)

// externalTicketNoter is the seam of the "add a note to the CRM ticket" route: narrow on purpose so HTTP tests can inject a fake.
// *ticketsapplication.AddExternalTicketNoteService satisfies it.
type externalTicketNoter interface {
	AddExternalTicketNote(ctx context.Context, cmd ticketsapplication.AddExternalTicketNoteCommand) (*ticketsapplication.NoteResult, error)
}

// externalTicketNoterShort is the optional second door of the note service (CP.09 R9): the same note with no transaction held while the CRM answers.
type externalTicketNoterShort interface {
	AddExternalTicketNoteShort(ctx context.Context, act ticketsapplication.SessionRunner, settle ticketsapplication.SettleRunner, cmd ticketsapplication.AddExternalTicketNoteCommand) (*ticketsapplication.NoteResult, error)
}

// SetAddTicketNoteService wires the note route. Nil (the default) answers 503 like every ticket route without its service.
func (h *CRMHandlers) SetAddTicketNoteService(svc externalTicketNoter) { h.addTicketNoteService = svc }

// noteBodyLimit bounds the request body: 8000 characters is at most 32 KB of UTF-8, plus the envelope.
const noteBodyLimit = 64 << 10

// addTicketNoteRequest: Private is a pointer on purpose. A note the client did not classify is refused instead of becoming a public one by default (a public
// note is what the CRM shows to the customer's side).
type addTicketNoteRequest struct {
	Content string `json:"content"`
	Private *bool  `json:"private"`
	// ServiceCaseID (optional): the demand whose ticket is meant; without it, the conversation's active ticket.
	ServiceCaseID *uuid.UUID `json:"service_case_id"`
}

type addTicketNoteResponse struct {
	Outcome          string `json:"outcome"`
	AttemptID        string `json:"attempt_id,omitempty"`
	LocalTicketID    string `json:"local_ticket_id,omitempty"`
	Provider         string `json:"provider,omitempty"`
	ExternalTicketID string `json:"external_ticket_id,omitempty"`
	FollowupID       string `json:"followup_id,omitempty"`
	Private          bool   `json:"private"`
	ContentChars     int    `json:"content_chars,omitempty"`
	Replayed         bool   `json:"replayed"`
}

// noteProblem is the body of every non-success answer: a stable Code the screen acts on, and a message that never carries the note, the CRM's own words or a credential.
type noteProblem struct {
	Error       string `json:"error"`
	Code        string `json:"code"`
	AttemptID   string `json:"attempt_id,omitempty"`
	FailureCode string `json:"failure_code,omitempty"`
}

func writeNoteJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func noteFail(w http.ResponseWriter, status int, code, msg string) {
	writeNoteJSON(w, status, noteProblem{Error: msg, Code: code})
}

// AddTicketNote — POST /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/ticket/note
// Header Idempotency-Key (required); body {"content": "...", "private": true|false} (both required). The ticket is the conversation's own linked CRM ticket; the
// caller never names it. 200 sent | replay; 409 NOTE_OUTCOME_UNCERTAIN (check the ticket in the CRM before sending again) | NOTE_IN_PROGRESS | NOTE_DUPLICATE;
// 422 NOTE_REJECTED (the CRM refused it, nothing written).
func (h *CRMHandlers) AddTicketNote(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := authn.FromContext(ctx); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h.addTicketNoteService == nil {
		ticketingUnavailable(w)
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		noteFail(w, http.StatusBadRequest, "IDEMPOTENCY_KEY_REQUIRED", "missing or empty Idempotency-Key header")
		return
	}
	tid, err := uuid.Parse(r.PathValue("tenant_id"))
	if err != nil {
		noteFail(w, http.StatusBadRequest, "INVALID_TENANT", "invalid tenant ID")
		return
	}
	cid, err := uuid.Parse(r.PathValue("conversation_id"))
	if err != nil {
		noteFail(w, http.StatusBadRequest, "INVALID_CONVERSATION", "invalid conversation ID")
		return
	}
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.ActorID == uuid.Nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var req addTicketNoteRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, noteBodyLimit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		noteFail(w, http.StatusBadRequest, "INVALID_BODY", "invalid request body")
		return
	}
	if req.Private == nil {
		noteFail(w, http.StatusBadRequest, "PRIVATE_REQUIRED", "private (true: internal, false: public) is required")
		return
	}

	noteCmd := ticketsapplication.AddExternalTicketNoteCommand{
		TenantID: tid, ConversationID: cid, ActorUserID: tc.ActorID, Content: req.Content, Private: *req.Private, IdempotencyKey: key, ServiceCaseID: req.ServiceCaseID,
	}
	var res *ticketsapplication.NoteResult
	if short, ok := h.addTicketNoteService.(externalTicketNoterShort); ok && h.dbPool != nil {
		// CP.09 R9: the CRM is written with no transaction held. The request's own transaction ends here (the authorization the middleware recorded is
		// committed); the service records its intent and the audit of the submission in a short session BEFORE the request leaves, the outcome in a system
		// session of the attempt's tenant, and revalidates the agent in a last short session. The answer leaves only after that last commit.
		if rerr := platformdb.ReleaseSession(ctx, w); rerr != nil {
			log.Printf("tickets add note: release session: %v", rerr)
			noteFail(w, http.StatusInternalServerError, "INTERNAL", "internal server error")
			return
		}
		res, err = short.AddExternalTicketNoteShort(ctx, ticketsadapters.NewActRunner(h.dbPool, tc.ActorID), ticketsadapters.NewSettleRunner(h.dbPool), noteCmd)
	} else {
		res, err = h.addTicketNoteService.AddExternalTicketNote(ctx, noteCmd)
	}
	if err != nil {
		if res != nil && res.Outcome == ticketsapplication.NoteUncertain {
			// the CRM may have the note and OMNIRA could not record the answer: still "check before sending again", never a plain 500
			log.Printf("tickets add note: %v", err)
			writeNoteOutcome(w, res)
			return
		}
		failAddTicketNote(w, err)
		return
	}
	writeNoteOutcome(w, res)
}

func writeNoteOutcome(w http.ResponseWriter, res *ticketsapplication.NoteResult) {
	switch res.Outcome {
	case ticketsapplication.NoteSent, ticketsapplication.NoteReplaySent:
		if res.Outcome == ticketsapplication.NoteReplaySent {
			w.Header().Set("Idempotent-Replayed", "true")
		}
		writeNoteJSON(w, http.StatusOK, addTicketNoteResponse{
			Outcome: string(res.Outcome), AttemptID: res.AttemptID.String(), LocalTicketID: res.LocalTicketID.String(), Provider: res.Provider,
			ExternalTicketID: res.ExternalTicketID, FollowupID: res.FollowupID, Private: res.Private, ContentChars: res.ContentChars,
			Replayed: res.Outcome == ticketsapplication.NoteReplaySent,
		})
	case ticketsapplication.NoteRejected:
		writeNoteJSON(w, http.StatusUnprocessableEntity, noteProblem{Error: "the CRM refused the note; nothing was written", Code: "NOTE_REJECTED", AttemptID: res.AttemptID.String(), FailureCode: res.FailureCode})
	case ticketsapplication.NoteUncertain:
		writeNoteJSON(w, http.StatusConflict, noteProblem{Error: "it could not be confirmed whether the note reached the CRM: check the ticket there before sending again", Code: "NOTE_OUTCOME_UNCERTAIN", AttemptID: res.AttemptID.String(), FailureCode: res.FailureCode})
	case ticketsapplication.NoteInProgress:
		writeNoteJSON(w, http.StatusConflict, noteProblem{Error: "this note is still being sent", Code: "NOTE_IN_PROGRESS", AttemptID: res.AttemptID.String()})
	case ticketsapplication.NoteDuplicate:
		writeNoteJSON(w, http.StatusConflict, noteProblem{Error: "the same note was just sent to this ticket", Code: "NOTE_DUPLICATE", AttemptID: res.AttemptID.String()})
	default:
		log.Printf("tickets add note: unknown outcome %q", res.Outcome)
		noteFail(w, http.StatusInternalServerError, "INTERNAL", "internal server error")
	}
}

func failAddTicketNote(w http.ResponseWriter, err error) {
	var resErr *ticketsports.ResolutionError
	switch {
	case errors.As(err, &resErr):
		ticketingUnavailable(w)
	case errors.Is(err, ticketsapplication.ErrNoteInvalid):
		noteFail(w, http.StatusBadRequest, "NOTE_INVALID", "the note is empty, too long or has characters that are not allowed")
	case errors.Is(err, ticketsapplication.ErrInvalidIdempotencyKey), errors.Is(err, ticketsapplication.ErrInvalidNoteCommand):
		noteFail(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid request")
	case errors.Is(err, ticketsapplication.ErrForbidden), errors.Is(err, ticketsapplication.ErrNotAssignedToYou):
		noteFail(w, http.StatusForbidden, "FORBIDDEN", "forbidden")
	case errors.Is(err, ticketsapplication.ErrConversationNotFound), errors.Is(err, ticketsapplication.ErrNoActiveTicket):
		noteFail(w, http.StatusNotFound, "NO_ACTIVE_TICKET", "no active ticket for this conversation")
	case errors.Is(err, ticketsports.ErrCaseNotInConversation):
		noteFail(w, http.StatusNotFound, "CASE_NOT_IN_CONVERSATION", "the demand does not belong to this conversation")
	case errors.Is(err, ticketsapplication.ErrUnassigned):
		noteFail(w, http.StatusConflict, "UNASSIGNED", "conversation must be assigned before a note can be sent")
	case errors.Is(err, ticketsapplication.ErrTicketNotLinked):
		noteFail(w, http.StatusConflict, "TICKET_NOT_LINKED", "active ticket is not linked to an external ticket")
	case errors.Is(err, ticketsapplication.ErrInconsistentExternalLink), errors.Is(err, ticketsapplication.ErrProviderMismatch):
		noteFail(w, http.StatusConflict, "RECONCILIATION_REQUIRED", "ticket requires reconciliation")
	case errors.Is(err, ticketsapplication.ErrNoteNotSupported):
		noteFail(w, http.StatusConflict, "NOTE_NOT_SUPPORTED", "this ticketing provider does not accept notes")
	case errors.Is(err, ticketsapplication.ErrNoteIdempotencyMismatch):
		noteFail(w, http.StatusUnprocessableEntity, "IDEMPOTENCY_KEY_REUSED", "idempotency key already used with a different note")
	case errors.Is(err, tenancyadapters.ErrServeDenied):
		// the Hub grant was revoked while the CRM answered (phase C re-authorizes): the refusal a stranger gets, no data
		noteFail(w, http.StatusNotFound, "NOT_FOUND", "not found")
	default:
		log.Printf("tickets add note: %v", err)
		noteFail(w, http.StatusInternalServerError, "INTERNAL", "internal server error")
	}
}
