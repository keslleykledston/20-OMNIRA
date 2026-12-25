package adapters

import (
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/platform/opsmetrics"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// Operational communities in the GROUPS view of the inbox (group-operations F8, P09, ADR-0061 / ADR-0062).
//
// It REUSES the grouping that already exists (operational_communities + community_item_links, migrations 000208-000210): no second family of tables, and no dependence on a native
// WhatsApp community. A community is a purely organizational layer of the company: it never widens who can read a group (the list is still the caller's own RLS session: membership,
// group.read, sector scope) and it never moves, copies or hides a group.
//
// The parameters exist only on `view=group` and only when ALL of these hold; otherwise they are IGNORED (the list is exactly the flat chronological one) and the summary answers 403:
//   - the instance switch OMNIRA_OPERATIONAL_COMMUNITIES_ENABLED (h.communities),
//   - the company's switch group_communities_inbox (entitlements.GroupCommunitiesInbox, default OFF) and inbox_group_views,
//   - the caller holds community.read in the context the request acts in (actor_has_permission: a member's role; a Hub delegate holds it only if a delegation carries it, and none
//     does today, so a delegate keeps the flat view. No new delegation was created for this).
//
// Parameters (all optional):
//
//	group_by=community   every row also carries `communities` (id, name, classification of each ACTIVE community the group is linked to). Order and cursor are unchanged.
//	community_id=<uuid>  only the groups linked to that community (a group in two communities is in both lists). 404 when the community is not visible to the caller (another company's id).
//	community_id=none    only the groups that are in NO active community: the unclassified ones, always reachable.
//
// The order is always the list's own (last valid message DESC, id DESC) so one cursor works on every page of every filter.

// communitiesListed counts the answers of the communities features, by feature and outcome class (no ids, no names).
var communitiesListed = opsmetrics.NewCounter("omnira_group_communities_inbox_total", "Communities in the groups view of the inbox, by feature", "feature",
	"list_by_community", "list_one_community", "list_unclassified", "summary", "summary_refused")

// CommunityRef is one community a group belongs to.
type CommunityRef struct {
	ID             uuid.UUID `json:"id"`
	Name           string    `json:"name"`
	Classification string    `json:"classification"` // primary | secondary
}

// communityParams is what the list adds for the communities: a WHERE fragment and the LATERAL join that fills communities (always present, NULL when not asked).
type communityParams struct {
	where string
	join  string
}

const noCommunityColumns = "LEFT JOIN LATERAL (SELECT NULL::json AS j) cm ON true"

// communityLinkedSQL is the EXISTS predicate "this conversation (alias c) is linked to an ACTIVE link of an ACTIVE community" with an optional extra condition on the link (l)
// and the community (oc). A group is linked by wa_groups (group_id) or, for the optional case of a conversation linked directly, by the conversation itself.
func communityLinkedSQL(extra string) string {
	return `EXISTS (SELECT 1 FROM community_item_links l JOIN operational_communities oc ON oc.tenant_id=l.tenant_id AND oc.id=l.community_id AND oc.status='active'
		WHERE l.tenant_id=c.tenant_id AND l.status='active' AND (l.group_id=c.wa_group_id OR l.conversation_id=c.id)` + extra + `)`
}

// communitiesAvailable says whether the communities features answer for this caller in this company: every switch on and community.read held in the acting context.
func (h *InboxAPIHandler) communitiesAvailable(r *http.Request, tc *tenancydomain.TenantContext, f groupFlags) (bool, error) {
	if !h.communities || !f.Views || !f.Communities || tc == nil || tc.ActorID == uuid.Nil {
		return false, nil
	}
	return tenancyadapters.ActorHasPermission(r.Context(), platformdb.QuerierFromContext(r.Context(), h.pool), tc.TenantID, tc.ActorID, "community.read")
}

// communityParams reads group_by / community_id of a `view=group` request. It returns ok=false only after answering (400, 404 or 500). `arg` binds a value to the query.
func (h *InboxAPIHandler) communityParams(w http.ResponseWriter, r *http.Request, tc *tenancydomain.TenantContext, f groupFlags, arg func(any) string) (communityParams, bool) {
	out := communityParams{join: noCommunityColumns}
	groupBy, communityID := r.URL.Query().Get("group_by"), r.URL.Query().Get("community_id")
	if groupBy == "" && communityID == "" {
		return out, true
	}
	on, err := h.communitiesAvailable(r, tc, f)
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return out, false
	}
	if !on {
		return out, true // ignored: the flat chronological list
	}
	switch groupBy {
	case "":
	case "community":
		out.join = `LEFT JOIN LATERAL (SELECT json_agg(json_build_object('id', oc.id, 'name', oc.name, 'classification', l.classification) ORDER BY l.classification, lower(oc.name), oc.id) AS j
			FROM community_item_links l JOIN operational_communities oc ON oc.tenant_id=l.tenant_id AND oc.id=l.community_id AND oc.status='active'
			WHERE l.tenant_id=c.tenant_id AND l.status='active' AND (l.group_id=c.wa_group_id OR l.conversation_id=c.id)) cm ON true`
		communitiesListed.Inc("list_by_community")
	default:
		http.Error(w, "invalid group_by filter", http.StatusBadRequest)
		return out, false
	}
	switch communityID {
	case "":
	case "none":
		out.where = " AND NOT " + communityLinkedSQL("")
		communitiesListed.Inc("list_unclassified")
	default:
		id, perr := uuid.Parse(communityID)
		if perr != nil {
			http.Error(w, "invalid community_id filter", http.StatusBadRequest)
			return out, false
		}
		// the community as the caller may read it (RLS of the company): another company's id is the same 404 as an unknown one
		var one int
		err := platformdb.QuerierFromContext(r.Context(), h.pool).QueryRow(r.Context(), `SELECT 1 FROM operational_communities WHERE tenant_id=$1 AND id=$2`, tc.TenantID, id).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "community not found", http.StatusNotFound)
			return out, false
		}
		if err != nil {
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return out, false
		}
		out.where = " AND " + communityLinkedSQL(" AND l.community_id="+arg(id))
		communitiesListed.Inc("list_one_community")
	}
	return out, true
}

// ---- GET /tenants/{tenant_id}/inbox/communities/summary

// communitySummaryRow counts, for ONE community (or the "no community" line), DISTINCT group conversations. UNITS: every number is a count of groups (conversations), never of
// messages, obligations or links.
type communitySummaryRow struct {
	CommunityID *uuid.UUID `json:"community_id"` // null on the "no community" line
	Name        string     `json:"name"`
	Color       string     `json:"color,omitempty"`
	Icon        string     `json:"icon,omitempty"`
	// Groups: distinct open groups of the caller's scope linked to this community.
	Groups int `json:"groups"`
	// UnreadGroups: of those, the ones with at least one inbound message the CALLER has not read (their own cursor). Always 0 while inbox_group_views is off for the company.
	UnreadGroups int `json:"unread_groups"`
	// OpenObligationGroups: of those, the ones with at least one OPEN reply obligation. Always 0 while group_reply_obligations is off for the company.
	OpenObligationGroups int `json:"open_obligation_groups"`
	// LastActivityAt: the last valid message (never a private note) of any of those groups; the group's creation when it has none; null when there are no groups.
	LastActivityAt *string `json:"last_activity_at"`
}

type communitySummaryResponse struct {
	Unit  string `json:"unit"`
	Scope string `json:"scope"`
	// TotalGroups / TotalUnreadGroups / TotalOpenObligationGroups count DISTINCT groups of the whole scope, so a group in two communities counts ONCE. They are NOT the sum of the
	// community lines (those can overlap) plus the "no community" line.
	TotalGroups                  int                   `json:"total_groups"`
	TotalUnreadGroups            int                   `json:"total_unread_groups"`
	TotalOpenObligationGroups    int                   `json:"total_open_obligation_groups"`
	Communities                  []communitySummaryRow `json:"communities"`
	WithoutCommunity             communitySummaryRow   `json:"without_community"`
	GroupsInMoreThanOneCommunity int                   `json:"groups_in_more_than_one_community"`
}

// CommunitiesSummary: GET /tenants/{tenant_id}/inbox/communities/summary. Scope = the groups' list's own: the company, the open group conversations the caller may read (membership,
// group.read, sector scope, internal-contact rule), computed in the caller's session. 403 unless every switch of the feature is on and the caller holds community.read (this route
// is for company members: it is not delegable to a Hub agent).
func (h *InboxAPIHandler) CommunitiesSummary(w http.ResponseWriter, r *http.Request) {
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
	on, err := h.communitiesAvailable(r, tc, flags)
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if !on || !h.groupConversations {
		communitiesListed.Inc("summary_refused")
		http.Error(w, "communities are not enabled for this company or caller", http.StatusForbidden)
		return
	}
	q := platformdb.QuerierFromContext(r.Context(), h.pool)
	where := "c.tenant_id=$1 AND " + flags.openStatusSQL() + " AND c.conversation_kind = 'group'"
	if restricted, perr := tenancyadapters.SectorScopeRestricts(r.Context(), q, tc); perr != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	} else if restricted {
		where += " AND conversation_in_sector_scope(c.tenant_id, $2, c.id)"
	}
	obligation := "false"
	if flags.Obligations {
		obligation = "EXISTS (SELECT 1 FROM group_reply_obligations o WHERE o.tenant_id=c.tenant_id AND o.conversation_id=c.id AND o.status='open')"
	}
	// one row per (group, community) pair of the ACTIVE links of ACTIVE communities, plus one row with a NULL community per group that has none: distinct groups are counted per
	// community with count(DISTINCT g.id), and the totals come from the groups CTE itself, so overlap never doubles a total.
	rows, err := q.Query(r.Context(), `
		WITH g AS (
		  SELECT c.id, c.wa_group_id,
		         COALESCE((SELECT max(m.created_at) FROM messages m WHERE m.tenant_id=c.tenant_id AND m.conversation_id=c.id AND NOT m.private AND NOT (m.direction='outbound' AND m.status='failed')), c.created_at) AS last_at,
		         `+unreadExistsSQL(flags.Views)+` AS unread,
		         `+obligation+` AS oblig
		  FROM conversations c
		  LEFT JOIN conversation_read_cursors rc ON rc.tenant_id=c.tenant_id AND rc.conversation_id=c.id AND rc.user_id=$2
		  WHERE `+where+`),
		gl AS (
		  SELECT DISTINCT g.id AS conv, l.community_id
		  FROM g JOIN community_item_links l ON l.tenant_id=$1 AND l.status='active' AND (l.group_id=g.wa_group_id OR l.conversation_id=g.id)
		  JOIN operational_communities oc ON oc.tenant_id=l.tenant_id AND oc.id=l.community_id AND oc.status='active')
		SELECT oc.id, oc.name, coalesce(oc.color,''), coalesce(oc.icon,''),
		       count(g.id), count(g.id) FILTER (WHERE g.unread), count(g.id) FILTER (WHERE g.oblig), max(g.last_at)
		FROM operational_communities oc
		LEFT JOIN gl ON gl.community_id=oc.id
		LEFT JOIN g ON g.id=gl.conv
		WHERE oc.tenant_id=$1 AND oc.status='active'
		GROUP BY oc.id, oc.name, oc.color, oc.icon, oc.sort_order
		ORDER BY oc.sort_order, lower(oc.name), oc.id`, tc.TenantID, tc.ActorID, h.unreadBaseline(flags))
	if err != nil {
		http.Error(w, "failed to summarize", http.StatusInternalServerError)
		return
	}
	resp := communitySummaryResponse{Unit: "distinct_group_conversations", Scope: "caller_visible_open_groups", Communities: []communitySummaryRow{}}
	for rows.Next() {
		var row communitySummaryRow
		var id uuid.UUID
		var last *time.Time
		if err := rows.Scan(&id, &row.Name, &row.Color, &row.Icon, &row.Groups, &row.UnreadGroups, &row.OpenObligationGroups, &last); err != nil {
			rows.Close()
			http.Error(w, "failed to summarize", http.StatusInternalServerError)
			return
		}
		row.CommunityID = &id
		row.LastActivityAt = rfc3339(last)
		resp.Communities = append(resp.Communities, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		http.Error(w, "failed to summarize", http.StatusInternalServerError)
		return
	}
	var none communitySummaryRow
	var last *time.Time
	err = q.QueryRow(r.Context(), `
		WITH g AS (
		  SELECT c.id, c.wa_group_id,
		         COALESCE((SELECT max(m.created_at) FROM messages m WHERE m.tenant_id=c.tenant_id AND m.conversation_id=c.id AND NOT m.private AND NOT (m.direction='outbound' AND m.status='failed')), c.created_at) AS last_at,
		         `+unreadExistsSQL(flags.Views)+` AS unread,
		         `+obligation+` AS oblig,
		         (SELECT count(DISTINCT l.community_id) FROM community_item_links l JOIN operational_communities oc ON oc.tenant_id=l.tenant_id AND oc.id=l.community_id AND oc.status='active'
		           WHERE l.tenant_id=c.tenant_id AND l.status='active' AND (l.group_id=c.wa_group_id OR l.conversation_id=c.id)) AS n_comm
		  FROM conversations c
		  LEFT JOIN conversation_read_cursors rc ON rc.tenant_id=c.tenant_id AND rc.conversation_id=c.id AND rc.user_id=$2
		  WHERE `+where+`)
		SELECT count(*) FILTER (WHERE n_comm=0), count(*) FILTER (WHERE n_comm=0 AND unread), count(*) FILTER (WHERE n_comm=0 AND oblig), max(last_at) FILTER (WHERE n_comm=0),
		       count(*), count(*) FILTER (WHERE unread), count(*) FILTER (WHERE oblig), count(*) FILTER (WHERE n_comm>1)
		FROM g`, tc.TenantID, tc.ActorID, h.unreadBaseline(flags)).Scan(&none.Groups, &none.UnreadGroups, &none.OpenObligationGroups, &last,
		&resp.TotalGroups, &resp.TotalUnreadGroups, &resp.TotalOpenObligationGroups, &resp.GroupsInMoreThanOneCommunity)
	if err != nil {
		http.Error(w, "failed to summarize", http.StatusInternalServerError)
		return
	}
	none.Name, none.LastActivityAt = "", rfc3339(last)
	resp.WithoutCommunity = none
	communitiesListed.Inc("summary")
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, resp)
}

// unreadExistsSQL is the "has at least one inbound message the caller has not read" boolean of the Counts query (rc = the caller's cursor, $3 = the baseline); false while the
// company's inbox_group_views switch is off.
func unreadExistsSQL(on bool) string {
	if !on {
		return "(false AND $3::timestamptz IS NOT NULL)"
	}
	return `EXISTS (SELECT 1 FROM messages um WHERE um.tenant_id=c.tenant_id AND um.conversation_id=c.id AND um.direction='inbound' AND NOT um.private
		AND (um.created_at, um.id) > (COALESCE(rc.last_read_at, $3::timestamptz), COALESCE(rc.last_read_message_id, '00000000-0000-0000-0000-000000000000'::uuid)))`
}

func rfc3339(t *time.Time) *string {
	if t == nil {
		return nil
	}
	v := t.UTC().Format(time.RFC3339Nano)
	return &v
}
