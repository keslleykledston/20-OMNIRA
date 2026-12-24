package adapters

import (
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/grouptriage/application"
	"github.com/omnira/omnira/internal/grouptriage/domain"
)

// CopilotHandler serves the suggestions of the contextual copilot of a group (group-operations F7). Routes, all under /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}:
//
//	GET  /copilot/suggestions?status=proposed|accepted|rejected|superseded|expired|all   conversation.read (Delegable)
//	POST /copilot/suggestions/{suggestion_id}/accept                                     service.update   applies it with the caller's permissions; 409 superseded when the state changed
//	POST /copilot/suggestions/{suggestion_id}/reject  {reason}                           service.update   the reason is required
//
// The tenant comes from the TenantContext (never the payload). 403 while the company's group_copilot_subjects switch is OFF. The AI has no route here: it only writes suggestions, in the worker.
type CopilotHandler struct{ svc *application.CopilotService }

func NewCopilotHandler(svc *application.CopilotService) *CopilotHandler {
	return &CopilotHandler{svc: svc}
}

// copilotFail answers a refusal of the copilot's commands; everything else is the common mapping.
func copilotFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrCopilotDisabled):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, domain.ErrSuperseded):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "superseded", "detail": "the state changed since the suggestion was made; it was retired and nothing was applied"})
	case errors.Is(err, domain.ErrNeedsSession):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "subject_needs_session", "detail": "the group has no service session to open the subject from"})
	default:
		fail(w, err)
	}
}

func (h *CopilotHandler) List(w http.ResponseWriter, r *http.Request) {
	tc, conv, ok := tenantContext(w, r)
	if !ok {
		return
	}
	items, err := h.svc.List(r.Context(), tc, conv, r.URL.Query().Get("status"))
	if err != nil {
		copilotFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *CopilotHandler) Accept(w http.ResponseWriter, r *http.Request) {
	tc, conv, ok := tenantContext(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("suggestion_id"))
	if err != nil {
		http.Error(w, "invalid suggestion_id", http.StatusBadRequest)
		return
	}
	res, err := h.svc.Accept(r.Context(), tc, conv, id)
	if err != nil {
		copilotFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

type rejectRequest struct {
	Reason string `json:"reason"`
}

func (h *CopilotHandler) Reject(w http.ResponseWriter, r *http.Request) {
	tc, conv, ok := tenantContext(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("suggestion_id"))
	if err != nil {
		http.Error(w, "invalid suggestion_id", http.StatusBadRequest)
		return
	}
	var req rejectRequest
	if !decode(w, r, &req) {
		return
	}
	out, err := h.svc.Reject(r.Context(), tc, conv, id, req.Reason)
	if err != nil {
		copilotFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
