package adapters_test

import (
	"context"
	"flag"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// The integration runner executes `go test` in a container that does not forward the environment, so the gate is a test flag:
//
//	scripts/test-integration.sh "./internal/inbox/adapters/ -v -timeout 20m -run TestListViewsExplainSynthetic -args -explain-group-views -explain-conversations=50000"
var (
	explainGroupViews = flag.Bool("explain-group-views", false, "run the synthetic EXPLAIN of the list views (50k conversations, 500k messages)")
	explainAppRole    = flag.Bool("explain-app-role", false, "also run the plans as the application's role under RLS (slow: tens of seconds per plan at 50k conversations); the default runs them as the table owner (no RLS)")
	explainSize       = flag.Int("explain-conversations", 50000, "number of conversations of the synthetic EXPLAIN (a fifth are groups, 10 messages each)")
)

// Measurement, not a gate: EXPLAIN (ANALYZE, BUFFERS) of the list query (the shape of ListConversations: last valid message LATERAL, the unanswered-inbound probe, the
// window / pendency predicate, ORDER BY last message DESC, id DESC LIMIT 51) over a synthetic company, under the application's role and RLS. It runs only with
// -explain-group-views (it inserts 50k conversations and 500k messages; size with -explain-conversations), and prints the plans with -v.
func TestListViewsExplainSynthetic(t *testing.T) {
	if !*explainGroupViews {
		t.Skip("pass -args -explain-group-views to run the synthetic EXPLAIN")
	}
	n := *explainSize
	e := newKindEnv(t)
	tenant := e.tenant()
	user := e.member(tenant, "tenant_admin")
	conn := e.connection(tenant)
	groups := n / 5
	privates := n - groups
	ctx := context.Background()
	c, err := e.seed.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	run := func(sql string, args ...any) {
		t.Helper()
		if _, err := c.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	run(`SET session_replication_role = replica`) // synthetic load only: no per-row triggers
	run(`INSERT INTO contacts(id,tenant_id,display_name,phone_e164)
	     SELECT uuid_generate_v4(), $1, 'Contato '||g, '+55'||lpad((9000000000+g)::text,11,'0') FROM generate_series(1,$2) g`, tenant, privates)
	run(`INSERT INTO wa_groups(id,tenant_id,channel_connection_id,provider_group_id,name,enabled,reading_state)
	     SELECT uuid_generate_v4(), $1, $2, '1203650'||lpad(g::text,10,'0')||'@g.us', 'Grupo '||g, true, 'enabled' FROM generate_series(1,$3) g`, tenant, conn.ID, groups)
	run(`INSERT INTO conversations(id,tenant_id,contact_id,channel_connection_id,status,conversation_kind,created_at)
	     SELECT uuid_generate_v4(), tenant_id, id, $2, 'open', 'customer_service', now() - interval '60 days' FROM contacts WHERE tenant_id=$1`, tenant, conn.ID)
	run(`INSERT INTO conversations(id,tenant_id,wa_group_id,channel_connection_id,status,conversation_kind,title,created_at)
	     SELECT uuid_generate_v4(), tenant_id, id, channel_connection_id, 'open', 'group', name, now() - interval '60 days' FROM wa_groups WHERE tenant_id=$1`, tenant)
	// 10 messages per conversation spread over 30 days; a fifth of the groups and a quarter of the privates were active in the last day
	run(`INSERT INTO messages(tenant_id,conversation_id,direction,message_type,body,status,created_at)
	     SELECT c.tenant_id, c.id, CASE WHEN m % 3 = 0 THEN 'outbound' ELSE 'inbound' END, 'text', 'x', CASE WHEN m % 3 = 0 THEN 'sent' ELSE 'received' END,
	            now() - (CASE WHEN (row_number() OVER (PARTITION BY c.conversation_kind ORDER BY c.id) % CASE c.conversation_kind WHEN 'group' THEN 5 ELSE 4 END) = 0 THEN random()*interval '20 hours' ELSE interval '1 day' + random()*interval '29 days' END)
	                    - (m * interval '1 minute')
	     FROM conversations c CROSS JOIN generate_series(1,10) m WHERE c.tenant_id=$1`, tenant)
	run(`ANALYZE conversations`)
	run(`ANALYZE messages`)
	run(`ANALYZE contacts`)
	run(`RESET session_replication_role`)
	run(`INSERT INTO tenant_entitlements(tenant_id,capability,enabled) VALUES($1,'inbox_group_views',true)`, tenant)

	const base = `
	SELECT c.id, COALESCE(lm.created_at,c.created_at) AS activity, w.since
	FROM conversations c
	LEFT JOIN contacts co ON co.id=c.contact_id AND co.tenant_id=c.tenant_id
	LEFT JOIN LATERAL (SELECT m.direction,m.message_type,m.body,m.created_at FROM messages m
		WHERE m.tenant_id=c.tenant_id AND m.conversation_id=c.id AND NOT m.private
		ORDER BY m.created_at DESC,m.id DESC LIMIT 1) lm ON true
	LEFT JOIN LATERAL (SELECT min(m.created_at) AS since FROM messages m
		WHERE lm.direction='inbound' AND m.tenant_id=c.tenant_id AND m.conversation_id=c.id AND m.direction='inbound'
		  AND m.created_at > COALESCE((SELECT max(o.created_at) FROM messages o
		        WHERE o.tenant_id=c.tenant_id AND o.conversation_id=c.id AND o.direction='outbound' AND o.status<>'failed' AND NOT o.private),'-infinity'::timestamptz)) w ON true
	WHERE c.tenant_id=$1 AND c.status='open' AND c.conversation_kind <> 'internal' AND (co.kind IS NULL OR co.kind <> 'spam')`
	const order = ` ORDER BY COALESCE(lm.created_at,c.created_at) DESC, c.id DESC LIMIT 51`
	cutoff := time.Now().Add(-24 * time.Hour)
	for _, q := range []struct{ name, where string }{
		{"no view (today's list)", ""},
		{"view=all", ` AND (c.conversation_kind IS DISTINCT FROM 'group' OR COALESCE(lm.created_at,c.created_at) >= $2 OR w.since IS NOT NULL)`},
		{"view=group", ` AND c.conversation_kind = 'group'`},
		{"view=private", ` AND c.conversation_kind IS DISTINCT FROM 'group'`},
	} {
		args := []any{tenant}
		if strings.Contains(q.where, "$2") {
			args = append(args, cutoff)
		}
		var plan []string
		explain := func(querier platformdb.Querier, sc context.Context) error {
			_, _ = querier.Exec(sc, `SELECT set_config('jit','off',true)`)
			rows, err := querier.Query(sc, `EXPLAIN (ANALYZE, BUFFERS, COSTS OFF, TIMING OFF) `+base+q.where+order, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					return err
				}
				plan = append(plan, line)
			}
			return rows.Err()
		}
		var err error
		role := "table owner, no RLS"
		if *explainAppRole {
			role = "application role, RLS"
			err = platformdb.WithTenantSession(ctx, e.app, user, false, func(sc context.Context) error {
				return explain(platformdb.QuerierFromContext(sc, e.app), sc)
			})
		} else {
			tx, terr := e.seed.Begin(ctx)
			if terr != nil {
				t.Fatal(terr)
			}
			err = explain(tx, ctx)
			_ = tx.Rollback(ctx)
		}
		if err != nil {
			t.Fatalf("%s: %v", q.name, err)
		}
		t.Logf("== %s (%d conversations, %d groups; %s)\n%s", q.name, n, groups, role, strings.Join(plan, "\n"))
	}
	_ = uuid.Nil
}
