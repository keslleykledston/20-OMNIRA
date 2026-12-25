package adapters

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/conversationcontrol"
	"github.com/omnira/omnira/internal/hub/domain"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// Per-row group operations of the HUB's list (group-operations F8/B2): the same facts the tenant inbox gives (capabilities, the caller's own unread count, the open reply
// obligations) with the same rules, for a Hub agent: the REAL user's read cursor (never a delegate's identity), the company's own switches (a company with a switch OFF is
// described exactly as before it existed), the agent's delegated permissions for triage (delegated_permissions: only what the contract and the grant carry).
//
// No N+1: ONE query for the companies of the page (switches and the agent's triage right) and ONE for the rows of the page, joining conversations / wa_groups / the cursor and
// probing messages and obligations per row through correlated subqueries (21 rows for the unread, 100 for the obligations at most). Everything runs in the caller's own session, so a row the caller may not read simply
// has no answer (and keeps the projection's values).

// CompanyGroupOps is what one company's switches say for this caller.
type CompanyGroupOps struct {
	Views       bool // inbox_group_views
	Obligations bool // group_reply_obligations
	Lifecycle   bool // group_lifecycle_policy
	Triage      bool // the agent holds service.create through the hub's grant for this company
}

// ItemGroupOps is what the page's row says for this caller.
type ItemGroupOps struct {
	Capabilities conversationcontrol.Capabilities
	Unread       *int // the caller's own count (capped at 20 in the Hub: see hubUnreadCap); nil while the company's inbox_group_views is OFF
	UnreadCapped bool
	Obligations  *int // open reply obligations (capped at 99); nil while the company's group_reply_obligations is OFF
}

// The caps of the two probes. The UNREAD probe is capped lower than the company's inbox (20, not 99): every message row it reads is checked against the Hub's own row-level rules
// (measured at ~11 ms per row on a warm dataset, docs of F8/B2), so a page of 50 groups with a long backlog must not read 100 rows each. "20+" is all a badge needs.
const (
	hubUnreadCap     = 20
	hubObligationCap = 99
)

// inboxGroupOpsRowsSQL: ONE query for the rows of a page, keyed by the page's items (unnest), probing messages (21 rows at most) and obligations (100 at most) per row through correlated subqueries. $1 item ids, $2 tenant ids, $3 conversation ids, $4 the caller, $5 the unread baseline, $6/$7 per-row switches (inbox_group_views / group_reply_obligations).
const inboxGroupOpsRowsSQL = `
		SELECT k.item_id, c.tenant_id, c.conversation_kind, wg.account_id IS NOT NULL,
		       CASE WHEN k.views THEN (SELECT count(*) FROM (SELECT 1 FROM messages um
		            WHERE um.tenant_id = c.tenant_id AND um.conversation_id = c.id AND um.direction = 'inbound' AND NOT um.private
		              AND (um.created_at, um.id) > (COALESCE(rc.last_read_at, group_ops_flag_since(c.tenant_id, 'inbox_group_views'), $5::timestamptz), COALESCE(rc.last_read_message_id, '00000000-0000-0000-0000-000000000000'::uuid))
		            LIMIT 21) x) END,
		       CASE WHEN k.obligs THEN (SELECT count(*) FROM (SELECT 1 FROM group_reply_obligations o
		            WHERE c.conversation_kind = 'group' AND o.tenant_id = c.tenant_id AND o.conversation_id = c.id AND o.status = 'open' LIMIT 100) y) END
		FROM unnest($1::uuid[], $2::uuid[], $3::uuid[], $6::bool[], $7::bool[]) AS k(item_id, tenant_id, conversation_id, views, obligs)
		JOIN conversations c ON c.tenant_id = k.tenant_id AND c.id = k.conversation_id
		LEFT JOIN wa_groups wg ON wg.tenant_id = c.tenant_id AND wg.id = c.wa_group_id
		LEFT JOIN conversation_read_cursors rc ON rc.tenant_id = c.tenant_id AND rc.conversation_id = c.id AND rc.user_id = $4`

// InboxGroupOps answers for the items of ONE page. companies has an entry for every company of the page; rows only for the items the caller can read.
func (r *PostgresHubRepository) InboxGroupOps(ctx context.Context, hubID, actor uuid.UUID, items []*domain.HubInboxItem, baseline time.Time) (map[uuid.UUID]CompanyGroupOps, map[uuid.UUID]ItemGroupOps, error) {
	companies, rows := map[uuid.UUID]CompanyGroupOps{}, map[uuid.UUID]ItemGroupOps{}
	if len(items) == 0 {
		return companies, rows, nil
	}
	q := platformdb.QuerierFromContext(ctx, r.pool)
	seen := map[uuid.UUID]bool{}
	var tenants []uuid.UUID
	for _, it := range items {
		if !seen[it.TenantID] {
			seen[it.TenantID] = true
			tenants = append(tenants, it.TenantID)
		}
	}
	trs, err := q.Query(ctx, `SELECT t, group_ops_flag(t,'inbox_group_views'), group_ops_flag(t,'group_reply_obligations'), group_ops_flag(t,'group_lifecycle_policy'),
			'service.create' = ANY (delegated_permissions(t, $2, $3))
		FROM unnest($1::uuid[]) t`, tenants, actor, hubID)
	if err != nil {
		return nil, nil, err
	}
	for trs.Next() {
		var t uuid.UUID
		var c CompanyGroupOps
		if err := trs.Scan(&t, &c.Views, &c.Obligations, &c.Lifecycle, &c.Triage); err != nil {
			trs.Close()
			return nil, nil, err
		}
		companies[t] = c
	}
	trs.Close()
	if err := trs.Err(); err != nil {
		return nil, nil, err
	}

	var itemIDs, tenantIDs, convIDs []uuid.UUID
	var views, obligs []bool
	for _, it := range items {
		c := companies[it.TenantID]
		itemIDs, tenantIDs, convIDs = append(itemIDs, it.ID), append(tenantIDs, it.TenantID), append(convIDs, it.ConversationID)
		views, obligs = append(views, c.Views), append(obligs, c.Obligations)
	}
	rs, err := q.Query(ctx, inboxGroupOpsRowsSQL,
		itemIDs, tenantIDs, convIDs, actor, baseline, views, obligs)
	if err != nil {
		return nil, nil, err
	}
	defer rs.Close()
	for rs.Next() {
		var id, tenant uuid.UUID
		var kind string
		var hasAccount bool
		var unread, oblig *int64
		if err := rs.Scan(&id, &tenant, &kind, &hasAccount, &unread, &oblig); err != nil {
			return nil, nil, err
		}
		c := companies[tenant]
		out := ItemGroupOps{Capabilities: conversationcontrol.CapabilitiesFor(kind, c.Lifecycle, c.Obligations && c.Triage, hasAccount)}
		if unread != nil {
			n := int(*unread)
			if n > hubUnreadCap {
				n, out.UnreadCapped = hubUnreadCap, true
			}
			out.Unread = &n
		}
		if oblig != nil {
			n := int(*oblig)
			if n > hubObligationCap {
				n = hubObligationCap
			}
			out.Obligations = &n
		}
		rows[id] = out
	}
	return companies, rows, rs.Err()
}
