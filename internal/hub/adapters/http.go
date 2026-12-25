package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/omnira/omnira/internal/conversationcontrol"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	"github.com/omnira/omnira/internal/hub/application"
	"github.com/omnira/omnira/internal/hub/domain"
	"github.com/omnira/omnira/internal/hub/ports"
	"github.com/omnira/omnira/internal/hub/provisioning"
	"github.com/omnira/omnira/internal/hub/replying"
	messagesadapters "github.com/omnira/omnira/internal/messages/adapters"
	messagesapp "github.com/omnira/omnira/internal/messages/application"
	"github.com/omnira/omnira/internal/platform/authn"
	"github.com/omnira/omnira/internal/platform/claimhook"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/platform/pagination"
	"github.com/omnira/omnira/internal/platform/ratelimit"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// HTTPHandler is the Hub API:
//
//	GET  /api/v1/hubs/{hub_id}/inbox                       the caller's authorized view of the hub's inbox
//	GET  /api/v1/hubs/{hub_id}/inbox/{item_id}             open one item: its conversation header and messages
//	POST /api/v1/hubs/{hub_id}/inbox/{item_id}/claim       take the conversation (reply-capable grant required)
//	POST /api/v1/hubs/{hub_id}/inbox/{item_id}/messages    answer it (reply-capable grant, claimed, Idempotency-Key)
//
// The reads are RLS-only; the writes authorize in the caller's session and execute through internal/hub/replying.
// All routes MUST be mounted behind the authn middleware and tenancyadapters.UserSessionMiddleware, which opens
// the caller's own RLS session (user id set, never system admin). Without that session every query below
// sees zero rows: the slice fails closed.
//
// Tenant authority never comes from the request: the inbox is whatever RLS shows this user, and an item is
// opened by ITS id; its tenant and queue are read from the persisted row and then authorized.
type HTTPHandler struct {
	pool  *pgxpool.Pool
	repo  *PostgresHubRepository
	authz *application.HubAuthorizationService
	reply *replying.Service
	// adminEnabled mirrors OMNIRA_HUB_ADMIN_API_ENABLED so the hub list only advertises the screen when its API is mounted.
	adminEnabled bool
	// accessEnabled mirrors OMNIRA_HUB_ACCESS_API_ENABLED for the same reason (the Access panel).
	accessEnabled bool
	// groupOrganizerEnabled mirrors OMNIRA_GROUP_ORGANIZER_ENABLED for the same reason (ADR-0059's Organizador de grupos).
	groupOrganizerEnabled bool
	// groupWindow and now: the window of the "Todos" view for groups and its clock (group-operations F2); zero / nil = 24h and time.Now.
	groupWindow time.Duration
	now         func() time.Time
	// events is the change signal of the aggregated tab (events.go); nil until WithEvents.
	events *eventsConfig
	// onClaim lets an optional module learn that the agent assumed the conversation (ADR-0049); nil: nobody.
	onClaim *claimhook.Hook
	// legacyInboxOff is the inverse of OMNIRA_HUB_LEGACY_INBOX_ENABLED (zero value = on, the behaviour before the switch); see legacy_inbox.go.
	legacyInboxOff bool
}

// WithClaimHook installs the hook that runs after an agent claimed a conversation through the Hub's own claim route (the same one the instance's assign route runs).
func (h *HTTPHandler) WithClaimHook(hook *claimhook.Hook) *HTTPHandler { h.onClaim = hook; return h }

// WithAdminAPI marks the company-management API as mounted (see ListMyHubs).
func (h *HTTPHandler) WithAdminAPI(enabled bool) *HTTPHandler { h.adminEnabled = enabled; return h }

// WithAccessAPI marks the Access panel API as mounted (see ListMyHubs).
func (h *HTTPHandler) WithAccessAPI(enabled bool) *HTTPHandler { h.accessEnabled = enabled; return h }

// WithGroupOrganizerAPI marks the group organizer API (ADR-0059) as mounted (see ListMyHubs).
func (h *HTTPHandler) WithGroupOrganizerAPI(enabled bool) *HTTPHandler {
	h.groupOrganizerEnabled = enabled
	return h
}

func NewHTTPHandler(pool *pgxpool.Pool) *HTTPHandler {
	repo := NewPostgresHubRepository(pool)
	authz := application.NewHubAuthorizationService(repo)
	return &HTTPHandler{pool: pool, repo: repo, authz: authz,
		reply: replying.New(pool, authz, repo, messagesadapters.NewPostgresOutboundStore(pool))}
}

type inboxItemDTO struct {
	ID             uuid.UUID  `json:"id"`
	TenantID       uuid.UUID  `json:"tenant_id"`
	TenantName     string     `json:"tenant_name"`
	ConversationID uuid.UUID  `json:"conversation_id"`
	QueueID        *uuid.UUID `json:"queue_id,omitempty"`
	CustomerName   string     `json:"customer_name"`
	Channel        string     `json:"channel"`
	Status         string     `json:"status"`
	Priority       string     `json:"priority"`
	SLADueAt       *time.Time `json:"sla_due_at,omitempty"`
	LastActivityAt *time.Time `json:"last_activity_at,omitempty"`
	UnreadCount    int        `json:"unread_count"`
	// Assignment is relative to the caller (none | me | other): the server never names another operator.
	Assignment string `json:"assignment"`
	// F8/B2, additive. For a company whose inbox_group_views switch is ON, unread_count is the CALLER's own (their read cursor, capped at 20 in the Hub, unread_capped says it was cut); for the
	// others it is the projection's, as before. Capabilities say what the server allows on this conversation for this agent (same rules as the company's inbox);
	// open_reply_obligations (the team's count, capped at 99) exists only while the company's group_reply_obligations switch is ON.
	UnreadCapped         bool                              `json:"unread_capped,omitempty"`
	Capabilities         *conversationcontrol.Capabilities `json:"capabilities,omitempty"`
	OpenReplyObligations *int                              `json:"open_reply_obligations,omitempty"`
}

func toDTO(i *domain.HubInboxItem, actor uuid.UUID) inboxItemDTO {
	assignment := "none"
	if i.AssignedUserID != nil {
		assignment = "other"
		if *i.AssignedUserID == actor {
			assignment = "me"
		}
	}
	return inboxItemDTO{ID: i.ID, TenantID: i.TenantID, ConversationID: i.ConversationID, QueueID: i.QueueID, CustomerName: i.CustomerName,
		Channel: i.Channel, Status: i.Status, Priority: i.Priority, SLADueAt: i.SLADueAt, LastActivityAt: i.LastActivityAt, UnreadCount: i.UnreadCount,
		Assignment: assignment}
}

// httpError is http.Error that also marks the response non-cacheable. (net/http's own Error strips Cache-Control
// on newer Go versions, so setting the header before calling it would not survive.)
func httpError(w http.ResponseWriter, msg string, code int) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	_, _ = fmt.Fprintln(w, msg)
}

// requestScope extracts the caller and the hub, and refuses every client-side tenant selector.
func requestScope(w http.ResponseWriter, r *http.Request) (actor, hub uuid.UUID, ok bool) {
	principal, err := authn.FromContext(r.Context())
	if err != nil || principal.UserID == uuid.Nil {
		httpError(w, "unauthorized", http.StatusUnauthorized)
		return uuid.Nil, uuid.Nil, false
	}
	// the person's own quota (the Hub's routes carry no company in the path, so the middleware before authentication could only count them in a shared bucket)
	if !ratelimit.EnforceUser(w, r, principal.UserID) {
		return uuid.Nil, uuid.Nil, false
	}
	// A tenant chosen by the client is not an input of this API at all.
	if r.URL.Query().Has("tenant_id") {
		httpError(w, "tenant selection is not accepted; access is derived from your grants", http.StatusBadRequest)
		return uuid.Nil, uuid.Nil, false
	}
	hubID, err := uuid.Parse(r.PathValue("hub_id"))
	if err != nil {
		httpError(w, "invalid request", http.StatusBadRequest)
		return uuid.Nil, uuid.Nil, false
	}
	return principal.UserID, hubID, true
}

func writeAccessError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, application.ErrAccessDenied):
		// One answer for "no such hub", "not a member", "no grant", "revoked", "out of scope": no enumeration
		// oracle, matching the API contract's Text404 ("not visible to the caller").
		httpError(w, "not found", http.StatusNotFound)
	case errors.Is(err, application.ErrInvalidRequest):
		httpError(w, "invalid request", http.StatusBadRequest)
	default:
		httpError(w, "internal server error", http.StatusInternalServerError)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

// noJIT turns JIT compilation off for the rest of THIS request's transaction. The policies behind the inbox make the plan look costly (nested function calls),
// so PostgreSQL JIT-compiles ~160 functions for a statement that then runs in tens of milliseconds: measured 146 ms with it and 89 ms without, for the same
// list at 10 000 items. The delegated context does the same in lock_served_tenant (migration 114); this is the Hub's own tab. Transaction-local, best effort.
func (h *HTTPHandler) noJIT(ctx context.Context) {
	_, _ = platformdb.QuerierFromContext(ctx, h.pool).Exec(ctx, `SELECT set_config('jit', 'off', true)`)
}

// ListInbox returns the hub inbox items the CALLER may see. RLS, running under the caller's session,
// removes every tenant/queue they hold no live grant for; the handler never receives a tenant list.
func (h *HTTPHandler) ListInbox(w http.ResponseWriter, r *http.Request) {
	actor, hubID, ok := requestScope(w, r)
	if !ok {
		return
	}
	h.noJIT(r.Context())
	if err := h.authz.AuthorizeHubMember(r.Context(), actor, hubID); err != nil {
		writeAccessError(w, err)
		return
	}
	opts := pagination.ParsePageOptionsFromQuery(r)
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err != nil || n < 1 {
			httpError(w, "invalid limit", http.StatusBadRequest)
			return
		}
	}
	only, ok := parseCompanyFilter(w, r)
	if !ok {
		return
	}
	// A query string Go cannot parse (a stray semicolon, a bad escape) would make net/url drop the offending parameter SILENTLY, turning a
	// mistyped segment into "everything": refuse it instead.
	parsed, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		httpError(w, "invalid query", http.StatusBadRequest)
		return
	}
	// Url.Query().Get reads only the FIRST value: `segment=open&segment=nope` would be accepted as "open". The parameters that narrow the page are single-valued.
	for _, key := range []string{"segment", "q", "include", "companies", "view"} {
		if len(parsed[key]) > 1 {
			httpError(w, "repeated parameter: "+key, http.StatusBadRequest)
			return
		}
	}
	// `segment` and `q` only narrow the page (the queue of pending attendances, mine, the history; a search by customer name).
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if len([]rune(query)) > 80 {
		httpError(w, "search text too long", http.StatusBadRequest)
		return
	}
	// What else the screen wants with the page. Counters cost a count over the caller's rows, so they are opt-in: `counts` (the numbers of the tabs
	// of the page, first page only) and `company_counts` (the number of each company's tab, for the probe that feeds the instance tabs).
	include := map[string]bool{}
	if raw := strings.TrimSpace(r.URL.Query().Get("include")); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimSpace(part)
			if part != "counts" && part != "company_counts" {
				httpError(w, "invalid include", http.StatusBadRequest)
				return
			}
			include[part] = true
		}
	}
	filter := ports.InboxFilter{Tenants: only, Segment: r.URL.Query().Get("segment"), Query: query, Actor: actor}
	switch view := r.URL.Query().Get("view"); view {
	case "":
	case "all", "private", "group":
		filter.View = view
		filter.GroupCutoff = h.groupViewCutoff()
	default:
		httpError(w, "invalid view", http.StatusBadRequest)
		return
	}
	items, next, err := h.repo.ListHubInboxItems(r.Context(), hubID, filter, opts.Limit, opts.Cursor)
	if errors.Is(err, ErrInvalidCursor) {
		httpError(w, "invalid cursor", http.StatusBadRequest)
		return
	}
	if errors.Is(err, ErrInvalidView) {
		httpError(w, "invalid view", http.StatusBadRequest)
		return
	}
	if errors.Is(err, ErrInvalidSegment) {
		httpError(w, "invalid segment", http.StatusBadRequest)
		return
	}
	if err != nil {
		httpError(w, "internal server error", http.StatusInternalServerError)
		return
	}
	names := h.tenantNames(r.Context(), items)
	// F8/B2: per-company switches (views_enabled, a map by tenant id) and per-row capabilities / the caller's unread / open obligations, in two queries for the whole page.
	var companyOps map[uuid.UUID]CompanyGroupOps
	var rowOps map[uuid.UUID]ItemGroupOps
	if c, rws, gerr := h.repo.InboxGroupOps(r.Context(), hubID, actor, items, h.groupViewCutoff()); gerr == nil {
		companyOps, rowOps = c, rws
	}
	out := make([]inboxItemDTO, 0, len(items))
	for _, it := range items {
		dto := toDTO(it, actor)
		dto.TenantName = names[it.TenantID]
		if op, ok := rowOps[it.ID]; ok {
			caps := op.Capabilities
			dto.Capabilities = &caps
			if op.Unread != nil {
				dto.UnreadCount, dto.UnreadCapped = *op.Unread, op.UnreadCapped
			}
			dto.OpenReplyObligations = op.Obligations
		}
		out = append(out, dto)
	}
	viewsEnabled := map[string]bool{}
	for t, c := range companyOps {
		viewsEnabled[t.String()] = c.Views
	}
	pagination.WritePaginationHeaders(w, &pagination.PageResult{Count: len(out), Limit: opts.Limit, HasMore: next != "", NextCursor: next})
	body := map[string]any{"items": out, "has_more": next != "", "next_cursor": next, "count": len(out), "limit": opts.Limit,
		"companies": h.companiesOf(r.Context(), hubID, actor, include["company_counts"]), "views_enabled": viewsEnabled}
	// The tabs' counters come with the first page only, and only when asked for (under the caller's own session, so only what RLS shows them).
	if include["counts"] && opts.Cursor == "" {
		if c, err := h.repo.CountHubInboxSegments(r.Context(), hubID, only, actor, h.groupViewCutoff()); err == nil {
			body["counts"] = c
		}
	}
	writeJSON(w, body)
}

// parseCompanyFilter reads `companies=<uuid>,<uuid>`: a screen filter that only NARROWS the caller's authorized view. It is
// not a tenant selector (tenant_id is still refused): rows outside the caller's grants are invisible whatever it says.
func parseCompanyFilter(w http.ResponseWriter, r *http.Request) ([]uuid.UUID, bool) {
	raw := strings.TrimSpace(r.URL.Query().Get("companies"))
	if raw == "" {
		return nil, true
	}
	parts := strings.Split(raw, ",")
	if len(parts) > 50 {
		httpError(w, "too many companies", http.StatusBadRequest)
		return nil, false
	}
	out := make([]uuid.UUID, 0, len(parts))
	for _, p := range parts {
		id, err := uuid.Parse(strings.TrimSpace(p))
		if err != nil || id == uuid.Nil {
			httpError(w, "invalid companies filter", http.StatusBadRequest)
			return nil, false
		}
		out = append(out, id)
	}
	return out, true
}

type companyDTO struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
	// FullContext tells the screen it may open the full workspace of this company for this person (ADR-0040): serving is enabled and the
	// person holds conversation.read there through this hub, right now. Display only: every request is decided again, by the server and the data layer.
	FullContext bool `json:"full_context"`
	// Open is how many attendances of this company are not finalized and Unanswered how many of those have customer messages nobody answered yet
	// (the badge of the company's tab). Counted from the inbox projection under the caller's own session, so only what RLS shows them.
	// Only when the request asked for them (include=company_counts): they cost a count over the caller's inbox rows.
	Open       *int `json:"open,omitempty"`
	Unanswered *int `json:"unanswered,omitempty"`
}

// companiesOf lists the companies this person is currently allowed to serve through the hub, to feed the screen's filter.
// It only describes (names for a dropdown); what is READABLE is still decided by RLS on every row.
func (h *HTTPHandler) companiesOf(ctx context.Context, hubID, actor uuid.UUID, withCounts bool) []companyDTO {
	out := []companyDTO{}
	// the counters of the company tabs are a count over the caller's inbox rows: only computed when asked for
	counts := `LEFT JOIN LATERAL (SELECT NULL::int AS open, NULL::int AS unanswered) n ON true`
	if withCounts {
		counts = `LEFT JOIN LATERAL (
			SELECT count(*) FILTER (WHERE COALESCE(i.status, 'open') <> 'closed')::int AS open,
			       count(*) FILTER (WHERE COALESCE(i.status, 'open') <> 'closed' AND COALESCE(i.unread_count, 0) > 0)::int AS unanswered
			FROM ` + liveInbox + ` i WHERE i.hub_id = g.hub_id AND i.tenant_id = t.id) n ON true`
	}
	rows, err := platformdb.QuerierFromContext(ctx, h.pool).Query(ctx, `
		SELECT DISTINCT t.id, COALESCE(NULLIF(t.trade_name, ''), t.legal_name) AS name,
		       ($3::boolean AND COALESCE('conversation.read' = ANY (delegated_permissions(t.id, $2, $1)), false)) AS full_context,
		       n.open, n.unanswered
		FROM effective_access_grants g
		JOIN hub_tenant_service_contracts k ON k.id = g.service_contract_id AND k.status = 'active' AND k.valid_from <= now() AND (k.valid_until IS NULL OR k.valid_until > now())
		JOIN tenants t ON t.id = g.tenant_id AND t.status = 'active'
		`+counts+`
		WHERE g.hub_id = $1 AND g.user_id = $2 AND g.status = 'active' AND g.valid_from <= now() AND (g.valid_until IS NULL OR g.valid_until > now())
		ORDER BY 2, 1`, hubID, actor, tenancyadapters.DelegatedServingEnabled())
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var c companyDTO
		if err := rows.Scan(&c.ID, &c.Name, &c.FullContext, &c.Open, &c.Unanswered); err == nil {
			out = append(out, c)
		}
	}
	return out
}

type messageDTO struct {
	ID          uuid.UUID `json:"id"`
	Direction   string    `json:"direction"`
	MessageType string    `json:"message_type"`
	Body        string    `json:"body"`
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
	// A WhatsApp group's message (ADR-0062): who wrote it in the group, by the same rule as the inbox (channeladapters.GroupAuthorColumns); the
	// phone is masked for a Hub agent. Absent for a private conversation.
	InGroup             bool       `json:"in_group,omitempty"`
	AuthorParticipantID *uuid.UUID `json:"author_participant_id,omitempty"`
	AuthorName          string     `json:"author_name,omitempty"`
	AuthorPhone         string     `json:"author_phone,omitempty"`
}

// OpenInboxItem opens one inbox item. Identity is resolved on the server: item id -> persisted row ->
// (tenant, queue) -> grant/contract/scope check -> EffectiveTenantContext -> conversation load.
func (h *HTTPHandler) OpenInboxItem(w http.ResponseWriter, r *http.Request) {
	actor, hubID, ok := requestScope(w, r)
	if !ok {
		return
	}
	itemID, err := uuid.Parse(r.PathValue("item_id"))
	if err != nil {
		httpError(w, "invalid request", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	if err := h.authz.AuthorizeHubMember(ctx, actor, hubID); err != nil {
		writeAccessError(w, err)
		return
	}
	item, err := h.repo.GetHubInboxItemByID(ctx, hubID, itemID)
	if err != nil {
		httpError(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if item == nil { // missing, or hidden by RLS: indistinguishable on purpose
		writeAccessError(w, application.ErrAccessDenied)
		return
	}
	correlation := r.Header.Get("X-Request-Id")
	if correlation == "" {
		correlation = uuid.NewString()
	}
	tc, err := h.authz.ResolveHubAccess(ctx, application.HubAccessRequest{
		ActorID: actor, HubID: hubID, TenantID: item.TenantID, QueueID: item.QueueID, CorrelationID: correlation,
	})
	if err != nil {
		writeAccessError(w, err)
		return
	}
	ctx = tenancydomain.WithTenantContext(ctx, tc)
	q := platformdb.QuerierFromContext(ctx, h.pool)

	var tenantName string
	var convStatus, convTitle string
	var convCreated time.Time
	var assignee *uuid.UUID
	var group bool // a WhatsApp group's: nobody has to hold it to answer (ADR-0062)
	err = q.QueryRow(ctx, `SELECT COALESCE(NULLIF(t.trade_name, ''), t.legal_name), c.status, COALESCE(c.title, ''), c.created_at, c.assigned_to_user_id, c.conversation_kind = 'group'
	                       FROM conversations c JOIN tenants t ON t.id = c.tenant_id
	                       WHERE c.id = $1 AND c.tenant_id = $2`, item.ConversationID, tc.TenantID).Scan(&tenantName, &convStatus, &convTitle, &convCreated, &assignee, &group)
	if err != nil {
		// RLS hid it or it vanished: same uniform answer, never a 500 that confirms existence
		writeAccessError(w, application.ErrAccessDenied)
		return
	}
	// ADR-0053: a private note is a CRM-only capability (external API), out of scope for the Hub feed until it has a UI that labels it as
	// internal — so it stays invisible here rather than risk a hub agent reading it as something that was sent to the customer.
	rows, err := q.Query(ctx, `SELECT m.id, m.direction, m.message_type, COALESCE(m.body, ''), m.status, m.created_at, m.in_group_conversation,
	                           `+channeladapters.GroupAuthorColumns+`
	                           FROM messages m `+channeladapters.GroupAuthorJoins+`
	                           WHERE m.conversation_id = $1 AND m.tenant_id = $2 AND NOT m.private
	                           ORDER BY m.created_at ASC, m.id ASC LIMIT 200`, item.ConversationID, tc.TenantID)
	if err != nil {
		httpError(w, "internal server error", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	msgs := []messageDTO{}
	for rows.Next() {
		var m messageDTO
		if err := rows.Scan(&m.ID, &m.Direction, &m.MessageType, &m.Body, &m.Status, &m.CreatedAt, &m.InGroup, &m.AuthorParticipantID, &m.AuthorName, &m.AuthorPhone); err != nil {
			httpError(w, "internal server error", http.StatusInternalServerError)
			return
		}
		m.AuthorPhone = channeladapters.MaskPhone(m.AuthorPhone) // the Hub tab is always a Hub agent
		msgs = append(msgs, m)
	}
	dto := toDTO(item, actor)
	dto.TenantName = tenantName
	// Who holds the conversation, WITHOUT naming anyone else: the composer only needs to know whether it is the caller.
	assignment := "none"
	if assignee != nil {
		assignment = "other"
		if *assignee == actor {
			assignment = "me"
		}
	}
	// Whether the screen may OFFER "finalize": the delegated key is held by the grant AND inside the contract's ceiling (delegated_permissions answers for the
	// caller only). Display only - the finalize route asks the database again; a failed lookup just hides the button.
	canFinalize := false
	if err := q.QueryRow(ctx, `SELECT 'conversation.finalize' = ANY(delegated_permissions($1, $2, $3))`, tc.TenantID, actor, hubID).Scan(&canFinalize); err != nil {
		canFinalize = false
	}
	// Every delegated key the caller holds in this company (the grant AND the contract's ceiling; delegated_permissions answers for the caller only), so the Hub pane
	// offers each panel of the full workspace only when the server will accept it. Display only: every request of a panel is decided again by the database. A failed
	// lookup just hides the panels.
	keys := []string{}
	if err := q.QueryRow(ctx, `SELECT COALESCE(array_agg(k ORDER BY k), '{}'::text[]) FROM unnest(delegated_permissions($1, $2, $3)) k`, tc.TenantID, actor, hubID).Scan(&keys); err != nil || keys == nil {
		keys = []string{}
	}
	serviceKeys := []string{}
	for _, k := range keys {
		if strings.HasPrefix(k, "service.") {
			serviceKeys = append(serviceKeys, k)
		}
	}
	writeJSON(w, map[string]any{
		"item":         dto,
		"tenant":       map[string]any{"id": tc.TenantID, "name": tenantName},
		"access":       map[string]any{"source": tc.Source, "hub_id": tc.HubID, "grant_id": tc.EffectiveGrantID, "can_reply": tc.CanReply, "can_finalize": canFinalize, "keys": keys, "service_keys": serviceKeys},
		"conversation": map[string]any{"id": item.ConversationID, "status": convStatus, "title": convTitle, "created_at": convCreated, "assignment": assignment, "group": group},
		"messages":     msgs,
	})
}

// tenantNames resolves display names for the tenants of the given rows, through the CALLER's session: a tenant the
// caller holds no live grant for is simply not readable (RLS), so a name can never leak for an unauthorized tenant.
func (h *HTTPHandler) tenantNames(ctx context.Context, items []*domain.HubInboxItem) map[uuid.UUID]string {
	out := map[uuid.UUID]string{}
	seen := map[uuid.UUID]bool{}
	var ids []uuid.UUID
	for _, it := range items {
		if !seen[it.TenantID] {
			seen[it.TenantID] = true
			ids = append(ids, it.TenantID)
		}
	}
	if len(ids) == 0 {
		return out
	}
	rows, err := platformdb.QuerierFromContext(ctx, h.pool).Query(ctx, `SELECT id, COALESCE(NULLIF(trade_name, ''), legal_name) FROM tenants WHERE id = ANY($1::uuid[])`, ids)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var name string
		if err := rows.Scan(&id, &name); err == nil {
			out[id] = name
		}
	}
	return out
}

type hubDTO struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
	Role string    `json:"role"`
	// CanManageCompanies only tells the UI whether to offer the company-management screen. The server re-decides every
	// request (AdminHandler); a client that ignores or forges this gains nothing.
	CanManageCompanies bool `json:"can_manage_companies"`
	// CanManageAccess: same idea for the Access panel (people and permissions); true for hub admins when it is mounted.
	CanManageAccess bool `json:"can_manage_access"`
	// CanManageInstances: at least one instance where the contract delegates management to this person (ADR-0038 phase 3).
	CanManageInstances bool `json:"can_manage_instances"`
	// CanManageGroups: at least one tenant where the contract delegates the 'groups' scope to this person (ADR-0059).
	CanManageGroups bool `json:"can_manage_groups"`
	// LegacyInboxEnabled tells the UI whether the old per-item inbox still answers (OMNIRA_HUB_LEGACY_INBOX_ENABLED); false: it shows the notice instead.
	LegacyInboxEnabled bool `json:"legacy_inbox_enabled"`
}

// ListMyHubs returns the active hubs the caller is a member of. Membership grants no tenant access by itself; this
// only lets the UI know whether to offer the Hub workspace and which hub to open. Mount behind UserSessionMiddleware.
func (h *HTTPHandler) ListMyHubs(w http.ResponseWriter, r *http.Request) {
	principal, err := authn.FromContext(r.Context())
	if err != nil || principal.UserID == uuid.Nil {
		httpError(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	rows, err := platformdb.QuerierFromContext(r.Context(), h.pool).Query(r.Context(), `
		SELECT h.id, h.name, r.key
		FROM hub_memberships hm
		JOIN service_hubs h ON h.id = hm.hub_id
		JOIN roles r ON r.id = hm.role_id
		WHERE hm.user_id = $1 AND h.status = 'active'
		ORDER BY h.name, h.id`, principal.UserID)
	if err != nil {
		httpError(w, "internal server error", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	out := []hubDTO{}
	for rows.Next() {
		d := hubDTO{LegacyInboxEnabled: h.LegacyInboxEnabled()}
		if err := rows.Scan(&d.ID, &d.Name, &d.Role); err != nil {
			httpError(w, "internal server error", http.StatusInternalServerError)
			return
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		httpError(w, "internal server error", http.StatusInternalServerError)
		return
	}
	rows.Close()
	if h.accessEnabled {
		for i := range out {
			out[i].CanManageAccess = out[i].Role == "hub_admin"
		}
	}
	if h.adminEnabled {
		isOp, err := provisioning.IsPlatformOperator(r.Context(), platformdb.QuerierFromContext(r.Context(), h.pool), principal.UserID)
		if err != nil {
			httpError(w, "internal server error", http.StatusInternalServerError)
			return
		}
		for i := range out {
			out[i].CanManageCompanies = isOp && out[i].Role == "hub_admin"
			// asked of the database (the same function the row-level policies use), for THIS person, never inferred from the role alone
			if err := platformdb.QuerierFromContext(r.Context(), h.pool).QueryRow(r.Context(),
				`SELECT EXISTS (SELECT 1 FROM hub_tenant_service_contracts c WHERE c.hub_id = $1 AND has_hub_manage_access(c.tenant_id, $2, NULL, $1))`,
				out[i].ID, principal.UserID).Scan(&out[i].CanManageInstances); err != nil {
				httpError(w, "internal server error", http.StatusInternalServerError)
				return
			}
		}
	}
	if h.groupOrganizerEnabled {
		for i := range out {
			// 'groups' explicitly, not NULL (unlike CanManageInstances): this must not light up for a contract that only
			// delegates channels/integrations/etc, only for one that was specifically given the groups scope.
			if err := platformdb.QuerierFromContext(r.Context(), h.pool).QueryRow(r.Context(),
				`SELECT EXISTS (SELECT 1 FROM hub_tenant_service_contracts c WHERE c.hub_id = $1 AND has_hub_manage_access(c.tenant_id, $2, 'groups', $1))`,
				out[i].ID, principal.UserID).Scan(&out[i].CanManageGroups); err != nil {
				httpError(w, "internal server error", http.StatusInternalServerError)
				return
			}
		}
	}
	writeJSON(w, map[string]any{"items": out})
}

type managedInstanceDTO struct {
	TenantID uuid.UUID `json:"tenant_id"`
	Name     string    `json:"name"`
	Scopes   []string  `json:"scopes"` // the delegated scopes this person may use here
}

// GET /api/v1/hubs/{hub_id}/managed — the instances of the hub this person may MANAGE (ADR-0038 phase 3), with the scopes. Asked of the
// database with the function the policies use; an unknown hub, a non-member and "nothing delegated" are all an empty list.
func (h *HTTPHandler) ListManaged(w http.ResponseWriter, r *http.Request) {
	actor, hub, ok := requestScope(w, r)
	if !ok {
		return
	}
	rows, err := platformdb.QuerierFromContext(r.Context(), h.pool).Query(r.Context(), `SELECT tenant_id, name, scopes FROM managed_instances($2, $1)`, hub, actor)
	if err != nil {
		httpError(w, "internal server error", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	out := []managedInstanceDTO{}
	for rows.Next() {
		var d managedInstanceDTO
		if err := rows.Scan(&d.TenantID, &d.Name, &d.Scopes); err != nil {
			httpError(w, "internal server error", http.StatusInternalServerError)
			return
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		httpError(w, "internal server error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"items": out})
}

// ---------------------------------------------------------------- write path (claim / reply)

type replyScope struct {
	actor, hub, item, expectedTenant uuid.UUID
}

type claimRequest struct {
	ExpectedTenantID uuid.UUID `json:"expected_tenant_id"`
}

type replyRequest struct {
	ExpectedTenantID uuid.UUID `json:"expected_tenant_id"`
	Text             string    `json:"text"`
	// AttachmentID: a file uploaded through UploadAttachment; Text is then its caption (ADR-0024).
	AttachmentID *uuid.UUID `json:"attachment_id,omitempty"`
}

// decodeWrite reads the small JSON body of a write. The only tenant-ish field a write carries is expected_tenant_id:
// the company the screen showed. It authorizes nothing; it only makes the server refuse when the screen and the
// persisted item disagree ("answering as A while looking at B").
func decodeWrite(w http.ResponseWriter, r *http.Request, into any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		httpError(w, "invalid request body", http.StatusBadRequest)
		return false
	}
	// exactly one JSON value: `{"a":1}{"b":2}` is not a request (Codex L3)
	if dec.More() {
		httpError(w, "invalid request body", http.StatusBadRequest)
		return false
	}
	return true
}

func writeReplyError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, conversationcontrol.ErrGroupSessionOperation):
		conversationcontrol.WriteRefusal(w, err)
	case errors.Is(err, application.ErrAccessDenied), errors.Is(err, messagesapp.ErrNotFound):
		httpError(w, "not found", http.StatusNotFound)
	case errors.Is(err, application.ErrReplyNotAllowed):
		httpError(w, "your access to this company is read-only", http.StatusForbidden)
	case errors.Is(err, replying.ErrTenantMismatch):
		httpError(w, "the company on screen is not the company of this conversation; reload", http.StatusConflict)
	case errors.Is(err, replying.ErrHeldByExternal):
		httpError(w, "conversation is held by an external application", http.StatusConflict)
	case errors.Is(err, replying.ErrTaken), errors.Is(err, messagesapp.ErrNotAssignedToYou):
		httpError(w, "conversation is assigned to another agent", http.StatusConflict)
	case errors.Is(err, replying.ErrNotHolder):
		httpError(w, "the conversation is not yours: only who holds it may transfer it", http.StatusConflict)
	case errors.Is(err, replying.ErrTransferTarget):
		httpError(w, "transfer target not available: that person cannot take this conversation now", http.StatusConflict)
	case errors.Is(err, replying.ErrClosed), errors.Is(err, messagesapp.ErrConversationClosed):
		httpError(w, "conversation is finalized: the contact's next message starts a new attendance", http.StatusConflict)
	case errors.Is(err, messagesapp.ErrHeldByExternal):
		httpError(w, "conversation is held by an external application", http.StatusConflict)
	case errors.Is(err, messagesapp.ErrUnassigned):
		httpError(w, "claim the conversation before replying", http.StatusConflict)
	case errors.Is(err, messagesapp.ErrChannelUnavailable):
		httpError(w, "conversation has no active text channel", http.StatusConflict)
	case errors.Is(err, messagesapp.ErrWindowClosed):
		httpError(w, "customer service window closed: free text is only accepted within 24 h of the customer's last message", http.StatusConflict)
	case errors.Is(err, messagesapp.ErrConversationChanged):
		httpError(w, "conversation changed, retry", http.StatusConflict)
	case errors.Is(err, messagesapp.ErrInvalidKey):
		httpError(w, "Idempotency-Key must be 8-128 chars of [A-Za-z0-9._:-]", http.StatusBadRequest)
	case errors.Is(err, messagesapp.ErrInvalidText), errors.Is(err, messagesapp.ErrIdempotencyMismatch):
		httpError(w, "invalid text or Idempotency-Key reused with a different request", http.StatusUnprocessableEntity)
	case errors.Is(err, application.ErrInvalidRequest):
		httpError(w, "invalid request", http.StatusBadRequest)
	default:
		log.Printf("hub write: %v", err)
		httpError(w, "internal server error", http.StatusInternalServerError)
	}
}

func (h *HTTPHandler) writeScope(w http.ResponseWriter, r *http.Request) (replyScope, bool) {
	actor, hubID, ok := requestScope(w, r)
	if !ok {
		return replyScope{}, false
	}
	itemID, err := uuid.Parse(r.PathValue("item_id"))
	if err != nil {
		httpError(w, "invalid request", http.StatusBadRequest)
		return replyScope{}, false
	}
	return replyScope{actor: actor, hub: hubID, item: itemID}, true
}

func correlationOf(r *http.Request) string {
	if v := r.Header.Get("X-Request-Id"); v != "" {
		return v
	}
	return uuid.NewString()
}

// ClaimItem serves POST /hubs/{hub_id}/inbox/{item_id}/claim: the agent takes the conversation. Needs a reply-capable grant.
func (h *HTTPHandler) ClaimItem(w http.ResponseWriter, r *http.Request) {
	sc, ok := h.writeScope(w, r)
	if !ok {
		return
	}
	var req claimRequest
	if !decodeWrite(w, r, &req) {
		return
	}
	t, err := h.reply.Authorize(r.Context(), sc.actor, sc.hub, sc.item, req.ExpectedTenantID, correlationOf(r))
	if err != nil {
		writeReplyError(w, err)
		return
	}
	if !refuseGroupSession(w, r.Context(), h.pool, t.Item.TenantID, t.Item.ConversationID, conversationcontrol.OpClaim) {
		return
	}
	changed, err := h.reply.Claim(r.Context(), sc.actor, t)
	if err != nil {
		writeReplyError(w, err)
		return
	}
	if changed && h.onClaim.Installed() {
		// the key is proven here, in the agent's own session, from the grant AND the contract's ceiling (the system session of the write cannot see them)
		var may bool
		qerr := platformdb.QuerierFromContext(r.Context(), h.pool).QueryRow(r.Context(), `SELECT 'service.create' = ANY (delegated_permissions($1, $2, $3))`, t.Item.TenantID, sc.actor, sc.hub).Scan(&may)
		switch {
		case qerr != nil:
			log.Printf("hub: claim hook permission check of conversation %s failed: %v", t.Item.ConversationID, qerr)
		case !may:
			log.Printf("hub: claim of conversation %s opened no protocol: the agent's grant lacks service.create", t.Item.ConversationID)
		default:
			openProtocolOnClaim(r.Context(), h.reply, h.onClaim, t, sc.actor)
		}
	}
	writeJSON(w, map[string]any{"item_id": t.Item.ID, "conversation_id": t.Item.ConversationID, "changed": changed,
		"tenant": map[string]any{"id": t.Item.TenantID, "name": t.TenantName}})
}

type transferRequest struct {
	ExpectedTenantID uuid.UUID  `json:"expected_tenant_id"`
	ToUserID         *uuid.UUID `json:"to_user_id"` // null = give it back to the queue
}

// TransferCandidates serves GET /hubs/{hub_id}/inbox/{item_id}/transfer-candidates?expected_tenant_id=: who the holder may hand the
// conversation to. The company on screen is checked like in every write (a stale screen gets 409, never another company's people).
func (h *HTTPHandler) TransferCandidates(w http.ResponseWriter, r *http.Request) {
	sc, ok := h.writeScope(w, r)
	if !ok {
		return
	}
	expected, err := uuid.Parse(r.URL.Query().Get("expected_tenant_id"))
	if err != nil {
		httpError(w, "invalid request", http.StatusBadRequest)
		return
	}
	t, err := h.reply.Authorize(r.Context(), sc.actor, sc.hub, sc.item, expected, correlationOf(r))
	if err != nil {
		writeReplyError(w, err)
		return
	}
	items, err := h.reply.Candidates(r.Context(), sc.actor, t)
	if err != nil {
		writeReplyError(w, err)
		return
	}
	writeJSON(w, map[string]any{"items": items})
}

// TransferItem serves POST /hubs/{hub_id}/inbox/{item_id}/transfer: the holder hands the conversation to another person of the hub, or
// gives it back to the queue (to_user_id null). Needs a reply-capable grant, and the person chosen must have one too.
func (h *HTTPHandler) TransferItem(w http.ResponseWriter, r *http.Request) {
	sc, ok := h.writeScope(w, r)
	if !ok {
		return
	}
	var req transferRequest
	if !decodeWrite(w, r, &req) {
		return
	}
	t, err := h.reply.Authorize(r.Context(), sc.actor, sc.hub, sc.item, req.ExpectedTenantID, correlationOf(r))
	if err != nil {
		writeReplyError(w, err)
		return
	}
	op := conversationcontrol.OpTransfer
	if req.ToUserID == nil {
		op = conversationcontrol.OpRelease
	}
	if !refuseGroupSession(w, r.Context(), h.pool, t.Item.TenantID, t.Item.ConversationID, op) {
		return
	}
	if err := h.reply.Transfer(r.Context(), sc.actor, t, req.ToUserID); err != nil {
		writeReplyError(w, err)
		return
	}
	writeJSON(w, map[string]any{"conversation_id": t.Item.ConversationID, "assigned_to": req.ToUserID,
		"tenant": map[string]any{"id": t.Item.TenantID, "name": t.TenantName}})
}

// ReplyItem serves POST /hubs/{hub_id}/inbox/{item_id}/messages: the agent answers. Idempotency-Key is required.
func (h *HTTPHandler) ReplyItem(w http.ResponseWriter, r *http.Request) {
	sc, ok := h.writeScope(w, r)
	if !ok {
		return
	}
	var req replyRequest
	if !decodeWrite(w, r, &req) {
		return
	}
	t, err := h.reply.Authorize(r.Context(), sc.actor, sc.hub, sc.item, req.ExpectedTenantID, correlationOf(r))
	if err != nil {
		writeReplyError(w, err)
		return
	}
	if req.AttachmentID != nil {
		res, err := h.reply.SendMedia(r.Context(), sc.actor, t, *req.AttachmentID, req.Text, r.Header.Get("Idempotency-Key"))
		if err != nil {
			writeMediaError(w, err)
			return
		}
		writeMediaMessage(w, res, map[string]any{"tenant": map[string]any{"id": t.Item.TenantID, "name": t.TenantName}})
		return
	}
	res, err := h.reply.Send(r.Context(), sc.actor, t, req.Text, r.Header.Get("Idempotency-Key"))
	if err != nil {
		writeReplyError(w, err)
		return
	}
	status := http.StatusAccepted
	if res.Replayed {
		status = http.StatusOK
		w.Header().Set("Idempotent-Replayed", "true")
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": res.Message.ID, "conversation_id": res.Message.ConversationID, "direction": "outbound", "body": res.Message.Body,
		"status": res.Message.Status, "created_at": res.Message.CreatedAt.UTC().Format(time.RFC3339),
		"tenant": map[string]any{"id": t.Item.TenantID, "name": t.TenantName},
	})
}

// WithGroupWindow sets the window of the "Todos" view for groups (OMNIRA_INBOX_GROUP_WINDOW_HOURS); zero or negative keeps 24h.
func (h *HTTPHandler) WithGroupWindow(d time.Duration) *HTTPHandler {
	h.groupWindow = d
	return h
}

// WithClock injects the clock the window is measured with (tests); nil keeps time.Now.
func (h *HTTPHandler) WithClock(now func() time.Time) *HTTPHandler {
	h.now = now
	return h
}

// groupViewCutoff is now - window rounded UP to the microsecond PostgreSQL stores (the same rule as the tenant inbox's), so the limit is inclusive.
func (h *HTTPHandler) groupViewCutoff() time.Time {
	now := time.Now()
	if h.now != nil {
		now = h.now()
	}
	window := h.groupWindow
	if window <= 0 {
		window = 24 * time.Hour
	}
	c := now.Add(-window)
	if t := c.Truncate(time.Microsecond); t.Before(c) {
		c = t.Add(time.Microsecond)
	}
	return c.UTC()
}
