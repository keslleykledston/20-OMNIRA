package adapters_test

// RLS cost benchmark (owner item 7, ADR-0061 consequence "custo das funções por linha nas tabelas de serviço não medido").
// Runs only with OMNIRA_RLS_BENCH=1 on the disposable integration database (scripts/test-integration-one.sh). Every
// measured number goes through the APPLICATION role under RLS (enforce mode), through the real HTTP handler and
// authorization middleware where there is one. The table owner (which bypasses RLS) is used ONLY as the reference that
// isolates what the policies cost on the same plan input; it is never reported as the product's performance.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
	"github.com/omnira/omnira/internal/testhelpers"
)

var execTimeRE = regexp.MustCompile(`Execution Time: ([0-9.]+) ms`)

func TestRLSCostOnRepresentativeVolumes(t *testing.T) {
	if os.Getenv("OMNIRA_RLS_BENCH") != "1" {
		t.Skip("benchmark: set OMNIRA_RLS_BENCH=1")
	}
	seedURL, appURL := testhelpers.RequireIntegrationDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	seed, err := pgxpool.New(ctx, seedURL)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Close()
	app, err := pgxpool.New(ctx, appURL)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := seed.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%.120s: %v", q, err)
		}
	}

	const (
		convs      = 20000 // private conversations per tenant (half open)
		msgsPer    = 10    // messages per private conversation  -> 200 000 per tenant
		groups     = 30    // WhatsApp groups with an open group conversation
		groupMsgs  = 3000  // messages per group conversation      ->  90 000 per tenant
		sessionsOf = 2     // one service session per this many private conversations
	)
	var roleAgent, roleSup uuid.UUID
	if err := seed.QueryRow(ctx, `SELECT id FROM roles WHERE key='tenant_agent' AND tenant_id IS NULL`).Scan(&roleAgent); err != nil {
		t.Fatal(err)
	}
	if err := seed.QueryRow(ctx, `SELECT id FROM roles WHERE key='tenant_supervisor' AND tenant_id IS NULL`).Scan(&roleSup); err != nil {
		t.Fatal(err)
	}
	type tn struct {
		id, conn, agent, sup, privateConv, groupConv uuid.UUID
	}
	var tenants []tn
	start := time.Now()
	for i := 0; i < 2; i++ { // two tenants of the same size: isolation is paid on a shared table
		x := tn{id: uuid.New(), conn: uuid.New(), agent: uuid.New(), sup: uuid.New()}
		exec(`INSERT INTO tenants(id,legal_name,status) VALUES($1,$2,'active')`, x.id, "bench "+x.id.String())
		for _, u := range []uuid.UUID{x.agent, x.sup} {
			exec(`INSERT INTO users(id,external_subject,email,status) VALUES($1,$2,$3,'active')`, u, u, u.String()+"@invalid")
		}
		exec(`INSERT INTO memberships(tenant_id,user_id,role_id,status) VALUES($1,$2,$3,'active'),($1,$4,$5,'active')`, x.id, x.agent, roleAgent, x.sup, roleSup)
		exec(`INSERT INTO queues(tenant_id,name,mode,is_default) VALUES($1,'Default','round_robin',true)`, x.id)
		exec(`INSERT INTO channel_connections(id,tenant_id,channel,provider,provider_kind,external_number_id,status) VALUES($1,$2,'whatsapp','waha','unofficial',$3,'active')`, x.conn, x.id, x.conn.String())
		exec(`INSERT INTO contacts(tenant_id,display_name,phone_e164) SELECT $1,'C'||g,'+55'||(9300000000+g)::text FROM generate_series(1,$2) g`, x.id, convs)
		exec(`INSERT INTO conversations(tenant_id,contact_id,channel_connection_id,status,created_at,updated_at)
		      SELECT $1, c.id, $2, CASE WHEN row_number() OVER (ORDER BY c.id) % 2 = 0 THEN 'open' ELSE 'closed' END,
		             now() - (row_number() OVER (ORDER BY c.id)) * interval '1 minute', now() - (row_number() OVER (ORDER BY c.id)) * interval '1 minute'
		      FROM contacts c WHERE c.tenant_id = $1`, x.id, x.conn)
		exec(`INSERT INTO messages(tenant_id,conversation_id,direction,message_type,body,status,created_at)
		      SELECT c.tenant_id, c.id, CASE WHEN g % 2 = 0 THEN 'inbound' ELSE 'outbound' END, 'text', 'mensagem '||g||' sobre internet lenta', 'received', c.created_at + g * interval '1 second'
		      FROM conversations c CROSS JOIN generate_series(1,$2) g WHERE c.tenant_id = $1`, x.id, msgsPer)
		exec(`INSERT INTO service_sessions(tenant_id,protocol,protocol_sequence,conversation_id,contact_id,status,opened_source)
		      SELECT c.tenant_id, 'AT-'||n, n, c.id, c.contact_id, 'open', 'finalize' -- bulk seed: the only source that skips the session-context check
		      FROM (SELECT c.*, row_number() OVER (ORDER BY c.id) n FROM conversations c WHERE c.tenant_id = $1 AND c.status='open') c WHERE c.n % $2 = 0`, x.id, sessionsOf/2)
		exec(`INSERT INTO wa_groups(tenant_id,channel_connection_id,provider_group_id,name,enabled,reading_state)
		      SELECT $1,$2,(120363000000000000+g)::text||'@g.us','Grupo '||g,true,'enabled' FROM generate_series(1,$3) g`, x.id, x.conn, groups)
		exec(`INSERT INTO conversations(tenant_id,wa_group_id,channel_connection_id,conversation_kind,title,status,automation_mode)
		      SELECT tenant_id, id, channel_connection_id, 'group', name, 'open', 'none' FROM wa_groups WHERE tenant_id = $1`, x.id)
		exec(`INSERT INTO messages(tenant_id,conversation_id,direction,message_type,body,status,created_at)
		      SELECT c.tenant_id, c.id, 'inbound', 'text', 'grupo msg '||g, 'received', now() - g * interval '1 second'
		      FROM conversations c CROSS JOIN generate_series(1,$2) g WHERE c.tenant_id = $1 AND c.conversation_kind = 'group'`, x.id, groupMsgs)
		if err := seed.QueryRow(ctx, `SELECT id FROM conversations WHERE tenant_id=$1 AND conversation_kind<>'group' AND status='open' ORDER BY updated_at DESC LIMIT 1`, x.id).Scan(&x.privateConv); err != nil {
			t.Fatal(err)
		}
		if err := seed.QueryRow(ctx, `SELECT id FROM conversations WHERE tenant_id=$1 AND conversation_kind='group' LIMIT 1`, x.id).Scan(&x.groupConv); err != nil {
			t.Fatal(err)
		}
		tenants = append(tenants, x)
		t.Cleanup(func() {
			bg := context.Background()
			_, _ = seed.Exec(bg, `DELETE FROM tenants WHERE id=$1`, x.id)
			_, _ = seed.Exec(bg, `DELETE FROM users WHERE id IN ($1,$2)`, x.agent, x.sup)
		})
	}
	exec(`ANALYZE contacts, conversations, messages, service_sessions, wa_groups`)
	var nMsg, nConv, nSess int
	_ = seed.QueryRow(ctx, `SELECT (SELECT count(*) FROM messages), (SELECT count(*) FROM conversations), (SELECT count(*) FROM service_sessions)`).Scan(&nMsg, &nConv, &nSess)
	t.Logf("seeded in %v: %d messages, %d conversations, %d service sessions in the database (2 tenants)", time.Since(start).Round(time.Second), nMsg, nConv, nSess)

	x := tenants[0]

	// ---- end-to-end through the real handler + authorization middleware, application role under RLS
	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(app), tenancyadapters.NewPostgresTenantRepository(app))
	h := inboxadapters.NewInboxAPIHandler(app)
	mux := http.NewServeMux()
	mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/conversations", tenancyadapters.AuthorizationMiddleware(app, authz)(http.HandlerFunc(h.ListConversations)))
	mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/messages", tenancyadapters.AuthorizationMiddleware(app, authz)(http.HandlerFunc(h.ListMessages)))
	timeHTTP := func(name string, user uuid.UUID, path string) {
		t.Helper()
		var d []time.Duration
		for i := 0; i < 25; i++ {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req = req.WithContext(authn.WithPrincipal(req.Context(), &authn.Principal{UserID: user, Subject: user.String()}))
			rec := httptest.NewRecorder()
			s := time.Now()
			mux.ServeHTTP(rec, req)
			d = append(d, time.Since(s))
			if rec.Code != 200 {
				t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
			}
		}
		sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
		t.Logf("HTTP %-48s p50=%7.1fms p95=%7.1fms", name, ms(d[len(d)/2]), ms(d[len(d)*95/100]))
	}
	base := "/api/v1/tenants/" + x.id.String() + "/inbox/conversations"
	timeHTTP("inbox list, agent, first page", x.agent, base+"?limit=50")
	timeHTTP("inbox list, supervisor (sees groups), first page", x.sup, base+"?limit=50")
	timeHTTP("inbox list, supervisor, status=open", x.sup, base+"?limit=50&status=open")
	timeHTTP("inbox list, supervisor, search", x.sup, base+"?limit=50&q=C1234")
	timeHTTP("messages of a private conversation, agent", x.agent, base+"/"+x.privateConv.String()+"/messages?limit=50")
	timeHTTP("messages of a group conversation, supervisor", x.sup, base+"/"+x.groupConv.String()+"/messages?limit=50")

	// ---- policy cost on the same statements: application role (RLS) vs table owner (reference, bypasses RLS)
	explainApp := func(user uuid.UUID, q string, args ...any) float64 {
		t.Helper()
		var out float64
		err := platformdb.WithTenantSession(ctx, app, user, false, func(sc context.Context) error {
			return parseExplain(sc, platformdb.QuerierFromContext(sc, app), q, args, &out)
		})
		if err != nil {
			t.Fatalf("explain (app): %v", err)
		}
		return out
	}
	explainOwner := func(q string, args ...any) float64 {
		t.Helper()
		var out float64
		if err := parseExplain(ctx, seed, q, args, &out); err != nil {
			t.Fatalf("explain (owner): %v", err)
		}
		return out
	}
	for _, c := range []struct {
		name string
		user uuid.UUID
		q    string
		args []any
	}{
		{"open conversations, newest 50", x.sup, `SELECT id FROM conversations WHERE tenant_id=$1 AND status='open' ORDER BY updated_at DESC LIMIT 50`, []any{x.id}},
		{"count open conversations (policy on every row)", x.sup, `SELECT count(*) FROM conversations WHERE tenant_id=$1 AND status='open'`, []any{x.id}},
		{"messages page, private conversation", x.agent, `SELECT id, body FROM messages WHERE tenant_id=$1 AND conversation_id=$2 ORDER BY created_at DESC LIMIT 50`, []any{x.id, x.privateConv}},
		{"messages page, group conversation", x.sup, `SELECT id, body FROM messages WHERE tenant_id=$1 AND conversation_id=$2 ORDER BY created_at DESC LIMIT 50`, []any{x.id, x.groupConv}},
		{"service session of a conversation", x.sup, `SELECT id FROM service_sessions WHERE tenant_id=$1 AND conversation_id=$2`, []any{x.id, x.privateConv}},
		{"count open service sessions (group guard per row)", x.sup, `SELECT count(*) FROM service_sessions WHERE tenant_id=$1 AND status='open'`, []any{x.id}},
		{"message search (body ILIKE), 50", x.sup, `SELECT id FROM messages WHERE tenant_id=$1 AND body ILIKE '%internet lenta%' LIMIT 50`, []any{x.id}},
	} {
		var appT, ownT []float64
		for i := 0; i < 7; i++ {
			appT = append(appT, explainApp(c.user, c.q, c.args...))
			ownT = append(ownT, explainOwner(c.q, c.args...))
		}
		a, o := median(appT), median(ownT)
		t.Logf("SQL  %-48s app(RLS)=%8.2fms owner=%8.2fms overhead=%+8.2fms", c.name, a, o, a-o)
	}
}

func parseExplain(ctx context.Context, q platformdb.Querier, sql string, args []any, out *float64) error {
	rows, err := q.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS) "+sql, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return err
		}
		if m := execTimeRE.FindStringSubmatch(line); m != nil {
			v, _ := strconv.ParseFloat(m[1], 64)
			*out = v
		}
	}
	if *out == 0 {
		return fmt.Errorf("no execution time in plan")
	}
	return rows.Err()
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func median(v []float64) float64 {
	sort.Float64s(v)
	return v[len(v)/2]
}
