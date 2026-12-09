package adapters_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	retentionadapters "github.com/omnira/omnira/internal/retention/adapters"
	retentionapp "github.com/omnira/omnira/internal/retention/application"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
)

// The retention policy on real PostgreSQL: configuration per tenant, a simulation that deletes nothing, legal holds, the two switches and the confirmation that guard
// the erasure of the assistant's derived memory, dependencies (a proposal being settled protects its session), revoked access, and isolation between tenants.
func TestRetentionPolicySimulationHoldsAndGuardedErasureOnRealPostgres(t *testing.T) {
	w := newWorld(t)
	admin := w.tenantMember("A", "tenant_admin", "active")
	agent := w.tenantMember("A", "tenant_agent", "active")
	adminB := w.tenantMember("B", "tenant_admin", "active")

	build := func(serverOn bool) http.Handler {
		repo := auditadapters.NewPostgresAuditEventRepository(w.app)
		svc := retentionapp.NewService(retentionadapters.NewStore(w.app), retentionadapters.NewAuditor(repo), serverOn)
		h := retentionadapters.NewHandler(w.app, svc, repo)
		authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(w.app), tenancyadapters.NewPostgresTenantRepository(w.app))
		session := tenancyadapters.AuthorizationMiddleware(w.app, authz)
		mux := http.NewServeMux()
		h.Routes(mux, func(fn http.HandlerFunc) http.Handler { return session(fn) })
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if u, err := uuid.Parse(r.Header.Get("X-Test-User")); err == nil {
				r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{UserID: u}))
			}
			mux.ServeHTTP(rw, r)
		})
	}
	off, on := build(false), build(true)
	do := func(h http.Handler, user uuid.UUID, tenant, method, path, body string) (int, map[string]any, string) {
		req := httptest.NewRequest(method, "/api/v1/tenants/"+w.tenant[tenant].String()+"/retention"+path, strings.NewReader(body))
		req.Header.Set("X-Test-User", user.String())
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var m map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
		return rec.Code, m, rec.Body.String()
	}

	// ---- data: tenant A (what the policy judges) and tenant B (what it must never touch) ----
	w.exec(`INSERT INTO messages (tenant_id, conversation_id, direction, body, status, created_at) VALUES ($1,$2,'inbound','antiga','received', now() - interval '400 days')`, w.tenant["A"], w.conv["A"])
	w.exec(`INSERT INTO messages (tenant_id, conversation_id, direction, body, status, created_at) VALUES ($1,$2,'inbound','recente','received', now())`, w.tenant["A"], w.conv["A"])
	w.exec(`INSERT INTO messages (tenant_id, conversation_id, direction, body, status, created_at) VALUES ($1,$2,'inbound','antiga do B','received', now() - interval '400 days')`, w.tenant["B"], w.conv["B"])

	session := func(tenant string, user, conv uuid.UUID, idleDays int) uuid.UUID {
		id := uuid.New()
		w.exec(`INSERT INTO copilot_sessions (id, tenant_id, user_id, conversation_id, created_at, updated_at) VALUES ($1,$2,$3,$4, now() - ($5::int * interval '1 day'), now() - ($5::int * interval '1 day'))`,
			id, w.tenant[tenant], user, conv, idleDays)
		w.exec(`INSERT INTO copilot_messages (tenant_id, user_id, session_id, role, text) VALUES ($1,$2,$3,'user','pergunta privada')`, w.tenant[tenant], user, id)
		w.exec(`INSERT INTO copilot_messages (tenant_id, user_id, session_id, role, text) VALUES ($1,$2,$3,'assistant','resposta privada')`, w.tenant[tenant], user, id)
		return id
	}
	proposal := func(tenant string, user, sess uuid.UUID, state string) {
		w.exec(`INSERT INTO copilot_proposals (tenant_id, user_id, session_id, kind, state, payload_hash, expires_at) VALUES ($1,$2,$3,'ticket_followup',$4,repeat('a',64), now() + interval '1 hour')`, w.tenant[tenant], user, sess, state)
	}
	aged := session("A", agent, w.conv["A"], 120)     // idle past 90 days: eligible
	fresh := session("A", admin, w.conv["A2"], 5)     // recent: stays
	proposal("A", agent, aged, "done")                // a finished proposal goes with its session
	settling := session("A", admin, w.conv["A"], 200) // old, but a proposal is still being settled: protected
	proposal("A", admin, settling, "uncertain")
	heldSess := session("A", agent, w.conv["A2"], 150) // old, in a conversation that will be under legal hold
	revokedUser := w.tenantMember("A", "tenant_agent", "revoked")
	revoked := session("A", revokedUser, w.conv["A0"], 2) // recent, but its author lost access: eligible at once
	agedB := session("B", adminB, w.conv["B"], 300)

	count := func(sql string, args ...any) int { return w.count(sql, args...) }
	tryAs := func(user uuid.UUID, sql string, args ...any) error { _, err := w.write(user, sql, args...); return err }
	snapshot := func() [6]int {
		return [6]int{count(`SELECT count(*) FROM messages WHERE tenant_id=$1`, w.tenant["A"]), count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action NOT LIKE 'retention.%'`, w.tenant["A"]),
			count(`SELECT count(*) FROM copilot_sessions WHERE tenant_id=$1`, w.tenant["A"]), count(`SELECT count(*) FROM copilot_messages WHERE tenant_id=$1`, w.tenant["A"]),
			count(`SELECT count(*) FROM copilot_sessions WHERE tenant_id=$1`, w.tenant["B"]), count(`SELECT count(*) FROM messages WHERE tenant_id=$1`, w.tenant["B"])}
	}
	before := snapshot()

	t.Run("only the administrator of the tenant reads or changes the policy; each tenant has its own", func(t *testing.T) {
		if code, _, b := do(on, agent, "A", "GET", "", ""); code != 403 {
			t.Fatalf("an agent: %d %s", code, b)
		}
		if code, _, b := do(on, adminB, "A", "GET", "", ""); code != 403 && code != 404 {
			t.Fatalf("the administrator of another tenant: %d %s", code, b)
		}
		code, m, b := do(on, admin, "A", "GET", "", "")
		pol, _ := m["policy"].(map[string]any)
		if code != 200 || m["configured"] != false || pol["messages_days"] != float64(365) || pol["copilot_private_days"] != float64(90) || pol["enforcement_enabled"] != false || m["server_erasure_enabled"] != true {
			t.Fatalf("defaults: %d %s", code, b)
		}
		if code, m, b := do(on, admin, "A", "PUT", "", `{"copilot_private_days":60,"audit_days":400}`); code != 200 || m["configured"] != true || m["policy"].(map[string]any)["copilot_private_days"] != float64(60) {
			t.Fatalf("update: %d %s", code, b)
		}
		if code, _, b := do(on, admin, "A", "PUT", "", `{"messages_days":1}`); code != 422 {
			t.Fatalf("out of range: %d %s", code, b)
		}
		if code, _, b := do(on, admin, "A", "PUT", "", `{"tenant_id":"`+uuid.NewString()+`"}`); code != 400 {
			t.Fatalf("an unknown field: %d %s", code, b)
		}
		if code, m, _ := do(on, adminB, "B", "GET", "", ""); code != 200 || m["configured"] != false {
			t.Fatalf("B must not inherit A's policy: %v", m)
		}
		if w.count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action='retention.policy_updated'`, w.tenant["A"]) != 1 {
			t.Fatal("the policy change must be audited once")
		}
		if code, _, _ := do(on, admin, "A", "PUT", "", `{"copilot_private_days":90}`); code != 200 { // back to the proposed value for the checks below
			t.Fatal("reset")
		}
	})

	t.Run("a simulation reports what is past retention and deletes nothing", func(t *testing.T) {
		code, m, b := do(on, admin, "A", "POST", "/simulate", "")
		if code != 200 || m["status"] != "completed" {
			t.Fatalf("simulate: %d %s", code, b)
		}
		rep := m["report"].(map[string]any)
		msgs := rep["messages"].(map[string]any)
		cp := rep["copilot_private"].(map[string]any)
		if msgs["past_retention"] != float64(1) || msgs["eligible"] != float64(1) {
			t.Fatalf("messages: %v", msgs)
		}
		if cp["eligible_sessions_aged"] != float64(2) || cp["eligible_sessions_access_revoked"] != float64(1) || cp["protected_by_pending_proposal"] != float64(1) || cp["held"] != float64(0) {
			t.Fatalf("copilot: %v", cp)
		}
		if cp["eligible_messages"] != float64(6) || cp["eligible_proposals"] != float64(1) { // aged+heldSess (not held yet) + revoked: 3 sessions x 2 messages
			t.Fatalf("copilot rows: %v", cp)
		}
		if rep["audit"].(map[string]any)["erasable"] != false {
			t.Fatal("the audit trail is never erasable")
		}
		if after := snapshot(); after != before {
			t.Fatalf("a simulation changed data: %v -> %v", before, after)
		}
		if w.count(`SELECT count(*) FROM retention_runs WHERE tenant_id=$1 AND kind='simulation'`, w.tenant["A"]) != 1 {
			t.Fatal("the simulation must be recorded")
		}
		_ = aged
		_ = fresh
	})

	t.Run("the erasure is refused, and the refusal recorded, until every switch and the confirmation are in place", func(t *testing.T) {
		if code, m, b := do(off, admin, "A", "POST", "/execute", `{"confirm":"`+retentionapp.ConfirmWord+`"}`); code != 409 || m["code"] != "server_switch_off" {
			t.Fatalf("server switch: %d %s", code, b)
		}
		if code, m, b := do(on, admin, "A", "POST", "/execute", `{"confirm":"`+retentionapp.ConfirmWord+`"}`); code != 409 || m["code"] != "tenant_switch_off" {
			t.Fatalf("tenant switch: %d %s", code, b)
		}
		if code, _, b := do(on, admin, "A", "PUT", "", `{"enforcement_enabled":true}`); code != 200 {
			t.Fatalf("enable: %d %s", code, b)
		}
		if code, m, b := do(on, admin, "A", "POST", "/execute", `{"confirm":"yes"}`); code != 409 || m["code"] != "not_confirmed" {
			t.Fatalf("confirmation: %d %s", code, b)
		}
		if code, _, b := do(on, agent, "A", "POST", "/execute", `{"confirm":"`+retentionapp.ConfirmWord+`"}`); code != 403 {
			t.Fatalf("an agent: %d %s", code, b)
		}
		if n := w.count(`SELECT count(*) FROM retention_runs WHERE tenant_id=$1 AND kind='execution' AND status='refused'`, w.tenant["A"]); n != 3 {
			t.Fatalf("the three refusals must be recorded, got %d", n)
		}
		if w.count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action='retention.execution_refused'`, w.tenant["A"]) != 3 {
			t.Fatal("refusals are audited")
		}
		if after := snapshot(); after != before {
			t.Fatalf("a refused erasure changed data: %v -> %v", before, after)
		}
	})

	t.Run("a legal hold protects: nothing it covers is eligible or erased", func(t *testing.T) {
		code, m, b := do(on, admin, "A", "POST", "/holds", `{"scope":"conversation","conversation_id":"`+w.conv["A2"].String()+`","reason":"processo 123 - preservar"}`)
		if code != 201 {
			t.Fatalf("hold: %d %s", code, b)
		}
		holdID := m["id"].(string)
		if code, _, b := do(on, admin, "A", "POST", "/holds", `{"scope":"conversation","conversation_id":"`+w.conv["A2"].String()+`","reason":"duplicada ok"}`); code != 409 {
			t.Fatalf("a second active hold on the same scope: %d %s", code, b)
		}
		if code, _, b := do(on, admin, "A", "POST", "/holds", `{"scope":"tenant","conversation_id":"`+w.conv["A"].String()+`","reason":"inconsistente"}`); code != 422 {
			t.Fatalf("scope/conversation mismatch: %d %s", code, b)
		}
		if code, _, b := do(on, admin, "A", "POST", "/holds", `{"scope":"conversation","conversation_id":"`+w.conv["B"].String()+`","reason":"conversa de outro tenant"}`); code != 404 {
			t.Fatalf("a conversation of another tenant: %d %s", code, b)
		}
		_, m, _ = do(on, admin, "A", "POST", "/simulate", "")
		cp := m["report"].(map[string]any)["copilot_private"].(map[string]any)
		if cp["held"] != float64(1) || cp["eligible_sessions_aged"] != float64(1) {
			t.Fatalf("the held session must leave the eligible set: %v", cp)
		}
		// release brings it back, and the hold stays on record (never deleted)
		if code, _, b := do(on, admin, "A", "POST", "/holds/"+holdID+"/release", ""); code != 200 {
			t.Fatalf("release: %d %s", code, b)
		}
		if code, _, _ := do(on, admin, "A", "POST", "/holds/"+holdID+"/release", ""); code != 404 {
			t.Fatal("releasing twice")
		}
		if w.count(`SELECT count(*) FROM retention_legal_holds WHERE id=$1 AND released_at IS NOT NULL`, uuid.MustParse(holdID)) != 1 {
			t.Fatal("a released hold stays on record")
		}
		// a tenant-wide hold blocks the whole erasure
		code, m, b = do(on, admin, "A", "POST", "/holds", `{"scope":"tenant","reason":"auditoria em curso"}`)
		if code != 201 {
			t.Fatalf("tenant hold: %d %s", code, b)
		}
		tenantHold := m["id"].(string)
		if code, m, b := do(on, admin, "A", "POST", "/execute", `{"confirm":"`+retentionapp.ConfirmWord+`"}`); code != 200 || !strings.Contains(b, `"blocked_by":"tenant_hold"`) || m["status"] != "completed" {
			t.Fatalf("under a tenant hold: %d %s", code, b)
		}
		if after := snapshot(); after != before {
			t.Fatalf("a tenant hold must block every erasure: %v -> %v", before, after)
		}
		if code, _, _ := do(on, admin, "A", "POST", "/holds/"+tenantHold+"/release", ""); code != 200 {
			t.Fatal("release tenant hold")
		}
		if w.count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action IN ('retention.hold_created','retention.hold_released')`, w.tenant["A"]) != 4 {
			t.Fatal("hold changes are audited")
		}
		// the reason (a legal matter) is not copied into the audit trail
		if w.count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND metadata::text LIKE '%processo 123%'`, w.tenant["A"]) != 0 {
			t.Fatal("the reason of a hold leaked into the audit trail")
		}
	})

	t.Run("the guarded erasure removes only the derived memory that is eligible, with its dependents", func(t *testing.T) {
		// protect the conversation of heldSess again to prove the exclusion at execution time too
		_, m, _ := do(on, admin, "A", "POST", "/holds", `{"scope":"conversation","conversation_id":"`+w.conv["A2"].String()+`","reason":"processo 123 - preservar"}`)
		holdID := m["id"].(string)
		code, m, b := do(on, admin, "A", "POST", "/execute", `{"confirm":"`+retentionapp.ConfirmWord+`"}`)
		if code != 200 || m["status"] != "completed" {
			t.Fatalf("execute: %d %s", code, b)
		}
		cp := m["report"].(map[string]any)["copilot_private"].(map[string]any)
		if cp["sessions_erased"] != float64(2) || cp["messages_erased"] != float64(4) || cp["proposals_erased"] != float64(1) {
			t.Fatalf("erased: %v", cp)
		}
		exists := func(id uuid.UUID) bool { return count(`SELECT count(*) FROM copilot_sessions WHERE id=$1`, id) == 1 }
		if exists(aged) || exists(revoked) {
			t.Fatal("an aged session and a session whose author lost access must go")
		}
		if !exists(fresh) || !exists(settling) || !exists(heldSess) || !exists(agedB) {
			t.Fatal("a recent session, one with a proposal being settled, a held one and another tenant's must stay")
		}
		if count(`SELECT count(*) FROM copilot_messages WHERE session_id IN ($1,$2)`, aged, revoked) != 0 || count(`SELECT count(*) FROM copilot_proposals WHERE session_id=$1`, aged) != 0 {
			t.Fatal("the dependents of an erased session must go with it")
		}
		after := snapshot()
		if after[0] != before[0] || after[1] != before[1] || after[4] != before[4] || after[5] != before[5] {
			t.Fatalf("operational history, audit and the other tenant must be untouched: %v -> %v", before, after)
		}
		if w.count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action='retention.executed'`, w.tenant["A"]) != 2 { // the run under the tenant hold (nothing erased) and this one
			t.Fatal("the erasure is audited")
		}
		// a second call has nothing left to erase
		if _, m, _ := do(on, admin, "A", "POST", "/execute", `{"confirm":"`+retentionapp.ConfirmWord+`"}`); m["report"].(map[string]any)["copilot_private"].(map[string]any)["sessions_erased"] != float64(0) {
			t.Fatal("idempotent")
		}
		_ = holdID
	})

	t.Run("another tenant's administrator cannot run the functions on this tenant, and an agent cannot call them at all", func(t *testing.T) {
		for _, q := range []string{
			`SELECT retention_report($1, now(), now(), now(), now(), now(), now())`,
			`SELECT retention_copilot_purge($1, now(), 10)`,
		} {
			if err := tryAs(adminB, q, w.tenant["A"]); err == nil || !strings.Contains(err.Error(), "not authorized") {
				t.Fatalf("%s as the other tenant's admin: %v", q, err)
			}
			if err := tryAs(agent, q, w.tenant["A"]); err == nil || !strings.Contains(err.Error(), "not authorized") {
				t.Fatalf("%s as an agent: %v", q, err)
			}
		}
		// the history of runs and holds is the administrator's alone
		if n := w.n(agent, `SELECT count(*) FROM retention_runs`); n != 0 {
			t.Fatalf("an agent reads %d runs", n)
		}
		if n := w.n(adminB, `SELECT count(*) FROM retention_runs WHERE tenant_id = $1`, w.tenant["A"]); n != 0 {
			t.Fatalf("the other tenant's admin reads %d runs", n)
		}
		runs, holds := w.count(`SELECT count(*) FROM retention_runs`), w.count(`SELECT count(*) FROM retention_legal_holds`)
		for _, q := range []string{`DELETE FROM retention_runs`, `UPDATE retention_runs SET status = 'completed'`, `DELETE FROM retention_legal_holds`} {
			if n, err := w.write(admin, q); err == nil && n != 0 {
				t.Fatalf("%s changed %d rows: the run history is append-only and a hold is released, never deleted", q, n)
			}
		}
		if w.count(`SELECT count(*) FROM retention_runs`) != runs || w.count(`SELECT count(*) FROM retention_legal_holds`) != holds {
			t.Fatal("rows disappeared")
		}
	})
}

// Codex review finding: a legal hold created while an erasure is running must not be ignored. Creating a hold and the erasure serialize on a per-tenant
// lock: the erasure waits for a hold whose transaction is already open, and reads the holds only after it commits.
func TestRetentionErasureWaitsForAHoldBeingCreated(t *testing.T) {
	w := newWorld(t)
	admin := w.tenantMember("A", "tenant_admin", "active")
	w.exec(`INSERT INTO tenant_retention_policies (tenant_id, enforcement_enabled) VALUES ($1, true)`, w.tenant["A"])
	sess := uuid.New()
	w.exec(`INSERT INTO copilot_sessions (id, tenant_id, user_id, conversation_id, created_at, updated_at) VALUES ($1,$2,$3,$4, now() - interval '200 days', now() - interval '200 days')`,
		sess, w.tenant["A"], admin, w.conv["A"])

	inserted, release, holdDone := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		holdDone <- platformdb.WithTenantSession(w.ctx, w.app, admin, false, func(c context.Context) error {
			q := platformdb.QuerierFromContext(c, w.app)
			if _, err := q.Exec(c, `INSERT INTO retention_legal_holds (tenant_id, scope, conversation_id, reason, created_by) VALUES ($1,'conversation',$2,'preservar',$3)`, w.tenant["A"], w.conv["A"], admin); err != nil {
				return err
			}
			close(inserted)
			<-release // the hold's transaction stays open (uncommitted) while the erasure starts
			return nil
		})
	}()
	<-inserted
	var once sync.Once
	releaseHold := func() { once.Do(func() { close(release) }) }
	t.Cleanup(releaseHold) // a failed assertion must not leave the hold's transaction open

	purged := make(chan string, 1)
	go func() {
		var raw string
		err := platformdb.WithTenantSession(w.ctx, w.app, admin, false, func(c context.Context) error {
			q := platformdb.QuerierFromContext(c, w.app)
			return q.QueryRow(c, `SELECT retention_copilot_purge($1, now() - interval '90 days', 200)::text`, w.tenant["A"]).Scan(&raw)
		})
		if err != nil {
			raw = "error: " + err.Error()
		}
		purged <- raw
	}()
	select {
	case r := <-purged:
		t.Fatalf("the erasure must wait for the hold being created, but returned: %s", r)
	case <-time.After(700 * time.Millisecond):
	}
	releaseHold()
	if err := <-holdDone; err != nil {
		t.Fatalf("hold: %v", err)
	}
	select {
	case r := <-purged:
		if !strings.Contains(r, `"sessions": 0`) {
			t.Fatalf("after the hold committed the erasure must not touch the held conversation: %s", r)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the erasure never resumed")
	}
	if w.count(`SELECT count(*) FROM copilot_sessions WHERE id=$1`, sess) != 1 {
		t.Fatal("the session under the concurrent hold was erased")
	}
}

// Codex review round 2: switching the tenant's enforcement off takes effect before the next batch even when it races with one that already started: the
// erasure takes the per-tenant lock first and only then reads the switch.
func TestRetentionErasureWaitsForTheEnforcementSwitchBeingTurnedOff(t *testing.T) {
	w := newWorld(t)
	admin := w.tenantMember("A", "tenant_admin", "active")
	w.exec(`INSERT INTO tenant_retention_policies (tenant_id, enforcement_enabled) VALUES ($1, true)`, w.tenant["A"])
	sess := uuid.New()
	w.exec(`INSERT INTO copilot_sessions (id, tenant_id, user_id, conversation_id, created_at, updated_at) VALUES ($1,$2,$3,$4, now() - interval '200 days', now() - interval '200 days')`,
		sess, w.tenant["A"], admin, w.conv["A"])

	updated, release, switchDone := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		switchDone <- platformdb.WithTenantSession(w.ctx, w.app, admin, false, func(c context.Context) error {
			q := platformdb.QuerierFromContext(c, w.app)
			if _, err := q.Exec(c, `UPDATE tenant_retention_policies SET enforcement_enabled = false WHERE tenant_id = $1`, w.tenant["A"]); err != nil {
				return err
			}
			close(updated)
			<-release // the switch's transaction stays open while an erasure batch starts
			return nil
		})
	}()
	<-updated
	var once sync.Once
	releaseSwitch := func() { once.Do(func() { close(release) }) }
	t.Cleanup(releaseSwitch)

	purged := make(chan string, 1)
	go func() {
		var raw string
		err := platformdb.WithTenantSession(w.ctx, w.app, admin, false, func(c context.Context) error {
			q := platformdb.QuerierFromContext(c, w.app)
			return q.QueryRow(c, `SELECT retention_copilot_purge($1, now() - interval '90 days', 200)::text`, w.tenant["A"]).Scan(&raw)
		})
		if err != nil {
			raw = "error: " + err.Error()
		}
		purged <- raw
	}()
	select {
	case r := <-purged:
		t.Fatalf("the erasure must wait for the switch being changed, but returned: %s", r)
	case <-time.After(700 * time.Millisecond):
	}
	releaseSwitch()
	if err := <-switchDone; err != nil {
		t.Fatalf("switch: %v", err)
	}
	select {
	case r := <-purged:
		if !strings.Contains(r, "enforcement is not enabled") {
			t.Fatalf("once the switch is off the erasure must refuse: %s", r)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the erasure never resumed")
	}
	if w.count(`SELECT count(*) FROM copilot_sessions WHERE id=$1`, sess) != 1 {
		t.Fatal("the session was erased after enforcement was turned off")
	}
}

// Codex review round 3: the cutoff the caller computed before the lock must not outlive a longer retention set meanwhile.
func TestRetentionErasureUsesThePolicyCurrentUnderTheLock(t *testing.T) {
	w := newWorld(t)
	admin := w.tenantMember("A", "tenant_admin", "active")
	w.exec(`INSERT INTO tenant_retention_policies (tenant_id, copilot_private_days, enforcement_enabled) VALUES ($1, 90, true)`, w.tenant["A"])
	sess := uuid.New()
	w.exec(`INSERT INTO copilot_sessions (id, tenant_id, user_id, conversation_id, created_at, updated_at) VALUES ($1,$2,$3,$4, now() - interval '120 days', now() - interval '120 days')`,
		sess, w.tenant["A"], admin, w.conv["A"])

	updated, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- platformdb.WithTenantSession(w.ctx, w.app, admin, false, func(c context.Context) error {
			q := platformdb.QuerierFromContext(c, w.app)
			if _, err := q.Exec(c, `UPDATE tenant_retention_policies SET copilot_private_days = 365 WHERE tenant_id = $1`, w.tenant["A"]); err != nil {
				return err
			}
			close(updated)
			<-release
			return nil
		})
	}()
	<-updated
	var once sync.Once
	releasePolicy := func() { once.Do(func() { close(release) }) }
	t.Cleanup(releasePolicy)

	purged := make(chan string, 1)
	go func() {
		var raw string
		// the cutoff of the OLD policy (90 days), as a caller that read the policy before the change would pass it
		err := platformdb.WithTenantSession(w.ctx, w.app, admin, false, func(c context.Context) error {
			q := platformdb.QuerierFromContext(c, w.app)
			return q.QueryRow(c, `SELECT retention_copilot_purge($1, now() - interval '90 days', 200)::text`, w.tenant["A"]).Scan(&raw)
		})
		if err != nil {
			raw = "error: " + err.Error()
		}
		purged <- raw
	}()
	time.Sleep(500 * time.Millisecond)
	releasePolicy()
	if err := <-done; err != nil {
		t.Fatalf("policy change: %v", err)
	}
	select {
	case r := <-purged:
		if !strings.Contains(r, `"sessions": 0`) {
			t.Fatalf("a session idle 120 days is inside the new 365-day retention and must not be erased: %s", r)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the erasure never resumed")
	}
	if w.count(`SELECT count(*) FROM copilot_sessions WHERE id=$1`, sess) != 1 {
		t.Fatal("the session was erased with a stale cutoff")
	}
}

// Codex review round 4: a proposal that starts to execute while an erasure batch selects its session must keep the session (and the record needed to
// reconcile an uncertain write): the transition takes a share lock on the session, which the erasure skips.
func TestRetentionErasureSkipsASessionWhoseProposalIsStartingToExecute(t *testing.T) {
	w := newWorld(t)
	admin := w.tenantMember("A", "tenant_admin", "active")
	w.exec(`INSERT INTO tenant_retention_policies (tenant_id, enforcement_enabled) VALUES ($1, true)`, w.tenant["A"])
	sess := uuid.New()
	w.exec(`INSERT INTO copilot_sessions (id, tenant_id, user_id, conversation_id, created_at, updated_at) VALUES ($1,$2,$3,$4, now() - interval '200 days', now() - interval '200 days')`,
		sess, w.tenant["A"], admin, w.conv["A"])
	prop := uuid.New()
	w.exec(`INSERT INTO copilot_proposals (id, tenant_id, user_id, session_id, kind, state, payload_hash, expires_at) VALUES ($1,$2,$3,$4,'ticket_followup','proposed',repeat('a',64), now() + interval '1 hour')`,
		prop, w.tenant["A"], admin, sess)

	started, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- platformdb.WithTenantSession(w.ctx, w.app, admin, false, func(c context.Context) error {
			q := platformdb.QuerierFromContext(c, w.app)
			if _, err := q.Exec(c, `UPDATE copilot_proposals SET state = 'executing' WHERE id = $1`, prop); err != nil {
				return err
			}
			close(started)
			<-release // the execution's transaction is still open when the erasure selects
			return nil
		})
	}()
	<-started
	var once sync.Once
	releaseExec := func() { once.Do(func() { close(release) }) }
	t.Cleanup(releaseExec)

	var raw string
	err := platformdb.WithTenantSession(w.ctx, w.app, admin, false, func(c context.Context) error {
		q := platformdb.QuerierFromContext(c, w.app)
		return q.QueryRow(c, `SELECT retention_copilot_purge($1, now() - interval '90 days', 200)::text`, w.tenant["A"]).Scan(&raw)
	})
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if !strings.Contains(raw, `"sessions": 0`) {
		t.Fatalf("the session whose proposal is starting to execute must be skipped: %s", raw)
	}
	releaseExec()
	if err := <-done; err != nil {
		t.Fatalf("execution: %v", err)
	}
	if w.count(`SELECT count(*) FROM copilot_proposals WHERE id=$1 AND state='executing'`, prop) != 1 || w.count(`SELECT count(*) FROM copilot_sessions WHERE id=$1`, sess) != 1 {
		t.Fatal("the executing proposal and its session must survive")
	}
}

// Codex review round 5: the erasure must never wait on a proposal row while it holds the session (a confirmation holds the proposal and then wants a share lock on the
// session: a lock-order cycle). A session with a proposal another transaction holds is left alone, and the confirmation then goes through.
func TestRetentionErasureDoesNotDeadlockWithAConfirmation(t *testing.T) {
	w := newWorld(t)
	admin := w.tenantMember("A", "tenant_admin", "active")
	w.exec(`INSERT INTO tenant_retention_policies (tenant_id, enforcement_enabled) VALUES ($1, true)`, w.tenant["A"])
	sess := uuid.New()
	w.exec(`INSERT INTO copilot_sessions (id, tenant_id, user_id, conversation_id, created_at, updated_at) VALUES ($1,$2,$3,$4, now() - interval '200 days', now() - interval '200 days')`,
		sess, w.tenant["A"], admin, w.conv["A"])
	prop := uuid.New()
	w.exec(`INSERT INTO copilot_proposals (id, tenant_id, user_id, session_id, kind, state, payload_hash, expires_at) VALUES ($1,$2,$3,$4,'ticket_followup','proposed',repeat('a',64), now() + interval '1 hour')`,
		prop, w.tenant["A"], admin, sess)

	holding, proceed, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- platformdb.WithTenantSession(w.ctx, w.app, admin, false, func(c context.Context) error {
			q := platformdb.QuerierFromContext(c, w.app)
			var one int
			if err := q.QueryRow(c, `SELECT 1 FROM copilot_proposals WHERE id = $1 FOR UPDATE`, prop).Scan(&one); err != nil { // the confirmation holds the proposal row...
				return err
			}
			close(holding)
			<-proceed // ...while the erasure runs, then moves the proposal into a state that needs the session
			_, err := q.Exec(c, `UPDATE copilot_proposals SET state = 'confirmed' WHERE id = $1`, prop)
			return err
		})
	}()
	<-holding
	var once sync.Once
	proceedNow := func() { once.Do(func() { close(proceed) }) }
	t.Cleanup(proceedNow)

	purged := make(chan string, 1)
	go func() {
		var raw string
		err := platformdb.WithTenantSession(w.ctx, w.app, admin, false, func(c context.Context) error {
			q := platformdb.QuerierFromContext(c, w.app)
			return q.QueryRow(c, `SELECT retention_copilot_purge($1, now() - interval '90 days', 200)::text`, w.tenant["A"]).Scan(&raw)
		})
		if err != nil {
			raw = "error: " + err.Error()
		}
		purged <- raw
	}()
	select {
	case r := <-purged:
		if !strings.Contains(r, `"sessions": 0`) {
			t.Fatalf("a session whose proposal another transaction holds must be left alone: %s", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the erasure waited on a proposal row while holding the session")
	}
	proceedNow()
	if err := <-done; err != nil {
		t.Fatalf("the confirmation must go through without a deadlock: %v", err)
	}
	if w.count(`SELECT count(*) FROM copilot_proposals WHERE id=$1 AND state='confirmed'`, prop) != 1 || w.count(`SELECT count(*) FROM copilot_sessions WHERE id=$1`, sess) != 1 {
		t.Fatal("the confirmed proposal and its session must survive")
	}
}
