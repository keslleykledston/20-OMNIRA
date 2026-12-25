package adapters

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/platform/opsmetrics"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// Read cursor PER AGENT (group-operations F3, P04). Each person has one cursor per conversation (conversation_read_cursors, migration 000253): the last message THEY have
// seen. It only moves forward, belongs to whoever wrote it (a request acts for the real user, a Hub agent included) and is visible only while the conversation is. Reading
// writes nothing else: it does not touch another person's cursor, another conversation, a reply obligation, the assignment or the order of the list. Behind the company's
// inbox_group_views switch (OFF: 403, nothing is written).

var triageCommands = opsmetrics.NewCounter("omnira_group_triage_commands_total", "Group triage commands that reached the database, by command and outcome class", "command",
	"mark_read", "mark_read_noop", "obligation_create", "obligation_resolve", "obligation_dismiss", "obligation_reopen", "obligation_update")

type markReadRequest struct {
	UpToMessageID uuid.UUID `json:"up_to_message_id"`
}

type markReadResponse struct {
	ConversationID    uuid.UUID `json:"conversation_id"`
	LastReadMessageID uuid.UUID `json:"last_read_message_id"`
	LastReadAt        string    `json:"last_read_at"`
	// Advanced is false when the request pointed at a message at or before the cursor: nothing was written and the cursor is returned as it was (it never moves back).
	Advanced bool `json:"advanced"`
}

// MarkRead: POST /tenants/{tenant_id}/inbox/conversations/{conversation_id}/read  {"up_to_message_id": "..."}
func (h *InboxAPIHandler) MarkRead(w http.ResponseWriter, r *http.Request) {
	tc, err := tenancydomain.FromContext(r.Context())
	if err != nil || tc.TenantID == uuid.Nil || tc.ActorID == uuid.Nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	conversationID, err := uuid.Parse(r.PathValue("conversation_id"))
	if err != nil {
		http.Error(w, "invalid conversation_id", http.StatusBadRequest)
		return
	}
	var req markReadRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.UpToMessageID == uuid.Nil {
		http.Error(w, "up_to_message_id is required", http.StatusBadRequest)
		return
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	flags, err := h.groupFlags(r.Context(), tc.TenantID)
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if !flags.Views {
		http.Error(w, "read cursors are not enabled for this company", http.StatusForbidden)
		return
	}
	q := platformdb.QuerierFromContext(r.Context(), h.pool)
	// the conversation, as the caller may see it (RLS: tenant, membership, group guard, queue scope, Hub scope); anything else is the same 404
	var visible bool
	if err := q.QueryRow(r.Context(), `SELECT true FROM conversations WHERE tenant_id=$1 AND id=$2 AND ($3::boolean OR wa_group_id IS NULL)`, tc.TenantID, conversationID, h.groupConversations).Scan(&visible); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "conversation not found", http.StatusNotFound)
			return
		}
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	// the message must be a (non-private) message of THIS conversation
	var at time.Time
	if err := q.QueryRow(r.Context(), `SELECT created_at FROM messages WHERE tenant_id=$1 AND conversation_id=$2 AND id=$3 AND NOT private`, tc.TenantID, conversationID, req.UpToMessageID).Scan(&at); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "message not found", http.StatusNotFound)
			return
		}
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	resp := markReadResponse{ConversationID: conversationID}
	var msg uuid.UUID
	var lastAt time.Time
	err = q.QueryRow(r.Context(), `
		INSERT INTO conversation_read_cursors AS rc (tenant_id, conversation_id, user_id, last_read_message_id, last_read_at) VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT (tenant_id, conversation_id, user_id) DO UPDATE SET last_read_message_id = EXCLUDED.last_read_message_id, last_read_at = EXCLUDED.last_read_at
		  WHERE (EXCLUDED.last_read_at, EXCLUDED.last_read_message_id) > (rc.last_read_at, rc.last_read_message_id)
		RETURNING last_read_message_id, last_read_at`, tc.TenantID, conversationID, tc.ActorID, req.UpToMessageID, at).Scan(&msg, &lastAt)
	switch {
	case err == nil:
		resp.Advanced = true
		triageCommands.Inc("mark_read")
	case errors.Is(err, pgx.ErrNoRows): // at or before the cursor: it stays as it is
		if err := q.QueryRow(r.Context(), `SELECT last_read_message_id, last_read_at FROM conversation_read_cursors WHERE tenant_id=$1 AND conversation_id=$2 AND user_id=$3`,
			tc.TenantID, conversationID, tc.ActorID).Scan(&msg, &lastAt); err != nil {
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		triageCommands.Inc("mark_read_noop")
	default:
		http.Error(w, "failed to mark as read", http.StatusInternalServerError)
		return
	}
	resp.LastReadMessageID, resp.LastReadAt = msg, lastAt.UTC().Format(time.RFC3339Nano)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, resp)
}

// viewCounts is one view's aggregates. UNITS: every number counts DISTINCT CONVERSATIONS, never messages and never obligations.
type viewCounts struct {
	// UnreadConversations: conversations of the view with at least one inbound message the CALLER has not read (their own cursor).
	UnreadConversations int `json:"unread_conversations"`
	// OpenReplyObligationGroups: groups of the view with at least one OPEN reply obligation (the team's, not the caller's). Always 0 in view private.
	OpenReplyObligationGroups int `json:"open_reply_obligation_groups"`
}

type countsResponse struct {
	Unit     string `json:"unit"`
	Scope    string `json:"scope"`
	Features struct {
		Unread           bool `json:"unread"`
		ReplyObligations bool `json:"reply_obligations"`
	} `json:"features"`
	Views map[string]viewCounts `json:"views"`
}

// Counts: GET /tenants/{tenant_id}/inbox/counts — the aggregates of the tabs, computed on the server in the caller's own session, so the scope is exactly the list's: the
// company, the rows the caller may read (membership, group.read, Hub scope, sector scope), open conversations, no spam and no internal conversations. Views: "all" (Todos) is
// private + group (a group with an unread message or an open obligation is in Todos whatever its age), "group", "private". Each number is a count of DISTINCT conversations.
// With inbox_group_views OFF everything is 0 (the switch is the feature's, not the data's).
func (h *InboxAPIHandler) Counts(w http.ResponseWriter, r *http.Request) {
	tc, err := tenancydomain.FromContext(r.Context())
	if err != nil || tc.TenantID == uuid.Nil || tc.ActorID == uuid.Nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	flags, err := h.groupFlags(r.Context(), tc.TenantID)
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	resp := countsResponse{Unit: "distinct_conversations", Scope: "caller_visible_open_conversations", Views: map[string]viewCounts{"all": {}, "group": {}, "private": {}}}
	resp.Features.Unread, resp.Features.ReplyObligations = flags.Views, flags.Views && flags.Obligations
	if flags.Views {
		q := platformdb.QuerierFromContext(r.Context(), h.pool)
		args := []any{tc.TenantID, tc.ActorID, h.unreadBaseline(flags)}
		where := "c.tenant_id=$1 AND " + flags.openStatusSQL() + " AND c.conversation_kind <> 'internal' AND (co.kind IS NULL OR co.kind <> 'spam')"
		if canInternal, perr := tenancyadapters.CanReadInternalConversations(r.Context(), q, tc); perr != nil {
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		} else if !canInternal {
			where += " AND (co.kind IS NULL OR co.kind <> 'internal') AND NOT EXISTS (SELECT 1 FROM unnest(tenant_internal_contact_ids($1::uuid)) ic WHERE ic = c.contact_id)"
		}
		if restricted, perr := tenancyadapters.SectorScopeRestricts(r.Context(), q, tc); perr != nil {
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		} else if restricted {
			where += " AND conversation_in_sector_scope(c.tenant_id, $2, c.id)"
		}
		if !h.groupConversations {
			where += " AND c.wa_group_id IS NULL"
		}
		obligation := "false"
		if flags.Obligations {
			obligation = "EXISTS (SELECT 1 FROM group_reply_obligations o WHERE o.tenant_id=c.tenant_id AND o.conversation_id=c.id AND o.status='open')"
		}
		var gUnread, pUnread, gOblig int
		err := q.QueryRow(r.Context(), `
			SELECT count(*) FILTER (WHERE g AND unread), count(*) FILTER (WHERE NOT g AND unread), count(*) FILTER (WHERE g AND oblig)
			FROM (SELECT c.conversation_kind = 'group' AS g,
			             EXISTS (SELECT 1 FROM messages um
			                     WHERE um.tenant_id=c.tenant_id AND um.conversation_id=c.id AND um.direction='inbound' AND NOT um.private
			                       AND (um.created_at, um.id) > (COALESCE(rc.last_read_at, $3::timestamptz), COALESCE(rc.last_read_message_id, '00000000-0000-0000-0000-000000000000'::uuid))) AS unread,
			             `+obligation+` AS oblig
			      FROM conversations c `+conversationJoinsSQL+`
			      LEFT JOIN conversation_read_cursors rc ON rc.tenant_id=c.tenant_id AND rc.conversation_id=c.id AND rc.user_id=$2
			      WHERE `+where+`) t`, args...).Scan(&gUnread, &pUnread, &gOblig)
		if err != nil {
			http.Error(w, "failed to count", http.StatusInternalServerError)
			return
		}
		resp.Views["group"] = viewCounts{UnreadConversations: gUnread, OpenReplyObligationGroups: gOblig}
		resp.Views["private"] = viewCounts{UnreadConversations: pUnread}
		resp.Views["all"] = viewCounts{UnreadConversations: gUnread + pUnread, OpenReplyObligationGroups: gOblig}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, resp)
}
