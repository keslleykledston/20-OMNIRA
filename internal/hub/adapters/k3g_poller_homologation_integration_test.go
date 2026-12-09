package adapters_test

// Ticket status poller, conditions to turn it on in homologation (docs/ops/K3G-CRM-HOMOLOGATION.md, "Poller em homologação").
// Real PostgreSQL with the application's own role, the REAL poller, store and runtime resolver, and a FIXTURE of the K3G CRM
// (fakeK3G, k3g_crm_integration_test.go). A pass is a contract test, never "the real CRM was polled".

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	channelcrypto "github.com/omnira/omnira/internal/channels/adapters/crypto"
	channelports "github.com/omnira/omnira/internal/channels/ports"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
)

// k3gWithToken is erpFor with a token of its own, so a request can be traced to the credential that made it.
func (w *world) k3gWithToken(t *testing.T, tenantKey string, f *fakeK3G, token string) uuid.UUID {
	t.Helper()
	cipher, err := channelcrypto.NewAESGCM([]byte(erpCipherKey))
	w.must(err)
	conn := uuid.New()
	w.exec(`INSERT INTO channel_connections(id, tenant_id, channel, provider, provider_kind, external_number_id, status, capabilities)
	        VALUES($1,$2,'erp','k3g_crm','official',$3,'active','[]')`, conn, w.tenant[tenantKey], "erp-"+conn.String())
	ref, err := channeladapters.NewPostgresCredentialStore(w.owner, cipher).Store(w.ctx, conn, channelports.Credential{Fields: map[string]string{"base_url": f.srv.URL, "token": token}})
	w.must(err)
	w.exec(`UPDATE channel_connections SET secret_ref = $2 WHERE id = $1`, conn, ref)
	return conn
}

func (w *world) pollerFor(resolver *ticketsadapters.K3GTicketingRuntimeResolver) *ticketsapplication.StatusPoller {
	p := ticketsapplication.NewStatusPoller(ticketsadapters.NewLocalTicketStore(w.app), resolver,
		func(ctx context.Context, fn func(context.Context) error) error {
			return platformdb.WithTenantSession(ctx, w.app, uuid.Nil, true, fn)
		},
		func(ctx context.Context, tenant uuid.UUID, fn func(context.Context) error) error {
			return platformdb.WithSystemTenantSession(ctx, w.app, tenant, fn)
		})
	p.MinAge, p.Batch = 0, 50
	return p
}

func (w *world) linkedTicket(tenantKey, external string) uuid.UUID {
	id := uuid.New()
	w.exec(`INSERT INTO tickets (id, tenant_id, conversation_id, status, subject, topic_scoped, provider, external_ticket_id, external_status, sync_status)
	        VALUES ($1,$2,$3,'open','x',true,'k3g',$4,'1','synced')`, id, w.tenant[tenantKey], w.conv[tenantKey], external)
	return id
}

// Isolation and authorization: each organization is read with ITS OWN token against ITS OWN CRM; a ticket of A is never asked of B's CRM
// and the other way round; an organization with no CRM connection is skipped (backs off) and never read with another one's credential.
func TestK3GPollerReadsEachOrganizationWithItsOwnCredentialOnly(t *testing.T) {
	w := newWorld(t)
	_, resolver := w.crmAPI(t)
	crmA, crmB := newFakeK3G(t), newFakeK3G(t)
	connB := w.k3gWithToken(t, "B", crmB, "token-of-tenant-B")
	w.k3gWithToken(t, "A", crmA, "token-of-tenant-A")
	crmA.set(func(f *fakeK3G) { f.status["70001"] = 5; f.company["70001"] = "co-1" })
	crmB.set(func(f *fakeK3G) { f.status["70002"] = 6; f.company["70002"] = "co-1" })
	ta, tb := w.linkedTicket("A", "70001"), w.linkedTicket("B", "70002")

	res := w.pollerFor(resolver).Tick(context.Background())
	if res.Checked != 2 || res.Changed != 2 || res.Failed != 0 {
		t.Fatalf("tick = %+v, want checked=2 changed=2 failed=0 (a ticket asked of the other organization's CRM would 404)", res)
	}
	if got := w.ownerOne(`SELECT external_status FROM tickets WHERE id = $1`, ta); got != "5" {
		t.Errorf("A's ticket = %q", got)
	}
	if got := w.ownerOne(`SELECT external_status FROM tickets WHERE id = $1`, tb); got != "6" {
		t.Errorf("B's ticket = %q", got)
	}
	for name, c := range map[string]struct {
		crm  *fakeK3G
		want string
	}{"A": {crmA, "Bearer token-of-tenant-A"}, "B": {crmB, "Bearer token-of-tenant-B"}} {
		c.crm.mu.Lock()
		auths := append([]string{}, c.crm.auths...)
		c.crm.mu.Unlock()
		if len(auths) == 0 {
			t.Fatalf("CRM %s was never read", name)
		}
		for _, a := range auths {
			if a != c.want {
				t.Fatalf("CRM %s received %q, want only %q", name, a, c.want)
			}
		}
	}
	// B loses its credential reference: its ticket backs off, A's is still read, and nobody reads B's ticket with A's credential
	w.exec(`UPDATE channel_connections SET secret_ref = NULL WHERE id = $1`, connB)
	w.exec(`UPDATE tickets SET external_status = '1', last_synced_at = NULL WHERE id = ANY($1)`, []uuid.UUID{ta, tb})
	crmA.set(func(f *fakeK3G) { f.status["70001"] = 6 })
	crmA.mu.Lock()
	before := len(crmA.auths)
	crmA.mu.Unlock()
	res = w.pollerFor(resolver).Tick(context.Background())
	if res.Failed != 1 {
		t.Fatalf("tick without B's credential = %+v, want failed=1", res)
	}
	if got := w.ownerOne(`SELECT external_status FROM tickets WHERE id = $1`, ta); got != "6" {
		t.Errorf("A's ticket must still be read: %q", got)
	}
	if n := w.count(`SELECT count(*) FROM tickets WHERE id = $1 AND external_poll_failures = 1 AND external_poll_next_at > now()`, tb); n != 1 {
		t.Errorf("B's ticket must back off")
	}
	crmA.mu.Lock()
	after := len(crmA.auths)
	crmA.mu.Unlock()
	if after-before != 1 {
		t.Errorf("CRM A received %d requests for one ticket of A", after-before)
	}
}

// Load and failure handling: the CRM being down never panics or stops the poller; the ticket stays as it was, backs off 5 min x 2^failures
// capped at 6 h, and a good read clears it. The batch is bounded.
func TestK3GPollerCRMDownBacksOffOnTheDocumentedScheduleAndRecovers(t *testing.T) {
	w := newWorld(t)
	_, resolver := w.crmAPI(t)
	crm := newFakeK3G(t)
	w.k3gFor(t, "A", crm)
	crm.set(func(f *fakeK3G) { f.status["71001"] = 5; f.company["71001"] = "co-1"; f.down = true })
	id := w.linkedTicket("A", "71001")
	p := w.pollerFor(resolver)

	wantMinutes := []float64{5, 10, 20, 40, 80, 160, 320, 360, 360} // 5 min x 2^failures, capped at 6 h
	for i, want := range wantMinutes {
		w.exec(`UPDATE tickets SET external_poll_next_at = now() - interval '1 second' WHERE id = $1`, id) // due again
		res := p.Tick(context.Background())
		if res.Failed != 1 || res.Changed != 0 {
			t.Fatalf("failure %d: tick = %+v", i+1, res)
		}
		var mins float64
		var failures int
		w.must(w.owner.QueryRow(w.ctx, `SELECT extract(epoch FROM external_poll_next_at - now())/60, external_poll_failures FROM tickets WHERE id = $1`, id).Scan(&mins, &failures))
		if failures != i+1 || mins < want-0.5 || mins > want+0.1 {
			t.Fatalf("after failure %d: next attempt in %.2f min (%d failures), want %.0f min", i+1, mins, failures, want)
		}
		if got := w.ownerOne(`SELECT external_status FROM tickets WHERE id = $1`, id); got != "1" {
			t.Fatalf("a failed read must leave the projection alone, got %q", got)
		}
	}
	// while it backs off, a tick does not even ask the CRM
	crm.mu.Lock()
	before := len(crm.auths)
	crm.mu.Unlock()
	if res := p.Tick(context.Background()); res.Checked != 0 || res.Failed != 0 {
		t.Fatalf("a backing-off ticket was read again: %+v", res)
	}
	crm.mu.Lock()
	if len(crm.auths) != before {
		t.Fatal("the CRM was called for a ticket that is backing off")
	}
	crm.mu.Unlock()
	// the CRM is back: the next due read changes the projection and clears the backoff
	crm.set(func(f *fakeK3G) { f.down = false })
	w.exec(`UPDATE tickets SET external_poll_next_at = now() - interval '1 second' WHERE id = $1`, id)
	if res := p.Tick(context.Background()); res.Changed != 1 || res.Failed != 0 {
		t.Fatalf("after recovery: %+v", res)
	}
	if n := w.count(`SELECT count(*) FROM tickets WHERE id = $1 AND external_status = '5' AND external_poll_failures = 0 AND external_poll_next_at IS NULL`, id); n != 1 {
		t.Fatal("a good read must update the status and clear the backoff")
	}
}

// Load: one tick reads at most Batch tickets (default 50, minimum age 5 min), never the whole table.
func TestK3GPollerTickIsBoundedByTheBatchAndTheMinimumAge(t *testing.T) {
	w := newWorld(t)
	_, resolver := w.crmAPI(t)
	crm := newFakeK3G(t)
	w.k3gFor(t, "A", crm)
	for i := 0; i < 12; i++ {
		ext := strconv.Itoa(72000 + i)
		crm.set(func(f *fakeK3G) { f.status[ext] = 1; f.company[ext] = "co-1" })
		w.linkedTicket("A", ext)
	}
	p := w.pollerFor(resolver)
	if def := ticketsapplication.NewStatusPoller(nil, nil, nil, nil); def.Batch != 50 || def.MinAge != 5*time.Minute || strings.Join(def.ClosedCodes, ",") != "5,6" {
		t.Fatalf("defaults: batch=%d minAge=%s closed=%v", def.Batch, def.MinAge, def.ClosedCodes)
	}
	p.Batch = 5
	if res := p.Tick(context.Background()); res.Checked != 5 {
		t.Fatalf("a tick read %d tickets, want the batch of 5", res.Checked)
	}
	// the 5 just read were synced a moment ago: with a minimum age of 1 h only the 7 never synced are due, then nothing is
	p.MinAge, p.Batch = time.Hour, 50
	if res := p.Tick(context.Background()); res.Checked != 7 {
		t.Fatalf("with a minimum age, only the never-synced tickets are due: %+v", res)
	}
	if res := p.Tick(context.Background()); res.Checked != 0 {
		t.Fatalf("tickets synced a moment ago were read again: %+v", res)
	}
}
