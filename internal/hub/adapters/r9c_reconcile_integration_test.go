package adapters_test

// CP.09 R9 (class 2), the reconciliation of a stuck create attempt ("external_exists"). The action locked the attempt (FOR UPDATE) in the request's transaction
// for the whole read of the ERP. It now locks and checks in one session, COMMITS (the lock and the connection go back), reads the ERP with nothing held, and
// writes the local ticket, the attempt and the audit in ONE new session of the actor, under a new lock that must find the attempt exactly as it was read.
//
// Real PostgreSQL, the application's role, a pool of 2 connections, the real handler; the ERP is the R9 fixture (its "get" endpoint can be held).

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	channelcrypto "github.com/omnira/omnira/internal/channels/adapters/crypto"
	"github.com/omnira/omnira/internal/platform/authn"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
)

type r9cRec struct {
	*r9Env
	supervisor uuid.UUID
}

func newR9cRec(t *testing.T) *r9cRec {
	t.Helper()
	e := newR9Env(t)
	w, p := e.w, e.small
	cipher, err := channelcrypto.NewAESGCM([]byte(erpCipherKey))
	w.must(err)
	resolver := ticketsadapters.NewK3GTicketingRuntimeResolver(p, channeladapters.NewPostgresChannelConnectionRepository(p), channeladapters.NewPostgresCredentialStore(p, cipher)).WithNet(w.testCRMNet())
	th := ticketsadapters.NewHandler(p).WithReconciliation(resolver, auditadapters.NewPostgresAuditEventRepository(p))
	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(p), tenancyadapters.NewPostgresTenantRepository(p))
	session := tenancyadapters.AuthorizationMiddleware(p, authz)
	who := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if u, err := uuid.Parse(r.Header.Get("X-Test-User")); err == nil {
				r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{UserID: u}))
			}
			next.ServeHTTP(rw, r)
		})
	}
	mux := http.NewServeMux()
	mux.Handle("POST /api/v1/tenants/{tenant_id}/ticket-reconciliation/create/{attempt_id}/resolve", who(session(http.HandlerFunc(th.ResolveCreateAttempt))))
	e.h = mux
	return &r9cRec{r9Env: e, supervisor: w.tenantMember("A", "tenant_supervisor", "active")}
}

// stuck seeds a local ticket and a blocking create attempt (outcome_unknown) of tenant A.
func (c *r9cRec) stuck() (attempt, ticket uuid.UUID) {
	conv := c.conv(c.supervisor, "")
	ticket = uuid.MustParse(c.w.ownerOne(`SELECT id::text FROM tickets WHERE conversation_id = $1`, conv))
	attempt = uuid.New()
	c.w.exec(`INSERT INTO ticket_external_create_attempts (id, tenant_id, conversation_id, actor_user_id, idempotency_key, request_hash, state, local_ticket_id)
		VALUES ($1, $2, $3, $4, $5, $6, 'outcome_unknown', $7)`, attempt, c.w.tenant["A"], conv, c.supervisor, "seed-"+attempt.String(), "hash-"+attempt.String(), ticket)
	return
}

func (c *r9cRec) path(attempt uuid.UUID) string {
	return "/api/v1/tenants/" + c.w.tenant["A"].String() + "/ticket-reconciliation/create/" + attempt.String() + "/resolve"
}

func (c *r9cRec) body(ext string) string {
	return `{"resolution":"external_exists","external_ticket_id":"` + ext + `","note":"achei no ERP pelo cliente e horario"}`
}

func (c *r9cRec) audits(attempt uuid.UUID) int {
	return c.w.count(`SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND resource_id = $2 AND action = 'ticket.create_attempt_reconciled'`, c.w.tenant["A"], attempt)
}

func (c *r9cRec) actor() r9Actor {
	u := c.supervisor
	return r9Actor{user: u, name: "supervisor", revoke: func() { c.w.exec(`UPDATE memberships SET status = 'inactive' WHERE user_id = $1`, u) }}
}

// lockFree: the attempt row can be locked by another session right now (a request that kept FOR UPDATE through the ERP read would fail this).
func (c *r9cRec) lockFree(attempt uuid.UUID) bool {
	c.t.Helper()
	tx, err := c.w.owner.Begin(c.w.ctx)
	c.w.must(err)
	defer func() { _ = tx.Rollback(c.w.ctx) }()
	_, err = tx.Exec(c.w.ctx, `SELECT 1 FROM ticket_external_create_attempts WHERE id = $1 FOR UPDATE NOWAIT`, attempt)
	return err == nil
}

// The ERP is read with no transaction, no connection and no row lock; the action then lands in one transaction.
func TestR9CReconcileHoldsNoTransactionNorLockWhileTheERPAnswers(t *testing.T) {
	c := newR9cRec(t)
	a := c.actor()
	attempt, ticket := c.stuck()
	ext := c.ext()
	g := c.crm.hold("get")
	call := c.start(context.Background(), a, c.path(attempt), c.body(ext), "reconcile-"+uuid.NewString()[:8])
	g.waitEntered(t)
	c.nothingHeld("while the ERP is read")
	if !c.lockFree(attempt) {
		t.Error("the attempt row is still locked while the ERP answers")
	}
	g.open()
	code, b := call.wait(t)
	if code != 200 || !strings.Contains(b, `"confirmed_success"`) {
		t.Fatalf("after the release: %d %s", code, b)
	}
	if got := c.w.ownerOne(`SELECT state FROM ticket_external_create_attempts WHERE id = $1`, attempt); got != "confirmed_success" {
		t.Errorf("attempt = %q", got)
	}
	if got := c.w.ownerOne(`SELECT COALESCE(external_ticket_id, '') FROM tickets WHERE id = $1`, ticket); got != ext {
		t.Errorf("local ticket linked to %q, want %q", got, ext)
	}
	if c.audits(attempt) != 1 {
		t.Errorf("audits = %d, want 1", c.audits(attempt))
	}
	c.nothingHeld("after the answer")
	c.crm.release("get")
}

// The attempt moves while the ERP is read (another action touched it): nothing is written, the answer is a conflict.
func TestR9CReconcileAnAttemptThatMovedWhileTheERPAnsweredChangesNothing(t *testing.T) {
	c := newR9cRec(t)
	a := c.actor()
	attempt, ticket := c.stuck()
	g := c.crm.hold("get")
	call := c.start(context.Background(), a, c.path(attempt), c.body(c.ext()), "reconcile-"+uuid.NewString()[:8])
	g.waitEntered(t)
	c.w.exec(`UPDATE ticket_external_create_attempts SET updated_at = updated_at + interval '1 second' WHERE id = $1`, attempt) // still stuck, but not the row that was read
	g.open()
	code, b := call.wait(t)
	if code != 409 || !strings.Contains(b, "attempt_changed") {
		t.Errorf("attempt that moved: %d %s, want 409 attempt_changed", code, b)
	}
	if got := c.w.ownerOne(`SELECT state FROM ticket_external_create_attempts WHERE id = $1`, attempt); got != "outcome_unknown" {
		t.Errorf("attempt = %q, want unchanged", got)
	}
	if got := c.w.ownerOne(`SELECT COALESCE(external_ticket_id, '') FROM tickets WHERE id = $1`, ticket); got != "" {
		t.Errorf("local ticket was linked to %q", got)
	}
	if c.audits(attempt) != 0 {
		t.Error("an audit was written for an action that changed nothing")
	}
	c.crm.release("get")
}

// A decision taken by someone else while the ERP is read is not overwritten (the other one finished first).
func TestR9CReconcileAnAttemptReconciledMeanwhileIsNotOverwritten(t *testing.T) {
	c := newR9cRec(t)
	a := c.actor()
	attempt, _ := c.stuck()
	g := c.crm.hold("get")
	call := c.start(context.Background(), a, c.path(attempt), c.body(c.ext()), "reconcile-"+uuid.NewString()[:8])
	g.waitEntered(t)
	c.w.exec(`UPDATE ticket_external_create_attempts SET state = 'confirmed_failure', reconciled_at = now(), reconciled_by = $2, reconciled_from_state = 'outcome_unknown',
		reconciliation_key = 'someone-else-1', reconciliation_verified = false, reconciliation_note = 'conferido por outra pessoa', reconciliation_request_hash = repeat('a', 64) WHERE id = $1`, attempt, c.supervisor)
	g.open()
	code, b := call.wait(t)
	if code != 409 {
		t.Errorf("attempt reconciled meanwhile: %d %s, want 409", code, b)
	}
	if got := c.w.ownerOne(`SELECT state FROM ticket_external_create_attempts WHERE id = $1`, attempt); got != "confirmed_failure" {
		t.Errorf("attempt = %q, the other decision was overwritten", got)
	}
	c.crm.release("get")
}

// The person loses the permission while the ERP is read: the action is theirs, so nothing is recorded and the answer is a refusal.
func TestR9CReconcileAPersonWhoLosesTheMembershipWhileTheERPAnswersChangesNothing(t *testing.T) {
	c := newR9cRec(t)
	a := c.actor()
	attempt, ticket := c.stuck()
	g := c.crm.hold("get")
	call := c.start(context.Background(), a, c.path(attempt), c.body(c.ext()), "reconcile-"+uuid.NewString()[:8])
	g.waitEntered(t)
	a.revoke()
	g.open()
	code, b := call.wait(t)
	if code != 403 && code != 404 {
		t.Errorf("after losing the membership: %d %s, want 403/404", code, b)
	}
	if strings.Contains(b, `"state"`) || strings.Contains(b, `"external_ticket_id"`) {
		t.Errorf("the refusal carries data: %s", b)
	}
	if got := c.w.ownerOne(`SELECT state FROM ticket_external_create_attempts WHERE id = $1`, attempt); got != "outcome_unknown" {
		t.Errorf("attempt = %q, want unchanged", got)
	}
	if got := c.w.ownerOne(`SELECT COALESCE(external_ticket_id, '') FROM tickets WHERE id = $1`, ticket); got != "" {
		t.Errorf("local ticket was linked to %q", got)
	}
	c.crm.release("get")
}

// Tenant B's attempt does not exist for a person of tenant A.
func TestR9CReconcileAnAttemptOfAnotherTenantIsNotFound(t *testing.T) {
	c := newR9cRec(t)
	a := c.actor()
	other := uuid.New()
	c.w.exec(`INSERT INTO ticket_external_create_attempts (id, tenant_id, conversation_id, actor_user_id, idempotency_key, request_hash, state)
		VALUES ($1, $2, $3, $4, $5, $6, 'outcome_unknown')`, other, c.w.tenant["B"], c.w.conv["B"], c.supervisor, "seed-"+other.String(), "hash-"+other.String())
	before := c.crm.n("get")
	code, b := c.do(a, c.path(other), c.body(c.ext()), "reconcile-"+uuid.NewString()[:8])
	if code != 404 {
		t.Errorf("another tenant's attempt: %d %s, want 404", code, b)
	}
	if c.crm.n("get") != before {
		t.Error("the ERP was read for an attempt that is not the tenant's")
	}
	if got := c.w.ownerOne(`SELECT state FROM ticket_external_create_attempts WHERE id = $1`, other); got != "outcome_unknown" {
		t.Errorf("tenant B's attempt = %q", got)
	}
}

// The same key twice at the same time: one change, one audit; the second answer is the replay.
func TestR9CReconcileTheSameKeyTwiceChangesOnceAndTheSecondIsAReplay(t *testing.T) {
	c := newR9cRec(t)
	a := c.actor()
	attempt, _ := c.stuck()
	ext := c.ext()
	key := "reconcile-" + uuid.NewString()[:8]
	g := c.crm.hold("get")
	first := c.start(context.Background(), a, c.path(attempt), c.body(ext), key)
	g.waitEntered(t)
	second := c.start(context.Background(), a, c.path(attempt), c.body(ext), key)
	g.waitEntered(t)
	c.nothingHeld("while two requests wait for the ERP")
	g.open()
	c1, b1 := first.wait(t)
	c2, b2 := second.wait(t)
	if c1 != 200 || c2 != 200 {
		t.Fatalf("first %d %s / second %d %s", c1, b1, c2, b2)
	}
	if !strings.Contains(b1, `"replayed":true`) && !strings.Contains(b2, `"replayed":true`) {
		t.Errorf("neither answer is a replay: %s | %s", b1, b2)
	}
	if c.audits(attempt) != 1 {
		t.Errorf("audits = %d, want 1", c.audits(attempt))
	}
	c.crm.release("get")
}

// The client goes away while the ERP is read: nothing stays held and the attempt is still stuck and reconcilable (nothing half written).
func TestR9CReconcileACancelledRequestLeavesNothingHeldAndTheAttemptReconcilable(t *testing.T) {
	c := newR9cRec(t)
	a := c.actor()
	attempt, _ := c.stuck()
	ext := c.ext()
	g := c.crm.hold("get")
	ctx, cancel := context.WithCancel(context.Background())
	call := c.start(ctx, a, c.path(attempt), c.body(ext), "reconcile-"+uuid.NewString()[:8])
	g.waitEntered(t)
	cancel()
	c.nothingHeld("after the client went away")
	g.open()
	call.wait(t)
	c.nothingHeld("after the handler returned")
	if got := c.w.ownerOne(`SELECT state FROM ticket_external_create_attempts WHERE id = $1`, attempt); got != "outcome_unknown" && got != "confirmed_success" {
		t.Errorf("attempt = %q, want a consistent state", got)
	}
	c.crm.release("get")
	if got := c.w.ownerOne(`SELECT state FROM ticket_external_create_attempts WHERE id = $1`, attempt); got == "outcome_unknown" {
		if code, b := c.do(a, c.path(attempt), c.body(ext), "reconcile-"+uuid.NewString()[:8]); code != 200 {
			t.Errorf("reconciling again: %d %s", code, b)
		}
	}
	c.nothingHeld("at the end")
}

// An ERP that cannot be read changes nothing and answers 502; an unknown id is 422.
func TestR9CReconcileAnERPThatCannotBeReadChangesNothing(t *testing.T) {
	c := newR9cRec(t)
	a := c.actor()
	attempt, _ := c.stuck()
	c.crm.mode("get", "hangup")
	code, b := c.do(a, c.path(attempt), c.body(c.ext()), "reconcile-"+uuid.NewString()[:8])
	c.crm.mode("get", "")
	if code != 502 {
		t.Errorf("unreadable ERP: %d %s, want 502", code, b)
	}
	if got := c.w.ownerOne(`SELECT state FROM ticket_external_create_attempts WHERE id = $1`, attempt); got != "outcome_unknown" {
		t.Errorf("attempt = %q, want unchanged", got)
	}
	if c.audits(attempt) != 0 {
		t.Error("an audit was written for an action that changed nothing")
	}
	c.nothingHeld("after the failure")
}
