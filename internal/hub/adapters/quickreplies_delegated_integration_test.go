package adapters_test

// Quick replies (migration 000228) for a Hub agent attending a company, on a real PostgreSQL through the REAL middleware: reading is delegable with
// conversation.reply and pinned to the instance the request acts for; only active replies; a queue's reply only inside the contract's queue scope;
// writing is never delegable; a revoked grant reads nothing; a membership of the same person contributes nothing while acting.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	quickrepliesadapters "github.com/omnira/omnira/internal/quickreplies/adapters"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

func quickRepliesMux(t *testing.T, w *world) http.Handler {
	t.Helper()
	tenancyadapters.EnableDelegatedServing(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false) })
	h := quickrepliesadapters.NewHandler(w.app, nil)
	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(w.app), tenancyadapters.NewPostgresTenantRepository(w.app))
	session := tenancyadapters.AuthorizationMiddleware(w.app, authz)
	who := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if u, err := uuid.Parse(r.Header.Get("X-Test-User")); err == nil {
				r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{UserID: u}))
			}
			next.ServeHTTP(rw, r)
		})
	}
	const t0 = "/api/v1/tenants/{tenant_id}"
	mux := http.NewServeMux()
	// the same wrapping as server.go
	mux.Handle("GET "+t0+"/quick-replies", tenancyadapters.Delegable("conversation.reply", who(session(http.HandlerFunc(h.List)))))
	mux.Handle("POST "+t0+"/quick-replies", who(session(http.HandlerFunc(h.Create))))
	mux.Handle("PATCH "+t0+"/quick-replies/{quick_reply_id}", who(session(http.HandlerFunc(h.Update))))
	return mux
}

func qrCall(h http.Handler, user uuid.UUID, tenant uuid.UUID, hub uuid.UUID, acting bool, method, path, body string) (int, []string) {
	req := httptest.NewRequest(method, "/api/v1/tenants/"+tenant.String()+path, strings.NewReader(body))
	req.Header.Set("X-Test-User", user.String())
	req.Header.Set("Content-Type", "application/json")
	if acting {
		req.Header.Set(tenancydomain.ActingAsHeader, "hub:"+hub.String())
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out struct {
		Items []struct {
			Shortcut string `json:"shortcut"`
		} `json:"items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	var names []string
	for _, it := range out.Items {
		names = append(names, it.Shortcut)
	}
	sort.Strings(names)
	return rec.Code, names
}

func TestAHubAgentReadsOnlyTheQuickRepliesOfTheInstanceItServes(t *testing.T) {
	w := newWorld(t)
	mux := quickRepliesMux(t, w)
	a, b := w.tenant["A"], w.tenant["B"]
	seed := func(tenant uuid.UUID, shortcut string, queue *uuid.UUID, active bool) uuid.UUID {
		id := uuid.New()
		w.exec(`INSERT INTO quick_replies (id, tenant_id, shortcut, title, body, queue_id, active) VALUES ($1,$2,$3,'t','b',$4,$5)`, id, tenant, shortcut, queue, active)
		return id
	}
	q1, q2 := w.queue1["A"], w.queue2["A"]
	ola := seed(a, "ola", nil, true)
	seed(a, "velha", nil, false)
	seed(a, "fila1", &q1, true)
	seed(a, "fila2", &q2, true)
	seed(b, "de-b", nil, true)
	// the contract of A reaches only queue 1
	w.exec(`UPDATE hub_tenant_service_contracts SET service_scope = $2::jsonb WHERE id = $1`, w.contract["A"], fmt.Sprintf(`{"queues":"listed","queue_ids":["%s"]}`, q1))
	keys := []string{"conversation.read", "conversation.reply", "tenant.manage"}
	w.ceiling("A", keys...)
	w.ceiling("B", keys...)

	agent := w.hubAgent("qr-agent")
	gA := w.grant(agent, "A")
	w.grantKeys(gA, keys...) // tenant.manage on the grant: never delegable, it must open nothing
	w.grantKeys(w.grant(agent, "B"), keys...)
	w.directMember(agent, "A") // also a member of A: while acting it contributes nothing

	code, got := qrCall(mux, agent, a, w.hub, true, "GET", "/quick-replies", "")
	if code != http.StatusOK || strings.Join(got, ",") != "fila1,ola" {
		t.Fatalf("delegate in A: the active tenant-wide reply and the one of a queue in scope only: %d %v", code, got)
	}
	if _, got := qrCall(mux, agent, a, w.hub, true, "GET", "/quick-replies?include_inactive=true", ""); strings.Join(got, ",") != "fila1,ola" {
		t.Fatalf("include_inactive opens nothing to a delegate: %v", got)
	}
	if _, got := qrCall(mux, agent, a, w.hub, true, "GET", "/quick-replies?queue_id="+q2.String(), ""); strings.Join(got, ",") != "ola" {
		t.Fatalf("asking for a queue outside the scope returns only the company's: %v", got)
	}
	if _, got := qrCall(mux, agent, b, w.hub, true, "GET", "/quick-replies", ""); strings.Join(got, ",") != "de-b" {
		t.Fatalf("acting for B, only B's: %v", got)
	}
	// the same person as a member of A (not acting) reads the member view
	if code, got := qrCall(mux, agent, a, w.hub, false, "GET", "/quick-replies?include_inactive=true", ""); code != http.StatusOK || len(got) != 4 {
		t.Fatalf("as a member of A: %d %v", code, got)
	}

	// one instance at a time, read and write, straight in SQL inside the delegated context of A
	w.attend(agent, "A", func(ctx context.Context, q platformdb.Querier) {
		var n int
		w.must(q.QueryRow(ctx, `SELECT count(*) FROM quick_replies WHERE tenant_id = $1`, b).Scan(&n))
		if n != 0 {
			t.Errorf("acting for A, the delegate reads %d rows of B", n)
		}
		if err := w.try(ctx, q, `INSERT INTO quick_replies (tenant_id, shortcut, title, body) VALUES ($1,'plantada','x','x')`, a); err == nil {
			t.Error("a delegate inserted a quick reply")
		}
		var changed int
		w.must(q.QueryRow(ctx, `WITH u AS (UPDATE quick_replies SET body = 'hack' WHERE id = $1 RETURNING 1) SELECT count(*) FROM u`, ola).Scan(&changed))
		if changed != 0 {
			t.Error("a delegate updated a quick reply")
		}
	})
	// writing is not a delegable route
	if code, _ := qrCall(mux, agent, a, w.hub, true, "POST", "/quick-replies", `{"shortcut":"nova","title":"x","body":"x"}`); code != http.StatusNotFound {
		t.Fatalf("delegated create = %d, want 404", code)
	}
	if code, _ := qrCall(mux, agent, a, w.hub, true, "PATCH", "/quick-replies/"+ola.String(), `{"body":"x"}`); code != http.StatusNotFound {
		t.Fatalf("delegated update = %d, want 404", code)
	}

	// without the reply key: refused; a person with no grant and no membership: refused
	reader := w.hubAgent("qr-reader")
	w.grantKeys(w.grant(reader, "A"), "conversation.read")
	if code, got := qrCall(mux, reader, a, w.hub, true, "GET", "/quick-replies", ""); code != http.StatusForbidden || len(got) != 0 {
		t.Fatalf("delegate without conversation.reply = %d %v, want 403", code, got)
	}
	stranger := w.hubAgent("qr-stranger")
	if code, got := qrCall(mux, stranger, a, w.hub, true, "GET", "/quick-replies", ""); code != http.StatusNotFound || len(got) != 0 {
		t.Fatalf("no grant = %d %v, want 404", code, got)
	}
	if code, got := qrCall(mux, stranger, a, w.hub, false, "GET", "/quick-replies", ""); code == http.StatusOK || len(got) != 0 {
		t.Fatalf("not a member, not acting = %d %v", code, got)
	}

	// a contract that reaches no queue ("none") attends nothing: not even the company-wide replies
	w.exec(`UPDATE hub_tenant_service_contracts SET service_scope = '{"queues":"none"}'::jsonb WHERE id = $1`, w.contract["A"])
	if code, got := qrCall(mux, agent, a, w.hub, true, "GET", "/quick-replies", ""); len(got) != 0 {
		t.Fatalf("contract with no queue: %d %v, want nothing", code, got)
	}
	w.exec(`UPDATE hub_tenant_service_contracts SET service_scope = '{"queues":"all"}'::jsonb WHERE id = $1`, w.contract["A"])
	if _, got := qrCall(mux, agent, a, w.hub, true, "GET", "/quick-replies", ""); strings.Join(got, ",") != "fila1,fila2,ola" {
		t.Fatalf("contract with every queue: %v", got)
	}

	// grant revoked: nothing
	w.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, gA)
	if code, got := qrCall(mux, agent, a, w.hub, true, "GET", "/quick-replies", ""); code != http.StatusNotFound || len(got) != 0 {
		t.Fatalf("revoked grant = %d %v, want 404", code, got)
	}
}
