package adapters_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/omnira/omnira/internal/hub/provisioning"
	"github.com/omnira/omnira/internal/testhelpers"
)

// CP.09 R9 (regression): GET /crm/tickets, GET /crm/tickets/{id} and GET /crm/context resolved the CRM credential inside the request's transaction and then waited
// for the CRM with it still open (idle in transaction, a pool connection checked out). The handlers now release the request transaction and the services touch
// the database only in short sessions (authorize -> CRM with NO connection -> re-authorize before delivering). The pool here has MaxConns=2 and its own
// application_name; the CRM is a fixture that blocks until released.

type r9Reads struct {
	w       *world
	api     *crmAPI
	crm     *fakeK3G
	appName string
	conv    uuid.UUID
	base    string
	member  uuid.UUID
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	rel     sync.Once
}

func newR9Reads(t *testing.T) *r9Reads {
	t.Helper()
	w := newWorld(t)
	_, appURL := testhelpers.RequireIntegrationDatabase(t)
	cfg, err := pgxpool.ParseConfig(appURL)
	w.must(err)
	cfg.MaxConns = 2
	appName := "r9-reads-" + uuid.NewString()[:8]
	cfg.ConnConfig.RuntimeParams["application_name"] = appName
	tight, err := pgxpool.NewWithConfig(context.Background(), cfg)
	w.must(err)
	t.Cleanup(tight.Close)
	w.app = tight // every handler and service below runs on the two-connection pool

	crm := newFakeK3G(t)
	api, _ := w.crmAPI(t)
	connERP := w.k3gFor(t, "A", crm)
	wa := w.channelConnection("A")
	group := w.waGroup("A", wa, "120363000000000099@g.us", "Acme - suporte", true)
	acme := w.account("A", "Acme Telecom")
	w.exec(`INSERT INTO account_external_links (tenant_id, account_id, provider, connection_id, external_company_id, source) VALUES ($1,$2,'k3g',$3,'co-1','directory_selection')`, w.tenant["A"], acme, connERP)
	w.exec(`UPDATE wa_groups SET account_id = $2 WHERE id = $1`, group, acme)
	conv := uuid.New()
	w.exec(`INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, queue_id) VALUES ($1,$2,$3,$4,'group','Acme - suporte',$5)`,
		conv, w.tenant["A"], group, wa, w.queue1["A"])
	member := w.tenantMember("A", "tenant_agent", "active")
	w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, conv, member)
	crm.set(func(f *fakeK3G) { f.status["29001"], f.company["29001"] = 2, "co-1" })
	r := &r9Reads{w: w, api: api, crm: crm, appName: appName, conv: conv, member: member, entered: make(chan struct{}), release: make(chan struct{}),
		base: "/api/v1/tenants/" + w.tenant["A"].String() + "/conversations/" + conv.String()}
	t.Cleanup(r.letGo) // runs before the pool closes (LIFO): a failed assertion must not leave a handler holding a connection
	return r
}

func (r *r9Reads) letGo() { r.rel.Do(func() { close(r.release) }) }

// block makes the fixture CRM hold every request until letGo; entered is closed when the first one arrives.
func (r *r9Reads) block() {
	r.crm.gate = func() {
		r.once.Do(func() { close(r.entered) })
		<-r.release
	}
}

// during asserts what the database looks like while the CRM is silent.
func (r *r9Reads) during(t *testing.T) {
	t.Helper()
	var idle int
	w := r.w
	w.must(w.owner.QueryRow(w.ctx, `SELECT count(*) FROM pg_stat_activity WHERE application_name=$1 AND state LIKE 'idle in transaction%'`, r.appName).Scan(&idle))
	if idle != 0 {
		t.Fatalf("%d sessions idle in transaction while the CRM is silent", idle)
	}
	if n := w.app.Stat().AcquiredConns(); n != 0 {
		t.Fatalf("%d pool connections checked out while the CRM is silent", n)
	}
}

type r9Answer struct {
	code int
	body string
}

// get runs the request in the background (as the middleware does: it opens the request transaction) and returns what it answered once the CRM is released.
func (r *r9Reads) get(path string, user uuid.UUID, acting string) <-chan r9Answer {
	done := make(chan r9Answer, 1)
	go func() {
		code, _, b := r.api.do("GET", path, "", user, acting)
		done <- r9Answer{code, b}
	}()
	return done
}

func (r *r9Reads) answer(t *testing.T, done <-chan r9Answer) r9Answer {
	t.Helper()
	select {
	case a := <-done:
		return a
	case <-time.After(15 * time.Second):
		t.Fatal("the request never finished")
		return r9Answer{}
	}
}

func (r *r9Reads) awaitCRM(t *testing.T) {
	t.Helper()
	select {
	case <-r.entered:
	case <-time.After(15 * time.Second):
		t.Fatal("the handler never reached the CRM")
	}
}

func TestR9CRMReadsHoldNoConnectionWhileTheCRMAnswers(t *testing.T) {
	for _, tc := range []struct{ name, path, want string }{
		{"GET /crm/tickets", "/crm/tickets?scope=active", "29001"},
		{"GET /crm/tickets/{id}", "/crm/tickets/29001", "descrição de 29001"},
		{"GET /crm/context", "/crm/context", "29001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newR9Reads(t)
			r.block()
			done := r.get(r.base+tc.path, r.member, "")
			r.awaitCRM(t)
			r.during(t)
			r.letGo()
			if a := r.answer(t, done); a.code != 200 || !strings.Contains(a.body, tc.want) {
				t.Fatalf("answer after the release: %d %s", a.code, a.body)
			}
		})
	}
}

// a member who loses the permission while the CRM is slow gets 403 and none of the CRM's data
func TestR9CRMReadsRefuseTheAnswerWhenTheMemberIsRevokedDuringTheWait(t *testing.T) {
	for _, tc := range []struct{ name, path, leak string }{
		{"GET /crm/tickets", "/crm/tickets?scope=active", "29001"},
		{"GET /crm/tickets/{id}", "/crm/tickets/29001", "descrição de 29001"},
		{"GET /crm/context", "/crm/context", "29001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newR9Reads(t)
			r.block()
			done := r.get(r.base+tc.path, r.member, "")
			r.awaitCRM(t)
			r.during(t)
			r.w.exec(`UPDATE memberships SET status = 'revoked' WHERE tenant_id = $1 AND user_id = $2`, r.w.tenant["A"], r.member)
			r.letGo()
			a := r.answer(t, done)
			if a.code != 403 && a.code != 404 || strings.Contains(a.body, tc.leak) {
				t.Fatalf("revoked during the wait: %d %s", a.code, a.body)
			}
		})
	}
}

// a Hub delegate whose grant is revoked while the CRM is slow gets 404 and none of the CRM's data; a live grant is served
func TestR9CRMReadsRefuseTheAnswerWhenTheHubGrantIsRevokedDuringTheWait(t *testing.T) {
	for _, tc := range []struct{ name, path, leak string }{
		{"GET /crm/tickets", "/crm/tickets?scope=active", "29001"},
		{"GET /crm/tickets/{id}", "/crm/tickets/29001", "descrição de 29001"},
		{"GET /crm/context", "/crm/context", "29001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newR9Reads(t)
			keys := append(append([]string{}, provisioning.ServingPresets["chamados"]...), "group.read")
			agent := r.w.ticketAgent(t, "r9-reader", "A", keys...)
			r.w.ceiling("A", keys...)
			r.w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, r.conv, agent)
			grant := r.w.grantOf(agent, "A")
			hub := "hub:" + r.w.hub.String()

			// control: a live grant is served with the CRM's data and holds nothing meanwhile
			r.block()
			done := r.get(r.base+tc.path, agent, hub)
			r.awaitCRM(t)
			r.during(t)
			r.letGo()
			if a := r.answer(t, done); a.code != 200 || !strings.Contains(a.body, tc.leak) {
				t.Fatalf("a live grant is served: %d %s", a.code, a.body)
			}

			// revoked during the wait
			r.entered, r.release, r.once, r.rel = make(chan struct{}), make(chan struct{}), sync.Once{}, sync.Once{}
			r.block()
			done = r.get(r.base+tc.path, agent, hub)
			r.awaitCRM(t)
			r.during(t)
			r.w.exec(`UPDATE effective_access_grants SET status='revoked' WHERE id=$1`, grant)
			r.letGo()
			a := r.answer(t, done)
			if a.code != 404 || strings.Contains(a.body, tc.leak) {
				t.Fatalf("grant revoked during the wait: %d %s, want 404 and no data", a.code, a.body)
			}
		})
	}
}

// Tenant A/B: the path names tenant B while the member belongs to A; nothing of A's CRM data is read or returned
func TestR9CRMReadsAcrossTenantsAnswerNothing(t *testing.T) {
	r := newR9Reads(t)
	other := "/api/v1/tenants/" + r.w.tenant["B"].String() + "/conversations/" + r.conv.String()
	for _, p := range []string{"/crm/tickets?scope=active", "/crm/tickets/29001", "/crm/context"} {
		code, _, b := r.api.do("GET", other+p, "", r.member, "")
		if code == http.StatusOK || strings.Contains(b, "29001") {
			t.Errorf("%s across tenants: %d %s", p, code, b)
		}
	}
}

// the request's own context being cancelled while the CRM is silent leaves no connection behind
func TestR9CRMReadsClientGoneLeavesNoConnection(t *testing.T) {
	r := newR9Reads(t)
	r.block()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequest("GET", r.base+"/crm/context", nil).WithContext(ctx)
		req.Header.Set("X-Test-User", r.member.String())
		r.api.h.ServeHTTP(httptest.NewRecorder(), req)
	}()
	r.awaitCRM(t)
	cancel() // the client hung up while the CRM is still silent
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("the request never finished")
	}
	deadline := time.Now().Add(5 * time.Second)
	for r.w.app.Stat().AcquiredConns() != 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	r.during(t)
}
