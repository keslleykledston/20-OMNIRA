package adapters

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	"github.com/omnira/omnira/internal/conversationcontrol"
	mediaports "github.com/omnira/omnira/internal/media/ports"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/platform/pagination"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

type InboxAPIHandler struct {
	pool        *pgxpool.Pool
	media       *MediaRetriever
	mediaReader mediaports.MediaReader
	// groupConversations (GROUPCONV.1, OMNIRA_GROUP_CONVERSATIONS_ENABLED): a group's attendance conversation is listed and readable here. Off (the
	// default): a group conversation is in no list and its read answers 404, so the Inbox is exactly what it was before. RLS
	// (conversations_group_guard) already hides it from whoever lacks group.read either way.
	groupConversations bool
	// groupWindow and now: the window of the "Todos" view for groups and the clock it is measured with (list_views.go); zero / nil = 24h and time.Now.
	groupWindow time.Duration
	now         func() time.Time
	// communities (OMNIRA_OPERATIONAL_COMMUNITIES_ENABLED, group-operations F8): the instance-level switch of the communities in the groups view; see list_communities.go.
	communities bool
}

func NewInboxAPIHandler(pool *pgxpool.Pool) *InboxAPIHandler { return &InboxAPIHandler{pool: pool} }

// WithGroupConversations lists and serves group conversations (GROUPCONV.1); see InboxAPIHandler.groupConversations.
func (h *InboxAPIHandler) WithGroupConversations(on bool) *InboxAPIHandler {
	h.groupConversations = on
	return h
}

func (h *InboxAPIHandler) WithMediaRetriever(m *MediaRetriever) *InboxAPIHandler {
	h.media = m
	return h
}

// WithMediaReader serves media from the quarantine-and-scan pipeline (ADR-0016). When set it replaces the
// live fetch from WAHA, which only worked for the few minutes WAHA kept the file.
func (h *InboxAPIHandler) WithMediaReader(r mediaports.MediaReader) *InboxAPIHandler {
	h.mediaReader = r
	return h
}

// displayNameSQL is the name shown for the other side of a conversation: the contact's, the staff member's for an
// internal conversation, or the group's for a group conversation (never a made-up value). Needs the joins of conversationJoinsSQL.
const displayNameSQL = "COALESCE(co.display_name, NULLIF(iu.display_name,''), iu.email, wg.name, '')"

// conversationJoinsSQL: the other side of a conversation (contact, staff member or WhatsApp group), for displayNameSQL; and the group's company
// (wa_groups.account_id -> customer_accounts) for groupColumnsSQL.
// groupColumnsSQL: GROUPCONV.2 DTO fields of a group conversation (empty / NULL for any other). Needs the joins of conversationJoinsSQL.
const groupColumnsSQL = "coalesce(wg.name,''),wg.account_id,coalesce(ga.name,'')"

const conversationJoinsSQL = `LEFT JOIN contacts co ON co.id=c.contact_id AND co.tenant_id=c.tenant_id
		LEFT JOIN users iu ON iu.id=c.internal_user_id
		LEFT JOIN wa_groups wg ON wg.tenant_id=c.tenant_id AND wg.id=c.wa_group_id
		LEFT JOIN customer_accounts ga ON ga.tenant_id=wg.tenant_id AND ga.id=wg.account_id`

type ConversationItem struct {
	ID uuid.UUID `json:"id"`
	// ContactID is absent for an INTERNAL conversation (a staff member, ADR-0018): staff are never contacts.
	ContactID      *uuid.UUID `json:"contact_id,omitempty"`
	InternalUserID *uuid.UUID `json:"internal_user_id,omitempty"`
	WaGroupID      *uuid.UUID `json:"wa_group_id,omitempty"` // the WhatsApp group of a 'group' conversation (GROUPCONV.1); absent otherwise
	// GROUPCONV.2, group conversations only (absent otherwise): the group's name, and the company (customer account) the group belongs to
	// (wa_groups.account_id), when one is linked.
	GroupName        string     `json:"group_name,omitempty"`
	GroupAccountID   *uuid.UUID `json:"group_account_id,omitempty"`
	GroupAccountName string     `json:"group_account_name,omitempty"`
	// ConversationKind: internal | customer_service | external_other | unclassified (ADR-0018). There is no "mixed":
	// HasUnclassifiedParticipants flags a conversation that also has someone not classified yet.
	ConversationKind            string     `json:"conversation_kind"`
	HasUnclassifiedParticipants bool       `json:"has_unclassified_participants"`
	ChannelConnectionID         *uuid.UUID `json:"channel_connection_id,omitempty"`
	Status                      string     `json:"status"`
	Title                       string     `json:"title"`
	AssignedToUserID            *uuid.UUID `json:"assigned_to_user_id,omitempty"`
	// Control is who holds the conversation, typed (ADR-0048): kind tenant_user | hub_user | crm_application, the version the clients
	// compare, and where it came from. Absent while free. An external application is named by kind only; its operator is never shown.
	Control *ControlItem `json:"control,omitempty"`
	// AssignedToName is the owner's display name, so the UI can say who has the attendance; QueueName is the queue's (list rows of the
	// Workspace's "Todas as operações" say where each conversation is). Conveniences: empty when they cannot be read.
	AssignedToName string     `json:"assigned_to_name,omitempty"`
	QueueID        *uuid.UUID `json:"queue_id,omitempty"`
	QueueName      string     `json:"queue_name,omitempty"`
	ContactName    string     `json:"contact_name"`
	ContactPhone   string     `json:"contact_phone"`
	// ContactWhatsAppName is the name the person declared on WhatsApp; the UI shows it smaller below ContactName (the
	// principal name: the team\'s alias when there is one) when they differ.
	ContactWhatsAppName string `json:"contact_whatsapp_name,omitempty"`
	// ContactKind is the contact's classification (ADR-0014/0018): unclassified | customer | internal | other | spam; empty for a
	// conversation with staff. ContactInternalRole (team | partner | supplier) accompanies contact_kind internal.
	ContactKind         string     `json:"contact_kind"`
	ContactInternalRole string     `json:"contact_internal_role,omitempty"`
	TicketStatus        *string    `json:"ticket_status,omitempty"`
	TicketPriority      *string    `json:"ticket_priority,omitempty"`
	CRMContactID        *uuid.UUID `json:"crm_contact_id,omitempty"`
	CreatedAt           string     `json:"created_at"`
	UpdatedAt           string     `json:"updated_at"`
	// MessageCount is filled only by GET /conversations/{id} (one extra count, not
	// worth paying on every row of the list); omitted elsewhere rather than sent as a false 0.
	MessageCount *int `json:"message_count,omitempty"`
	// List-only (GET /inbox/conversations): the last real message, so the Inbox can sort by
	// activity and show a WhatsApp-like preview without a request per row. WaitingSince is
	// when the customer started waiting for an answer (earliest inbound after the last
	// non-failed outbound); omitted when the last message is ours.
	LastMessageAt        *string `json:"last_message_at,omitempty"`
	LastMessageDirection string  `json:"last_message_direction,omitempty"`
	LastMessageType      string  `json:"last_message_type,omitempty"`
	LastMessagePreview   string  `json:"last_message_preview,omitempty"`
	WaitingSince         *string `json:"waiting_since,omitempty"`
	// F3 (group-operations, ADR-0062), additive. UnreadCount (list only, and only while the company's inbox_group_views switch is ON; absent otherwise): how many inbound
	// messages (not private notes) the CALLER has not read in this conversation, counted from their own read cursor (from now-window when they have none yet), capped at
	// 99; UnreadCapped says the real number is higher. It is per person: another agent's reading never changes it, and reading never resolves a reply obligation.
	UnreadCount  *int `json:"unread_count,omitempty"`
	UnreadCapped bool `json:"unread_capped,omitempty"`
	// Capabilities (list and detail): what the server allows on this conversation, so the UI renders actions from it (see conversationcontrol.Capabilities).
	Capabilities *conversationcontrol.Capabilities `json:"capabilities,omitempty"`
	// OpenReplyObligations (list only; F8/B2): how many reply obligations are OPEN on this conversation (a group's), capped at 99; present only while the company's
	// group_reply_obligations switch is ON (absent otherwise, never a false 0). It is the team's count, not the caller's.
	OpenReplyObligations *int `json:"open_reply_obligations,omitempty"`
	// Communities (list only; F8): the operational communities this group belongs to, present only with group_by=community on an enabled company (see list_communities.go).
	Communities []CommunityRef `json:"communities,omitempty"`
}

// conversationPage is the list answer: the page plus ViewsEnabled (the company's inbox_group_views switch), so a client knows whether Todos / Individuais / Grupos and the
// unread counters exist for this company without trying them.
type conversationPage struct {
	*pagination.PageResult
	ViewsEnabled bool `json:"views_enabled"`
}

// ControlItem is the typed holder of a conversation. Version only grows; a client that read version N and acts later learns about a change by the
// version it gets back.
type ControlItem struct {
	Kind    string  `json:"kind"`
	Origin  string  `json:"origin,omitempty"`
	Version int64   `json:"version"`
	Since   *string `json:"since,omitempty"`
}

type MessageItem struct {
	ID                  uuid.UUID  `json:"id"`
	ConversationID      uuid.UUID  `json:"conversation_id"`
	ChannelConnectionID *uuid.UUID `json:"channel_connection_id,omitempty"`
	Direction           string     `json:"direction"`
	MessageType         string     `json:"message_type"`
	Body                string     `json:"body,omitempty"`
	MimeType            string     `json:"mime_type,omitempty"`
	SizeBytes           int64      `json:"size_bytes,omitempty"`
	Status              string     `json:"status"`
	CreatedAt           string     `json:"created_at"`
	// MediaStatus is the state of the attachment pipeline (pending|quarantined|clean|infected|rejected|
	// source_gone|failed); empty for messages without media.
	MediaStatus string `json:"media_status,omitempty"`
	// MediaText is text derived from the attachment (today: the audio transcript), pending|done|empty|failed in
	// MediaTextStatus. It is untrusted data: clients show it as plain text only. MediaTextSuspicious marks text
	// that appears to be addressed to an AI.
	MediaText           string `json:"media_text,omitempty"`
	MediaTextStatus     string `json:"media_text_status,omitempty"`
	MediaTextSuspicious bool   `json:"media_text_suspicious,omitempty"`
	// FailureReason says why a message failed or is uncertain (a short class such as "rejected", or the provider's own
	// code and title for a failure reported after it accepted the message). Never message content.
	FailureReason string `json:"failure_reason,omitempty"`
	// SenderKind says who sent an OUTBOUND message, so the timeline can tell a person from automation: "agent" (a person
	// using OMNIRA), "external_app" (an application through the external API), "automation" (flow, menu, notice, the
	// bot) or "device" (sent from the phone itself, outside OMNIRA). Empty for inbound. A kind only, never an identity.
	SenderKind string `json:"sender_kind,omitempty"`
	// GROUPCONV.2, messages of a group conversation only (absent otherwise): who wrote it in the group (a group has a different author per
	// message). AuthorParticipantID is the channel participant (migration 000064); AuthorName is the contact's name when the participant is
	// bound to one, else the name the author declared on WhatsApp; AuthorPhone is the bound contact's phone, else the number in the author's
	// WhatsApp address when it carries one (an opaque @lid does not: empty); for a Hub agent acting for the company the phone is masked
	// (channeladapters.MaskPhone) and the name is the participant's own unless the agent may read the bound contact. ReplyToMessageID is the quoted message, when it is in the same
	// conversation.
	AuthorParticipantID *uuid.UUID `json:"author_participant_id,omitempty"`
	AuthorName          string     `json:"author_name,omitempty"`
	AuthorPhone         string     `json:"author_phone,omitempty"`
	ReplyToMessageID    *uuid.UUID `json:"reply_to_message_id,omitempty"`
	// SentAsName (E1.3) is the attendance name a person's message left with (the copy stored at the send), so the timeline names the
	// author while Body stays the text that was typed, without the header the channel received. Absent when it left without a header.
	SentAsName string `json:"sent_as_name,omitempty"`
}

// ListConversations pages the tenant's conversations by LAST ACTIVITY (last message, else
// creation), newest first, with no cap on how far a client can page (cursor on
// (last_activity, id)). Optional filters: q (contact name or phone), assigned=me, waiting=true
// (the last message is from the customer), assigned=none|<user uuid>, conversation_kind=private (view filters only).
func (h *InboxAPIHandler) ListConversations(w http.ResponseWriter, r *http.Request) {
	tc, err := tenancydomain.FromContext(r.Context())
	if err != nil || tc.TenantID == uuid.Nil {
		http.Error(w, "tenant context not found", http.StatusInternalServerError)
		return
	}
	opts, cursor, err := pageOptionsFor(r, "last_activity:desc")
	if err != nil {
		http.Error(w, "invalid pagination", http.StatusBadRequest)
		return
	}
	args := []any{tc.TenantID}
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	where := "c.tenant_id=$1"
	if q := strings.TrimSpace(r.URL.Query().Get("q")); q != "" {
		if len(q) > 100 {
			http.Error(w, "invalid search", http.StatusBadRequest)
			return
		}
		like := arg("%" + escapeLike(q) + "%")
		clause := displayNameSQL + " ILIKE " + like + " OR co.whatsapp_name ILIKE " + like
		if digits, ok := phoneDigits(q); ok {
			clause += " OR co.phone_e164 LIKE " + arg("%"+digits+"%")
		}
		where += " AND (" + clause + ")"
	}
	switch r.URL.Query().Get("assigned") {
	case "":
	case "me":
		if tc.ActorID == uuid.Nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		where += " AND c.assigned_to_user_id=" + arg(tc.ActorID)
	case "none":
		// Workspace "Todas as operações": a VIEW filter like the others (who holds it), never an authorization boundary. A conversation an
		// external application controls (ADR-0048) is not "without an owner", so it is not listed here.
		where += " AND c.assigned_to_user_id IS NULL AND c.control_kind IS NULL"
	default:
		uid, perr := uuid.Parse(r.URL.Query().Get("assigned"))
		if perr != nil {
			http.Error(w, "invalid assigned filter", http.StatusBadRequest)
			return
		}
		where += " AND c.assigned_to_user_id=" + arg(uid)
	}
	// ADR-0043 (S3-lite): a VIEW filter by group (sector), not an authorization boundary - a person who may read the tenant's
	// conversations still can, with or without it. "mine" = the groups the caller is an active member of, plus what is assigned to
	// the caller; "none" = conversations without a group; a uuid = that group.
	switch qf := r.URL.Query().Get("queue"); qf {
	case "":
	case "mine":
		if tc.ActorID == uuid.Nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		actor := arg(tc.ActorID)
		where += " AND (c.assigned_to_user_id=" + actor + " OR c.queue_id IN (SELECT qm.queue_id FROM queue_members qm WHERE qm.tenant_id=c.tenant_id AND qm.user_id=" + actor + " AND qm.active))"
	case "none":
		where += " AND c.queue_id IS NULL"
	default:
		qid, perr := uuid.Parse(qf)
		if perr != nil {
			http.Error(w, "invalid queue filter", http.StatusBadRequest)
			return
		}
		where += " AND c.queue_id=" + arg(qid)
	}
	// Spam is kept (nothing is silently dropped) but out of the default view; ask for it explicitly.
	switch kind := r.URL.Query().Get("kind"); kind {
	case "":
		where += " AND (co.kind IS NULL OR co.kind <> 'spam')"
	case "unclassified", "customer", "internal", "other", "spam":
		where += " AND co.kind=" + arg(kind)
	default:
		http.Error(w, "invalid kind filter", http.StatusBadRequest)
		return
	}
	// ADR-0018 (Interno): without conversation.read_internal the conversations of contacts declared internal are not in any list.
	if canInternal, perr := tenancyadapters.CanReadInternalConversations(r.Context(), platformdb.QuerierFromContext(r.Context(), h.pool), tc); perr != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	} else if !canInternal {
		// tenant_internal_contact_ids (000229) answers even when the caller cannot read contacts (a Hub delegate without contact keys sees no co row)
		where += " AND (co.kind IS NULL OR co.kind <> 'internal') AND NOT EXISTS (SELECT 1 FROM unnest(tenant_internal_contact_ids($1::uuid)) ic WHERE ic = c.contact_id)"
	}
	// ADR-0043 S3: with the company's sector scope on, an agent's list holds only their queues, their own conversations and the unqueued ones (same SQL decision as the routes).
	if restricted, perr := tenancyadapters.SectorScopeRestricts(r.Context(), platformdb.QuerierFromContext(r.Context(), h.pool), tc); perr != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	} else if restricted {
		where += " AND conversation_in_sector_scope(c.tenant_id, " + arg(tc.ActorID) + ", c.id)"
	}
	// Conversations with staff (internal) are kept but, like spam, out of the default view: they are not attendance.
	// Ask for them (or any other kind) explicitly with conversation_kind.
	// GROUPCONV.1: a group conversation is attendance too, so with the flag on it is in the default view; with the flag off it is in no view.
	if !h.groupConversations {
		where += " AND c.wa_group_id IS NULL"
	}
	const activity = "COALESCE(lm.created_at,c.created_at)"
	// F2 views (list_views.go): only with the company's switch ON; otherwise `view` is ignored and nothing below changes.
	view, ok := parseView(w, r.URL.Query().Get("view"))
	if !ok {
		return
	}
	flags, ferr := h.groupFlags(r.Context(), tc.TenantID)
	if ferr != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	// asked BEFORE the page query: its rows keep the request's connection busy until they are read
	caps := h.capabilityDeriver(r.Context(), tc, flags)
	// the caller's unread probe (list_views.go): bind placeholders exist only while the switch is ON
	unreadJoin := unreadJoinSQL(false, "", "")
	if flags.Views {
		unreadJoin = unreadJoinSQL(true, arg(tc.ActorID), arg(h.unreadBaseline(flags)))
	}
	// F8: communities in the groups view (list_communities.go). Asked BEFORE the page query like the capabilities; params are IGNORED unless every switch is on.
	comm := communityParams{join: noCommunityColumns}
	if view == "group" && flags.Views {
		var okc bool
		if comm, okc = h.communityParams(w, r, tc, flags, arg); !okc {
			return
		}
		where += comm.where
	}
	obligationJoin := "LEFT JOIN LATERAL (SELECT NULL::bigint AS n) ob ON true"
	if flags.Obligations {
		// the open obligations of a GROUP row, capped (the probe stops at 100 rows); individual rows cost nothing and read 0
		obligationJoin = `LEFT JOIN LATERAL (SELECT count(*) AS n FROM (SELECT 1 FROM group_reply_obligations ob_ WHERE c.conversation_kind='group' AND ob_.tenant_id=c.tenant_id
			AND ob_.conversation_id=c.id AND ob_.status='open' LIMIT 100) x) ob ON true`
	}
	if view != "" {
		if flags.Views {
			switch view {
			case "private":
				where += " AND c.conversation_kind IS DISTINCT FROM 'group'"
			case "group":
				where += " AND c.conversation_kind = 'group'"
			case "all":
				where += " AND (c.conversation_kind IS DISTINCT FROM 'group' OR " + activity + " >= " + arg(groupViewCutoff(h.clock(), h.groupWindow)) + " OR " + groupPendingExceptionSQL(flags.Obligations, flags.Subjects) + ")"
			}
		}
	}
	switch ck := r.URL.Query().Get("conversation_kind"); ck {
	case "":
		where += " AND c.conversation_kind <> 'internal'"
	case "internal":
		// the Internas view: conversations with verified staff AND with contacts an operator declared internal (team on a
		// personal number, partners, suppliers). The second kind stays external_other, so the default list keeps showing it.
		where += " AND (c.conversation_kind='internal' OR co.kind='internal')"
	case "customer_service", "external_other", "unclassified":
		where += " AND c.conversation_kind=" + arg(ck)
	case "group":
		if !h.groupConversations {
			http.Error(w, "invalid conversation_kind filter", http.StatusBadRequest)
			return
		}
		where += " AND c.conversation_kind='group'"
	case "private":
		// every attendance that is not a WhatsApp group's (the default view without the groups)
		where += " AND c.conversation_kind NOT IN ('internal','group')"
	default:
		http.Error(w, "invalid conversation_kind filter", http.StatusBadRequest)
		return
	}
	// ADR-0020: finalized attendances are out of the default view (the work queue), like spam and staff conversations; ask for
	// them with status=closed, or for everything with status=all.
	switch st := r.URL.Query().Get("status"); st {
	case "", "open":
		where += " AND " + flags.openStatusSQL()
	case "closed":
		where += " AND c.status='closed'"
	case "all":
	default:
		http.Error(w, "invalid status filter", http.StatusBadRequest)
		return
	}
	if ch := r.URL.Query().Get("channel_connection_id"); ch != "" {
		chID, perr := uuid.Parse(ch)
		if perr != nil {
			http.Error(w, "invalid channel_connection_id filter", http.StatusBadRequest)
			return
		}
		where += " AND c.channel_connection_id=" + arg(chID)
	}
	if r.URL.Query().Get("waiting") == "true" {
		where += " AND lm.direction='inbound'"
	}
	if cursor != nil {
		where += " AND (" + activity + ",c.id) < (" + arg(cursor.Timestamp) + "," + arg(cursor.ID) + ")"
	}
	limit := arg(opts.Limit + 1)
	// JIT off for THIS request's transaction (as the Hub's noJIT): the policies make the plan look costly, so PostgreSQL spent 2.7–3.0 s
	// JIT-compiling ~870 functions per page at 10k open conversations; with JIT off the same handler answers in ~0.76 s (docs/perf/RLS-BENCHMARK.md).
	// Transaction-local, best effort.
	_, _ = platformdb.QuerierFromContext(r.Context(), h.pool).Exec(r.Context(), `SELECT set_config('jit', 'off', true)`)
	// P03: a send that failed never reached the customer, so it does not reposition the conversation. Behind inbox_group_views like the rest of the new ordering rules:
	// with the switch OFF the list (individual attendances included) is exactly what it was.
	lastValidSQL := ""
	if flags.Views {
		lastValidSQL = "AND NOT (m.direction='outbound' AND m.status='failed')"
	}
	rows, err := platformdb.QuerierFromContext(r.Context(), h.pool).Query(r.Context(), `
		SELECT c.id,c.contact_id,c.channel_connection_id,c.status,c.title,c.assigned_to_user_id,c.queue_id,
		       `+displayNameSQL+`,coalesce(co.phone_e164,''),t.status,t.priority,c.crm_contact_id,c.created_at,c.updated_at,
		       `+activity+`,lm.created_at,coalesce(lm.direction,''),coalesce(lm.message_type,''),left(coalesce(lm.body,''),160),w.since,coalesce(co.kind,''),
		       c.conversation_kind,c.has_unclassified_participants,c.internal_user_id,coalesce(co.whatsapp_name,''),coalesce(co.internal_role,''),
		       c.control_kind,c.control_origin,c.control_version,c.control_since,c.wa_group_id,`+groupColumnsSQL+`,
		       coalesce(lq.name,''),coalesce(NULLIF(btrim(lu.display_name),''),lu.email,tenant_peer_name(c.tenant_id,c.assigned_to_user_id),''),
		       u.n,ob.n,cm.j
		FROM conversations c `+conversationJoinsSQL+`
		`+unreadJoin+`
		`+obligationJoin+`
		`+comm.join+`
		LEFT JOIN queues lq ON lq.id=c.queue_id AND lq.tenant_id=c.tenant_id
		LEFT JOIN users lu ON lu.id=c.assigned_to_user_id
		LEFT JOIN LATERAL (SELECT tk.status,tk.priority FROM tickets tk
			WHERE tk.conversation_id=c.id AND tk.tenant_id=c.tenant_id AND tk.status IN ('open','in_progress','waiting')
			ORDER BY tk.topic_scoped ASC, tk.created_at DESC LIMIT 1) t ON true
		LEFT JOIN LATERAL (SELECT m.direction,m.message_type,m.body,m.created_at FROM messages m
			WHERE m.tenant_id=c.tenant_id AND m.conversation_id=c.id AND NOT m.private
			  `+lastValidSQL+`
			ORDER BY m.created_at DESC,m.id DESC LIMIT 1) lm ON true
		LEFT JOIN LATERAL (SELECT min(m.created_at) AS since FROM messages m
			WHERE lm.direction='inbound' AND m.tenant_id=c.tenant_id AND m.conversation_id=c.id AND m.direction='inbound'
			  AND m.created_at > COALESCE((SELECT max(o.created_at) FROM messages o
			        WHERE o.tenant_id=c.tenant_id AND o.conversation_id=c.id AND o.direction='outbound' AND o.status<>'failed' AND NOT o.private),'-infinity'::timestamptz)) w ON true
		WHERE `+where+` ORDER BY `+activity+` DESC,c.id DESC LIMIT `+limit, args...)
	if err != nil {
		http.Error(w, "failed to list conversations", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	items := make([]interface{}, 0, opts.Limit)
	var last ConversationItem
	var lastActivity time.Time
	// Check the limit BEFORE rows.Next(): calling Next first consumed the lookahead row (LIMIT n+1),
	// so the hasMore probe below always saw nothing and has_more was never true.
	for len(items) < opts.Limit && rows.Next() {
		last, lastActivity, err = scanConversationListItem(rows)
		if err != nil {
			http.Error(w, "failed to read conversations", http.StatusInternalServerError)
			return
		}
		last.Capabilities = caps(last)
		items = append(items, last)
	}
	hasMore := rows.Next()
	result := pagination.NewPageResult(items, opts.Limit, "", hasMore)
	if hasMore {
		result.NextCursor = (&pagination.Cursor{ID: last.ID.String(), Timestamp: lastActivity}).Encode()
	}
	pagination.WritePaginationHeaders(w, result)
	writeJSON(w, conversationPage{PageResult: result, ViewsEnabled: flags.Views})
}

// escapeLike makes user text literal inside a LIKE/ILIKE pattern.
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// phoneDigits returns the digits of q when q LOOKS like a phone number (digits plus the usual
// formatting: space, +, -, ., parentheses) and has at least 3 of them. Text such as "100%" is a
// name search and must not also match phone numbers by its digits.
func phoneDigits(q string) (string, bool) {
	var b strings.Builder
	for _, r := range q {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == ' ' || r == '+' || r == '-' || r == '.' || r == '(' || r == ')':
		default:
			return "", false
		}
	}
	return b.String(), b.Len() >= 3
}

// GetConversation returns one conversation of the TenantContext tenant. A
// conversation of another tenant and an unknown id are indistinguishable (404).
func (h *InboxAPIHandler) GetConversation(w http.ResponseWriter, r *http.Request) {
	tenantID, err := requestTenant(r)
	if err != nil {
		http.Error(w, "tenant context not found", http.StatusInternalServerError)
		return
	}
	conversationID, err := uuid.Parse(r.PathValue("conversation_id"))
	if err != nil {
		http.Error(w, "invalid conversation_id", http.StatusBadRequest)
		return
	}
	item, err := scanConversationItem(platformdb.QuerierFromContext(r.Context(), h.pool).QueryRow(r.Context(), `
		SELECT c.id,c.contact_id,c.channel_connection_id,c.status,c.title,c.assigned_to_user_id,c.queue_id,
		       `+displayNameSQL+`,coalesce(co.phone_e164,''),t.status,t.priority,c.crm_contact_id,c.created_at,c.updated_at,coalesce(co.kind,''),
		       c.conversation_kind,c.has_unclassified_participants,c.internal_user_id,coalesce(co.whatsapp_name,''),coalesce(co.internal_role,''),
		       c.control_kind,c.control_origin,c.control_version,c.control_since,c.wa_group_id,`+groupColumnsSQL+`
		FROM conversations c `+conversationJoinsSQL+`
		LEFT JOIN tickets t ON t.conversation_id=c.id AND t.tenant_id=c.tenant_id AND t.status IN ('open','in_progress','waiting')
		WHERE c.tenant_id=$1 AND c.id=$2 AND ($3::boolean OR c.wa_group_id IS NULL)
		ORDER BY t.topic_scoped ASC NULLS LAST, t.created_at DESC NULLS LAST LIMIT 1`, tenantID, conversationID, h.groupConversations))
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "conversation not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "failed to read conversation", http.StatusInternalServerError)
		return
	}
	var messageCount int
	if err := platformdb.QuerierFromContext(r.Context(), h.pool).QueryRow(r.Context(),
		`SELECT count(*) FROM messages WHERE tenant_id=$1 AND conversation_id=$2 AND NOT private`, tenantID, conversationID).Scan(&messageCount); err != nil {
		http.Error(w, "failed to read conversation", http.StatusInternalServerError)
		return
	}
	item.MessageCount = &messageCount
	if flags, ferr := h.groupFlags(r.Context(), tenantID); ferr == nil {
		if tc, terr := tenancydomain.FromContext(r.Context()); terr == nil {
			item.Capabilities = h.capabilityDeriver(r.Context(), tc, flags)(item)
		}
	}
	if item.AssignedToUserID != nil {
		// A name is a convenience: if it cannot be read the UI falls back to a generic label.
		var name string
		if err := platformdb.QuerierFromContext(r.Context(), h.pool).QueryRow(r.Context(),
			`SELECT COALESCE((SELECT COALESCE(NULLIF(btrim(display_name),''), email) FROM users WHERE id=$2), tenant_peer_name($1,$2), '')`, tenantID, *item.AssignedToUserID).Scan(&name); err == nil {
			item.AssignedToName = name
		}
	}
	writeJSON(w, item)
}

// MentionCandidates: GET /tenants/{tenant_id}/inbox/conversations/{conversation_id}/mention-candidates — who the composer can mention with
// "@" in a WhatsApp group's conversation: the people who wrote in that group, by the name the team sees. Never a phone or a provider id. Empty
// for a conversation that is not a group's, or one the caller cannot read (row-level rules).
func (h *InboxAPIHandler) MentionCandidates(w http.ResponseWriter, r *http.Request) {
	tenantID, err := requestTenant(r)
	if err != nil {
		http.Error(w, "tenant context not found", http.StatusInternalServerError)
		return
	}
	conversationID, err := uuid.Parse(r.PathValue("conversation_id"))
	if err != nil {
		http.Error(w, "invalid conversation_id", http.StatusBadRequest)
		return
	}
	type candidate struct {
		ID   uuid.UUID `json:"id"`
		Name string    `json:"name"`
	}
	items := []candidate{}
	if h.groupConversations {
		targets, err := channeladapters.GroupMentionTargets(r.Context(), platformdb.QuerierFromContext(r.Context(), h.pool), tenantID, conversationID)
		if err != nil {
			http.Error(w, "failed to list mention candidates", http.StatusInternalServerError)
			return
		}
		for _, t := range targets {
			items = append(items, candidate{ID: t.ID, Name: t.Name})
		}
	}
	writeJSON(w, map[string]any{"items": items})
}

func (h *InboxAPIHandler) ListMessages(w http.ResponseWriter, r *http.Request) {
	tenantID, err := requestTenant(r)
	if err != nil {
		http.Error(w, "tenant context not found", http.StatusInternalServerError)
		return
	}
	conversationID, err := uuid.Parse(r.PathValue("conversation_id"))
	if err != nil {
		http.Error(w, "invalid conversation_id", http.StatusBadRequest)
		return
	}
	opts, cursor, err := pageOptions(r)
	if err != nil {
		http.Error(w, "invalid pagination", http.StatusBadRequest)
		return
	}
	args := []any{tenantID, conversationID, opts.Limit + 1}
	delegated := false
	if tc, err := tenancydomain.FromContext(r.Context()); err == nil && tc.Source == tenancydomain.AccessSourceHubServe {
		delegated = true
	}
	// ADR-0053: a private note is a CRM-only capability (external API), out of scope for the Workspace feed until it has a UI that labels it as
	// internal — so it stays invisible here rather than risk an operator reading it as something that was sent to the customer.
	where := "m.tenant_id=$1 AND m.conversation_id=$2 AND NOT m.private"
	if !h.groupConversations { // GROUPCONV.1/2: with the flag off a group conversation is not served here (RLS still hides it from who lacks group.read)
		where += " AND NOT m.in_group_conversation"
	}
	limitPos := 3
	if cursor != nil {
		where += " AND (m.created_at,m.id) < ($3,$4)"
		args = []any{tenantID, conversationID, cursor.Timestamp, cursor.ID, opts.Limit + 1}
		limitPos = 5
	}
	q := platformdb.QuerierFromContext(r.Context(), h.pool)
	// A mention arrives in a group message as "@<digits of the participant's id>": it is shown by the participant's name, as the Grupos tab does.
	// Names only of the group's own line, loaded when the conversation is a group's (the caller's row-level rules decide what is readable).
	var mentions map[string]string
	if h.groupConversations {
		var connectionID uuid.UUID
		err := q.QueryRow(r.Context(), `SELECT channel_connection_id FROM conversations WHERE tenant_id=$1 AND id=$2 AND wa_group_id IS NOT NULL AND channel_connection_id IS NOT NULL`,
			tenantID, conversationID).Scan(&connectionID)
		if err == nil {
			mentions, err = channeladapters.MentionNames(r.Context(), q, tenantID, connectionID)
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "failed to list messages", http.StatusInternalServerError)
			return
		}
	}
	rows, err := q.Query(r.Context(), `
		SELECT m.id,m.conversation_id,m.channel_connection_id,m.direction,m.message_type,m.body,m.media_ref,m.mime_type,m.size_bytes,m.status,m.created_at,
		       COALESCE(mm.status, CASE WHEN om.id IS NULL THEN '' WHEN om.file_purged_at IS NOT NULL THEN 'source_gone' ELSE 'clean' END),
		       CASE WHEN ma.status='done' THEN ma.body ELSE '' END, COALESCE(ma.status,''), COALESCE(ma.suspicious,false),
		       COALESCE(m.failure_reason,''),
		       CASE WHEN m.direction <> 'outbound' THEN ''
		            WHEN m.sent_by_user_id IS NOT NULL THEN 'agent'
		            WHEN m.sent_by_installation_id IS NOT NULL THEN 'external_app'
		            WHEN m.idempotency_key IS NOT NULL THEN 'automation'
		            ELSE 'device' END,
		       `+channeladapters.GroupAuthorColumns+`,
		       m.reply_to_message_id,
		       COALESCE(m.attendance_name, '')
		FROM messages m
		`+channeladapters.GroupAuthorJoins+`
		LEFT JOIN message_media mm ON mm.tenant_id=m.tenant_id AND mm.message_id=m.id
		LEFT JOIN message_outbound_media om ON om.tenant_id=m.tenant_id AND om.message_id=m.id
		LEFT JOIN message_media_analysis ma ON ma.tenant_id=m.tenant_id AND ma.message_id=m.id AND ma.kind='transcript'
		WHERE `+where+` ORDER BY m.created_at DESC,m.id DESC LIMIT $`+strconv.Itoa(limitPos), args...)
	if err != nil {
		http.Error(w, "failed to list messages", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	items := make([]interface{}, 0, opts.Limit)
	var last MessageItem
	// Check the limit BEFORE rows.Next(): calling Next first consumed the lookahead row (LIMIT n+1),
	// so the hasMore probe below always saw nothing and has_more was never true.
	for len(items) < opts.Limit && rows.Next() {
		last, err = scanMessageItem(rows)
		if err != nil {
			http.Error(w, "failed to read messages", http.StatusInternalServerError)
			return
		}
		if delegated && last.AuthorPhone != "" { // a Hub agent sees the author of a group message, not their number (ADR-0062)
			last.AuthorPhone = channeladapters.MaskPhone(last.AuthorPhone)
		}
		// both ways: a mention the team sent is stored as the provider writes it too
		last.Body = channeladapters.ResolveMentions(last.Body, mentions)
		items = append(items, last)
	}
	hasMore := rows.Next()
	result := pagination.NewPageResult(items, opts.Limit, "", hasMore)
	if hasMore {
		result.NextCursor = (&pagination.Cursor{ID: last.ID.String(), Timestamp: parseTime(last.CreatedAt)}).Encode()
	}
	pagination.WritePaginationHeaders(w, result)
	writeJSON(w, result)
}

type rowScanner interface{ Scan(...any) error }

func scanConversationItem(row rowScanner) (ConversationItem, error) {
	var item ConversationItem
	var status string
	var ticketStatus, ticketPriority *string
	var created, updated time.Time
	var ctrlKind, ctrlOrigin *string
	var ctrlVersion int64
	var ctrlSince *time.Time
	err := row.Scan(&item.ID, &item.ContactID, &item.ChannelConnectionID, &status, &item.Title, &item.AssignedToUserID, &item.QueueID, &item.ContactName, &item.ContactPhone, &ticketStatus, &ticketPriority, &item.CRMContactID, &created, &updated, &item.ContactKind,
		&item.ConversationKind, &item.HasUnclassifiedParticipants, &item.InternalUserID, &item.ContactWhatsAppName, &item.ContactInternalRole, &ctrlKind, &ctrlOrigin, &ctrlVersion, &ctrlSince, &item.WaGroupID,
		&item.GroupName, &item.GroupAccountID, &item.GroupAccountName)
	item.Status, item.TicketStatus, item.TicketPriority = status, ticketStatus, ticketPriority
	item.Control = controlItem(ctrlKind, ctrlOrigin, ctrlVersion, ctrlSince)
	item.CreatedAt, item.UpdatedAt = created.UTC().Format(time.RFC3339Nano), updated.UTC().Format(time.RFC3339Nano)
	return item, err
}

func scanConversationListItem(row rowScanner) (ConversationItem, time.Time, error) {
	var item ConversationItem
	var status string
	var ticketStatus, ticketPriority *string
	var created, updated, activity time.Time
	var lastAt, waitingSince *time.Time
	var ctrlKind, ctrlOrigin *string
	var ctrlVersion int64
	var ctrlSince *time.Time
	var unread, oblig *int64
	var comm []byte
	err := row.Scan(&item.ID, &item.ContactID, &item.ChannelConnectionID, &status, &item.Title, &item.AssignedToUserID, &item.QueueID, &item.ContactName, &item.ContactPhone, &ticketStatus, &ticketPriority, &item.CRMContactID, &created, &updated,
		&activity, &lastAt, &item.LastMessageDirection, &item.LastMessageType, &item.LastMessagePreview, &waitingSince, &item.ContactKind,
		&item.ConversationKind, &item.HasUnclassifiedParticipants, &item.InternalUserID, &item.ContactWhatsAppName, &item.ContactInternalRole, &ctrlKind, &ctrlOrigin, &ctrlVersion, &ctrlSince, &item.WaGroupID,
		&item.GroupName, &item.GroupAccountID, &item.GroupAccountName, &item.QueueName, &item.AssignedToName, &unread, &oblig, &comm)
	item.Status, item.TicketStatus, item.TicketPriority = status, ticketStatus, ticketPriority
	if oblig != nil { // NULL while group_reply_obligations is OFF
		n := int(*oblig)
		if n > unreadCap {
			n = unreadCap
		}
		item.OpenReplyObligations = &n
	}
	if len(comm) > 0 {
		_ = json.Unmarshal(comm, &item.Communities)
	}
	item.Control = controlItem(ctrlKind, ctrlOrigin, ctrlVersion, ctrlSince)
	item.CreatedAt, item.UpdatedAt = created.UTC().Format(time.RFC3339Nano), updated.UTC().Format(time.RFC3339Nano)
	if unread != nil { // NULL while inbox_group_views is OFF
		n := int(*unread)
		if n > unreadCap {
			n, item.UnreadCapped = unreadCap, true
		}
		item.UnreadCount = &n
	}
	if lastAt != nil {
		v := lastAt.UTC().Format(time.RFC3339Nano)
		item.LastMessageAt = &v
	}
	if waitingSince != nil {
		v := waitingSince.UTC().Format(time.RFC3339Nano)
		item.WaitingSince = &v
	}
	return item, activity, err
}

func scanMessageItem(row rowScanner) (MessageItem, error) {
	var item MessageItem
	var direction, status string
	var created time.Time
	var mediaRef interface{} // discard media_ref from DB row; never expose to public DTO
	err := row.Scan(&item.ID, &item.ConversationID, &item.ChannelConnectionID, &direction, &item.MessageType, &item.Body, &mediaRef, &item.MimeType, &item.SizeBytes, &status, &created, &item.MediaStatus, &item.MediaText, &item.MediaTextStatus, &item.MediaTextSuspicious, &item.FailureReason, &item.SenderKind,
		&item.AuthorParticipantID, &item.AuthorName, &item.AuthorPhone, &item.ReplyToMessageID, &item.SentAsName)
	item.Direction, item.Status, item.CreatedAt = direction, status, created.UTC().Format(time.RFC3339Nano)
	return item, err
}

func requestTenant(r *http.Request) (uuid.UUID, error) {
	tc, err := tenancydomain.FromContext(r.Context())
	if err != nil || tc.TenantID == uuid.Nil {
		return uuid.Nil, errors.New("tenant context required")
	}
	return tc.TenantID, nil
}

func pageOptions(r *http.Request) (*pagination.PageOptions, *pagination.Cursor, error) {
	return pageOptionsFor(r, "created_at:desc")
}

// pageOptionsFor accepts only the endpoint's own sort (or none): the cursor's timestamp
// means a different column per endpoint, so a foreign sort must be rejected, not guessed.
func pageOptionsFor(r *http.Request, sort string) (*pagination.PageOptions, *pagination.Cursor, error) {
	opts := pagination.ParsePageOptionsFromQuery(r)
	if opts.Sort != "" && opts.Sort != sort {
		return nil, nil, errors.New("unsupported sort")
	}
	cursor, err := pagination.DecodeCursor(opts.Cursor)
	return opts, cursor, err
}

func parseTime(value string) time.Time {
	parsed, _ := time.Parse(time.RFC3339Nano, value)
	return parsed
}
func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

// GetMedia returns media bytes for a message with security constraints:
// - Message must be readable by tenant (RLS)
// - Origin must match configured trusted WAHA URL exactly
// - Content-Type is sniffed, not trusted
// - Active content (HTML, SVG, etc.) returns 415, bytes not returned
// - Safe inline: raster images only (jpeg, png, webp, gif)
// - Everything else: attachment with safe filename
func (h *InboxAPIHandler) GetMedia(w http.ResponseWriter, r *http.Request) {
	if h.mediaReader != nil {
		h.serveStoredMedia(w, r)
		return
	}
	if h.media == nil {
		http.Error(w, "media retrieval not configured", http.StatusInternalServerError)
		return
	}

	tenantID, err := requestTenant(r)
	if err != nil {
		http.Error(w, "tenant context not found", http.StatusInternalServerError)
		return
	}

	messageID, err := uuid.Parse(r.PathValue("message_id"))
	if err != nil {
		http.Error(w, "invalid message_id", http.StatusBadRequest)
		return
	}

	body, mimeType, err := h.media.Retrieve(r.Context(), tenantID, messageID)
	if err != nil {
		// Log the error for observability, but return generic response to client.
		if strings.Contains(err.Error(), "not found") {
			http.Error(w, "media not found", http.StatusNotFound)
		} else if strings.Contains(err.Error(), "not allowed") || strings.Contains(err.Error(), "type not allowed") {
			http.Error(w, "media type not allowed", http.StatusUnsupportedMediaType)
		} else if strings.Contains(err.Error(), "too large") {
			http.Error(w, "media too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "failed to retrieve media", http.StatusInternalServerError)
		}
		return
	}

	// Set security headers.
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")

	// Determine if inline or attachment.
	isInline := isInlineImage(mimeType)
	if isInline {
		w.Header().Set("Content-Type", mimeType)
		w.Header().Set("Content-Disposition", "inline")
	} else {
		w.Header().Set("Content-Type", "application/octet-stream")
		filename := sanitizeFilename("media_" + messageID.String() + extensionForMime(mimeType))
		w.Header().Set("Content-Disposition", "attachment; filename=\""+filename+"\"")
	}

	w.Header().Set("Content-Length", strconv.FormatInt(int64(len(body)), 10))
	_, _ = w.Write(body)
}

func isInlineImage(mimeType string) bool {
	normalized := strings.ToLower(strings.Split(mimeType, ";")[0])
	switch normalized {
	case "image/jpeg", "image/png", "image/webp", "image/gif":
		return true
	}
	return false
}

func extensionForMime(mimeType string) string {
	normalized := strings.ToLower(strings.Split(mimeType, ";")[0])
	switch normalized {
	case "image/jpeg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "audio/ogg":
		return ".ogg"
	case "audio/mpeg":
		return ".mp3"
	case "audio/mp4":
		return ".m4a"
	case "audio/wav":
		return ".wav"
	case "video/mp4":
		return ".mp4"
	case "video/webm":
		return ".webm"
	case "application/pdf":
		return ".pdf"
	case "text/plain":
		return ".txt"
	default:
		return ".bin"
	}
}

func sanitizeFilename(name string) string {
	// Remove path separators and null bytes.
	name = strings.ReplaceAll(name, "/", "_")
	name = strings.ReplaceAll(name, "\\", "_")
	name = strings.ReplaceAll(name, "\x00", "")
	// Remove control characters.
	return strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return '_'
		}
		return r
	}, name)
}

// serveStoredMedia answers with a file the antivirus cleared, and with an explicit status otherwise, so the UI
// can say what is going on instead of showing a broken image. Nothing but the clean area is ever opened.
func (h *InboxAPIHandler) serveStoredMedia(w http.ResponseWriter, r *http.Request) {
	tenantID, err := requestTenant(r)
	if err != nil {
		http.Error(w, "tenant context not found", http.StatusInternalServerError)
		return
	}
	messageID, err := uuid.Parse(r.PathValue("message_id"))
	if err != nil {
		http.Error(w, "invalid message_id", http.StatusBadRequest)
		return
	}
	media, err := h.mediaReader.Open(r.Context(), tenantID, messageID)
	if errors.Is(err, mediaports.ErrMediaNotFound) {
		http.Error(w, "media not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "failed to retrieve media", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Media-Status", media.Status)
	if media.File == nil {
		switch media.Status {
		case "pending", "quarantined":
			http.Error(w, "media is being checked", http.StatusConflict)
		case "infected", "rejected", "failed":
			http.Error(w, "media blocked for security reasons", http.StatusForbidden)
		default: // source_gone, purged
			http.Error(w, "media no longer available", http.StatusGone)
		}
		return
	}
	defer media.File.Close()

	// Even cleared files are treated as hostile in the browser: no scripts, no framing, no sniffing.
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	if isInlineSafeMime(media.Mime) {
		w.Header().Set("Content-Type", media.Mime)
		w.Header().Set("Content-Disposition", "inline")
		// A cleared file is immutable, so images and audio may sit in the operator's own browser cache for a
		// day (no re-download on every reopen) and are revalidated by ETag after that. `private` keeps shared
		// caches out. Video and documents stay no-store.
		if isCacheableMime(media.Mime) && media.SHA256 != "" {
			w.Header().Set("Cache-Control", "private, max-age=86400")
			w.Header().Set("ETag", `"`+media.SHA256+`"`)
		}
	} else {
		w.Header().Set("Content-Type", "application/octet-stream")
		name := sanitizeFilename("media_" + messageID.String() + extensionForMime(media.Mime))
		w.Header().Set("Content-Disposition", "attachment; filename=\""+name+"\"")
	}
	// the file is open and authorized: the rest is a stream to the client, which must not keep a database connection idle in transaction for as long as
	// the client takes to read it (commit gate LAB, docs/ops/TXGATE-HOMOLOGACAO.md)
	if err := platformdb.ReleaseSession(r.Context(), w); err != nil {
		http.Error(w, "failed to retrieve media", http.StatusInternalServerError)
		return
	}
	// ServeContent adds Range support, which the audio player needs to seek.
	http.ServeContent(w, r, "", time.Time{}, io.ReadSeeker(media.File))
}

// isCacheableMime: images and audio only.
func isCacheableMime(mime string) bool {
	m := strings.ToLower(strings.Split(mime, ";")[0])
	return strings.HasPrefix(m, "image/") || strings.HasPrefix(m, "audio/")
}

// isInlineSafeMime lists what the browser may render itself: raster images and audio/video that passed the
// allow-list. Documents (PDF, text) are always downloads.
func isInlineSafeMime(mime string) bool {
	switch strings.ToLower(strings.Split(mime, ";")[0]) {
	case "image/jpeg", "image/png", "image/webp", "image/gif",
		"audio/ogg", "audio/mpeg", "audio/mp4", "audio/wav", "audio/flac", "audio/amr",
		"video/mp4", "video/webm", "video/quicktime":
		return true
	}
	return false
}

func controlItem(kind, origin *string, version int64, since *time.Time) *ControlItem {
	if kind == nil {
		return nil
	}
	c := &ControlItem{Kind: *kind, Version: version}
	if origin != nil {
		c.Origin = *origin
	}
	if since != nil {
		v := since.UTC().Format(time.RFC3339Nano)
		c.Since = &v
	}
	return c
}
