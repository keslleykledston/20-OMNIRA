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
	// call performs one request through the real handlers (the reads and the refresh are mounted on different fixtures)
	call func(method, path string, user uuid.UUID, acting string) (int, string)
}

// r9World is a world whose application pool has two connections and its own application_name.
func r9World(t *testing.T) (*world, string) {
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
	return w, appName
}

func newR9Reads(t *testing.T) *r9Reads {
	t.Helper()
	w, appName := r9World(t)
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
	r.call = func(method, path string, user uuid.UUID, acting string) (int, string) {
		code, _, b := api.do(method, path, "", user, acting)
		return code, b
	}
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
	return r.request("GET", path, user, acting)
}

func (r *r9Reads) request(method, path string, user uuid.UUID, acting string) <-chan r9Answer {
	done := make(chan r9Answer, 1)
	go func() {
		code, b := r.call(method, path, user, acting)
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
		code, b := r.call("GET", other+p, r.member, "")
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

// newR9Refresh: a member (and, below, a Hub agent) holding conversation A with a ticket linked to the CRM's 29001; the CRM moved it to status 2.
func newR9Refresh(t *testing.T) (*r9Reads, uuid.UUID) {
	t.Helper()
	w, appName := r9World(t)
	crm := newFakeK3G(t)
	api := w.erpAPI(t)
	w.k3gFor(t, "A", crm)
	member := w.tenantMember("A", "tenant_agent", "active")
	conv := w.conv["A"]
	w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, conv, member)
	crm.set(func(f *fakeK3G) { f.status["29001"], f.company["29001"] = 2, "co-1" })
	ticket := w.linkedTicket("A", "29001")
	r := &r9Reads{w: w, crm: crm, appName: appName, conv: conv, member: member, entered: make(chan struct{}), release: make(chan struct{}),
		base: "/api/v1/tenants/" + w.tenant["A"].String() + "/conversations/" + conv.String()}
	r.call = func(method, path string, user uuid.UUID, acting string) (int, string) {
		return api.do(method, path, "", user, acting)
	}
	t.Cleanup(r.letGo)
	return r, ticket
}

func (r *r9Reads) projection(ticket uuid.UUID) string {
	return r.w.ownerOne(`SELECT external_status || ':' || sync_status FROM tickets WHERE id = $1`, ticket)
}

// CP.09 R9: POST /ticket/refresh authorized, read the CRM and wrote the projection in ONE request transaction, which stayed open during the CRM call.
func TestR9RefreshHoldsNoConnectionWhileTheCRMAnswersAndWritesAfterwards(t *testing.T) {
	r, ticket := newR9Refresh(t)
	r.block()
	done := r.request("POST", r.base+"/ticket/refresh", r.member, "")
	r.awaitCRM(t)
	r.during(t)
	if got := r.projection(ticket); got != "1:synced" {
		t.Fatalf("projection written before the CRM answered: %s", got)
	}
	r.letGo()
	if a := r.answer(t, done); a.code != 200 || !strings.Contains(a.body, `"external_status":"2"`) {
		t.Fatalf("refresh: %d %s", a.code, a.body)
	}
	if got := r.projection(ticket); got != "2:synced" {
		t.Fatalf("projection after the refresh = %s", got)
	}
	if n := r.w.count(`SELECT count(*) FROM ticket_external_status_events WHERE ticket_id = $1 AND source = 'refresh'`, ticket); n != 1 {
		t.Fatalf("status events = %d, want 1", n)
	}
}

func TestR9RefreshWritesNothingWhenAccessIsLostDuringTheWait(t *testing.T) {
	t.Run("member revoked", func(t *testing.T) {
		r, ticket := newR9Refresh(t)
		r.block()
		done := r.request("POST", r.base+"/ticket/refresh", r.member, "")
		r.awaitCRM(t)
		r.during(t)
		r.w.exec(`UPDATE memberships SET status = 'revoked' WHERE tenant_id = $1 AND user_id = $2`, r.w.tenant["A"], r.member)
		r.letGo()
		if a := r.answer(t, done); a.code != 403 && a.code != 404 || strings.Contains(a.body, `"external_status"`) {
			t.Fatalf("revoked during the wait: %d %s", a.code, a.body)
		}
		if got := r.projection(ticket); got != "1:synced" {
			t.Fatalf("a revoked member's refresh wrote the projection: %s", got)
		}
	})
	t.Run("Hub grant revoked", func(t *testing.T) {
		r, ticket := newR9Refresh(t)
		agent := r.w.ticketAgent(t, "r9-refresher", "A")
		r.w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, r.conv, agent)
		grant := r.w.grantOf(agent, "A")
		r.block()
		done := r.request("POST", r.base+"/ticket/refresh", agent, "hub:"+r.w.hub.String())
		r.awaitCRM(t)
		r.during(t)
		r.w.exec(`UPDATE effective_access_grants SET status='revoked' WHERE id=$1`, grant)
		r.letGo()
		if a := r.answer(t, done); a.code != 404 || strings.Contains(a.body, `"external_status"`) {
			t.Fatalf("grant revoked during the wait: %d %s, want 404", a.code, a.body)
		}
		if got := r.projection(ticket); got != "1:synced" {
			t.Fatalf("a revoked delegate's refresh wrote the projection: %s", got)
		}
	})
	t.Run("the active ticket changed", func(t *testing.T) {
		r, ticket := newR9Refresh(t)
		r.block()
		done := r.request("POST", r.base+"/ticket/refresh", r.member, "")
		r.awaitCRM(t)
		r.w.exec(`UPDATE tickets SET status = 'closed' WHERE id = $1`, ticket)
		r.w.exec(`INSERT INTO tickets (tenant_id, conversation_id, status, subject, topic_scoped, provider, external_ticket_id, external_status, sync_status)
		        VALUES ($1,$2,'open','y',true,'k3g','29002','1','synced')`, r.w.tenant["A"], r.conv)
		r.letGo()
		if a := r.answer(t, done); a.code != 409 {
			t.Fatalf("active ticket changed during the wait: %d %s, want 409", a.code, a.body)
		}
		if got := r.projection(ticket); got != "1:synced" {
			t.Fatalf("the old ticket's projection was written onto a changed conversation: %s", got)
		}
		if n := r.w.count(`SELECT count(*) FROM tickets WHERE conversation_id = $1 AND external_ticket_id = '29002' AND external_status = '1'`, r.conv); n != 1 {
			t.Fatalf("the new ticket was touched")
		}
	})
}

// Tenant A/B: B's path names A's conversation id; nothing is read from the CRM or written
func TestR9RefreshAcrossTenantsAnswersNothing(t *testing.T) {
	r, ticket := newR9Refresh(t)
	other := "/api/v1/tenants/" + r.w.tenant["B"].String() + "/conversations/" + r.conv.String() + "/ticket/refresh"
	if code, b := r.call("POST", other, r.member, ""); code == http.StatusOK || strings.Contains(b, "29001") {
		t.Fatalf("across tenants: %d %s", code, b)
	}
	if got := r.projection(ticket); got != "1:synced" {
		t.Fatalf("projection = %s", got)
	}
}

// CP.09 R9: the worker's StatusPoller kept one system session of the tenant open for the whole batch, CRM reads included.
func newR9Poller(t *testing.T) (*r9Reads, uuid.UUID, func() chan struct{ checked, changed, failed int }) {
	t.Helper()
	w, appName := r9World(t)
	crm := newFakeK3G(t)
	_, resolver := w.crmAPI(t)
	w.k3gFor(t, "A", crm)
	crm.set(func(f *fakeK3G) { f.status["29001"], f.company["29001"] = 5, "co-1" })
	ticket := w.linkedTicket("A", "29001")
	r := &r9Reads{w: w, crm: crm, appName: appName, conv: w.conv["A"], entered: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(r.letGo)
	poller := w.pollerFor(resolver)
	poller.Batch = 5000 // the database is shared with the other tests of the package: whatever they left due is read (and backs off) too; only this ticket matters here
	tick := func() chan struct{ checked, changed, failed int } {
		done := make(chan struct{ checked, changed, failed int }, 1)
		go func() {
			res := poller.Tick(context.Background())
			done <- struct{ checked, changed, failed int }{res.Checked, res.Changed, res.Failed}
		}()
		return done
	}
	return r, ticket, tick
}

func TestR9StatusPollerHoldsNoSessionWhileTheCRMAnswers(t *testing.T) {
	r, ticket, tick := newR9Poller(t)
	r.block()
	done := tick()
	r.awaitCRM(t)
	r.during(t)
	r.letGo()
	select {
	case res := <-done:
		if res.changed != 1 {
			t.Fatalf("tick = %+v", res)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the tick never finished")
	}
	if got := r.projection(ticket); got != "5:synced" {
		t.Fatalf("projection = %s", got)
	}
	if n := r.w.count(`SELECT count(*) FROM ticket_external_status_events WHERE ticket_id = $1 AND source = 'poll'`, ticket); n != 1 {
		t.Fatalf("status events = %d, want 1", n)
	}
}

// the link moved to another external ticket while the CRM answered: what was read is not written onto it
func TestR9StatusPollerWritesNothingWhenTheLinkMovedDuringTheRead(t *testing.T) {
	r, ticket, tick := newR9Poller(t)
	r.block()
	done := tick()
	r.awaitCRM(t)
	r.w.exec(`UPDATE tickets SET external_ticket_id = '29777', external_status = '3' WHERE id = $1`, ticket)
	r.letGo()
	select {
	case res := <-done:
		if res.changed != 0 {
			t.Fatalf("tick = %+v", res)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the tick never finished")
	}
	if got := r.projection(ticket); got != "3:synced" {
		t.Fatalf("the read of 29001 was written onto the ticket that moved to 29777: %s", got)
	}
}

// a CRM that fails: the ticket backs off (in a session of its own, after the read) and nothing stays open
func TestR9StatusPollerBacksOffAFailedReadWithNoSessionHeld(t *testing.T) {
	r, ticket, tick := newR9Poller(t)
	r.crm.set(func(f *fakeK3G) { f.down = true })
	r.block()
	done := tick()
	r.awaitCRM(t)
	r.during(t)
	r.letGo()
	select {
	case res := <-done:
		if res.failed < 1 {
			t.Fatalf("tick = %+v", res)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the tick never finished")
	}
	if got := r.projection(ticket); got != "1:synced" {
		t.Fatalf("projection = %s", got)
	}
	if n := r.w.count(`SELECT count(*) FROM tickets WHERE id = $1 AND external_poll_failures > 0`, ticket); n != 1 {
		t.Fatalf("the failed read was not backed off")
	}
}
