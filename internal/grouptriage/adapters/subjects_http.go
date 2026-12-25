package adapters

import (
	"net/http"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/grouptriage/application"
	"github.com/omnira/omnira/internal/grouptriage/domain"
)

// SubjectsHandler serves the subjects of a group conversation (group-operations F5). Routes, all under /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}:
//
//	GET    /subjects?status=working|all|open|investigating|waiting|resolved|closed|cancelled   conversation.read (Delegable)  the occurrences of the group with evidence count and SLA
//	POST   /subjects  {title, origin_message_id?, evidence_message_ids?[]}   service.create (+ service.update with evidence)  201 created, 200 replay of the same Idempotency-Key
//	GET    /subjects/{case_id}                                                                  conversation.read              one subject with its evidence
//	GET    /subjects/{case_id}/evidence                                                         conversation.read
//	POST   /subjects/{case_id}/evidence  {message_id, relation}                                 service.update                 201 created, 200 when it already stood
//	DELETE /subjects/{case_id}/evidence/{message_id}                                            service.update
//	GET    /messages/{message_id}/subjects                                                      conversation.read              the subjects a message sustains
//
// Opening, assigning, resolving and reopening the occurrence stay on /service-cases (If-Match). The tenant comes from the TenantContext, never the payload. 403 while the
// company's group_case_subjects switch is OFF.
type SubjectsHandler struct{ svc *application.SubjectService }

func NewSubjectsHandler(svc *application.SubjectService) *SubjectsHandler {
	return &SubjectsHandler{svc: svc}
}

func pathID(w http.ResponseWriter, r *http.Request, key string) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue(key))
	if err != nil {
		http.Error(w, "invalid "+key, http.StatusBadRequest)
		return uuid.Nil, false
	}
	return id, true
}

func (h *SubjectsHandler) List(w http.ResponseWriter, r *http.Request) {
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

func (h *SubjectsHandler) Get(w http.ResponseWriter, r *http.Request) {
	tc, conv, ok := tenantContext(w, r)
	if !ok {
		return
	}
	caseID, ok := pathID(w, r, "case_id")
	if !ok {
		return
	}
	sub, ev, err := h.svc.Get(r.Context(), tc, conv, caseID)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"subject": sub, "evidence": ev})
}

func (h *SubjectsHandler) Evidence(w http.ResponseWriter, r *http.Request) {
	tc, conv, ok := tenantContext(w, r)
	if !ok {
		return
	}
	caseID, ok := pathID(w, r, "case_id")
	if !ok {
		return
	}
	items, err := h.svc.Evidence(r.Context(), tc, conv, caseID)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *SubjectsHandler) AddEvidence(w http.ResponseWriter, r *http.Request) {
	tc, conv, ok := tenantContext(w, r)
	if !ok {
		return
	}
	caseID, ok := pathID(w, r, "case_id")
	if !ok {
		return
	}
	var req struct {
		MessageID uuid.UUID `json:"message_id"`
		Relation  string    `json:"relation"`
	}
	if !decode(w, r, &req) {
		return
	}
	ev, created, err := h.svc.AddEvidence(r.Context(), tc, conv, caseID, req.MessageID, domain.Relation(req.Relation))
	if err != nil {
		fail(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, ev)
}

func (h *SubjectsHandler) RemoveEvidence(w http.ResponseWriter, r *http.Request) {
	tc, conv, ok := tenantContext(w, r)
	if !ok {
		return
	}
	caseID, ok := pathID(w, r, "case_id")
	if !ok {
		return
	}
	msg, ok := pathID(w, r, "message_id")
	if !ok {
		return
	}
	if err := h.svc.RemoveEvidence(r.Context(), tc, conv, caseID, msg); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *SubjectsHandler) OfMessage(w http.ResponseWriter, r *http.Request) {
	tc, conv, ok := tenantContext(w, r)
	if !ok {
		return
	}
	msg, ok := pathID(w, r, "message_id")
	if !ok {
		return
	}
	items, err := h.svc.OfMessage(r.Context(), tc, conv, msg)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

type createSubjectRequest struct {
	Title              string      `json:"title"`
	OriginMessageID    *uuid.UUID  `json:"origin_message_id"`
	EvidenceMessageIDs []uuid.UUID `json:"evidence_message_ids"`
}

// Create: POST .../subjects. A new subject of a group WITHOUT a service session: the occurrence is tied directly to the group conversation (the lifecycle policy refuses sessions
// in a group). Idempotency-Key makes a repeated command return the same subject (200 instead of 201).
func (h *SubjectsHandler) Create(w http.ResponseWriter, r *http.Request) {
	tc, conv, ok := tenantContext(w, r)
	if !ok {
		return
	}
	var req createSubjectRequest
	if !decode(w, r, &req) {
		return
	}
	sub, created, err := h.svc.CreateSubject(r.Context(), tc, conv, application.CreateSubjectInput{Title: req.Title, OriginMessageID: req.OriginMessageID,
		EvidenceMessageIDs: req.EvidenceMessageIDs, IdempotencyKey: r.Header.Get("Idempotency-Key")})
	if err != nil {
		fail(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, sub)
}
