package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
	ticketsports "github.com/omnira/omnira/internal/tickets/ports"
)

// ERPCentralHandlers serves the ERP/CRM central of a group conversation (group-operations F6, ADR-0062 "Central ERP do grupo"). Routes, all under
// /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id} and all behind the company's switch group_erp_central (403 while it is off; the capabilities answer 200 with
// everything disabled):
//
//	GET  /erp/capabilities                                  ticket.read|create|update  what the company's adapter and the caller's keys really allow, with the reason when not
//	GET  /erp/tickets?scope=company|group|subject&subject_id=&status=open|history|all&cursor=&page_size=   ticket.read|create   the scoped list; company needs ONE company for the group
//	POST /subjects/{case_id}/erp-ticket/link {external_ticket_id}                                          ticket.create   ties an EXISTING ERP ticket of the group's company to a subject
//	POST /erp/preview {service_case_id, content, private, message_ids, attachment_ids}                     ticket.update   what WILL be sent + a confirmation token; sends nothing
//	POST /erp/followup {confirmation_token, ...the same payload..., idempotency_key}                       ticket.update   the follow-up flow that already exists, behind the token
//
// Retrying only the file that failed and reconciling an uncertain write by reading are the routes that already exist (.../ticket/followup/{attempt_id}/retry-files and /reconcile).
// The company is never a field of any request: the server reads it from the group.
type ERPCentralHandlers struct {
	pool *pgxpool.Pool
	crm  *CRMHandlers

	mu  sync.Mutex
	svc *ticketsapplication.ERPCentralService
}

// NewERPCentralHandlers builds the handlers on the CRM handlers' services (set by the composition root AFTER the routes are registered, so the service is built on first
// use). Without them (no CRM wiring) every route answers 503 like the other ticket routes.
func NewERPCentralHandlers(pool *pgxpool.Pool, crm *CRMHandlers) *ERPCentralHandlers {
	return &ERPCentralHandlers{pool: pool, crm: crm}
}

// SetService wires a ready service (tests).
func (h *ERPCentralHandlers) SetService(svc *ticketsapplication.ERPCentralService) {
	h.mu.Lock()
	h.svc = svc
	h.mu.Unlock()
}

func (h *ERPCentralHandlers) service() *ticketsapplication.ERPCentralService {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.svc != nil {
		return h.svc
	}
	browse, ok := h.crm.crmBrowse.(*ticketsapplication.CRMBrowseService)
	if !ok || browse == nil || h.pool == nil {
		return nil
	}
	followup, _ := h.crm.addTicketFollowupService.(*ticketsapplication.AddExternalTicketFollowupService)
	h.svc = ticketsapplication.NewERPCentralService(browse, followup, ticketsadapters.NewERPCentralStore(h.pool), auditadapters.NewPostgresAuditEventRepository(h.pool))
	return h.svc
}

func erpJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func erpProblem(w http.ResponseWriter, status int, code, detail string) {
	erpJSON(w, status, map[string]string{"code": code, "error": detail})
}

// erpPrelude: authentication, wiring and the ids. The tenant of the request is the path's, checked against the TenantContext by the service.
func (h *ERPCentralHandlers) erpPrelude(w http.ResponseWriter, r *http.Request) (svc *ticketsapplication.ERPCentralService, tid, cid uuid.UUID, ok bool) {
	if _, err := authn.FromContext(r.Context()); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if svc = h.service(); svc == nil {
		ticketingUnavailable(w)
		return
	}
	var err1, err2 error
	tid, err1 = uuid.Parse(r.PathValue("tenant_id"))
	cid, err2 = uuid.Parse(r.PathValue("conversation_id"))
	if err1 != nil || err2 != nil {
		erpProblem(w, http.StatusBadRequest, "invalid_request", "invalid tenant or conversation ID")
		return
	}
	return svc, tid, cid, true
}

// erpFail answers a refusal with a stable code. What the follow-up flow already says (its own codes) is answered by failFollowup.
func erpFail(w http.ResponseWriter, err error) {
	var unresolved *ticketsapplication.CompanyUnresolvedError
	var res *ticketsports.ResolutionError
	var uncertain *ticketsapplication.UncertainWriteError
	switch {
	case errors.As(err, &uncertain):
		erpJSON(w, http.StatusConflict, map[string]string{"code": "write_outcome_uncertain", "attempt_id": uncertain.AttemptID.String(),
			"error": "the same comment may already be in the ERP: reconcile it by reading the ERP before sending again"})
	case errors.Is(err, ticketsapplication.ErrERPCentralDisabled):
		erpProblem(w, http.StatusForbidden, "erp_central_disabled", "the ERP central is off for this company")
	case errors.As(err, &unresolved):
		erpJSON(w, http.StatusConflict, map[string]string{"code": ticketsapplication.ErrCodeCompanyUnresolved, "reason": unresolved.Reason,
			"error": "the group has no single ERP company: classify the group first; the conversation is not affected"})
	case errors.As(err, &res):
		erpProblem(w, http.StatusConflict, "erp_not_configured", "the ERP integration is not configured for this company")
	case errors.Is(err, ticketsapplication.ErrNotAGroupConversation):
		erpProblem(w, http.StatusConflict, "not_a_group", "the ERP central serves group conversations only")
	case errors.Is(err, tenancyadapters.ErrServeDenied), errors.Is(err, ticketsapplication.ErrConversationNotFound), errors.Is(err, ticketsports.ErrCaseNotInConversation),
		errors.Is(err, ticketsapplication.ErrTicketNotInCompany):
		erpProblem(w, http.StatusNotFound, "not_found", "not found")
	case errors.Is(err, ticketsapplication.ErrForbidden), errors.Is(err, ticketsapplication.ErrNotAssignedToYou), errors.Is(err, ticketsapplication.ErrUnassigned):
		erpProblem(w, http.StatusForbidden, "forbidden", "forbidden")
	case errors.Is(err, ticketsapplication.ErrBrowseUnsupported):
		erpProblem(w, http.StatusConflict, "not_supported_by_adapter", "the ERP adapter cannot do this")
	case errors.Is(err, ticketsports.ErrCaseHasOtherTicket):
		erpProblem(w, http.StatusConflict, "case_already_has_ticket", "the subject already has another ERP ticket (one ticket per demand)")
	case errors.Is(err, ticketsports.ErrTicketLinkedElsewhere):
		erpProblem(w, http.StatusConflict, "ticket_already_linked", "the ERP ticket is already linked to another subject")
	case errors.Is(err, ticketsapplication.ErrERPUnavailable):
		erpProblem(w, http.StatusServiceUnavailable, "erp_unavailable", "the ERP did not answer; nothing was changed")
	case errors.Is(err, ticketsapplication.ErrInvalidCursor):
		erpProblem(w, http.StatusBadRequest, "invalid_cursor", "invalid cursor")
	case errors.Is(err, ticketsapplication.ErrInvalidERPRequest):
		erpProblem(w, http.StatusBadRequest, "invalid_request", "invalid request")
	case errors.Is(err, ticketsapplication.ErrConfirmationRequired):
		erpProblem(w, http.StatusUnprocessableEntity, "confirmation_required", "preview the write and confirm it with the token")
	case errors.Is(err, ticketsapplication.ErrConfirmationExpired):
		erpProblem(w, http.StatusConflict, "confirmation_expired", "the confirmation expired: preview again")
	case errors.Is(err, ticketsapplication.ErrEquivalentWriteInProgress):
		erpProblem(w, http.StatusConflict, "equivalent_write_in_progress", "the same comment is being sent to this ERP ticket or was just sent: look at the ticket before sending it again")
	case errors.Is(err, ticketsapplication.ErrConfirmationUsed):
		erpProblem(w, http.StatusConflict, "confirmation_already_used", "the confirmation was already used: preview again")
	case errors.Is(err, ticketsapplication.ErrConfirmationMismatch):
		erpProblem(w, http.StatusConflict, "confirmation_mismatch", "what is being sent differs from what was previewed: preview again")
	case errors.Is(err, ticketsapplication.ErrConfirmationInvalid):
		erpProblem(w, http.StatusConflict, "confirmation_invalid", "the confirmation is not valid for this conversation and ticket: preview again")
	default:
		failFollowup(w, err)
	}
}

func decodeERPBody(w http.ResponseWriter, r *http.Request, into any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, followupBodyLimit))
	dec.DisallowUnknownFields() // a company_id (or anything the server did not ask for) is refused, never ignored
	if err := dec.Decode(into); err != nil {
		erpProblem(w, http.StatusBadRequest, "invalid_request", "invalid request body")
		return false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		erpProblem(w, http.StatusBadRequest, "invalid_request", "invalid request body")
		return false
	}
	return true
}

func capJSON(c ticketsapplication.Capability) map[string]any {
	m := map[string]any{"enabled": c.Enabled}
	if c.Reason != "" {
		m["reason"] = c.Reason
	}
	return m
}

// Capabilities — GET .../erp/capabilities
func (h *ERPCentralHandlers) Capabilities(w http.ResponseWriter, r *http.Request) {
	svc, tid, cid, ok := h.erpPrelude(w, r)
	if !ok {
		return
	}
	res, err := svc.Capabilities(r.Context(), tid, cid)
	if err != nil {
		erpFail(w, err)
		return
	}
	c := res.Capabilities
	company := map[string]any{"state": res.CompanyState}
	if res.CompanyReason != "" {
		company["reason"] = res.CompanyReason
	}
	scopes := map[string]any{}
	for k, v := range res.ListScopes {
		scopes[k] = capJSON(v)
	}
	erpJSON(w, http.StatusOK, map[string]any{
		"enabled": res.Enabled, "company": company,
		"capabilities": map[string]any{
			"list": capJSON(c.List), "detail": capJSON(c.Detail), "create": capJSON(c.Create), "link_existing": capJSON(c.LinkExisting), "comment": capJSON(c.Comment),
			"attach": capJSON(c.Attach), "edit_status": capJSON(c.EditStatus), "edit_fields": capJSON(c.EditFields), "open_in_erp": capJSON(c.OpenInERP),
		},
		"list_scopes": scopes,
	})
}

// shortRun releases the request's transaction (the middleware already authorized the tenant in it) and returns the runner for the service's later database touches, as the
// browse routes do; nil without a pool (unit tests).
func (h *ERPCentralHandlers) shortRun(w http.ResponseWriter, r *http.Request) (ticketsapplication.SessionRunner, bool) {
	return h.crm.releaseToShortSessions(w, r)
}

// Tickets — GET .../erp/tickets
func (h *ERPCentralHandlers) Tickets(w http.ResponseWriter, r *http.Request) {
	svc, tid, cid, ok := h.erpPrelude(w, r)
	if !ok {
		return
	}
	qs := r.URL.Query()
	q := ticketsapplication.ERPListQuery{TenantID: tid, ConversationID: cid, Scope: qs.Get("scope"), Status: qs.Get("status"), Cursor: qs.Get("cursor")}
	if v := qs.Get("subject_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			erpProblem(w, http.StatusBadRequest, "invalid_request", "invalid subject_id")
			return
		}
		q.SubjectID = &id
	}
	if v := qs.Get("page_size"); v != "" {
		n := 0
		for _, c := range v {
			if c < '0' || c > '9' || n > 1000 {
				erpProblem(w, http.StatusBadRequest, "invalid_request", "invalid page_size")
				return
			}
			n = n*10 + int(c-'0')
		}
		q.PageSize = n
	}
	run, ok := h.shortRun(w, r)
	if !ok {
		return
	}
	res, err := svc.ListTickets(r.Context(), run, q)
	if err != nil {
		erpFail(w, err)
		return
	}
	items := make([]map[string]any, 0, len(res.Items))
	for _, t := range res.Items {
		it := map[string]any{"external_id": t.ExternalID, "title": t.Title, "status_code": t.StatusCode, "status_label": t.StatusLabel, "assignee": strOrNil(t.Assignee),
			"updated_at": rfc3339OrNil(t.UpdatedAt), "linked": t.Linked, "linked_elsewhere": t.LinkedElsewhere, "crm_url": strOrNil(t.CRMURL)}
		if t.ServiceCaseID != nil {
			it["service_case_id"] = t.ServiceCaseID.String()
		}
		if t.OpenedByName != "" {
			it["opened_by_name"] = t.OpenedByName
		}
		items = append(items, it)
	}
	out := map[string]any{"scope": res.Scope, "state": res.State, "items": items, "has_more": res.HasMore, "total": res.Total, "cached": res.Cached,
		"last_synced_at": rfc3339OrNil(res.LastSyncedAt)}
	if res.NextCursor != "" {
		out["next_cursor"] = res.NextCursor
	}
	if res.CompanyID != "" {
		out["company"] = map[string]string{"id": res.CompanyID}
	}
	erpJSON(w, http.StatusOK, out)
}

// LinkTicket — POST .../subjects/{case_id}/erp-ticket/link
func (h *ERPCentralHandlers) LinkTicket(w http.ResponseWriter, r *http.Request) {
	svc, tid, cid, ok := h.erpPrelude(w, r)
	if !ok {
		return
	}
	caseID, err := uuid.Parse(r.PathValue("case_id"))
	if err != nil {
		erpProblem(w, http.StatusBadRequest, "invalid_request", "invalid case_id")
		return
	}
	var req struct {
		ExternalTicketID string `json:"external_ticket_id"`
	}
	if !decodeERPBody(w, r, &req) {
		return
	}
	run, ok := h.shortRun(w, r)
	if !ok {
		return
	}
	res, err := svc.LinkExisting(r.Context(), run, ticketsapplication.ERPLinkCommand{TenantID: tid, ConversationID: cid, CaseID: caseID, ExternalTicketID: req.ExternalTicketID})
	if err != nil {
		erpFail(w, err)
		return
	}
	status := http.StatusCreated
	if res.Replayed {
		status = http.StatusOK
	}
	erpJSON(w, status, map[string]any{"linked": true, "replayed": res.Replayed, "service_case_id": res.ServiceCaseID.String(), "local_ticket_id": res.LocalTicketID.String(),
		"provider": res.Provider, "external_ticket_id": res.ExternalTicketID, "status_code": res.StatusCode, "status_label": res.StatusLabel})
}

type erpWriteBody struct {
	ServiceCaseID *uuid.UUID `json:"service_case_id"`
	// SubjectID is the same demand under the name the group's screen uses (a subject IS the occurrence); when both are sent they must be the same. IncludeSubjectEvidence asks the
	// SERVER to take the demand's evidence messages (never private notes) as the selected messages, after the ones in message_ids: the client never lists them, the preview does.
	SubjectID              *uuid.UUID  `json:"subject_id"`
	IncludeSubjectEvidence bool        `json:"include_subject_evidence"`
	Content                string      `json:"content"`
	Private                *bool       `json:"private"`
	MessageIDs             []uuid.UUID `json:"message_ids"`
	AttachmentIDs          []uuid.UUID `json:"attachment_ids"`
}

type erpFollowupBody struct {
	erpWriteBody
	ConfirmationToken string `json:"confirmation_token"`
	IdempotencyKey    string `json:"idempotency_key"`
}

func (b erpWriteBody) command(tid, cid uuid.UUID) (ticketsapplication.ERPWriteCommand, bool) {
	caseID := b.ServiceCaseID
	if caseID == nil {
		caseID = b.SubjectID
	} else if b.SubjectID != nil && *b.SubjectID != *caseID {
		return ticketsapplication.ERPWriteCommand{}, false
	}
	if caseID == nil {
		return ticketsapplication.ERPWriteCommand{}, false
	}
	return ticketsapplication.ERPWriteCommand{TenantID: tid, ConversationID: cid, ServiceCaseID: *caseID, Content: b.Content, Private: b.Private, MessageIDs: b.MessageIDs, AttachmentIDs: b.AttachmentIDs}, true
}

// Preview — POST .../erp/preview
func (h *ERPCentralHandlers) Preview(w http.ResponseWriter, r *http.Request) {
	svc, tid, cid, ok := h.erpPrelude(w, r)
	if !ok {
		return
	}
	var req erpWriteBody
	if !decodeERPBody(w, r, &req) {
		return
	}
	cmd, ok := req.command(tid, cid)
	if !ok {
		erpProblem(w, http.StatusBadRequest, "invalid_request", "service_case_id (or subject_id) is required")
		return
	}
	if req.IncludeSubjectEvidence {
		var err error
		if cmd, err = svc.WithSubjectEvidence(r.Context(), cmd); err != nil {
			erpFail(w, err)
			return
		}
	}
	p, err := svc.PreviewWrite(r.Context(), cmd)
	if err != nil {
		erpFail(w, err)
		return
	}
	msgs := make([]map[string]any, 0, len(p.Messages))
	for _, m := range p.Messages {
		msgs = append(msgs, map[string]any{"message_id": m.ID.String(), "direction": m.Direction, "kind": m.Kind, "created_at": m.CreatedAt.UTC().Format(time.RFC3339), "text_chars": m.TextChars, "is_evidence": m.IsEvidence})
	}
	files := make([]map[string]any, 0, len(p.Files))
	for _, f := range p.Files {
		files = append(files, map[string]any{"message_id": f.MessageID.String(), "name": f.Name, "mime": f.MIME, "size_bytes": f.SizeBytes})
	}
	visibility := "public"
	if p.Private {
		visibility = "internal"
	}
	erpJSON(w, http.StatusOK, map[string]any{
		"action": p.Action,
		"destination": map[string]any{"company_id": p.CompanyID, "provider": p.Provider, "external_ticket_id": p.ExternalTicketID, "status_code": p.TicketStatusCode,
			"status_label": p.TicketStatusLabel, "service_case_id": p.ServiceCaseID.String(), "local_ticket_id": p.LocalTicketID.String()},
		"comment":            map[string]any{"content": p.Content, "chars": p.ContentChars, "private": p.Private, "visibility": visibility, "author": map[string]any{"user_id": p.AuthorUserID.String(), "name": p.AuthorName}},
		"messages":           msgs,
		"files":              files,
		"total_file_bytes":   p.TotalFileBytes,
		"confirmation_token": p.ConfirmationToken,
		"expires_at":         p.ExpiresAt.UTC().Format(time.RFC3339),
	})
}

// recWriter keeps the status and the head of the body the follow-up flow answered, so the token can be given back when nothing left.
type recWriter struct {
	http.ResponseWriter
	status int
	head   bytes.Buffer
}

func (r *recWriter) WriteHeader(c int) {
	r.status = c
	r.ResponseWriter.WriteHeader(c)
}

func (r *recWriter) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	if r.head.Len() < 4096 {
		r.head.Write(b)
	}
	return r.ResponseWriter.Write(b)
}

func (r *recWriter) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// nothingLeft: the follow-up flow answered a refusal that happened BEFORE anything was recorded or sent (so the confirmation may be used again after the person fixes the payload).
func (r *recWriter) nothingLeft() bool {
	switch r.status {
	case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound:
		return true
	case http.StatusUnprocessableEntity:
		var p struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(r.head.Bytes(), &p)
		return p.Code == "ATTACHMENT_REFUSED"
	}
	return false
}

// Followup — POST .../erp/followup: the token first, then the follow-up flow that already exists (same attempt record, same per-file results, same reconciliation).
func (h *ERPCentralHandlers) Followup(w http.ResponseWriter, r *http.Request) {
	svc, tid, cid, ok := h.erpPrelude(w, r)
	if !ok {
		return
	}
	tc, err := tenancydomain.FromContext(r.Context())
	if err != nil || tc.ActorID == uuid.Nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var req erpFollowupBody
	if !decodeERPBody(w, r, &req) {
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		key = req.IdempotencyKey
	} else if req.IdempotencyKey != "" && req.IdempotencyKey != key {
		erpProblem(w, http.StatusBadRequest, "idempotency_key_mismatch", "the Idempotency-Key header and the body's idempotency_key differ")
		return
	}
	if key == "" {
		erpProblem(w, http.StatusBadRequest, "idempotency_key_required", "missing or empty Idempotency-Key header")
		return
	}
	cmd, ok := req.command(tid, cid)
	if !ok {
		erpProblem(w, http.StatusBadRequest, "invalid_request", "service_case_id (or subject_id) is required")
		return
	}
	if req.IncludeSubjectEvidence {
		// the same resolution the preview made: if the evidence changed since, the payload hash differs and the confirmation is refused (409 confirmation_mismatch)
		if cmd, err = svc.WithSubjectEvidence(r.Context(), cmd); err != nil {
			erpFail(w, err)
			return
		}
		req.MessageIDs = cmd.MessageIDs
	}
	conf, err := svc.ConfirmWrite(r.Context(), ticketsapplication.ERPConfirmCommand{ERPWriteCommand: cmd, Token: req.ConfirmationToken, IdempotencyKey: key})
	if err != nil {
		erpFail(w, err)
		return
	}
	// the consumption is committed BEFORE the follow-up flow works (it releases the request's transaction itself and touches the database only in short sessions)
	if h.pool != nil {
		if err := platformdb.ReleaseSession(r.Context(), w); err != nil {
			log.Printf("erp central: release session: %v", err)
			erpProblem(w, http.StatusInternalServerError, "internal", "internal server error")
			return
		}
	}
	inner, _ := json.Marshal(map[string]any{"content": req.Content, "private": req.Private, "message_ids": req.MessageIDs, "attachment_ids": req.AttachmentIDs,
		"idempotency_key": key, "service_case_id": cmd.ServiceCaseID})
	r2 := r.Clone(r.Context())
	r2.Body = io.NopCloser(bytes.NewReader(inner))
	r2.Header.Set("Idempotency-Key", key)
	rec := &recWriter{ResponseWriter: w}
	h.crm.AddTicketFollowup(rec, r2)
	if rec.nothingLeft() {
		release := func(c context.Context) error {
			svc.ReleaseConfirmation(c, tid, tc.ActorID, conf, key)
			return nil
		}
		if h.pool != nil {
			_ = ticketsadapters.ShortRunner(h.pool, tc.ActorID)(context.WithoutCancel(r.Context()), release)
		} else {
			_ = release(r.Context())
		}
	}
}
