package adapters_test

// Ticket status poller, LAB checks before homologation (docs/ops/POLLER-HOMOLOGACAO.md): two instances at once, load across five tenants, no
// loop between the CRM and OMNIRA, nothing secret in the log. Real PostgreSQL with the application's own role, the REAL poller and store, and the
// FIXTURE CRM (fakeK3G). A pass is a contract test, never "the real CRM was polled".

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
)

// addTenant adds one more tenant (with a contact and a conversation) to the world, for the load test (the world starts with A, B, C).
func (w *world) addTenant(key string) {
	tid := uuid.New()
	w.tenant[key] = tid
	w.exec(`INSERT INTO tenants (id, legal_name, status) VALUES ($1, $2, 'active')`, tid, "Tenant "+key+" "+tid.String()[:8])
	contact := uuid.New()
	w.exec(`INSERT INTO contacts (id, tenant_id, display_name, phone_e164) VALUES ($1, $2, $3, $4)`, contact, tid, "Cliente "+key, fmt.Sprintf("+5521%09d", time.Now().UnixNano()%1_000_000_000))
	w.queue1[key], w.queue2[key] = uuid.New(), uuid.New()
	w.exec(`INSERT INTO queues (id, tenant_id, name) VALUES ($1, $2, 'q1'), ($3, $2, 'q2')`, w.queue1[key], tid, w.queue2[key])
	w.conv[key] = w.conversation(tid, contact, &[]uuid.UUID{w.queue1[key]}[0])
}

// quiesce parks every linked ticket left by earlier tests of this database (a day ahead), so a test counts only its own.
func (w *world) quiesce() {
	w.exec(`UPDATE tickets SET external_poll_next_at = now() + interval '1 day' WHERE external_ticket_id IS NOT NULL`)
}

// statusEvents counts the events of one tenant's ticket (external ids repeat across tests: every fixture CRM numbers from 30000).
func (w *world) statusEvents(tenantKey, external string) int {
	return w.count(`SELECT count(*) FROM ticket_external_status_events WHERE tenant_id = $1 AND external_ticket_id = $2`, w.tenant[tenantKey], external)
}

// Two instances of the poller (two workers, a rolling deploy, a restart that overlaps) tick at the same moment over the same due tickets: every
// ticket is read ONCE in the CRM and records ONE status event. Without a claim both instances list the same ids, read them twice and write the
// same change twice.
func TestK3GPollerTwoInstancesAtOnceReadAndRecordEachTicketOnce(t *testing.T) {
	w := newWorld(t)
	w.quiesce()
	_, resolver := w.crmAPI(t)
	crm := newFakeK3G(t)
	crm.gate = func() { time.Sleep(15 * time.Millisecond) } // keeps the first instance inside its batch while the second one lists
	w.k3gFor(t, "A", crm)
	const n = 30
	var ext []string
	for i := 0; i < n; i++ {
		e := strconv.Itoa(73000 + i)
		ext = append(ext, e)
		crm.set(func(f *fakeK3G) { f.status[e] = 2; f.company[e] = "co-1" })
		w.linkedTicket("A", e)
	}
	var wg sync.WaitGroup
	results := make([]ticketsapplication.PollResult, 2)
	start := make(chan struct{})
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p := w.pollerFor(resolver)
			<-start
			results[i] = p.Tick(context.Background())
		}(i)
	}
	close(start)
	wg.Wait()
	if got := results[0].Checked + results[1].Checked; got != n {
		t.Errorf("the two instances read %d tickets between them (%+v), want exactly %d", got, results, n)
	}
	for _, e := range ext {
		if r := crm.reads(e); r != 1 {
			t.Errorf("ticket %s was read %d times in the CRM, want 1", e, r)
		}
		if ev := w.statusEvents("A", e); ev != 1 {
			t.Errorf("ticket %s has %d status events, want 1", e, ev)
		}
	}
}

// A claim is a lease, not a lock for good: an instance that dies after claiming leaves the tickets due again once the lease runs out, and a claimed
// ticket is not handed to another instance before that.
func TestK3GPollerClaimExpiresSoADeadInstanceDoesNotStrandTickets(t *testing.T) {
	w := newWorld(t)
	w.quiesce()
	store := ticketsadapters.NewLocalTicketStore(w.app)
	w.linkedTicket("A", "74001")
	list := func() int {
		var got []string
		err := platformdb.WithTenantSession(w.ctx, w.app, uuid.Nil, true, func(c context.Context) error {
			due, err := store.DueLinkedTickets(c, []string{"5", "6"}, 0, 50)
			for _, d := range due {
				got = append(got, d.TicketID.String())
			}
			return err
		})
		w.must(err)
		return len(got)
	}
	if n := list(); n != 1 {
		t.Fatalf("first claim: %d, want 1", n)
	}
	if n := list(); n != 0 {
		t.Fatalf("a claimed ticket was handed out again: %d", n)
	}
	w.exec(`UPDATE tickets SET external_poll_next_at = now() - interval '1 second' WHERE external_ticket_id = '74001'`) // the lease ran out (the instance died)
	if n := list(); n != 1 {
		t.Fatalf("after the lease: %d, want 1", n)
	}
}

// The same status change seen by two readers (the poller and an agent's explicit refresh, or a retried write) is ONE event in the timeline.
func TestK3GStatusChangeSeenTwiceIsOneEvent(t *testing.T) {
	w := newWorld(t)
	w.quiesce()
	store := ticketsadapters.NewLocalTicketStore(w.app)
	id := w.linkedTicket("A", "75001")
	record := func(from, to, source string) {
		err := platformdb.WithSystemTenantSession(w.ctx, w.app, w.tenant["A"], func(c context.Context) error {
			tk, err := store.GetLinkedTicket(c, id)
			if err != nil {
				return err
			}
			st := from
			tk.ExternalStatus = &st
			return store.RecordExternalStatusChange(c, tk, to, "Resolvido", source, time.Now().UTC())
		})
		w.must(err)
	}
	record("1", "5", "poll")
	record("1", "5", "refresh") // the other reader saw the same move
	if n := w.statusEvents("A", "75001"); n != 1 {
		t.Fatalf("the same 1>5 move produced %d events, want 1", n)
	}
	record("5", "1", "poll") // a real reopening is a new event
	record("1", "5", "poll") // and so is the next resolution, even though it repeats an old pair, once the move in between was recorded
	if n := w.statusEvents("A", "75001"); n != 3 {
		t.Fatalf("reopen + resolve again: %d events, want 3", n)
	}
}

// Context update and no loop: a ticket OMNIRA itself opened in the CRM is born with the status the CRM answered, so the first poll finds nothing
// to report (OMNIRA's own write is never reported back as a CRM change); the poller never writes to the CRM (only GETs); a real change made in the
// CRM reaches the timeline once, and polling again, with the CRM unchanged, adds nothing.
func TestK3GPollerNoEventForOmniraOwnTicketAndNoLoopWithTheCRM(t *testing.T) {
	w := newWorld(t)
	w.quiesce()
	w.connect("A")
	crm := newFakeK3G(t)
	api, resolver := w.crmAPI(t)
	w.k3gFor(t, "A", crm)
	member := w.tenantMember("A", "tenant_agent", "active")
	conv := w.conv["A"]
	w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, conv, member)
	base := "/api/v1/tenants/" + w.tenant["A"].String() + "/conversations/" + conv.String()
	kase := w.demand("A", conv, "Sem sinal")
	if code, _, b := api.do("POST", base+"/ticket", caseBody("co-1", "Sem sinal", kase), member, "", "Idempotency-Key", "poller-own-ticket-1"); code != 201 {
		t.Fatalf("OMNIRA opens the ticket: %d %s", code, b)
	}
	external := w.ownerOne(`SELECT external_ticket_id FROM tickets WHERE tenant_id = $1 AND service_case_id = $2`, w.tenant["A"], kase)
	p := w.pollerFor(resolver)
	p.MinAge = 0

	if res := p.Tick(context.Background()); res.Checked != 1 || res.Changed != 0 || res.Failed != 0 {
		t.Fatalf("first poll of OMNIRA's own ticket: %+v, want checked=1 changed=0", res)
	}
	if n := w.statusEvents("A", external); n != 0 {
		t.Fatalf("OMNIRA's own creation was reported as a CRM change: %d events", n)
	}
	crm.set(func(f *fakeK3G) { f.status[external] = 5 })
	if res := p.Tick(context.Background()); res.Changed != 1 {
		t.Fatalf("the CRM moved it: %+v", res)
	}
	for i := 0; i < 3; i++ {
		if res := p.Tick(context.Background()); res.Changed != 0 {
			t.Fatalf("poll %d with the CRM unchanged reported a change: %+v", i+2, res)
		}
	}
	if n := w.statusEvents("A", external); n != 1 {
		t.Fatalf("events = %d, want 1", n)
	}
	if code, _, b := api.do("GET", base+"/timeline", "", member, ""); code != 200 || strings.Count(b, "ticket_status_changed") != 1 || !strings.Contains(b, external) {
		t.Errorf("timeline must carry exactly one ticket_status_changed for %s: %d %s", external, code, b)
	}
	crm.mu.Lock()
	defer crm.mu.Unlock()
	for _, path := range crm.paths {
		if strings.HasPrefix(path, "POST ") || strings.HasPrefix(path, "PUT ") || strings.HasPrefix(path, "PATCH ") || strings.HasPrefix(path, "DELETE ") {
			if path != "POST /api/support/tickets" { // the one write is OMNIRA's own creation, before any poll
				t.Errorf("the poller wrote to the CRM: %s", path)
			}
		}
	}
	if len(crm.creates) != 1 {
		t.Errorf("CRM POSTs = %d, want 1 (the creation)", len(crm.creates))
	}
}

// Load (LAB numbers, see docs/ops/POLLER-HOMOLOGACAO.md): 200 linked tickets in 5 tenants, batch 50, one CRM per tenant. One of the five CRMs is down.
// Each tick asks the CRM at most Batch times, every ticket of a healthy tenant is read exactly once and changed once, the tenant whose CRM is down
// is asked once per ticket and then left alone (backoff), and nothing secret reaches the log even when the CRM echoes the credential it received.
func TestK3GPollerLoad200TicketsFiveTenantsBatch50(t *testing.T) {
	w := newWorld(t)
	w.quiesce()
	w.addTenant("D")
	w.addTenant("E")
	// the CRM net policy lists the tenants of the world: build it after D and E exist
	_, resolver := w.crmAPIWith(t, w.testCRMNet())

	const perTenant = 40
	keys := []string{"A", "B", "C", "D", "E"}
	crms := map[string]*fakeK3G{}
	ext := map[string][]string{}
	for ti, k := range keys {
		crm := newFakeK3G(t)
		crms[k] = crm
		w.k3gWithToken(t, k, crm, "secret-token-of-"+k)
		for i := 0; i < perTenant; i++ {
			e := strconv.Itoa(80000 + ti*1000 + i)
			ext[k] = append(ext[k], e)
			crm.set(func(f *fakeK3G) { f.status[e] = 2; f.company[e] = "co-1" })
			w.linkedTicket(k, e)
		}
	}
	crms["E"].set(func(f *fakeK3G) { f.down = true; f.echoAuth = true })

	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	p := w.pollerFor(resolver)
	p.MinAge, p.Batch = time.Hour, 50
	total := func() (n int) {
		for _, c := range crms {
			c.mu.Lock()
			n += len(c.paths)
			c.mu.Unlock()
		}
		return n
	}
	begin := time.Now()
	var sumChecked, sumChanged, sumFailed, ticks int
	for ; ticks < 12; ticks++ {
		before, t0 := total(), time.Now()
		res := p.Tick(context.Background())
		calls := total() - before
		t.Logf("LAB tick %d: checked=%d changed=%d failed=%d crm_calls=%d elapsed=%s", ticks+1, res.Checked, res.Changed, res.Failed, calls, time.Since(t0).Round(time.Millisecond))
		if calls > p.Batch {
			t.Errorf("tick %d asked the CRM %d times, the batch is %d", ticks+1, calls, p.Batch)
		}
		if res.Checked == 0 {
			break
		}
		sumChecked += res.Checked
		sumChanged += res.Changed
		sumFailed += res.Failed
	}
	t.Logf("LAB total: 200 tickets/5 tenants/batch 50: %d ticks, checked=%d changed=%d failed=%d, wall=%s", ticks, sumChecked, sumChanged, sumFailed, time.Since(begin).Round(time.Millisecond))

	if sumChecked != 200 || sumFailed != perTenant {
		t.Errorf("checked=%d failed=%d, want 200 and %d (only the tenant whose CRM is down fails)", sumChecked, sumFailed, perTenant)
	}
	for _, k := range keys {
		for _, e := range ext[k] {
			if r := crms[k].reads(e); r != 1 {
				t.Errorf("tenant %s ticket %s read %d times, want 1 (a failing one backs off, a healthy one is not due again within the minimum age)", k, e, r)
			}
			want := 1 // the fixture moved to 2, the projection started at 1
			if k == "E" {
				want = 0
			}
			if ev := w.statusEvents(k, e); ev != want {
				t.Errorf("tenant %s ticket %s has %d status events, want %d", k, e, ev, want)
			}
		}
		for _, a := range crms[k].auths {
			if a != "Bearer secret-token-of-"+k {
				t.Errorf("tenant %s CRM received %q", k, a)
			}
		}
	}
	if n := w.count(`SELECT count(*) FROM tickets WHERE external_poll_failures = 1 AND external_poll_next_at > now() AND tenant_id = $1`, w.tenant["E"]); n != perTenant {
		t.Errorf("tickets of the tenant with the CRM down in backoff: %d, want %d", n, perTenant)
	}
	if out := logs.String(); strings.Contains(out, "secret-token-of-") || strings.Contains(out, "Bearer") {
		t.Errorf("the log carries a credential:\n%s", out)
	}
}
