package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	auditports "github.com/omnira/omnira/internal/audit/ports"
	"github.com/omnira/omnira/internal/copilot/application"
	"github.com/omnira/omnira/internal/copilot/domain"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/platform/ratelimit"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// PermissionUse is the key that lets a person use the assistant (migration 238: granted by default to every role that attends conversations (conversation.claim)).
const PermissionUse = "copilot.use"

// Handler serves the Copilot routes of a conversation. NOT delegable: a Hub agent attending an instance does not reach it yet (the session is the author's own
// and the executors speak the instance's services as a direct member).
type Handler struct {
	pool    *pgxpool.Pool
	svc     *application.Service
	audit   auditports.AuditEventRepository
	limiter *ratelimit.Limiter
}

func NewHandler(pool *pgxpool.Pool, svc *application.Service, audit auditports.AuditEventRepository) *Handler {
	l := ratelimit.NewLimiter()
	l.SetQuota(ratelimit.QuotaTypeUser, 20, time.Minute)
	return &Handler{pool: pool, svc: svc, audit: audit, limiter: l}
}

// Routes registers the handlers; wrap adds authentication and the tenant session.
func (h *Handler) Routes(mux *http.ServeMux, wrap func(http.HandlerFunc) http.Handler) {
	const base = "/api/v1/tenants/{tenant_id}/conversations/{conversation_id}/copilot"
	// Every route is delegable under ONE key (copilot.use) so that a Hub agent can use the same assistant (CP.03); whether a delegate is actually admitted is the
	// DelegationGate's call, off by default (OMNIRA_COPILOT_DELEGATED_ENABLED). Members are never affected by it.
	route := func(method, suffix string, fn http.HandlerFunc) {
		mux.Handle(method+" "+base+suffix, tenancyadapters.Delegable(PermissionUse, wrap(DelegationGate(fn))))
	}
	route("GET", "/status", h.Status)
	route("GET", "/session", h.GetSession)
	route("DELETE", "/session", h.ClearSession)
	route("POST", "/messages", h.Ask)
	route("POST", "/proposals/{proposal_id}/edit", h.EditProposal)
	route("POST", "/proposals/{proposal_id}/confirm", h.ConfirmProposal)
	route("POST", "/proposals/{proposal_id}/cancel", h.CancelProposal)
}

var delegationEnabled atomic.Bool

// EnableDelegation is the server's own switch for the Copilot to serve a Hub agent acting by delegation (OMNIRA_COPILOT_DELEGATED_ENABLED, default off). It never
// widens anything by itself: the delegated door (contract, grant, ceiling, copilot.use) and RLS still decide every request.
func EnableDelegation(on bool) { delegationEnabled.Store(on) }

// DelegationEnabled reports the switch.
func DelegationEnabled() bool { return delegationEnabled.Load() }

// DelegationGate answers 404 to a request acting for a Hub while the switch is off (the same answer an unmarked route gives), and lets members through untouched.
// It runs inside the tenant session, so the TenantContext is already resolved.
func DelegationGate(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if tc, err := tenancydomain.FromContext(r.Context()); err == nil && tc != nil && tc.Source == tenancydomain.AccessSourceHubServe && !delegationEnabled.Load() {
			http.NotFound(w, r)
			return
		}
		next(w, r)
	}
}

type reqCtx struct {
	tc   *tenancydomain.TenantContext
	conv uuid.UUID
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeCode(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code, "code": code})
}

// prep authenticates, requires a member (or a Hub agent admitted by the delegated door) with copilot.use and a conversation this person can see (RLS + the middleware's queue scope), and never
// trusts an id from the body. ok=false means the answer was already written.
func (h *Handler) prep(w http.ResponseWriter, r *http.Request) (reqCtx, bool) {
	ctx := r.Context()
	if _, err := authn.FromContext(ctx); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return reqCtx{}, false
	}
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc == nil || tc.TenantID == uuid.Nil || tc.ActorID == uuid.Nil || (tc.Source != tenancydomain.AccessSourceDirect && !(tc.Source == tenancydomain.AccessSourceHubServe && tc.HubID != nil)) {
		writeCode(w, http.StatusForbidden, "not_permitted")
		return reqCtx{}, false
	}
	conv, err := uuid.Parse(r.PathValue("conversation_id"))
	if err != nil {
		http.Error(w, "invalid conversation_id", http.StatusBadRequest)
		return reqCtx{}, false
	}
	q := platformdb.QuerierFromContext(ctx, h.pool)
	can, err := tenancyadapters.ActorHasPermission(ctx, q, tc.TenantID, tc.ActorID, PermissionUse)
	if err != nil {
		http.Error(w, "failed to check permission", http.StatusInternalServerError)
		return reqCtx{}, false
	}
	if !can {
		writeCode(w, http.StatusForbidden, "not_permitted")
		return reqCtx{}, false
	}
	if tc.Source == tenancydomain.AccessSourceHubServe {
		// authorization to use the AI is not access to the conversation: a delegate must hold the key that reads it, as the AI summary also demands (ai.assist alone
		// must never send text the person cannot see to the provider). The queue scope and the group/internal-contact guards come from RLS in the query below.
		read, err := tenancyadapters.ActorHasPermission(ctx, q, tc.TenantID, tc.ActorID, "conversation.read")
		if err != nil {
			http.Error(w, "failed to check permission", http.StatusInternalServerError)
			return reqCtx{}, false
		}
		if !read {
			writeCode(w, http.StatusForbidden, "not_permitted")
			return reqCtx{}, false
		}
	}
	var one bool
	if err := q.QueryRow(ctx, `SELECT true FROM conversations WHERE tenant_id=$1 AND id=$2`, tc.TenantID, conv).Scan(&one); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "conversation not found", http.StatusNotFound)
		} else {
			http.Error(w, "failed to verify conversation", http.StatusInternalServerError)
		}
		return reqCtx{}, false
	}
	// from here on the request's transaction is not needed: the Store, the Backend and the Executor open short sessions of their own, so no handler holds
	// a connection while it waits for a second one (or for the model, or for the CRM)
	if err := platformdb.ReleaseSession(ctx, w); err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return reqCtx{}, false
	}
	return reqCtx{tc: tc, conv: conv}, true
}

func (rc reqCtx) env(company string) application.Env {
	return application.Env{TenantID: rc.tc.TenantID, UserID: rc.tc.ActorID, ConversationID: rc.conv, CompanyID: company}
}

func (h *Handler) auditEvent(ctx context.Context, rc reqCtx, action auditdomain.AuditAction, meta map[string]any) {
	ev, err := auditdomain.NewAuditEvent(rc.tc.TenantID, rc.tc.ActorID, action, auditdomain.ResourceConversation, rc.conv, auditdomain.OutcomeSuccess, uuid.New())
	if err != nil {
		return
	}
	ev.Metadata = meta
	// the request session may be gone (the model call runs without one): the event is stored in its own short session as the agent
	if err := inSession(ctx, h.pool, rc.tc.ActorID, func(ctx context.Context) error { return h.audit.Store(ctx, ev) }); err != nil {
		log.Printf("copilot: audit event not stored: %v", err)
	}
}

// longRequestBudget is how long an answer or a confirmed write may take to be WRITTEN back. The api server's WriteTimeout (15 s) is right for every other route, but a question
// runs a bounded loop of model calls (45 s each) and CRM reads (25 s each) and a confirmation runs the CRM write (up to 2 min): with the global limit the connection was closed
// before the answer, which was already stored, could be sent (CP.06 measurement: a 6 s CRM answered 500 after 48 s). Only these two routes extend their own deadline.
const longRequestBudget = 4 * time.Minute

func extendWriteDeadline(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(longRequestBudget)) // a writer that cannot (tests, recorders) keeps the server default
}

func (h *Handler) Status(w http.ResponseWriter, r *http.Request) {
	rc, ok := h.prep(w, r)
	if !ok {
		return
	}
	state := "ok"
	switch h.svc.Status() {
	case application.StatusDisabled:
		state = "disabled"
	case application.StatusUnavailable:
		state = "unavailable"
	}
	_ = rc
	// what the assistant can look at in THIS server: text always; the conversation's own images, PDFs, audio and short video only on request (the model asks, one file at a
	// time) and only while the media switch is on. "video_on_demand" stays false: no video is ever sent unless the model asks for that one message.
	modalities := []string{"text"}
	if state == "ok" && h.svc.MediaEnabled() {
		modalities = append(modalities, "image", "document", "audio", "video")
	}
	writeJSON(w, http.StatusOK, map[string]any{"state": state, "modalities": modalities, "video_on_demand": false})
}

func (h *Handler) GetSession(w http.ResponseWriter, r *http.Request) {
	rc, ok := h.prep(w, r)
	if !ok {
		return
	}
	sess, msgs, props, err := h.svc.Session(r.Context(), rc.tc.TenantID, rc.tc.ActorID, rc.conv)
	if err != nil {
		if isAccessLost(err) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		log.Printf("copilot: session: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	// the session is one per conversation but what was said belongs to the company it was said about: another company's history is never shown here
	company := r.URL.Query().Get("company_id")
	keptMsgs := make([]domain.Message, 0, len(msgs))
	for _, m := range msgs {
		if m.CompanyID == company {
			keptMsgs = append(keptMsgs, m)
		}
	}
	keptProps := make([]domain.Proposal, 0, len(props))
	for _, p := range props {
		if p.CompanyID == company {
			keptProps = append(keptProps, p)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"session_id": sess.ID, "conversation_id": rc.conv, "company_id": company, "messages": keptMsgs, "proposals": keptProps})
}

func (h *Handler) ClearSession(w http.ResponseWriter, r *http.Request) {
	rc, ok := h.prep(w, r)
	if !ok {
		return
	}
	if err := h.svc.Clear(r.Context(), rc.tc.TenantID, rc.tc.ActorID, rc.conv); err != nil {
		if isAccessLost(err) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		log.Printf("copilot: clear: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type askBody struct {
	SessionID       string   `json:"session_id"`
	Text            string   `json:"text"`
	CompanyID       string   `json:"company_id"`
	ClientRequestID string   `json:"client_request_id"`
	AttachMessageID []string `json:"attach_message_ids"`
	// FocusMessageIDs (CP.09): the messages of THIS conversation the agent selected on screen to be looked at (a photo, a voice note, a PDF). They do not widen anything: the model is told which
	// ones and may then call inspect_media, which authorizes, limits and budgets each one exactly as when the model asks on its own.
	FocusMessageIDs []string `json:"focus_message_ids"`
}

func decode(w http.ResponseWriter, r *http.Request, into any) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		writeCode(w, http.StatusBadRequest, "bad_request")
		return false
	}
	return true
}

// Ask answers one question. The request's database session is RELEASED before the model is called (the Store and the Backend open short sessions of
// their own), so no connection waits on the provider.
func (h *Handler) Ask(w http.ResponseWriter, r *http.Request) {
	rc, ok := h.prep(w, r)
	if !ok {
		return
	}
	extendWriteDeadline(w)
	var b askBody
	if !decode(w, r, &b) {
		return
	}
	if len(b.AttachMessageID) > 0 {
		writeCode(w, http.StatusBadRequest, "attachments_not_supported_yet")
		return
	}
	if len(b.CompanyID) > 128 || len(b.FocusMessageIDs) > application.MaxFocusMessages {
		writeCode(w, http.StatusBadRequest, "bad_request")
		return
	}
	focus := make([]uuid.UUID, 0, len(b.FocusMessageIDs))
	for _, raw := range b.FocusMessageIDs {
		id, err := uuid.Parse(raw)
		if err != nil || id == uuid.Nil {
			writeCode(w, http.StatusBadRequest, "bad_request")
			return
		}
		focus = append(focus, id)
	}
	allowed, _, reset := h.limiter.Allow(r.Context(), ratelimit.QuotaTypeUser, "copilot:"+rc.tc.ActorID.String())
	if !allowed {
		w.Header().Set("Retry-After", reset.UTC().Format(time.RFC1123))
		writeCode(w, http.StatusTooManyRequests, "rate_limited")
		return
	}
	if b.SessionID != "" {
		// the client was looking at another session (the agent cleared it, or the page is stale): refuse BEFORE paying for an answer it must not show
		if sid, err := h.svc.SessionID(r.Context(), rc.tc.TenantID, rc.tc.ActorID, rc.conv); err != nil {
			if isAccessLost(err) {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			log.Printf("copilot: ask: session id: %v", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		} else if sid.String() != b.SessionID {
			writeCode(w, http.StatusConflict, "context_changed")
			return
		}
	}
	ctx := r.Context() // still carries the tenant context; its database session is gone
	ans, err := h.svc.Ask(ctx, application.AskInput{Env: rc.env(b.CompanyID), Text: b.Text, RequestID: b.ClientRequestID, FocusMessageIDs: focus})
	if err != nil {
		switch {
		case errors.Is(err, application.ErrDisabled):
			writeCode(w, http.StatusServiceUnavailable, "disabled")
		case errors.Is(err, application.ErrNoBudget):
			writeCode(w, http.StatusServiceUnavailable, "no_budget")
		case errors.Is(err, application.ErrUnavailable):
			writeCode(w, http.StatusServiceUnavailable, "ai_unavailable")
		case errors.Is(err, application.ErrBadRequest):
			writeCode(w, http.StatusBadRequest, "bad_request")
		case errors.Is(err, application.ErrMediaDisabled):
			writeCode(w, http.StatusUnprocessableEntity, "media_disabled")
		case errors.Is(err, application.ErrBusy):
			writeCode(w, http.StatusTooManyRequests, "busy")
		case errors.Is(err, application.ErrContextChanged):
			writeCode(w, http.StatusConflict, "context_changed")
		case errors.Is(err, context.Canceled):
			// the agent gave up (or the screen dropped the question because the access changed): nothing to answer, nothing was stored. The calls in flight were cancelled
			// on OUR side only (the provider's own processing is not confirmed to have stopped); reads only: a write is never started by an ask.
			log.Printf("copilot: ask cancelled by the client before it finished")
		case isAccessLost(err):
			// the access was revoked while the answer was being prepared (re-checked after every tool round and before anything is stored): the same refusal a stranger gets, never a server error
			http.Error(w, "not found", http.StatusNotFound)
		default:
			log.Printf("copilot: ask: %v", err)
			http.Error(w, "internal server error", http.StatusInternalServerError)
		}
		return
	}
	if !ans.Replayed {
		h.auditEvent(ctx, rc, auditdomain.ActionCopilotAsk, map[string]any{"sources": len(ans.Message.Sources), "proposals": len(ans.Proposals), "uncertainty": string(ans.Message.Uncertainty)})
	}
	props := ans.Proposals
	if props == nil {
		props = []domain.Proposal{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"state": "ok", "session_id": ans.Session.ID, "conversation_id": rc.conv, "company_id": b.CompanyID,
		"message": ans.Message, "proposals": props, "replayed": ans.Replayed})
}

// isAccessLost: the access ended (a revoked grant, membership or key), as seen by any layer: the refusal is 404, the one a stranger gets.
func isAccessLost(err error) bool {
	return errors.Is(err, application.ErrAccessLost) || errors.Is(err, tenancyadapters.ErrServeDenied)
}

func (h *Handler) proposalID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("proposal_id"))
	if err != nil {
		http.Error(w, "invalid proposal_id", http.StatusBadRequest)
		return uuid.Nil, false
	}
	return id, true
}

func writeProposalError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, application.ErrNotFound):
		writeCode(w, http.StatusNotFound, "not_found")
	case errors.Is(err, application.ErrProposalState):
		writeCode(w, http.StatusConflict, "proposal_state")
	case errors.Is(err, application.ErrHashMismatch), errors.Is(err, application.ErrContextChanged):
		writeCode(w, http.StatusConflict, "context_changed")
	case errors.Is(err, application.ErrBadRequest):
		writeCode(w, http.StatusBadRequest, "bad_request")
	case errors.Is(err, application.ErrNotEnabled):
		writeCode(w, http.StatusNotImplemented, "not_enabled")
	case errors.Is(err, application.ErrDisabled):
		writeCode(w, http.StatusServiceUnavailable, "disabled")
	case errors.Is(err, application.ErrCapacity):
		w.Header().Set("Retry-After", "10")
		writeCode(w, http.StatusServiceUnavailable, "busy")
	default:
		log.Printf("copilot: proposal: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

func (h *Handler) EditProposal(w http.ResponseWriter, r *http.Request) {
	rc, ok := h.prep(w, r)
	if !ok {
		return
	}
	id, ok := h.proposalID(w, r)
	if !ok {
		return
	}
	var b struct {
		Payload json.RawMessage `json:"payload"`
	}
	if !decode(w, r, &b) {
		return
	}
	p, err := h.svc.EditProposal(r.Context(), rc.env(r.URL.Query().Get("company_id")), id, b.Payload)
	if err != nil {
		writeProposalError(w, err)
		return
	}
	h.auditEvent(r.Context(), rc, auditdomain.ActionCopilotProposalEdit, map[string]any{"proposal_id": id.String(), "kind": string(p.Kind), "payload_hash": p.PayloadHash})
	writeJSON(w, http.StatusOK, map[string]any{"proposal": p})
}

func (h *Handler) CancelProposal(w http.ResponseWriter, r *http.Request) {
	rc, ok := h.prep(w, r)
	if !ok {
		return
	}
	id, ok := h.proposalID(w, r)
	if !ok {
		return
	}
	if err := h.svc.CancelProposal(r.Context(), rc.env(r.URL.Query().Get("company_id")), id); err != nil {
		writeProposalError(w, err)
		return
	}
	h.auditEvent(r.Context(), rc, auditdomain.ActionCopilotProposalCancel, map[string]any{"proposal_id": id.String()})
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) ConfirmProposal(w http.ResponseWriter, r *http.Request) {
	rc, ok := h.prep(w, r)
	if !ok {
		return
	}
	extendWriteDeadline(w)
	id, ok := h.proposalID(w, r)
	if !ok {
		return
	}
	var b struct {
		PayloadHash     string `json:"payload_hash"`
		ClientRequestID string `json:"client_request_id"`
		CompanyID       string `json:"company_id"`
	}
	if !decode(w, r, &b) {
		return
	}
	if len(b.ClientRequestID) < 8 {
		writeCode(w, http.StatusBadRequest, "bad_request")
		return
	}
	p, err := h.svc.ConfirmProposal(r.Context(), rc.env(b.CompanyID), id, b.PayloadHash)
	if err != nil {
		writeProposalError(w, err)
		return
	}
	h.auditEvent(r.Context(), rc, auditdomain.ActionCopilotProposalConfirm, map[string]any{"proposal_id": id.String(), "kind": string(p.Kind), "state": string(p.State), "payload_hash": p.PayloadHash})
	writeJSON(w, http.StatusOK, map[string]any{"proposal": p})
}
