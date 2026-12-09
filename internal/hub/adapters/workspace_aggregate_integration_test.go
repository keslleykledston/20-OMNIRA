package adapters_test

// Workspace "Todas as operações" (docs/product/W5-W6-PARITY.md): the aggregated list is the client reading GET /me/operations and then the
// EXISTING list of each operation with that operation's own acting value (one request = one tenant session = middleware + RLS), merging the
// pages. Nothing new authorizes anything. This file proves, on a real PostgreSQL with the application role and the real middleware + handlers,
// that the merge of everything the client can ask holds only what each operation authorizes: member operation (membership), delegated
// operation (hub -> contract -> grant, contract scope "listed"), contract "none", grant and membership revoked; with every filter the view
// offers (waiting, private/group, assigned, queue). The cost of 10 operations is measured by TestWorkspaceAggregateTenOperationsCost.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	hubadapters "github.com/omnira/omnira/internal/hub/adapters"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
)

// aggregateAPI mounts the two routes the aggregated view uses, as httpserver does (Delegable -> authn stand-in -> middleware -> handler).
type aggregateAPI struct{ h http.Handler }

func newAggregateAPI(w *world) *aggregateAPI {
	inbox := inboxadapters.NewInboxAPIHandler(w.app).WithGroupConversations(true)
	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(w.app), tenancyadapters.NewPostgresTenantRepository(w.app))
	session := tenancyadapters.AuthorizationMiddleware(w.app, authz)
	mux := http.NewServeMux()
	mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/conversations",
		tenancyadapters.Delegable("conversation.read", testUser(session(http.HandlerFunc(inbox.ListConversations)))))
	mux.Handle("GET /api/v1/me/operations", testUser(tenancyadapters.UserSessionMiddleware(w.app)(http.HandlerFunc(hubadapters.NewHTTPHandler(w.app).ListMyOperations))))
	return &aggregateAPI{h: mux}
}

func (a *aggregateAPI) get(user uuid.UUID, path, acting string) (int, []byte) {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("X-Test-User", user.String())
	if acting != "" {
		req.Header.Set("X-Omnira-Acting-As", acting)
	}
	rec := httptest.NewRecorder()
	a.h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

type aggOp struct {
	Key      string    `json:"key"`
	TenantID uuid.UUID `json:"tenant_id"`
	Acting   string    `json:"acting"`
	Limited  bool      `json:"limited"`
}

// aggregate does exactly what web/src/lib/workspaceAggregate.ts does: the operations, then each non-limited operation's list with its own
// acting value and the same query; returns conversation id -> operation key, and the operations whose list was refused.
func (a *aggregateAPI) aggregate(t *testing.T, user uuid.UUID, query string) (map[string]string, []string) {
	t.Helper()
	code, body := a.get(user, "/api/v1/me/operations?include=waiting,limited", "")
	if code != 200 {
		t.Fatalf("/me/operations: %d %s", code, body)
	}
	var ops []aggOp
	if err := json.Unmarshal(body, &ops); err != nil {
		t.Fatal(err)
	}
	seen, refused := map[string]string{}, []string{}
	for _, op := range ops {
		if op.Limited {
			continue
		}
		code, body := a.get(user, "/api/v1/tenants/"+op.TenantID.String()+"/inbox/conversations?limit=50"+query, op.Acting)
		if code != 200 {
			refused = append(refused, op.Key)
			continue
		}
		var page struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatal(err)
		}
		for _, it := range page.Items {
			if prev, dup := seen[it.ID]; dup && prev != op.Key {
				t.Errorf("conversation %s listed by two operations (%s, %s)", it.ID, prev, op.Key)
			}
			seen[it.ID] = op.Key
		}
	}
	return seen, refused
}

func TestWorkspaceAggregateShowsOnlyWhatEachOperationAuthorizes(t *testing.T) {
	g := newGroupConvWorld(t) // A: private q1 (conv A), q2 (A2), no queue (A0), group q1 (g.conv)
	w := g.world
	tenancyadapters.EnableDelegatedServing(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false) })
	api := newAggregateAPI(w)

	groupB := uuid.New()
	connB := w.channelConnection("B")
	waB := w.waGroup("B", connB, "120363000000000094@g.us", "Grupo B agregado", true)
	w.sys(func(ctx context.Context, q platformdb.Querier) {
		_, err := q.Exec(ctx, `INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, queue_id)
			VALUES ($1,$2,$3,$4,'group','Grupo B agregado',$5)`, groupB, w.tenant["B"], waB, connB, w.queue1["B"])
		w.must(err)
	})
	// C has more than its first conversation: whatever the contract says, none of it may appear
	contactC := uuid.New()
	w.exec(`INSERT INTO contacts (id, tenant_id, display_name, phone_e164) VALUES ($1, $2, 'Cliente C2', '+5511900000094')`, contactC, w.tenant["C"])
	convC2 := w.conversation(w.tenant["C"], contactC, nil)

	keys := []string{"conversation.read", "group.read"}
	person := w.hubAgent("aggregate")
	w.directMember(person, "B")    // own operation B
	w.ceiling("A", keys...)        // delegated operation A, contract "listed" with q1 only
	grantA := w.grant(person, "A") //
	w.grantKeys(grantA, keys...)   //
	w.ceiling("C", keys...)        // delegated C, contract "none": nothing
	w.grantKeys(w.grant(person, "C"), keys...)
	w.exec(`UPDATE hub_tenant_service_contracts SET service_scope = $2::jsonb WHERE id = $1`, w.contract["A"],
		fmt.Sprintf(`{"queues":"listed","queue_ids":["%s"]}`, w.queue1["A"]))
	w.exec(`UPDATE hub_tenant_service_contracts SET service_scope = '{"queues":"none"}'::jsonb WHERE id = $1`, w.contract["C"])
	colleague := w.user("colleague-a") // holds the out-of-scope conversation A2
	w.directMember(colleague, "A")
	w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, w.conv["A2"], colleague)

	opB := "m:" + w.tenant["B"].String()
	opA := "h:" + w.hub.String() + ":" + w.tenant["A"].String()
	outside := []uuid.UUID{w.conv["A2"], w.conv["A0"], w.conv["C"], convC2}
	ids := func(us ...uuid.UUID) []string {
		out := make([]string, 0, len(us))
		for _, u := range us {
			out = append(out, u.String())
		}
		sort.Strings(out)
		return out
	}
	check := func(name, query string, want ...uuid.UUID) map[string]string {
		t.Helper()
		got, refused := api.aggregate(t, person, query)
		keysGot := make([]string, 0, len(got))
		for id := range got {
			keysGot = append(keysGot, id)
		}
		sort.Strings(keysGot)
		if strings.Join(keysGot, ",") != strings.Join(ids(want...), ",") {
			t.Errorf("%s: got %v, want %v (refused %v)", name, keysGot, ids(want...), refused)
		}
		for _, o := range outside {
			if _, ok := got[o.String()]; ok {
				t.Errorf("%s: out-of-authorization conversation %s listed", name, o)
			}
		}
		return got
	}

	t.Run("every filter of the view stays inside each operation's authorization", func(t *testing.T) {
		got := check("no filter", "", w.conv["B"], groupB, w.conv["A"], g.conv)
		if got[w.conv["A"].String()] != opA || got[g.conv.String()] != opA || got[w.conv["B"].String()] != opB {
			t.Errorf("each conversation must come from its own operation: %v", got)
		}
		check("waiting (the seeded private conversations end with the customer)", "&waiting=true", w.conv["B"], w.conv["A"])
		check("private", "&conversation_kind=private", w.conv["B"], w.conv["A"])
		check("group", "&conversation_kind=group", groupB, g.conv)
		check("a group by name", "&conversation_kind=group&q=agregado", groupB)
		check("unassigned", "&assigned=none", w.conv["B"], groupB, w.conv["A"], g.conv)
		check("held by a colleague outside the contract's queues", "&assigned="+colleague.String())
		check("A's q1 sent to every operation finds only A's", "&queue="+w.queue1["A"].String(), w.conv["A"], g.conv)
		check("A's q2 (outside the contract) finds nothing", "&queue="+w.queue2["A"].String())
		check("closed and all", "&status=all", w.conv["B"], groupB, w.conv["A"], g.conv)
	})

	t.Run("a contract 'none' gives nothing, read or write", func(t *testing.T) {
		code, body := api.get(person, "/api/v1/tenants/"+w.tenant["C"].String()+"/inbox/conversations?status=all", "hub:"+w.hub.String())
		if code == 200 && (strings.Contains(string(body), w.conv["C"].String()) || strings.Contains(string(body), convC2.String())) {
			t.Errorf("contract none listed C's conversations: %s", body)
		}
		if n, err := w.writeActing(person, "C", `UPDATE conversations SET title = 'x' WHERE tenant_id = $1`, w.tenant["C"]); err == nil && n != 0 {
			t.Errorf("contract none: %d conversations of C written", n)
		}
	})

	// The view itself only reads; attending happens in the operation's own Workspace through the existing routes (DelegatedWrites,
	// serving_writes_integration_test.go). Here: the member writes its own tenant (positive control of the session), and a delegated session
	// never writes outside the contract's queues nor another tenant.
	t.Run("writes: own tenant yes; acting on A never outside the listed queue nor on B", func(t *testing.T) {
		if n, err := w.write(person, `UPDATE conversations SET title = 'agg' WHERE id = $1`, w.conv["B"]); err != nil || n != 1 {
			t.Errorf("member write on B: %d %v", n, err)
		}
		if n, err := w.write(person, `UPDATE conversations SET title = 'agg' WHERE id = $1`, w.conv["A"]); err == nil && n != 0 {
			t.Errorf("member session wrote A (not a member): %d", n)
		}
		for _, c := range []uuid.UUID{w.conv["A2"], w.conv["A0"], w.conv["B"]} {
			if n, err := w.writeActing(person, "A", `UPDATE conversations SET title = 'agg' WHERE id = $1`, c); err == nil && n != 0 {
				t.Errorf("acting on A wrote %s", c)
			}
		}
	})

	t.Run("a member header on the delegated tenant is refused (no borrowing between operations)", func(t *testing.T) {
		if code, body := api.get(person, "/api/v1/tenants/"+w.tenant["A"].String()+"/inbox/conversations", "member"); code == 200 {
			t.Errorf("member header on A: 200 %s", body)
		}
	})

	t.Run("revoked grant: the delegated operation leaves the view, the own stays", func(t *testing.T) {
		w.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, grantA)
		check("after revoking A", "", w.conv["B"], groupB)
		if n, err := w.writeActing(person, "A", `UPDATE conversations SET title = 'x' WHERE id = $1`, w.conv["A"]); err == nil && n != 0 {
			t.Error("revoked grant still writes")
		}
		w.exec(`UPDATE effective_access_grants SET status = 'active' WHERE id = $1`, grantA)
	})

	t.Run("revoked membership: the own operation leaves the view, the delegated stays", func(t *testing.T) {
		w.exec(`UPDATE memberships SET status = 'revoked' WHERE tenant_id = $1 AND user_id = $2`, w.tenant["B"], person)
		check("after revoking B", "", w.conv["A"], g.conv)
	})
}

// writeActing runs a write as the user in the delegated context of tenantKey (the middleware's door, lock_served_tenant); if the context
// cannot be entered nothing is written and (0, nil) is returned.
func (w *world) writeActing(user uuid.UUID, tenantKey, sql string, args ...any) (int64, error) {
	var n int64
	err := platformdb.WithTenantSession(w.ctx, w.app, user, false, func(c context.Context) error {
		q := platformdb.QuerierFromContext(c, w.app)
		var ok *bool
		if err := q.QueryRow(c, `SELECT lock_served_tenant($1,$2,$3)`, w.tenant[tenantKey], user, w.hub).Scan(&ok); err != nil || ok == nil || !*ok {
			return nil
		}
		tag, err := q.Exec(c, sql, args...)
		n = tag.RowsAffected()
		return err
	})
	return n, err
}

// The cost of the aggregated view for a person with 10 operations (5 own, 5 through the Hub), measured through the real handlers under RLS
// with the application role. The browser sends the 10 list requests in parallel; this prints each request and the sequential sum (upper
// bound). Runs only with OMNIRA_RLS_BENCH=1:
//
//	OMNIRA_RLS_BENCH=1 VERBOSE=1 TIMEOUT=30m scripts/test-integration-one.sh ./internal/hub/adapters TestWorkspaceAggregateTenOperationsCost
func TestWorkspaceAggregateTenOperationsCost(t *testing.T) {
	if os.Getenv("OMNIRA_RLS_BENCH") != "1" {
		t.Skip("benchmark: set OMNIRA_RLS_BENCH=1")
	}
	const perTenant, waitingEvery = 2000, 4 // 2000 open conversations per operation, 1 in 4 waiting
	w := newWorld(t)
	tenancyadapters.EnableDelegatedServing(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false) })
	api := newAggregateAPI(w)
	person := w.hubAgent("ten-ops")
	keys := []string{"conversation.read", "group.read"}
	tenants := make([]uuid.UUID, 0, 10)
	for i := 0; i < 10; i++ {
		tid := uuid.New()
		tenants = append(tenants, tid)
		w.exec(`INSERT INTO tenants (id, legal_name, status) VALUES ($1, $2, 'active')`, tid, fmt.Sprintf("Provedor %02d %s", i, tid.String()[:8]))
		w.exec(`INSERT INTO queues (tenant_id, name) VALUES ($1, 'Suporte')`, tid)
		w.exec(`INSERT INTO contacts (tenant_id, display_name, phone_e164)
		        SELECT $1, 'Cliente '||g, '+55119'||lpad(($2::int*100000+g)::text, 8, '0') FROM generate_series(1,$3) g`, tid, i, perTenant)
		w.exec(`INSERT INTO conversations (tenant_id, contact_id, queue_id, status)
		        SELECT co.tenant_id, co.id, (SELECT id FROM queues WHERE tenant_id = $1 LIMIT 1), 'open' FROM contacts co WHERE co.tenant_id = $1`, tid)
		w.exec(`INSERT INTO messages (tenant_id, conversation_id, direction, created_at)
		        SELECT c.tenant_id, c.id, CASE WHEN row_number() OVER (ORDER BY c.id) % $2 = 0 THEN 'inbound' ELSE 'outbound' END,
		               now() - (row_number() OVER (ORDER BY c.id)) * interval '1 minute'
		        FROM conversations c WHERE c.tenant_id = $1`, tid, waitingEvery)
		if i < 5 {
			w.exec(`INSERT INTO memberships (tenant_id, user_id, role_id) VALUES ($1, $2, $3)`, tid, person, w.roleTenantAgent)
			continue
		}
		contract := uuid.New()
		w.exec(`INSERT INTO hub_tenant_service_contracts (id, hub_id, tenant_id, valid_from, service_scope, delegable_permissions)
		        VALUES ($1, $2, $3, now() - interval '1 day', '{"queues":"all"}', $4)`, contract, w.hub, tid, keys)
		w.exec(`INSERT INTO hub_inbox_items (hub_id, tenant_id, conversation_id, queue_id)
		        SELECT $1, c.tenant_id, c.id, c.queue_id FROM conversations c WHERE c.tenant_id = $2`, w.hub, tid)
		w.exec(`INSERT INTO effective_access_grants (hub_id, user_id, tenant_id, service_contract_id, valid_from, permissions)
		        VALUES ($1, $2, $3, $4, now() - interval '1 day', $5)`, w.hub, person, tid, contract, keys)
	}
	w.exec(`ANALYZE`)

	code, body := api.get(person, "/api/v1/me/operations?include=waiting,limited", "")
	var ops []aggOp
	if code != 200 || json.Unmarshal(body, &ops) != nil || len(ops) != 10 {
		t.Fatalf("operations: %d %s", code, body)
	}
	ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
	for _, query := range []string{"&waiting=true", "", "&conversation_kind=private&assigned=none"} {
		const reps = 7
		var opsT, maxT, sumT []time.Duration
		for r := 0; r < reps+1; r++ { // the first round warms caches and is not counted
			s := time.Now()
			if c, b := api.get(person, "/api/v1/me/operations?include=waiting,limited", ""); c != 200 {
				t.Fatalf("operations: %d %s", c, b)
			}
			o := time.Since(s)
			var mx, sum time.Duration
			for _, op := range ops {
				s := time.Now()
				c, b := api.get(person, "/api/v1/tenants/"+op.TenantID.String()+"/inbox/conversations?limit=50"+query, op.Acting)
				d := time.Since(s)
				if c != 200 || !strings.Contains(string(b), `"items":[{`) {
					t.Fatalf("%s %s: %d %.200s", op.Key, query, c, b)
				}
				sum += d
				if d > mx {
					mx = d
				}
			}
			if r > 0 {
				opsT, maxT, sumT = append(opsT, o), append(maxT, mx), append(sumT, sum)
			}
		}
		p50 := func(d []time.Duration) float64 {
			sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
			return ms(d[len(d)/2])
		}
		t.Logf("10 operations x %d conversations, query %-45q: /me/operations p50=%.1fms; slowest list p50=%.1fms; 10 lists sequential p50=%.1fms",
			perTenant, query, p50(opsT), p50(maxT), p50(sumT))
	}
	_ = tenants
}
