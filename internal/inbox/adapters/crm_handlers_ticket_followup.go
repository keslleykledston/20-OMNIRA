package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
	ticketsdomain "github.com/omnira/omnira/internal/tickets/domain"
	ticketsports "github.com/omnira/omnira/internal/tickets/ports"
)

// externalTicketFollowup is the seam of the "add to the ticket" routes (a follow-up with files): narrow on purpose so HTTP tests can inject a fake.
// *ticketsapplication.AddExternalTicketFollowupService satisfies it.
type externalTicketFollowup interface {
	AddExternalTicketFollowup(ctx context.Context, cmd ticketsapplication.AddFollowupCommand) (*ticketsapplication.FollowupResult, error)
	RetryFollowupFiles(ctx context.Context, cmd ticketsapplication.RetryFollowupFilesCommand) (*ticketsapplication.FollowupResult, error)
	ReconcileFollowup(ctx context.Context, cmd ticketsapplication.ReconcileFollowupCommand) (*ticketsapplication.FollowupResult, error)
	ReconcileFollowupByRead(ctx context.Context, cmd ticketsapplication.ReconcileByReadCommand) (*ticketsapplication.FollowupResult, error)
	GetFollowup(ctx context.Context, q ticketsapplication.GetFollowupQuery) (*ticketsapplication.FollowupResult, error)
}

// externalTicketFollowupShort is the optional second door of the follow-up service (CP.09 R9): the same operations with no transaction held while the CRM
// answers (the text, each file's upload, the read of the timeline). The service decides the sessions; the handler only releases the request's transaction
// first. A fake without these methods keeps the old path.
type externalTicketFollowupShort interface {
	AddExternalTicketFollowupShort(ctx context.Context, act ticketsapplication.SessionRunner, settle ticketsapplication.SettleRunner, cmd ticketsapplication.AddFollowupCommand) (*ticketsapplication.FollowupResult, error)
	RetryFollowupFilesShort(ctx context.Context, act ticketsapplication.SessionRunner, settle ticketsapplication.SettleRunner, cmd ticketsapplication.RetryFollowupFilesCommand) (*ticketsapplication.FollowupResult, error)
	ReconcileFollowupByReadShort(ctx context.Context, act ticketsapplication.SessionRunner, cmd ticketsapplication.ReconcileByReadCommand) (*ticketsapplication.FollowupResult, error)
}

// followupShort: the Short door of the wired service and the runners, after ending the request's own transaction (the authorization the middleware recorded
// is committed). ok=false: no Short door (or no pool): the caller uses the old path. rejected=true: the answer was already written.
func (h *CRMHandlers) followupShort(w http.ResponseWriter, r *http.Request, actor uuid.UUID) (short externalTicketFollowupShort, act ticketsapplication.SessionRunner, settle ticketsapplication.SettleRunner, ok, rejected bool) {
	short, isShort := h.addTicketFollowupService.(externalTicketFollowupShort)
	if !isShort || h.dbPool == nil {
		return nil, nil, nil, false, false
	}
	if err := platformdb.ReleaseSession(r.Context(), w); err != nil {
		log.Printf("tickets followup: release session: %v", err)
		followupFail(w, http.StatusInternalServerError, "INTERNAL", "internal server error")
		return nil, nil, nil, false, true
	}
	return short, ticketsadapters.NewActRunner(h.dbPool, actor), ticketsadapters.NewSettleRunner(h.dbPool), true, false
}

// SetAddTicketFollowupService wires the follow-up routes. Nil (the default) answers 503 like every ticket route without its service.
func (h *CRMHandlers) SetAddTicketFollowupService(svc externalTicketFollowup) {
	h.addTicketFollowupService = svc
}

// followupBodyLimit: the text (at most 8000 characters, 32 KB of UTF-8) plus up to 100 message ids and 10 file ids.
const followupBodyLimit = 128 << 10

type addTicketFollowupRequest struct {
	Content string `json:"content"`
	// Private is a pointer on purpose, like the note: a follow-up the client did not classify is refused instead of becoming a public one.
	Private       *bool       `json:"private"`
	MessageIDs    []uuid.UUID `json:"message_ids"`
	AttachmentIDs []uuid.UUID `json:"attachment_ids"`
	// IdempotencyKey is accepted in the body as well as in the Idempotency-Key header; when both are sent they must be equal.
	IdempotencyKey string `json:"idempotency_key"`
	// ServiceCaseID (optional): the demand whose ticket is meant; without it, the conversation's active ticket.
	ServiceCaseID *uuid.UUID `json:"service_case_id"`
}

type retryFollowupFilesRequest struct {
	FileIDs []uuid.UUID `json:"file_ids"`
	// ServiceCaseID (optional): the demand whose ticket is meant; without it, the conversation's active ticket.
	ServiceCaseID *uuid.UUID `json:"service_case_id"`
}

type reconcileFollowupRequest struct {
	Scope    string      `json:"scope"`    // "followup" | "files" (ignored for "auto": the attempt says what is uncertain)
	Decision string      `json:"decision"` // "auto" (read the CRM: a verdict, never a confirmation by resemblance) | "exists" | "missing" | "candidate" (the person's own decisions)
	FileIDs  []uuid.UUID `json:"file_ids"`
	// CandidateID (decision "candidate", scope followup): the CRM follow-up id the person was shown as a probable match.
	CandidateID string `json:"candidate_id"`
	// FileCandidates (decision "candidate", scope files): file id -> the CRM attachment id the person was shown for it.
	FileCandidates map[uuid.UUID]string `json:"file_candidates"`
	// ServiceCaseID (decision "auto"): the demand whose ticket is read, as in the request that made the attempt. The other decisions act on the attempt alone.
	ServiceCaseID *uuid.UUID `json:"service_case_id"`
}

// readFileResponse / readResponse: what reading the CRM concluded. Ids, classes and counts only; never the text, a file name taken from the CRM or its words.
type readFileResponse struct {
	ID          string `json:"id"`
	Result      string `json:"result"` // proven | probable_match | not_found | ambiguous | unreadable
	Reason      string `json:"reason,omitempty"`
	Match       string `json:"match,omitempty"`
	CandidateID string `json:"candidate_id,omitempty"`
}

// readCandidateResponse: the CRM item that looks like the uncertain follow-up (a probable match, NOT confirmed): its id, date and size, never the text.
type readCandidateResponse struct {
	ID    string     `json:"id"`
	At    *time.Time `json:"at,omitempty"`
	Chars int        `json:"chars"`
}

type readResponse struct {
	Scope      string                 `json:"scope"`
	Result     string                 `json:"result"` // proven | probable_match | not_found | ambiguous | unreadable
	Reason     string                 `json:"reason,omitempty"`
	Truncated  bool                   `json:"truncated"`
	Candidates int                    `json:"candidates"`
	Candidate  *readCandidateResponse `json:"candidate,omitempty"`
	Files      []readFileResponse     `json:"files"`
}

// pendingResponse: the follow-up (no id) waits for a person ("Pendente de reconciliação"); what the last reading concluded and the probable candidate.
type pendingResponse struct {
	Verdict        string     `json:"verdict,omitempty"`
	Reason         string     `json:"reason,omitempty"`
	CandidateID    string     `json:"candidate_id,omitempty"`
	CandidateAt    *time.Time `json:"candidate_at,omitempty"`
	CandidateChars int        `json:"candidate_chars,omitempty"`
	CheckedAt      *time.Time `json:"checked_at,omitempty"`
}

type followupFileResponse struct {
	ID               string `json:"id"`
	Position         int    `json:"position"`
	MessageID        string `json:"message_id"`
	Name             string `json:"name"`
	MIME             string `json:"mime"`
	SizeBytes        int64  `json:"size_bytes"`
	State            string `json:"state"`
	FailureCode      string `json:"failure_code,omitempty"`
	ManualResolution string `json:"manual_resolution,omitempty"`
	SendCount        int    `json:"send_count"`
	// an UNCERTAIN file: what the last reading concluded (a probable match is not confirmed) and the CRM's attachment id of the candidate
	ReadVerdict string `json:"read_verdict,omitempty"`
	ReadReason  string `json:"read_reason,omitempty"`
	CandidateID string `json:"candidate_id,omitempty"`
}

// followupResponse is the ONE body of every answer about an attempt (success or not), so the screen always has the state of each file. Never the text, a URL,
// the CRM's address or a credential.
type followupResponse struct {
	Outcome          string                 `json:"outcome"`
	Code             string                 `json:"code,omitempty"`
	AttemptID        string                 `json:"attempt_id,omitempty"`
	LocalTicketID    string                 `json:"local_ticket_id,omitempty"`
	Provider         string                 `json:"provider,omitempty"`
	ExternalTicketID string                 `json:"external_ticket_id,omitempty"`
	FollowupID       string                 `json:"followup_id,omitempty"`
	Private          bool                   `json:"private"`
	ContentChars     int                    `json:"content_chars,omitempty"`
	MessageCount     int                    `json:"message_count"`
	AttachmentCount  int                    `json:"attachment_count"`
	ManualResolution string                 `json:"manual_resolution,omitempty"`
	FailureCode      string                 `json:"failure_code,omitempty"`
	Replayed         bool                   `json:"replayed"`
	Files            []followupFileResponse `json:"files"`
	// Pending: while the follow-up itself is uncertain (no id, no decision): "Pendente de reconciliação"
	Pending *pendingResponse `json:"pending_reconciliation,omitempty"`
	// Read: only on the answer of the automatic "Conferir no CRM"
	Read *readResponse `json:"read,omitempty"`
}

type followupProblem struct {
	Error     string `json:"error"`
	Code      string `json:"code"`
	MessageID string `json:"message_id,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

func followupFail(w http.ResponseWriter, status int, code, msg string) {
	writeNoteJSON(w, status, followupProblem{Error: msg, Code: code})
}

func followupBody(res *ticketsapplication.FollowupResult, code string) followupResponse {
	b := followupResponse{
		Outcome: string(res.Outcome), Code: code, AttemptID: res.AttemptID.String(), LocalTicketID: res.LocalTicketID.String(), Provider: res.Provider,
		ExternalTicketID: res.ExternalTicketID, FollowupID: res.FollowupID, Private: res.Private, ContentChars: res.ContentChars, MessageCount: res.MessageCount,
		AttachmentCount: res.AttachmentCount, ManualResolution: res.ManualResolution, Replayed: res.Outcome == ticketsapplication.NoteReplaySent,
		Files: []followupFileResponse{},
	}
	if res.Outcome != ticketsapplication.NoteSent && res.Outcome != ticketsapplication.NoteReplaySent {
		b.FailureCode = res.FailureCode
	}
	for _, f := range res.Files {
		b.Files = append(b.Files, followupFileResponse{ID: f.ID.String(), Position: f.Position, MessageID: f.SourceMessageID.String(), Name: f.Name, MIME: f.MIME, SizeBytes: f.SizeBytes,
			State: string(f.State), FailureCode: f.FailureCode, ManualResolution: f.ManualResolution, SendCount: f.SendCount,
			ReadVerdict: f.ReadVerdict, ReadReason: f.ReadReason, CandidateID: f.CandidateID})
	}
	if res.Pending != nil {
		p := res.Pending
		b.Pending = &pendingResponse{Verdict: p.Verdict, Reason: p.Reason, CandidateID: p.CandidateID, CandidateAt: p.CandidateAt, CandidateChars: p.CandidateChars, CheckedAt: p.CheckedAt}
	}
	if res.Read != nil {
		rd := &readResponse{Scope: string(res.Read.Scope), Result: string(res.Read.Result), Reason: res.Read.Reason, Truncated: res.Read.Truncated, Candidates: res.Read.Candidates, Files: []readFileResponse{}}
		for _, f := range res.Read.Files {
			rd.Files = append(rd.Files, readFileResponse{ID: f.FileID.String(), Result: string(f.Result), Reason: f.Reason, Match: f.Match, CandidateID: f.CandidateID})
		}
		if c := res.Read.Candidate; c != nil {
			rd.Candidate = &readCandidateResponse{ID: c.ID, At: c.At, Chars: c.Chars}
		}
		b.Read = rd
	}
	return b
}

// writeFollowupOutcome: the status says what happened to the FOLLOW-UP (200 sent or replayed; 409 uncertain / in progress / duplicate; 422 refused by the CRM);
// each file's own state is in the body whatever the status.
func writeFollowupOutcome(w http.ResponseWriter, res *ticketsapplication.FollowupResult) {
	switch res.Outcome {
	case ticketsapplication.NoteSent, ticketsapplication.NoteReplaySent:
		if res.Outcome == ticketsapplication.NoteReplaySent {
			w.Header().Set("Idempotent-Replayed", "true")
		}
		writeNoteJSON(w, http.StatusOK, followupBody(res, ""))
	case ticketsapplication.NoteRejected:
		writeNoteJSON(w, http.StatusUnprocessableEntity, followupBody(res, "NOTE_REJECTED"))
	case ticketsapplication.NoteUncertain:
		writeNoteJSON(w, http.StatusConflict, followupBody(res, "NOTE_OUTCOME_UNCERTAIN"))
	case ticketsapplication.NoteInProgress:
		writeNoteJSON(w, http.StatusConflict, followupBody(res, "NOTE_IN_PROGRESS"))
	case ticketsapplication.NoteDuplicate:
		writeNoteJSON(w, http.StatusConflict, followupBody(res, "NOTE_DUPLICATE"))
	default:
		log.Printf("tickets followup: unknown outcome %q", res.Outcome)
		followupFail(w, http.StatusInternalServerError, "INTERNAL", "internal server error")
	}
}

// writeFollowupState is the answer of retry / reconcile / read: the attempt as it is now, always 200 (the files carry the result).
func writeFollowupState(w http.ResponseWriter, res *ticketsapplication.FollowupResult) {
	switch res.Outcome {
	case ticketsapplication.NoteReplaySent:
		res.Outcome = ticketsapplication.NoteSent
	}
	writeNoteJSON(w, http.StatusOK, followupBody(res, ""))
}

// followupPrelude: authentication, wiring, tenant and conversation ids and the actor, shared by the four routes.
func (h *CRMHandlers) followupPrelude(w http.ResponseWriter, r *http.Request) (tid, cid, actor uuid.UUID, ok bool) {
	ctx := r.Context()
	if _, err := authn.FromContext(ctx); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h.addTicketFollowupService == nil {
		ticketingUnavailable(w)
		return
	}
	var err error
	if tid, err = uuid.Parse(r.PathValue("tenant_id")); err != nil {
		followupFail(w, http.StatusBadRequest, "INVALID_TENANT", "invalid tenant ID")
		return
	}
	if cid, err = uuid.Parse(r.PathValue("conversation_id")); err != nil {
		followupFail(w, http.StatusBadRequest, "INVALID_CONVERSATION", "invalid conversation ID")
		return
	}
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.ActorID == uuid.Nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	return tid, cid, tc.ActorID, true
}

func decodeFollowupBody(w http.ResponseWriter, r *http.Request, into any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, followupBodyLimit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		followupFail(w, http.StatusBadRequest, "INVALID_BODY", "invalid request body")
		return false
	}
	return true
}

// AddTicketFollowup — POST /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/ticket/followup
// Header Idempotency-Key (or the body's idempotency_key); body {"content": "...", "private": true|false, "message_ids": [...], "attachment_ids": [...]}.
// The ticket is the conversation's own linked CRM ticket, or the one of the demand named by service_case_id; the caller never names it. attachment_ids are ids of MESSAGES of this conversation that carry a file
// (at most 10); message_ids are the messages the text was built from (checked, counted, audited; the text is the person's reviewed text). Nothing is sent to
// WhatsApp. 200 the follow-up is on the ticket (read each file's state in the body) | replay; 409 NOTE_OUTCOME_UNCERTAIN | NOTE_IN_PROGRESS | NOTE_DUPLICATE;
// 422 NOTE_REJECTED | ATTACHMENT_REFUSED (a selected file cannot be sent, with its reason; nothing was sent).
func (h *CRMHandlers) AddTicketFollowup(w http.ResponseWriter, r *http.Request) {
	tid, cid, actor, ok := h.followupPrelude(w, r)
	if !ok {
		return
	}
	var req addTicketFollowupRequest
	if !decodeFollowupBody(w, r, &req) {
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		key = req.IdempotencyKey
	} else if req.IdempotencyKey != "" && req.IdempotencyKey != key {
		followupFail(w, http.StatusBadRequest, "IDEMPOTENCY_KEY_MISMATCH", "the Idempotency-Key header and the body's idempotency_key differ")
		return
	}
	if key == "" {
		followupFail(w, http.StatusBadRequest, "IDEMPOTENCY_KEY_REQUIRED", "missing or empty Idempotency-Key header")
		return
	}
	if req.Private == nil {
		followupFail(w, http.StatusBadRequest, "PRIVATE_REQUIRED", "private (true: internal, false: public) is required")
		return
	}
	cmd := ticketsapplication.AddFollowupCommand{
		TenantID: tid, ConversationID: cid, ActorUserID: actor, Content: req.Content, Private: *req.Private,
		MessageIDs: req.MessageIDs, AttachmentIDs: req.AttachmentIDs, IdempotencyKey: key, ServiceCaseID: req.ServiceCaseID,
	}
	var (
		res *ticketsapplication.FollowupResult
		err error
	)
	if short, act, settle, ok, rejected := h.followupShort(w, r, actor); rejected {
		return
	} else if ok {
		res, err = short.AddExternalTicketFollowupShort(r.Context(), act, settle, cmd)
	} else {
		res, err = h.addTicketFollowupService.AddExternalTicketFollowup(r.Context(), cmd)
	}
	if err != nil {
		if res != nil && res.Outcome == ticketsapplication.NoteUncertain {
			// the CRM may have the follow-up and OMNIRA could not record the answer: still "check before sending again", never a plain 500
			log.Printf("tickets add followup: %v", err)
			writeFollowupOutcome(w, res)
			return
		}
		failFollowup(w, err)
		return
	}
	writeFollowupOutcome(w, res)
}

// GetTicketFollowup — GET .../ticket/followup/{attempt_id}: the attempt and each file as recorded now (after a reload or a timeout of the screen).
func (h *CRMHandlers) GetTicketFollowup(w http.ResponseWriter, r *http.Request) {
	tid, cid, actor, ok := h.followupPrelude(w, r)
	if !ok {
		return
	}
	aid, err := uuid.Parse(r.PathValue("attempt_id"))
	if err != nil {
		followupFail(w, http.StatusBadRequest, "INVALID_ATTEMPT", "invalid attempt ID")
		return
	}
	res, err := h.addTicketFollowupService.GetFollowup(r.Context(), ticketsapplication.GetFollowupQuery{TenantID: tid, ConversationID: cid, ActorUserID: actor, AttemptID: aid})
	if err != nil {
		failFollowup(w, err)
		return
	}
	writeFollowupState(w, res)
}

// RetryTicketFollowupFiles — POST .../ticket/followup/{attempt_id}/retry-files, body {"file_ids": [...]}: sends again, to the SAME follow-up, files the CRM
// refused or did not tie to it. Never a confirmed or an uncertain file (409 FILE_NOT_RETRYABLE), never a new follow-up.
func (h *CRMHandlers) RetryTicketFollowupFiles(w http.ResponseWriter, r *http.Request) {
	tid, cid, actor, ok := h.followupPrelude(w, r)
	if !ok {
		return
	}
	aid, err := uuid.Parse(r.PathValue("attempt_id"))
	if err != nil {
		followupFail(w, http.StatusBadRequest, "INVALID_ATTEMPT", "invalid attempt ID")
		return
	}
	var req retryFollowupFilesRequest
	if !decodeFollowupBody(w, r, &req) {
		return
	}
	cmd := ticketsapplication.RetryFollowupFilesCommand{TenantID: tid, ConversationID: cid, ActorUserID: actor, AttemptID: aid, FileIDs: req.FileIDs, ServiceCaseID: req.ServiceCaseID}
	var res *ticketsapplication.FollowupResult
	if short, act, settle, ok, rejected := h.followupShort(w, r, actor); rejected {
		return
	} else if ok {
		res, err = short.RetryFollowupFilesShort(r.Context(), act, settle, cmd)
	} else {
		res, err = h.addTicketFollowupService.RetryFollowupFiles(r.Context(), cmd)
	}
	if err != nil {
		failFollowup(w, err)
		return
	}
	writeFollowupState(w, res)
}

// ReconcileTicketFollowup — POST .../ticket/followup/{attempt_id}/reconcile, body {"decision": "auto"} or {"scope": "followup"|"files", "decision": "exists"|"missing", "file_ids": [...]}.
//   - "auto" ("Conferir no CRM"): READS the CRM ticket's timeline and answers a VERDICT in "read": proven | probable_match | not_found | ambiguous | unreadable.
//     Only "proven" (an identifier OMNIRA already holds reappeared) changes a state. A match by name, or by text fingerprint, is only "probable_match": the
//     attempt / file stays pending reconciliation, with the candidate (id, date, size) in the answer; nothing is adopted, rejected or sent. Same permission as
//     the other routes.
//   - "exists" / "missing": records what the person found in the CRM about something uncertain.
//   - "candidate": the person explicitly confirms the probable match they were shown: {"scope":"followup","decision":"candidate","candidate_id":"..."} or
//     {"scope":"files","decision":"candidate","file_candidates":{"<file id>":"<attachment id>"}}. Each id must be the one the last reading recorded (409
//     CANDIDATE_NOT_CURRENT otherwise). Recorded with who and when, and audited.
//
// None ever sends anything to the CRM.
func (h *CRMHandlers) ReconcileTicketFollowup(w http.ResponseWriter, r *http.Request) {
	tid, cid, actor, ok := h.followupPrelude(w, r)
	if !ok {
		return
	}
	aid, err := uuid.Parse(r.PathValue("attempt_id"))
	if err != nil {
		followupFail(w, http.StatusBadRequest, "INVALID_ATTEMPT", "invalid attempt ID")
		return
	}
	var req reconcileFollowupRequest
	if !decodeFollowupBody(w, r, &req) {
		return
	}
	if req.Decision == "auto" {
		cmd := ticketsapplication.ReconcileByReadCommand{TenantID: tid, ConversationID: cid, ActorUserID: actor, AttemptID: aid, ServiceCaseID: req.ServiceCaseID}
		var res *ticketsapplication.FollowupResult
		if short, act, _, ok, rejected := h.followupShort(w, r, actor); rejected {
			return
		} else if ok {
			res, err = short.ReconcileFollowupByReadShort(r.Context(), act, cmd)
		} else {
			res, err = h.addTicketFollowupService.ReconcileFollowupByRead(r.Context(), cmd)
		}
		if err != nil {
			failFollowup(w, err)
			return
		}
		writeFollowupState(w, res)
		return
	}
	res, err := h.addTicketFollowupService.ReconcileFollowup(r.Context(), ticketsapplication.ReconcileFollowupCommand{
		TenantID: tid, ConversationID: cid, ActorUserID: actor, AttemptID: aid, Scope: ticketsapplication.ResolveScope(req.Scope),
		FileIDs: req.FileIDs, Decision: ticketsdomain.ManualResolution(req.Decision), CandidateID: req.CandidateID, FileCandidates: req.FileCandidates,
	})
	if err != nil {
		failFollowup(w, err)
		return
	}
	writeFollowupState(w, res)
}

func failFollowup(w http.ResponseWriter, err error) {
	var resErr *ticketsports.ResolutionError
	var refused *ticketsapplication.AttachmentRefusedError
	switch {
	case errors.As(err, &refused):
		writeNoteJSON(w, http.StatusUnprocessableEntity, followupProblem{Error: "a selected file cannot be sent; nothing was sent", Code: "ATTACHMENT_REFUSED", MessageID: refused.MessageID.String(), Reason: refused.Reason})
	case errors.As(err, &resErr):
		ticketingUnavailable(w)
	case errors.Is(err, ticketsapplication.ErrNoteInvalid):
		followupFail(w, http.StatusBadRequest, "NOTE_INVALID", "the text is empty, too long or has characters that are not allowed")
	case errors.Is(err, ticketsapplication.ErrTooManyAttachments):
		followupFail(w, http.StatusBadRequest, "TOO_MANY_ATTACHMENTS", "at most 10 files per follow-up")
	case errors.Is(err, ticketsapplication.ErrFollowupInvalid), errors.Is(err, ticketsapplication.ErrInvalidFollowupCommand), errors.Is(err, ticketsapplication.ErrInvalidIdempotencyKey):
		followupFail(w, http.StatusBadRequest, "INVALID_REQUEST", "invalid request")
	case errors.Is(err, ticketsapplication.ErrSelectionOutsideConversation):
		followupFail(w, http.StatusNotFound, "SELECTION_NOT_FOUND", "a selected message or file is not part of this conversation")
	case errors.Is(err, ticketsapplication.ErrForbidden), errors.Is(err, ticketsapplication.ErrNotAssignedToYou):
		followupFail(w, http.StatusForbidden, "FORBIDDEN", "forbidden")
	case errors.Is(err, ticketsapplication.ErrConversationNotFound), errors.Is(err, ticketsapplication.ErrNoActiveTicket):
		followupFail(w, http.StatusNotFound, "NO_ACTIVE_TICKET", "no active ticket for this conversation")
	case errors.Is(err, ticketsports.ErrCaseNotInConversation):
		followupFail(w, http.StatusNotFound, "CASE_NOT_IN_CONVERSATION", "the demand does not belong to this conversation")
	case errors.Is(err, ticketsapplication.ErrAttemptNotFound):
		followupFail(w, http.StatusNotFound, "ATTEMPT_NOT_FOUND", "follow-up not found for this conversation")
	case errors.Is(err, ticketsapplication.ErrUnassigned):
		followupFail(w, http.StatusConflict, "UNASSIGNED", "conversation must be assigned before a follow-up can be sent")
	case errors.Is(err, ticketsapplication.ErrTicketNotLinked):
		followupFail(w, http.StatusConflict, "TICKET_NOT_LINKED", "active ticket is not linked to an external ticket")
	case errors.Is(err, ticketsapplication.ErrInconsistentExternalLink), errors.Is(err, ticketsapplication.ErrProviderMismatch):
		followupFail(w, http.StatusConflict, "RECONCILIATION_REQUIRED", "ticket requires reconciliation")
	case errors.Is(err, ticketsapplication.ErrNoteNotSupported):
		followupFail(w, http.StatusConflict, "NOTE_NOT_SUPPORTED", "this ticketing provider does not accept notes")
	case errors.Is(err, ticketsapplication.ErrAttachmentsNotSupported):
		followupFail(w, http.StatusConflict, "ATTACHMENTS_NOT_SUPPORTED", "this ticketing provider does not accept attachments")
	case errors.Is(err, ticketsapplication.ErrAttemptOtherTicket):
		followupFail(w, http.StatusConflict, "ATTEMPT_OTHER_TICKET", "the follow-up belongs to a ticket this conversation is not linked to any more")
	case errors.Is(err, ticketsapplication.ErrFollowupNotConfirmed):
		followupFail(w, http.StatusConflict, "FOLLOWUP_NOT_CONFIRMED", "the follow-up was not confirmed by the CRM: there is nothing to attach files to")
	case errors.Is(err, ticketsapplication.ErrFileNotRetryable):
		followupFail(w, http.StatusConflict, "FILE_NOT_RETRYABLE", "a selected file is not in a state that may be sent again")
	case errors.Is(err, ticketsapplication.ErrNothingToResolve), errors.Is(err, ticketsadapters.ErrFollowupResolutionNotApplicable):
		followupFail(w, http.StatusConflict, "NOTHING_TO_RESOLVE", "nothing is waiting for a decision")
	case errors.Is(err, ticketsapplication.ErrCandidateNotCurrent):
		followupFail(w, http.StatusConflict, "CANDIDATE_NOT_CURRENT", "the confirmed CRM item is not the current candidate: check the CRM again")
	case errors.Is(err, ticketsapplication.ErrNoteIdempotencyMismatch):
		followupFail(w, http.StatusUnprocessableEntity, "IDEMPOTENCY_KEY_REUSED", "idempotency key already used with a different follow-up")
	case errors.Is(err, tenancyadapters.ErrServeDenied):
		// the Hub grant was revoked while the CRM answered (the last session re-authorizes): the refusal a stranger gets, no data
		followupFail(w, http.StatusNotFound, "NOT_FOUND", "not found")
	default:
		log.Printf("tickets followup: %v", err)
		followupFail(w, http.StatusInternalServerError, "INTERNAL", "internal server error")
	}
}
