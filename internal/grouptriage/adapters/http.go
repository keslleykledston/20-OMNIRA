package adapters

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/grouptriage/application"
	"github.com/omnira/omnira/internal/grouptriage/domain"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// Handler serves the reply obligations of a group conversation. Routes (all under /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}):
//
//	GET   /reply-obligations?status=open|resolved|dismissed|all  conversation.read (Delegable)
//	POST  /reply-obligations                                      service.create
//	POST  /reply-obligations/{obligation_id}/resolve|dismiss|reopen  service.create
//	PATCH /reply-obligations/{obligation_id}                      service.create (+ service.assign to assign somebody else)
//
// The tenant comes from the TenantContext (never the payload). Every command carries the `version` it read.
type Handler struct{ svc *application.Service }

func NewHandler(svc *application.Service) *Handler { return &Handler{svc: svc} }

func tenantContext(w http.ResponseWriter, r *http.Request) (*tenancydomain.TenantContext, uuid.UUID, bool) {
	tc, err := tenancydomain.FromContext(r.Context())
	if err != nil || tc.TenantID == uuid.Nil || tc.ActorID == uuid.Nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return nil, uuid.Nil, false
	}
	conversation, err := uuid.Parse(r.PathValue("conversation_id"))
	if err != nil {
		http.Error(w, "invalid conversation_id", http.StatusBadRequest)
		return nil, uuid.Nil, false
	}
	return tc, conversation, true
}

func decode(w http.ResponseWriter, r *http.Request, into any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// fail answers a domain refusal. A version conflict says so in the body (the client reloads and decides), never overwriting silently.
func fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrDisabled), errors.Is(err, domain.ErrSubjectsDisabled), errors.Is(err, domain.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, domain.ErrCaseOpenerUnavailable):
		http.Error(w, "the service context is not enabled", http.StatusServiceUnavailable)
	case errors.Is(err, domain.ErrNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, domain.ErrNotGroup):
		http.Error(w, "reply obligations exist only on group conversations", http.StatusConflict)
	case errors.Is(err, domain.ErrVersionConflict):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "version_conflict", "detail": "the obligation changed since it was read"})
	case errors.Is(err, domain.ErrInvalidState):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "invalid_state", "detail": "the obligation is not in a state that allows this command"})
	case errors.Is(err, domain.ErrInvalid):
		http.Error(w, "invalid request", http.StatusUnprocessableEntity)
	default:
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// List: GET .../reply-obligations
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	tc, conv, ok := tenantContext(w, r)
	if !ok {
		return
	}
	items, err := h.svc.List(r.Context(), tc, conv, r.URL.Query().Get("status"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

type createRequest struct {
	OriginMessageID uuid.UUID  `json:"origin_message_id"`
	ServiceCaseID   *uuid.UUID `json:"service_case_id"`
	TopicThreadID   *uuid.UUID `json:"topic_thread_id"`
	AssignedUserID  *uuid.UUID `json:"assigned_user_id"`
	Note            *string    `json:"note"`
}

// Create: POST .../reply-obligations — 201 when created, 200 with the existing open obligation of the same message.
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	tc, conv, ok := tenantContext(w, r)
	if !ok {
		return
	}
	var req createRequest
	if !decode(w, r, &req) {
		return
	}
	o, created, err := h.svc.Create(r.Context(), tc, conv, application.CreateInput{OriginMessageID: req.OriginMessageID, ServiceCaseID: req.ServiceCaseID,
		TopicThreadID: req.TopicThreadID, AssignedUserID: req.AssignedUserID, Note: req.Note})
	if err != nil {
		fail(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, o)
}

type statusRequest struct {
	Version int     `json:"version"`
	Note    *string `json:"note"`
}

func (h *Handler) status(cmd domain.Command) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tc, conv, ok := tenantContext(w, r)
		if !ok {
			return
		}
		id, err := uuid.Parse(r.PathValue("obligation_id"))
		if err != nil {
			http.Error(w, "invalid obligation_id", http.StatusBadRequest)
			return
		}
		var req statusRequest
		if !decode(w, r, &req) {
			return
		}
		o, err := h.svc.Status(r.Context(), tc, conv, id, cmd, req.Version, req.Note)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, o)
	}
}

// Resolve, Dismiss and Reopen: POST .../reply-obligations/{obligation_id}/resolve|dismiss|reopen  {"version": n, "note": "..."}
func (h *Handler) Resolve(w http.ResponseWriter, r *http.Request) { h.status(domain.CmdResolve)(w, r) }
func (h *Handler) Dismiss(w http.ResponseWriter, r *http.Request) { h.status(domain.CmdDismiss)(w, r) }
func (h *Handler) Reopen(w http.ResponseWriter, r *http.Request)  { h.status(domain.CmdReopen)(w, r) }

// Update: PATCH .../reply-obligations/{obligation_id}  {"version": n, "service_case_id": uuid|null, "topic_thread_id": uuid|null, "assigned_user_id": uuid|null, "note": string|null}
// A field that is ABSENT is left alone; present with null it is cleared.
func (h *Handler) Update(w http.ResponseWriter, r *http.Request) {
	tc, conv, ok := tenantContext(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("obligation_id"))
	if err != nil {
		http.Error(w, "invalid obligation_id", http.StatusBadRequest)
		return
	}
	var raw map[string]json.RawMessage
	if !decode(w, r, &raw) {
		return
	}
	var version int
	if v, has := raw["version"]; !has || json.Unmarshal(v, &version) != nil {
		http.Error(w, "version is required", http.StatusBadRequest)
		return
	}
	var p domain.Patch
	for key, v := range raw {
		var err error
		switch key {
		case "version":
		case "service_case_id":
			p.ServiceCaseSet, err = true, json.Unmarshal(v, &p.ServiceCaseID)
		case "topic_thread_id":
			p.TopicThreadSet, err = true, json.Unmarshal(v, &p.TopicThreadID)
		case "assigned_user_id":
			p.AssigneeSet, err = true, json.Unmarshal(v, &p.AssignedUserID)
		case "note":
			p.NoteSet, err = true, json.Unmarshal(v, &p.Note)
		default:
			http.Error(w, "unknown field "+key, http.StatusBadRequest)
			return
		}
		if err != nil {
			http.Error(w, "invalid "+key, http.StatusBadRequest)
			return
		}
	}
	o, err := h.svc.Update(r.Context(), tc, conv, id, version, p)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, o)
}
