package adapters

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/conversationcontrol"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// Inbox views (group-operations F2, P02/P03, ADR-0062).
//
// `view` = all | private | group on the conversation list, behind the per-company switch entitlements.InboxGroupViews (default OFF; OFF: `view` is ignored and the
// list is exactly what it was). With it ON:
//   - view=private: every conversation that is not a WhatsApp group's.
//   - view=group:   every group of the caller's scope, with no window (old groups stay reachable).
//   - view=all (Todos): everything view=private shows, plus the groups that are inside the window (last VALID message at or after the cutoff, inclusive) or that have a
//     KNOWN PENDENCY (groupPendingExceptionSQL). A known pendency is never hidden by age.
//
// The order is the list's own (last valid message DESC, id DESC; a private note never counts) in every view, so the cursor of one page is valid on the next page and on
// the other tabs, and a window that moves between two requests only removes rows OLDER than the cursor: no row is lost or repeated.

// DefaultGroupWindow is the window of "Todos" for groups when nothing is configured (OMNIRA_INBOX_GROUP_WINDOW_HOURS).
const DefaultGroupWindow = 24 * time.Hour

// groupPendingExceptionSQL is the list of reasons that keep an OLD group in "Todos" (group-operations F3). It is a SQL boolean over the columns of ListConversations (c =
// conversation, lm = last valid message, w = the unanswered-inbound probe, unread = the caller's unread count of unreadSQL). A KNOWN PENDENCY is never hidden by age:
//
//   - the caller has messages unread (their own read cursor; see unreadSQL): always a reason (inbox_group_views is ON wherever this is used);
//   - a reply obligation is OPEN on the group (group_reply_obligations ON): the team still owes an answer, whoever reads or replies;
//   - with the obligations switch OFF only: the customers' last message has no operator reply after it (w.since), the F2 rule;
//   - with the obligations switch ON that last rule is DROPPED: the pending answer is the obligation a person marked, not the order of the last two messages (P04 "não
//     presumir resposta pendente para toda mensagem de grupo"), so a group whose customers wrote last but that nobody marked, and that the caller has read, leaves Todos
//     after the window (it stays in Grupos);
//   - with the company's group_case_subjects switch ON: a SUBJECT of the group is still waiting for the TEAM'S action (openSubjectExistsSQL; decision D7): open or under
//     investigation and not classified as informative / duplicate / no action. A subject waiting for the customer (`waiting`), resolved, closed, cancelled or classified is not.
//
// An open ERP ticket or any other "ocorrência" without such a pending action is NOT a reason, with the switches on or off.
func groupPendingExceptionSQL(obligations, subjects bool, unread string) string {
	subject := ""
	if subjects {
		subject = " OR " + openSubjectExistsSQL("c.tenant_id", "c.id")
	}
	if obligations {
		return "(" + unread + " > 0 OR EXISTS (SELECT 1 FROM group_reply_obligations go_ WHERE go_.tenant_id=c.tenant_id AND go_.conversation_id=c.id AND go_.status='open')" + subject + ")"
	}
	return "(w.since IS NOT NULL OR " + unread + " > 0" + subject + ")"
}

// openSubjectExistsSQL: the group conversation (tenant and conversation SQL expressions) has a subject (service_cases tied to it directly, by its origin session or by a linked
// session: the same three ties service_case_in_conversation answers, as indexed lookups instead of a function call per case) that is `open` or `investigating` and not classified.
// It runs under the caller's own RLS: a subject the caller cannot read is not a pendency for them. The caller guards it with the company's group_case_subjects switch.
func openSubjectExistsSQL(tenant, conversation string) string {
	const pending = "sc_.status IN ('open','investigating') AND sc_.classification IS NULL"
	return `(EXISTS (SELECT 1 FROM service_cases sc_ WHERE sc_.tenant_id=` + tenant + ` AND sc_.conversation_id=` + conversation + ` AND ` + pending + `)
		OR EXISTS (SELECT 1 FROM service_sessions ss_ JOIN service_cases sc_ ON sc_.tenant_id=ss_.tenant_id AND sc_.origin_session_id=ss_.id
		           WHERE ss_.tenant_id=` + tenant + ` AND ss_.conversation_id=` + conversation + ` AND ` + pending + `)
		OR EXISTS (SELECT 1 FROM service_sessions ss_ JOIN service_case_sessions sl_ ON sl_.tenant_id=ss_.tenant_id AND sl_.session_id=ss_.id
		           JOIN service_cases sc_ ON sc_.tenant_id=sl_.tenant_id AND sc_.id=sl_.case_id
		           WHERE ss_.tenant_id=` + tenant + ` AND ss_.conversation_id=` + conversation + ` AND ` + pending + `))`
}

// unreadCap is the most unread messages a row counts; the DTO says "99+" past it. The probe stops at unreadCap+1 rows, so its cost is bounded however long the backlog is.
const unreadCap = 99

// unreadSQL returns the join of the caller's read cursor (rc) and the count of the UNREAD messages of the row for that caller: inbound, not a private note, after the cursor
// (created_at, id); with NO cursor yet, from the baseline instant on (arg $baseline: the instant the company turned the switch ON, inclusive; see unreadBaseline), so the
// history that existed before the feature (an import, an old backlog) never floods the counter and a newer message never ages out. With the switch OFF it is NULL and costs
// nothing. The count is a subquery and not a join on purpose: PostgreSQL then runs it for the rows of the page, not for every conversation before ORDER BY ... LIMIT.
// `actor` and `baseline` are bind placeholders.
func unreadSQL(on bool, actor, baseline string) (join, count string) {
	if !on {
		return "", "NULL::bigint"
	}
	join = `LEFT JOIN conversation_read_cursors rc ON rc.tenant_id=c.tenant_id AND rc.conversation_id=c.id AND rc.user_id=` + actor
	count = `(SELECT count(*) FROM (SELECT 1 FROM messages um
			WHERE um.tenant_id=c.tenant_id AND um.conversation_id=c.id AND um.direction='inbound' AND NOT um.private
			  AND (um.created_at, um.id) > (COALESCE(rc.last_read_at, ` + baseline + `::timestamptz), COALESCE(rc.last_read_message_id, '00000000-0000-0000-0000-000000000000'::uuid))
			LIMIT 100) x)`
	return join, count
}

// groupViewCutoff is the instant at or after which a group's last message is "recent": now - window, rounded UP to the microsecond that PostgreSQL stores, so that a
// message exactly at the limit is in and one a single microsecond older is out.
func groupViewCutoff(now time.Time, window time.Duration) time.Time {
	if window <= 0 {
		window = DefaultGroupWindow
	}
	c := now.Add(-window)
	if t := c.Truncate(time.Microsecond); t.Before(c) {
		c = t.Add(time.Microsecond)
	}
	return c.UTC()
}

// WithGroupWindow sets the window of "Todos" for groups (config OMNIRA_INBOX_GROUP_WINDOW_HOURS); zero or negative keeps DefaultGroupWindow.
func (h *InboxAPIHandler) WithGroupWindow(d time.Duration) *InboxAPIHandler {
	h.groupWindow = d
	return h
}

// WithCommunities sets the instance switch of the communities in the groups view (OMNIRA_OPERATIONAL_COMMUNITIES_ENABLED); off (the default) ignores the parameters and refuses the summary.
func (h *InboxAPIHandler) WithCommunities(on bool) *InboxAPIHandler {
	h.communities = on
	return h
}

// WithClock injects the clock the window is measured with (tests); nil keeps time.Now.
func (h *InboxAPIHandler) WithClock(now func() time.Time) *InboxAPIHandler {
	h.now = now
	return h
}

func (h *InboxAPIHandler) clock() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

// parseView validates the `view` parameter (never silently widened: an unknown value is a 400).
func parseView(w http.ResponseWriter, raw string) (string, bool) {
	switch raw {
	case "", "all", "private", "group":
		return raw, true
	}
	http.Error(w, "invalid view filter", http.StatusBadRequest)
	return "", false
}

// groupFlags are the company's group-operations switches, read through group_ops_flag (migration 000253): a member, a Hub delegate acting for the company and a Hub
// member with reach all get the company's real decision (the plain table is not readable by a delegate beyond one key, which made a switch look OFF for them).
type groupFlags struct {
	Views       bool // inbox_group_views: views, read cursor, unread counters, counts
	Obligations bool // group_reply_obligations
	Lifecycle   bool // group_lifecycle_policy (the conversation's capabilities; with the views, also the default status filter, see openStatusSQL)
	Subjects    bool // group_case_subjects (a subject waiting for the team's action keeps the group in Todos)
	Communities bool // group_communities_inbox (F8; also needs the instance switch and community.read, see list_communities.go)
	// ViewsSince is the instant the company turned inbox_group_views ON (nil when unknown): the FIXED reference of the unread counter of a person without a cursor (C1).
	ViewsSince *time.Time
}

func (h *InboxAPIHandler) groupFlags(ctx context.Context, tenant uuid.UUID) (groupFlags, error) {
	var f groupFlags
	err := platformdb.QuerierFromContext(ctx, h.pool).QueryRow(ctx, `SELECT group_ops_flag($1,'inbox_group_views'), group_ops_flag($1,'group_reply_obligations'), group_ops_flag($1,'group_lifecycle_policy'), group_ops_flag($1,'group_communities_inbox'), group_ops_flag_since($1,'inbox_group_views'), group_ops_flag($1,'group_case_subjects')`,
		tenant).Scan(&f.Views, &f.Obligations, &f.Lifecycle, &f.Communities, &f.ViewsSince, &f.Subjects)
	return f, err
}

// openStatusSQL is the default status filter of the lists and aggregates (c = conversation). A group has no service session to finalize (group-operations F1), so a group that an older
// version left `closed` would vanish from every view for good: with BOTH inbox_group_views and group_lifecycle_policy ON the default filter keeps every group (C2). An individual
// conversation is unaffected, `status=closed` keeps its meaning, and with either switch OFF it is exactly `c.status='open'`.
func (f groupFlags) openStatusSQL() string {
	if f.Views && f.Lifecycle {
		return "(c.status='open' OR c.conversation_kind='group')"
	}
	return "c.status='open'"
}

// unreadBaseline is the instant before which a conversation WITHOUT a cursor counts nothing as unread: the FIXED instant the company turned inbox_group_views ON (C1: the history
// that existed before the feature never floods the counter, and a message that arrived after it stays unread however much time passes). Only when the company has no such
// instant on record does it fall back to now - the group window.
func (h *InboxAPIHandler) unreadBaseline(f groupFlags) time.Time {
	if f.ViewsSince != nil {
		return f.ViewsSince.UTC()
	}
	return groupViewCutoff(h.clock(), h.groupWindow)
}

// capabilityDeriver returns the function that fills ConversationItem.Capabilities for the caller (conversationcontrol.CapabilitiesFor). "The caller may triage" is asked of the
// database ONCE per request (service.create, in the member or delegated context), and only when the obligations switch is ON; a failure to ask answers "no" (never a
// capability the server did not confirm).
func (h *InboxAPIHandler) capabilityDeriver(ctx context.Context, tc *tenancydomain.TenantContext, f groupFlags) func(ConversationItem) *conversationcontrol.Capabilities {
	triage := false
	if f.Obligations && tc != nil && tc.ActorID != uuid.Nil {
		ok, err := tenancyadapters.ActorHasPermission(ctx, platformdb.QuerierFromContext(ctx, h.pool), tc.TenantID, tc.ActorID, "service.create")
		triage = err == nil && ok
	}
	return func(it ConversationItem) *conversationcontrol.Capabilities {
		c := conversationcontrol.CapabilitiesFor(it.ConversationKind, f.Lifecycle, triage, it.GroupAccountID != nil)
		return &c
	}
}
