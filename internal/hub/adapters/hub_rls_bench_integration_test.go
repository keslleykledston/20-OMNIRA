package adapters_test

// RLS cost benchmark of the DELEGATED (Hub agent) context (owner item 7; ADR-0062 G4 MEDIUM "the group guard calls actor_has_permission, which
// builds delegated_permissions, per row in the delegated context"). Sibling of internal/inbox/adapters/rls_bench_integration_test.go (same method,
// docs/perf/RLS-BENCHMARK.md "Hub delegado"). Runs only with OMNIRA_RLS_BENCH=1 on the disposable integration database:
//   OMNIRA_RLS_BENCH=1 VERBOSE=1 TIMEOUT=90m HUB_BENCH_COMPARE=1 HUB_BENCH_REPS=5 scripts/test-integration-one.sh ./internal/hub/adapters TestHubDelegatedRLSCost
// Every product number is the APPLICATION role under RLS with a signed session context (mode enforce in that script), through the real handlers
// and middleware (X-Omnira-Acting-As: hub:<id>). The table owner (bypasses RLS) is printed only as the reference of the same plan input.
// With the server started with track_functions=all (PG_ARGS="-c track_functions=all"), a diagnostic block prints which functions run per row;
// that run is for breakdown only, never for the numbers (tracking adds its own cost).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	hubadapters "github.com/omnira/omnira/internal/hub/adapters"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
	"github.com/omnira/omnira/internal/testhelpers"
)

var hbExecTimeRE = regexp.MustCompile(`Execution Time: ([0-9.]+) ms`)

func TestHubDelegatedRLSCost(t *testing.T) {
	if os.Getenv("OMNIRA_RLS_BENCH") != "1" {
		t.Skip("benchmark: set OMNIRA_RLS_BENCH=1")
	}
	seedURL, appURL := testhelpers.RequireIntegrationDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 85*time.Minute)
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
			t.Fatalf("%.140s: %v", q, err)
		}
	}
	var mode string
	_ = seed.QueryRow(ctx, `SELECT mode FROM session_ctx_mode`).Scan(&mode)
	var trackFns string
	_ = seed.QueryRow(ctx, `SELECT current_setting('track_functions')`).Scan(&trackFns)
	t.Logf("session context mode: %s; track_functions: %s", mode, trackFns)

	// An ISP / outsourcing hub: one hub serving 4 companies; per company 4 queues (sectors), 10 000 private conversations (half open, spread over
	// the queues), 10 messages each, one service session per 2 open conversations, 20 enabled WhatsApp groups with an open conversation (spread over
	// the queues) and 1 500 messages each, and one service session per group conversation. The Hub projection (hub_inbox_items) holds every
	// conversation. Totals: 4 x (100 000 + 30 000) = 520 000 messages, 40 080 conversations.
	const (
		nTenants  = 4
		convs     = 10000
		msgsPer   = 10
		groups    = 20
		groupMsgs = 1500
	)
	baseKeys := []string{"conversation.read", "conversation.reply", "conversation.claim", "contact.read", "media.read", "service.read", "service.create", "service.update"}
	grpKeys := append(append([]string{}, baseKeys...), "group.read")
	role := func(key string) uuid.UUID {
		var id uuid.UUID
		if err := seed.QueryRow(ctx, `SELECT id FROM roles WHERE key=$1 AND tenant_id IS NULL`, key).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	roleSup, roleAgent, roleHubAgent := role("tenant_supervisor"), role("tenant_agent"), role("hub_agent")

	hub := uuid.New()
	exec(`INSERT INTO service_hubs (id, name) VALUES ($1, $2)`, hub, "Bench Hub "+hub.String()[:8])
	newUser := func(name string) uuid.UUID {
		u := uuid.New()
		exec(`INSERT INTO users(id,external_subject,email,status) VALUES($1,$2,$3,'active')`, u, name+"-"+u.String(), u.String()+"@invalid")
		return u
	}
	dGrp, dNoGrp := newUser("hub-agent-groups"), newUser("hub-agent-no-groups")
	exec(`INSERT INTO hub_memberships (hub_id, user_id, role_id) VALUES ($1,$2,$4),($1,$3,$4)`, hub, dGrp, dNoGrp, roleHubAgent)
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = seed.Exec(bg, `DELETE FROM service_hubs WHERE id=$1`, hub)
	})

	type tn struct {
		id, conn, contract, grantGrp, grantNoGrp, sup, agent uuid.UUID
		queues                                               []uuid.UUID
		privateConv, groupConv                               uuid.UUID
	}
	var tenants []tn
	start := time.Now()
	for i := 0; i < nTenants; i++ {
		x := tn{id: uuid.New(), conn: uuid.New(), contract: uuid.New(), grantGrp: uuid.New(), grantNoGrp: uuid.New()}
		exec(`INSERT INTO tenants(id,legal_name,status) VALUES($1,$2,'active')`, x.id, fmt.Sprintf("ISP %d %s", i, x.id.String()[:8]))
		x.sup, x.agent = newUser("sup"), newUser("agent")
		exec(`INSERT INTO memberships(tenant_id,user_id,role_id,status) VALUES($1,$2,$3,'active'),($1,$4,$5,'active')`, x.id, x.sup, roleSup, x.agent, roleAgent)
		for j, name := range []string{"Suporte", "Financeiro", "Comercial", "Cobranca"} {
			q := uuid.New()
			exec(`INSERT INTO queues(id,tenant_id,name,mode,is_default) VALUES($1,$2,$3,'round_robin',$4)`, q, x.id, name, j == 0)
			x.queues = append(x.queues, q)
		}
		exec(`INSERT INTO channel_connections(id,tenant_id,channel,provider,provider_kind,external_number_id,status) VALUES($1,$2,'whatsapp','waha','unofficial',$3,'active')`, x.conn, x.id, x.conn.String())
		exec(`INSERT INTO contacts(tenant_id,display_name,phone_e164) SELECT $1,'C'||g,'+55'||(9300000000+$3::bigint*100000+g)::text FROM generate_series(1,$2) g`, x.id, convs, i)
		exec(`INSERT INTO conversations(tenant_id,contact_id,channel_connection_id,queue_id,status,created_at,updated_at)
		      SELECT $1, c.id, $2, ($3::uuid[])[1 + (n % 4)], CASE WHEN n % 2 = 0 THEN 'open' ELSE 'closed' END,
		             now() - n * interval '1 minute', now() - n * interval '1 minute'
		      FROM (SELECT c.id, row_number() OVER (ORDER BY c.id) n FROM contacts c WHERE c.tenant_id = $1) c`, x.id, x.conn, x.queues)
		exec(`INSERT INTO messages(tenant_id,conversation_id,direction,message_type,body,status,created_at)
		      SELECT c.tenant_id, c.id, CASE WHEN g % 2 = 0 THEN 'inbound' ELSE 'outbound' END, 'text', 'mensagem '||g||' sobre internet lenta', 'received', c.created_at + g * interval '1 second'
		      FROM conversations c CROSS JOIN generate_series(1,$2) g WHERE c.tenant_id = $1`, x.id, msgsPer)
		exec(`INSERT INTO service_sessions(tenant_id,protocol,protocol_sequence,conversation_id,contact_id,queue_id,status,opened_source)
		      SELECT c.tenant_id, 'AT-'||n, n, c.id, c.contact_id, c.queue_id, 'open', 'finalize' -- bulk seed: the only source that skips the session-context check
		      FROM (SELECT c.*, row_number() OVER (ORDER BY c.id) n FROM conversations c WHERE c.tenant_id = $1 AND c.status='open') c WHERE c.n % 2 = 0`, x.id)
		exec(`INSERT INTO wa_groups(tenant_id,channel_connection_id,provider_group_id,name,enabled,reading_state)
		      SELECT $1,$2,(120363000000000000+$4::bigint*1000+g)::text||'@g.us','Grupo '||g,true,'enabled' FROM generate_series(1,$3) g`, x.id, x.conn, groups, i)
		exec(`INSERT INTO conversations(tenant_id,wa_group_id,channel_connection_id,conversation_kind,title,status,automation_mode,queue_id)
		      SELECT tenant_id, id, channel_connection_id, 'group', name, 'open', 'none', ($2::uuid[])[1 + (row_number() OVER (ORDER BY id) % 4)]::uuid
		      FROM wa_groups WHERE tenant_id = $1`, x.id, x.queues)
		exec(`INSERT INTO messages(tenant_id,conversation_id,direction,message_type,body,status,created_at)
		      SELECT c.tenant_id, c.id, 'inbound', 'text', 'grupo msg '||g, 'received', now() - g * interval '1 second'
		      FROM conversations c CROSS JOIN generate_series(1,$2) g WHERE c.tenant_id = $1 AND c.conversation_kind = 'group'`, x.id, groupMsgs)
		exec(`INSERT INTO service_sessions(tenant_id,protocol,protocol_sequence,conversation_id,queue_id,status,opened_source)
		      SELECT c.tenant_id, 'GR-'||n, 100000 + n, c.id, c.queue_id, 'open', 'finalize'
		      FROM (SELECT c.*, row_number() OVER (ORDER BY c.id) n FROM conversations c WHERE c.tenant_id = $1 AND c.conversation_kind='group') c`, x.id)
		// the contract: every queue (mode A), ceiling with group.read; two grants: with and without group.read
		exec(`INSERT INTO hub_tenant_service_contracts (id, hub_id, tenant_id, valid_from, service_scope, delegable_permissions)
		      VALUES ($1,$2,$3, now() - interval '1 day', '{"queues":"all"}', $4)`, x.contract, hub, x.id, grpKeys)
		exec(`INSERT INTO effective_access_grants (id, hub_id, user_id, tenant_id, service_contract_id, valid_from, permissions)
		      VALUES ($1,$2,$3,$4,$5, now() - interval '1 day', $6), ($7,$2,$8,$4,$5, now() - interval '1 day', $9)`,
			x.grantGrp, hub, dGrp, x.id, x.contract, grpKeys, x.grantNoGrp, dNoGrp, baseKeys)
		exec(`INSERT INTO hub_inbox_items (hub_id, tenant_id, conversation_id, queue_id, customer_name, status, last_activity_at, unread_count)
		      SELECT $1, c.tenant_id, c.id, c.queue_id, COALESCE(ct.display_name, c.title, ''), c.status, c.created_at,
		             CASE WHEN c.status = 'open' AND (c.wa_group_id IS NOT NULL OR row_number() OVER (ORDER BY c.id) % 3 = 0) THEN 1 ELSE 0 END
		      FROM conversations c LEFT JOIN contacts ct ON ct.id = c.contact_id WHERE c.tenant_id = $2`, hub, x.id)
		// the private conversation (open, first queue, with a session) and the group conversation (first queue) the reads target
		if err := seed.QueryRow(ctx, `SELECT c.id FROM conversations c JOIN service_sessions s ON s.tenant_id = c.tenant_id AND s.conversation_id = c.id
			WHERE c.tenant_id=$1 AND c.wa_group_id IS NULL AND c.status='open' AND c.queue_id=$2 ORDER BY c.updated_at DESC LIMIT 1`, x.id, x.queues[0]).Scan(&x.privateConv); err != nil {
			t.Fatal(err)
		}
		if err := seed.QueryRow(ctx, `SELECT id FROM conversations WHERE tenant_id=$1 AND conversation_kind='group' AND queue_id=$2 LIMIT 1`, x.id, x.queues[0]).Scan(&x.groupConv); err != nil {
			t.Fatal(err)
		}
		tenants = append(tenants, x)
		t.Cleanup(func() {
			bg := context.Background()
			_, _ = seed.Exec(bg, `DELETE FROM tenants WHERE id=$1`, x.id)
			_, _ = seed.Exec(bg, `DELETE FROM users WHERE id IN ($1,$2)`, x.sup, x.agent)
		})
	}
	t.Cleanup(func() { _, _ = seed.Exec(context.Background(), `DELETE FROM users WHERE id IN ($1,$2)`, dGrp, dNoGrp) })
	exec(`ANALYZE contacts, conversations, messages, service_sessions, wa_groups, memberships, role_permissions, hub_inbox_items,
	      effective_access_grants, hub_tenant_service_contracts, hub_memberships`)
	var nMsg, nConv, nSess, nItems int
	_ = seed.QueryRow(ctx, `SELECT (SELECT count(*) FROM messages), (SELECT count(*) FROM conversations), (SELECT count(*) FROM service_sessions), (SELECT count(*) FROM hub_inbox_items)`).Scan(&nMsg, &nConv, &nSess, &nItems)
	t.Logf("seeded in %v: %d messages, %d conversations, %d service sessions, %d hub inbox items (%d tenants, 1 hub)", time.Since(start).Round(time.Second), nMsg, nConv, nSess, nItems, nTenants)

	x := tenants[0]
	listed := func() string {
		return fmt.Sprintf(`{"queues":"listed","queue_ids":["%s","%s"]}`, x.queues[0], x.queues[1])
	}
	setScope := func(scope string) {
		exec(`UPDATE hub_tenant_service_contracts SET service_scope = $2::jsonb WHERE id = $1`, x.contract, scope)
	}
	acting := "hub:" + hub.String()

	// ---- the real handlers + middleware, as mounted by httpserver (Delegable -> authn stand-in -> AuthorizationMiddleware -> handler)
	tenancyadapters.EnableDelegatedServing(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false) })
	inbox := inboxadapters.NewInboxAPIHandler(app).WithGroupConversations(true)
	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(app), tenancyadapters.NewPostgresTenantRepository(app))
	session := tenancyadapters.AuthorizationMiddleware(app, authz)
	who := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if u, err := uuid.Parse(r.Header.Get("X-Test-User")); err == nil {
				r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{UserID: u, Subject: u.String()}))
			}
			next.ServeHTTP(rw, r)
		})
	}
	const t0 = "/api/v1/tenants/{tenant_id}"
	mux := http.NewServeMux()
	mux.Handle("GET "+t0+"/inbox/conversations", tenancyadapters.Delegable("conversation.read", who(session(http.HandlerFunc(inbox.ListConversations)))))
	mux.Handle("GET "+t0+"/inbox/conversations/{conversation_id}/messages", tenancyadapters.Delegable("conversation.read", who(session(http.HandlerFunc(inbox.ListMessages)))))
	mux.Handle("GET "+t0+"/inbox/conversations/{conversation_id}/timeline", tenancyadapters.Delegable("conversation.read", who(session(http.HandlerFunc(inbox.ListTimeline)))))
	mux.Handle("GET /api/v1/me/operations", who(tenancyadapters.UserSessionMiddleware(app)(http.HandlerFunc(hubadapters.NewHTTPHandler(app).ListMyOperations))))
	get := func(user uuid.UUID, path, act string) (int, string, time.Duration) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Test-User", user.String())
		if act != "" {
			req.Header.Set("X-Omnira-Acting-As", act)
		}
		rec := httptest.NewRecorder()
		s := time.Now()
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String(), time.Since(s)
	}
	reps, sqlReps := hbEnvInt("HUB_BENCH_REPS", 15), hbEnvInt("HUB_BENCH_SQL_REPS", 5)
	timeHTTP := func(name string, user uuid.UUID, act, path string, want int) {
		t.Helper()
		for i := 0; i < 1; i++ { // warm-up, not counted (the first request of a subject pays cold caches)
			get(user, path, act)
		}
		var d []time.Duration
		for i := 0; i < reps; i++ {
			code, body, el := get(user, path, act)
			if !hbAnswered(code, body, want) {
				t.Fatalf("%s: got %d want %d: %.200s", name, code, want, body)
			}
			d = append(d, el)
		}
		sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
		t.Logf("HTTP %-66s p50=%8.1fms p95=%8.1fms (%d)", name, hbMs(d[len(d)/2]), hbMs(d[len(d)*95/100]), want)
	}
	nextCursor := func(user uuid.UUID, act, path string) string {
		t.Helper()
		code, body, _ := get(user, path, act)
		if code != 200 {
			t.Fatalf("cursor probe %s: %d %.200s", path, code, body)
		}
		var page struct {
			NextCursor string `json:"next_cursor"`
		}
		if err := json.Unmarshal([]byte(body), &page); err != nil || page.NextCursor == "" {
			t.Fatalf("no next_cursor on %s: %v %.200s", path, err, body)
		}
		return page.NextCursor
	}
	base := "/api/v1/tenants/" + x.id.String() + "/inbox/conversations"
	type subject struct {
		name string
		user uuid.UUID
		act  string
		grp  bool // sees group conversations
	}
	sup := subject{"member supervisor", x.sup, "", true}
	agt := subject{"member agent", x.agent, "", true}
	hg := subject{"hub delegate +group.read", dGrp, acting, true}
	hn := subject{"hub delegate -group.read", dNoGrp, acting, false}

	httpSuite := func(phase string, subs []subject) {
		for _, s := range subs {
			p := phase + ", " + s.name
			timeHTTP(p+": list first page", s.user, s.act, base+"?limit=50", 200)
			cur := nextCursor(s.user, s.act, base+"?limit=50")
			timeHTTP(p+": list page 2 (cursor)", s.user, s.act, base+"?limit=50&cursor="+cur, 200)
			timeHTTP(p+": list queue filter (Suporte)", s.user, s.act, base+"?limit=50&queue="+x.queues[0].String(), 200)
			timeHTTP(p+": list search q=C1234", s.user, s.act, base+"?limit=50&q=C1234", 200)
			timeHTTP(p+": history status=closed", s.user, s.act, base+"?limit=50&status=closed", 200)
			timeHTTP(p+": list conversation_kind=group", s.user, s.act, base+"?limit=50&conversation_kind=group", 200)
			timeHTTP(p+": messages, private conversation", s.user, s.act, base+"/"+x.privateConv.String()+"/messages?limit=50", 200)
			timeHTTP(p+": timeline, private conversation", s.user, s.act, base+"/"+x.privateConv.String()+"/timeline", 200)
			want := 200
			if !s.grp {
				want = hbEmpty // the route answers an empty page (the group's messages are invisible), as for any unknown conversation
			}
			timeHTTP(p+": messages, group conversation", s.user, s.act, base+"/"+x.groupConv.String()+"/messages?limit=50", want)
			if s.grp {
				gc := nextCursor(s.user, s.act, base+"/"+x.groupConv.String()+"/messages?limit=50")
				timeHTTP(p+": messages, group conversation page 2", s.user, s.act, base+"/"+x.groupConv.String()+"/messages?limit=50&cursor="+gc, 200)
			}
		}
	}
	opsSuite := func(phase string) {
		for _, s := range []subject{sup, hg, hn} {
			timeHTTP(phase+", "+s.name+": GET /me/operations?include=waiting,limited", s.user, "", "/api/v1/me/operations?include=waiting,limited", 200)
		}
	}

	// ---- EXPLAIN (ANALYZE, BUFFERS) as the application role, member session or delegated session (lock_served_tenant, the middleware's door)
	inSession := func(s subject, fn func(c context.Context, q platformdb.Querier)) {
		t.Helper()
		err := platformdb.WithTenantSession(ctx, app, s.user, false, func(c context.Context) error {
			q := platformdb.QuerierFromContext(c, app)
			if s.act != "" {
				var ok *bool
				if err := q.QueryRow(c, `SELECT lock_served_tenant($1,$2,$3)`, x.id, s.user, hub).Scan(&ok); err != nil {
					return err
				}
				if ok == nil || !*ok {
					return fmt.Errorf("could not enter the delegated context")
				}
			}
			fn(c, q)
			return nil
		})
		if err != nil {
			t.Fatalf("session %s: %v", s.name, err)
		}
	}
	explainAs := func(s subject, q string, args ...any) float64 {
		t.Helper()
		var out float64
		inSession(s, func(c context.Context, qq platformdb.Querier) {
			if err := hbParseExplain(c, qq, q, args, &out); err != nil {
				t.Fatalf("explain (%s): %v", s.name, err)
			}
		})
		return out
	}
	explainOwner := func(q string, args ...any) float64 {
		t.Helper()
		var out float64
		if err := hbParseExplain(ctx, seed, q, args, &out); err != nil {
			t.Fatalf("explain (owner): %v", err)
		}
		return out
	}
	type sqlCase struct {
		name, q string
		conv    uuid.UUID // $2 when set
	}
	sqlCases := []sqlCase{
		{"open conversations, newest 50", `SELECT id FROM conversations WHERE tenant_id=$1 AND status='open' ORDER BY updated_at DESC LIMIT 50`, uuid.Nil},
		{"count open conversations (policy per row)", `SELECT count(*) FROM conversations WHERE tenant_id=$1 AND status='open'`, uuid.Nil},
		{"count group conversations (group guard per row)", `SELECT count(*) FROM conversations WHERE tenant_id=$1 AND wa_group_id IS NOT NULL`, uuid.Nil},
		{"messages page, private conversation", `SELECT id, body FROM messages WHERE tenant_id=$1 AND conversation_id=$2 ORDER BY created_at DESC LIMIT 50`, x.privateConv},
		{"messages page, group conversation", `SELECT id, body FROM messages WHERE tenant_id=$1 AND conversation_id=$2 ORDER BY created_at DESC LIMIT 50`, x.groupConv},
		{"count messages of one group conversation (1 500 rows)", `SELECT count(*) FROM messages WHERE tenant_id=$1 AND conversation_id=$2`, x.groupConv},
		{"count group messages of the company (30 000 rows)", `SELECT count(*) FROM messages WHERE tenant_id=$1 AND in_group_conversation`, uuid.Nil},
		{"count open service sessions (group guard per row)", `SELECT count(*) FROM service_sessions WHERE tenant_id=$1 AND status='open'`, uuid.Nil},
		{"open service sessions, newest 50 (the list route's shape)", `SELECT id FROM service_sessions WHERE tenant_id=$1 AND status='open' ORDER BY opened_at DESC, id DESC LIMIT 50`, uuid.Nil},
		{"service session of a conversation (the panel)", `SELECT id FROM service_sessions WHERE tenant_id=$1 AND conversation_id=$2`, x.privateConv},
	}
	sqlSuite := func(phase string, subs []subject) {
		for _, c := range sqlCases {
			args := []any{x.id}
			if c.conv != uuid.Nil {
				args = append(args, c.conv)
			}
			var own []float64
			for i := 0; i < sqlReps; i++ {
				own = append(own, explainOwner(c.q, args...))
			}
			line := fmt.Sprintf("SQL  %-6s %-52s owner=%8.2fms", phase, c.name, hbMedian(own))
			for _, s := range subs {
				var v []float64
				for i := 0; i < sqlReps; i++ {
					v = append(v, explainAs(s, c.q, args...))
				}
				line += fmt.Sprintf(" | %s=%8.2fms", s.name, hbMedian(v))
			}
			t.Log(line)
		}
	}

	// ---- per-call cost of the helpers (generate_series of 10 000, argument depends on the row so nothing is folded or cached)
	const calls = 10000
	tArg := `(CASE WHEN g > 0 THEN $1::uuid END)`
	type fnCase struct{ name, pred string }
	fns := []fnCase{
		{"actor_has_permission(group.read)", `COALESCE(public.actor_has_permission(` + tArg + `, public.current_user_id(), 'group.read'), false)`},
		{"actor_has_permission(conversation.read)", `COALESCE(public.actor_has_permission(` + tArg + `, public.current_user_id(), 'conversation.read'), false)`},
		{"delegated_permissions(tenant, me, hub)", `cardinality(public.delegated_permissions(` + tArg + `, public.current_user_id(), $2::uuid)) >= 0`},
		{"group_conversation_readable(tenant)", `public.group_conversation_readable(` + tArg + `)`},
		{"group_conversation_access(tenant, queue, true)", `public.group_conversation_access(` + tArg + `, $3::uuid, true)`},
		{"has_active_hub_access(me, tenant, queue, hub, true)", `public.has_active_hub_access(public.current_user_id(), ` + tArg + `, $3::uuid, $2::uuid, true)`},
		{"service_conversation_visible (000154 acting scope)", `public.service_conversation_visible(` + tArg + `, '` + x.privateConv.String() + `'::uuid)`},
		{"has_active_membership (pre-existing tenant policy)", `public.has_active_membership(` + tArg + `, (SELECT public.current_user_id()))`},
	}
	fnSuite := func(phase string, subs []subject) {
		for _, s := range subs {
			bare := func() float64 {
				var v []float64
				for i := 0; i < 7; i++ {
					v = append(v, explainAs(s, `SELECT count(*) FROM generate_series(1,`+strconv.Itoa(calls)+`) g WHERE g > 0 AND $1::uuid IS NOT NULL AND $2::uuid IS NOT NULL AND $3::uuid IS NOT NULL`, x.id, hub, x.queues[0]))
				}
				return hbMedian(v)
			}()
			for _, f := range fns {
				var v []float64
				for i := 0; i < 7; i++ {
					v = append(v, explainAs(s, `SELECT count(*) FROM generate_series(1,`+strconv.Itoa(calls)+`) g WHERE `+f.pred+` AND $2::uuid IS NOT NULL AND $3::uuid IS NOT NULL`, x.id, hub, x.queues[0]))
				}
				m := hbMedian(v)
				t.Logf("FN   %-6s %-26s %-52s %8.2fms /%d = %7.2fus per call", phase, s.name, f.name, m-bare, calls, (m-bare)*1000/calls)
			}
		}
	}

	// ---- the SSE recheck of a delegated instance stream (sse.go delegatedStillHolds + refreshGroups), each its own short transaction as in production
	sseSuite := func(phase string) {
		for _, s := range []subject{hg, hn} {
			var cycle, visible []time.Duration
			for i := 0; i < 27; i++ {
				st := time.Now()
				if _, err := tenancyadapters.AuthorizeServing(ctx, app, s.user, x.id, hub, []string{"conversation.read"}); err != nil {
					t.Fatalf("recheck %s: %v", s.name, err)
				}
				if _, err := tenancyadapters.ServingScopeUnrestricted(ctx, app, s.user, x.id, hub); err != nil {
					t.Fatal(err)
				}
				readable, err := tenancyadapters.ServingGroupsReadable(ctx, app, s.user, x.id, hub)
				if err != nil || readable != s.grp {
					t.Fatalf("groups readable %s: %v %v", s.name, readable, err)
				}
				el := time.Since(st)
				st = time.Now()
				vis, err := tenancyadapters.ServingConversationVisible(ctx, app, s.user, x.id, hub, x.privateConv)
				if err != nil || !vis {
					t.Fatalf("conversation visible %s: %v %v", s.name, vis, err)
				}
				if i >= 2 {
					cycle, visible = append(cycle, el), append(visible, time.Since(st))
				}
			}
			sort.Slice(cycle, func(i, j int) bool { return cycle[i] < cycle[j] })
			sort.Slice(visible, func(i, j int) bool { return visible[i] < visible[j] })
			t.Logf("SSE  %-6s %-26s recheck cycle (authorize+scope+groups) p50=%6.2fms p95=%6.2fms | per-event visibility lookup p50=%6.2fms p95=%6.2fms",
				phase, s.name, hbMs(cycle[len(cycle)/2]), hbMs(cycle[len(cycle)*95/100]), hbMs(visible[len(visible)/2]), hbMs(visible[len(visible)*95/100]))
		}
	}

	// ---- diagnostic only (track_functions=all): which functions run, how often, for the statements that evaluate the group guard per row
	diagSuite := func() {
		if trackFns != "all" {
			return
		}
		for _, s := range []subject{sup, hg, hn} {
			for _, c := range []sqlCase{
				{"count group messages of the company", `SELECT count(*) FROM messages WHERE tenant_id=$1 AND in_group_conversation`, uuid.Nil},
				{"count open service sessions", `SELECT count(*) FROM service_sessions WHERE tenant_id=$1 AND status='open'`, uuid.Nil},
				{"count group conversations", `SELECT count(*) FROM conversations WHERE tenant_id=$1 AND wa_group_id IS NOT NULL`, uuid.Nil},
			} {
				inSession(s, func(cc context.Context, q platformdb.Querier) {
					snap := func() map[string][3]float64 {
						rows, err := q.Query(cc, `SELECT schemaname||'.'||funcname, calls, total_time, self_time FROM pg_stat_xact_user_functions`)
						if err != nil {
							t.Fatal(err)
						}
						defer rows.Close()
						m := map[string][3]float64{}
						for rows.Next() {
							var n string
							var calls int64
							var tot, self float64
							if err := rows.Scan(&n, &calls, &tot, &self); err != nil {
								t.Fatal(err)
							}
							m[n] = [3]float64{float64(calls), tot, self}
						}
						return m
					}
					before := snap()
					var plan []string
					rows, err := q.Query(cc, "EXPLAIN (ANALYZE, BUFFERS) "+c.q, x.id)
					if err != nil {
						t.Fatal(err)
					}
					for rows.Next() {
						var l string
						_ = rows.Scan(&l)
						plan = append(plan, l)
					}
					rows.Close()
					after := snap()
					type fs struct {
						n               string
						calls, tot, slf float64
					}
					var list []fs
					for n, a := range after {
						b := before[n]
						if a[0]-b[0] > 0 {
							list = append(list, fs{n, a[0] - b[0], a[1] - b[1], a[2] - b[2]})
						}
					}
					sort.Slice(list, func(i, j int) bool { return list[i].tot > list[j].tot })
					t.Logf("DIAG %s / %s:\n  %s", s.name, c.name, strings.Join(plan, "\n  "))
					for i, f := range list {
						if i == 12 {
							break
						}
						t.Logf("DIAG   fn %-48s calls=%7.0f total=%9.2fms self=%9.2fms", f.n, f.calls, f.tot, f.slf)
					}
				})
			}
		}
	}

	if code, body, _ := get(dNoGrp, base+"/"+uuid.New().String()+"/messages?limit=50", acting); true {
		t.Logf("probe: messages of a conversation that does not exist, delegate: %d %.80s", code, body)
	}
	// ======================= run (one subject at a time; phases: contract mode A "all", then B "listed" with 2 of 4 queues)
	setScope(`{"queues":"all"}`)
	// HUB_BENCH_COMPARE=1: same seed, same session: first the per-row guards (000224 rolled back), then 000224 applied again, then the full run.
	if os.Getenv("HUB_BENCH_COMPARE") == "1" {
		migration := func(suffix string) string {
			raw, err := os.ReadFile("../../../migrations/000224_group_guard_once_per_statement." + suffix + ".sql")
			if err != nil {
				t.Fatal(err)
			}
			return string(raw)
		}
		exec(migration("down"))
		t.Log("== BEFORE: 000224 rolled back (group guards per row)")
		httpSuite("before", []subject{sup, hg, hn})
		sqlSuite("before", []subject{sup, hg, hn})
		exec(migration("up"))
		t.Log("== AFTER: 000224 applied (group guards once per statement)")
	}
	httpSuite("all", []subject{sup, agt, hg, hn})
	opsSuite("all")
	sqlSuite("all", []subject{sup, hg, hn})
	fnSuite("all", []subject{sup, hg, hn})
	sseSuite("all")
	diagSuite()

	setScope(listed())
	httpSuite("listed", []subject{hg, hn})
	opsSuite("listed")
	sqlSuite("listed", []subject{hg, hn})
	fnSuite("listed", []subject{hg})
	sseSuite("listed")
	setScope(`{"queues":"all"}`)

	// ---- revocation: the next request after the change (committed) is refused; how long that request takes
	revoke := func(name, change, restore string, args []any, path string, want int) {
		// change and restore name only the parameters they use ($1 always, then $2 for the change and $3 for the restore, or $2 for both)
		changeArgs, restoreArgs := args, args
		if len(args) == 3 {
			changeArgs, restoreArgs = args[:2], []any{args[0], args[2]}
			restore = strings.ReplaceAll(restore, "$3", "$2")
		}
		var d []time.Duration
		var codes []int
		for i := 0; i < 5; i++ {
			if code, _, _ := get(dGrp, path, acting); code != 200 {
				t.Fatalf("%s: before the change got %d", name, code)
			}
			exec(change, changeArgs...)
			changed := time.Now()
			code, body, _ := get(dGrp, path, acting)
			d = append(d, time.Since(changed))
			codes = append(codes, code)
			exec(restore, restoreArgs...)
			if !hbAnswered(code, body, want) {
				t.Fatalf("%s: the next request answered %d, want %d", name, code, want)
			}
		}
		sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
		t.Logf("REVOKE %-58s next request refused (%d) in p50=%7.1fms max=%7.1fms (5 trials, codes %v)", name, want, hbMs(d[len(d)/2]), hbMs(d[len(d)-1]), codes)
	}
	grpMsgs := base + "/" + x.groupConv.String() + "/messages?limit=50"
	revoke("grant revoked -> inbox list", `UPDATE effective_access_grants SET status='revoked' WHERE id=$1`, `UPDATE effective_access_grants SET status='active' WHERE id=$1`,
		[]any{x.grantGrp}, base+"?limit=50", 404)
	revoke("grant revoked -> group messages", `UPDATE effective_access_grants SET status='revoked' WHERE id=$1`, `UPDATE effective_access_grants SET status='active' WHERE id=$1`,
		[]any{x.grantGrp}, grpMsgs, 404)
	revoke("group.read removed from the grant -> group messages", `UPDATE effective_access_grants SET permissions=$2 WHERE id=$1`, `UPDATE effective_access_grants SET permissions=$3 WHERE id=$1`,
		[]any{x.grantGrp, baseKeys, grpKeys}, grpMsgs, hbEmpty)
	revoke("group.read removed from the ceiling -> group messages", `UPDATE hub_tenant_service_contracts SET delegable_permissions=$2 WHERE id=$1`, `UPDATE hub_tenant_service_contracts SET delegable_permissions=$3 WHERE id=$1`,
		[]any{x.contract, baseKeys, grpKeys}, grpMsgs, hbEmpty)
	revoke("queue leaves the contract (listed) -> group messages", `UPDATE hub_tenant_service_contracts SET service_scope=$2::jsonb WHERE id=$1`, `UPDATE hub_tenant_service_contracts SET service_scope=$3::jsonb WHERE id=$1`,
		[]any{x.contract, fmt.Sprintf(`{"queues":"listed","queue_ids":["%s"]}`, x.queues[1]), `{"queues":"all"}`}, grpMsgs, hbEmpty)
	// the stream: the recheck refuses right after the revocation (the stream ends at its next recheck, every DelegatedRecheck - DatabaseTimeout)
	exec(`UPDATE effective_access_grants SET status='revoked' WHERE id=$1`, x.grantGrp)
	st := time.Now()
	_, rerr := tenancyadapters.AuthorizeServing(ctx, app, dGrp, x.id, hub, []string{"conversation.read"})
	t.Logf("REVOKE SSE recheck after grant revoked: refused=%v in %.1fms", rerr != nil, hbMs(time.Since(st)))
	exec(`UPDATE effective_access_grants SET status='active' WHERE id=$1`, x.grantGrp)
	if rerr == nil {
		t.Fatal("the stream recheck still admitted a revoked grant")
	}
}

func hbParseExplain(ctx context.Context, q platformdb.Querier, sql string, args []any, out *float64) error {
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
		if m := hbExecTimeRE.FindStringSubmatch(line); m != nil {
			v, _ := strconv.ParseFloat(m[1], 64)
			*out = v
		}
	}
	if *out == 0 {
		return fmt.Errorf("no execution time in plan")
	}
	return rows.Err()
}

// hbEmpty: "200 with an empty page" (what a reader gets for a conversation they cannot see on the messages route).
const hbEmpty = -200

func hbAnswered(code int, body string, want int) bool {
	if want == hbEmpty {
		return code == http.StatusOK && strings.Contains(body, `"count":0`)
	}
	return code == want
}

func hbEnvInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil && v > 0 {
		return v
	}
	return def
}

func hbMs(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func hbMedian(v []float64) float64 {
	sort.Float64s(v)
	return v[len(v)/2]
}
