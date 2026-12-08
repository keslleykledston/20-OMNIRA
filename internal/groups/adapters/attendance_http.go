package adapters

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// GROUPCONV.1: a WhatsApp group becomes a conversation (conversation_kind 'group', wa_group_id -> wa_groups, migration 000209) so it can be
// queued, assigned and attended with the same machinery as a 1:1 conversation. It OPENS it and (GROUPCONV.2) copies the group's recent history into it;
// new messages arrive through the intake (groupconv_messages.go). Nothing is sent, and automation_mode stays 'none' (a CHECK keeps it so), so no flow, menu, open notice or farewell ever runs
// on it. Assignment and transfer go through the existing routing endpoints.

// WithConversations turns the group attendance endpoint on (OMNIRA_GROUP_CONVERSATIONS_ENABLED). Off: it answers 404, as if it did not exist.
func (h *Handler) WithConversations(on bool) *Handler {
	h.conversations = on
	return h
}

type groupAttendance struct {
	ConversationID uuid.UUID  `json:"conversation_id"`
	GroupID        uuid.UUID  `json:"group_id"`
	Status         string     `json:"status"`
	Title          string     `json:"title"`
	QueueID        *uuid.UUID `json:"queue_id"`
	AssignedTo     *uuid.UUID `json:"assigned_to_user_id"`
	CreatedAt      time.Time  `json:"created_at"`
	// Created is false when the group already had an open conversation: the call is idempotent and returns it unchanged (its queue included;
	// moving it is a transfer, through the routing endpoints).
	Created bool `json:"created"`
}

// OpenAttendance: POST /api/v1/tenants/{tenant_id}/groups/{group_id}/attendance, body {"queue_id"?}. Needs group.read AND group.manage.
// 201 with the new conversation, 200 with the open one that already existed, 404 for an unknown group (or the flag off), 409 when the group's
// reading is off, 422 for a queue that is not this company's.
func (h *Handler) OpenAttendance(w http.ResponseWriter, r *http.Request) {
	if !h.conversations {
		http.NotFound(w, r)
		return
	}
	tc, ok := h.session(w, r, permRead)
	if !ok {
		return
	}
	if _, ok := h.session(w, r, permManage); !ok {
		return
	}
	id, ok := groupID(w, r)
	if !ok {
		return
	}
	var req struct {
		QueueID *uuid.UUID `json:"queue_id"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		http.Error(w, "body must be {\"queue_id\": <uuid, optional>}", http.StatusBadRequest)
		return
	}
	if dec.More() {
		http.Error(w, "body must be one JSON object", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	q := platformdb.QuerierFromContext(ctx, h.pool)

	var conn uuid.UUID
	var name string
	var enabled bool
	err := q.QueryRow(ctx, `SELECT channel_connection_id, name, enabled FROM wa_groups WHERE tenant_id = $1 AND id = $2`, tc.TenantID, id).Scan(&conn, &name, &enabled)
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "group not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "failed to read group", http.StatusInternalServerError)
		return
	}
	if !enabled {
		http.Error(w, "the group's reading is off: turn it on before opening an attendance", http.StatusConflict)
		return
	}
	if req.QueueID != nil {
		var exists bool
		if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM queues WHERE tenant_id = $1 AND id = $2)`, tc.TenantID, *req.QueueID).Scan(&exists); err != nil {
			http.Error(w, "failed to read queue", http.StatusInternalServerError)
			return
		}
		if !exists {
			http.Error(w, "queue_id is not a queue of this company", http.StatusUnprocessableEntity)
			return
		}
	}
	// One open conversation per group (conversations_open_group_uq): ON CONFLICT DO NOTHING makes two simultaneous calls converge on the same row.
	var out groupAttendance
	// The open conversation found on a conflict can be finalized before it is read back: then try again (bounded), so a
	// retry never answers 500 nor races into a second attendance.
	for attempt := 0; ; attempt++ {
		var conversationID uuid.UUID
		err = q.QueryRow(ctx, `
		INSERT INTO conversations (tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, queue_id, status, automation_mode)
		VALUES ($1, $2, $3, 'group', $4, $5, 'open', 'none')
		ON CONFLICT (tenant_id, wa_group_id) WHERE status = 'open' AND wa_group_id IS NOT NULL DO NOTHING
		RETURNING id`, tc.TenantID, id, conn, name, req.QueueID).Scan(&conversationID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			out.Created = false
		case err != nil:
			http.Error(w, "failed to open the attendance", http.StatusInternalServerError)
			return
		default:
			out.Created = true
			// GROUPCONV.2: the new conversation starts with the group's recent history (idempotent, see BackfillGroupConversation)
			if _, err := BackfillGroupConversation(ctx, q, tc.TenantID, id, conversationID); err != nil {
				http.Error(w, "failed to open the attendance", http.StatusInternalServerError)
				return
			}
		}
		err = q.QueryRow(ctx, `
		SELECT id, wa_group_id, status, title, queue_id, assigned_to_user_id, created_at
		FROM conversations WHERE tenant_id = $1 AND wa_group_id = $2 AND status = 'open'`, tc.TenantID, id).
			Scan(&out.ConversationID, &out.GroupID, &out.Status, &out.Title, &out.QueueID, &out.AssignedTo, &out.CreatedAt)
		if errors.Is(err, pgx.ErrNoRows) && !out.Created && attempt < 2 {
			continue
		}
		break
	}
	if err != nil {
		http.Error(w, "failed to read the attendance", http.StatusInternalServerError)
		return
	}
	status := http.StatusOK
	if out.Created {
		status = http.StatusCreated
		meta := map[string]any{"conversation_id": out.ConversationID.String(), "created": true}
		if out.QueueID != nil {
			meta["queue_id"] = out.QueueID.String()
		}
		h.record(r, tc, id, auditdomain.ActionGroupAttendanceOpened, meta)
	}
	writeJSON(w, status, out)
}
