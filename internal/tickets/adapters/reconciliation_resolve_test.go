package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
	"github.com/omnira/omnira/internal/tool/connectors"
)

// Real-Postgres tests of the reconciliation ACTION on a stuck external create attempt (migration 000226, ADR-0013 addendum).
// The provider is a fake: CreateTicket must never be reached; external_exists always reads the ticket once (GetTicket) and requires a note.

type fakeReconcileConnector struct {
	mu       sync.Mutex
	gets     int
	creates  int
	snapshot *connectors.ExternalTicket
	getErr   error
}

func (f *fakeReconcileConnector) Name() string { return "k3g" }
func (f *fakeReconcileConnector) GetTicket(_ context.Context, id string) (*connectors.ExternalTicket, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets++
	if f.getErr != nil {
		return nil, f.getErr
	}
	if f.snapshot != nil {
		return f.snapshot, nil
	}
	return &connectors.ExternalTicket{ExternalID: id, ExternalStatus: "1", ExternalStatusLabel: "Aberto"}, nil
}
func (f *fakeReconcileConnector) CreateTicket(context.Context, connectors.CreateTicketRequest) (*connectors.ExternalTicket, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creates++
	return nil, errors.New("CreateTicket must never be called by reconciliation")
}
func (f *fakeReconcileConnector) UpdateTicketStatus(context.Context, string, connectors.ExternalStatusTarget) (*connectors.ExternalTicket, error) {
	return nil, errors.New("UpdateTicketStatus must never be called by reconciliation")
}

type fakeReconcileResolver struct{ conn *fakeReconcileConnector }

func (f fakeReconcileResolver) Resolve(context.Context, uuid.UUID) (*ports.TicketingRuntime, error) {
	return &ports.TicketingRuntime{TicketingConnector: f.conn, ConnectionID: uuid.New()}, nil
}

func newResolveHandler(app *pgxpool.Pool, conn *fakeReconcileConnector) *Handler {
	return NewHandler(app).WithReconciliation(fakeReconcileResolver{conn: conn}, auditadapters.NewPostgresAuditEventRepository(app))
}

func callResolve(t *testing.T, pool *pgxpool.Pool, h *Handler, tenantID, userID, attemptID uuid.UUID, source tenancydomain.AccessSource, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	target := "/api/v1/tenants/" + tenantID.String() + "/ticket-reconciliation/create/" + attemptID.String() + "/resolve"
	err := platformdb.WithTenantSession(context.Background(), pool, userID, false, func(sessionCtx context.Context) error {
		tc := &tenancydomain.TenantContext{TenantID: tenantID, ActorID: userID, Source: source}
		req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body)).WithContext(tenancydomain.WithTenantContext(sessionCtx, tc))
		req.SetPathValue("tenant_id", tenantID.String())
		req.SetPathValue("attempt_id", attemptID.String())
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		h.ResolveCreateAttempt(rec, req)
		return nil
	})
	if err != nil && rec.Code == http.StatusOK {
		t.Fatalf("tenant session: %v", err)
	}
	return rec
}

type attemptRow struct {
	state, provider, externalID string
	synced, reconciled          bool
	reconciledBy                *uuid.UUID
}

func loadAttemptRow(t *testing.T, seed *pgxpool.Pool, id uuid.UUID) attemptRow {
	t.Helper()
	var r attemptRow
	var provider, ext *string
	var syncedAt, reconciledAt *time.Time
	if err := seed.QueryRow(context.Background(), `SELECT state, provider, external_ticket_id, projection_synced_at, reconciled_at, reconciled_by
		FROM ticket_external_create_attempts WHERE id=$1`, id).Scan(&r.state, &provider, &ext, &syncedAt, &reconciledAt, &r.reconciledBy); err != nil {
		t.Fatalf("load attempt: %v", err)
	}
	if provider != nil {
		r.provider = *provider
	}
	if ext != nil {
		r.externalID = *ext
	}
	r.synced, r.reconciled = syncedAt != nil, reconciledAt != nil
	return r
}

func countReconcileAudits(t *testing.T, seed *pgxpool.Pool, tenantID, attemptID uuid.UUID) int {
	t.Helper()
	var n int
	if err := seed.QueryRow(context.Background(), `SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND resource_id=$2 AND action='ticket.create_attempt_reconciled'`,
		tenantID, attemptID).Scan(&n); err != nil {
		t.Fatalf("count audits: %v", err)
	}
	return n
}

// stuckAttempt seeds a local ticket + a blocking create attempt in the given state, updated `age` ago.
func stuckAttempt(t *testing.T, seed *pgxpool.Pool, tenantID, actorID uuid.UUID, state string, age time.Duration) (attemptID, ticketID, conversationID uuid.UUID) {
	t.Helper()
	ticketID = seedTicket(t, seed, tenantID, "Internet caiu", "open", "medium", time.Now().UTC())
	if err := seed.QueryRow(context.Background(), `SELECT conversation_id FROM tickets WHERE id=$1`, ticketID).Scan(&conversationID); err != nil {
		t.Fatalf("ticket conversation: %v", err)
	}
	at := time.Now().UTC().Add(-age)
	attemptID = seedCreateAttempt(t, seed, tenantID, conversationID, actorID, state, createAttemptSeed{localTicketID: &ticketID, createdAt: &at, updatedAt: &at})
	return
}

const notCreatedBody = `{"resolution":"not_created","note":"conferido no ERP: nada foi aberto"}`

func existsBody(id string) string {
	return `{"resolution":"external_exists","external_ticket_id":"` + id + `","note":"achei no ERP pelo cliente e horario"}`
}

func TestResolveRequiresTicketReconcile(t *testing.T) {
	seed, app := seedPool(t), appPool(t)
	tenantID := seedTenant(t, seed, "resolveperm")
	adminID := seedMember(t, seed, tenantID, "tenant_admin", "active")
	agentID := seedMember(t, seed, tenantID, "tenant_agent", "active")
	attemptID, _, _ := stuckAttempt(t, seed, tenantID, adminID, "outcome_unknown", time.Hour)

	conn := &fakeReconcileConnector{}
	h := newResolveHandler(app, conn)
	for i, body := range []string{notCreatedBody, existsBody("123")} {
		rec := callResolve(t, app, h, tenantID, agentID, attemptID, tenancydomain.AccessSourceDirect, "resolve-perm-"+string(rune('a'+i))+"-key", body)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("tenant_agent: HTTP %d, want exactly 403: %s", rec.Code, rec.Body.String())
		}
	}
	if got := loadAttemptRow(t, seed, attemptID); got.state != "outcome_unknown" || got.reconciled {
		t.Fatalf("attempt changed without permission: %+v", got)
	}
	if n := countReconcileAudits(t, seed, tenantID, attemptID); n != 0 {
		t.Fatalf("audit events = %d for a refused action, want 0", n)
	}
	if conn.gets != 0 || conn.creates != 0 {
		t.Fatalf("provider reached without permission: gets=%d creates=%d", conn.gets, conn.creates)
	}
}

func TestResolveRevokedMembershipIsRefused(t *testing.T) {
	seed, app := seedPool(t), appPool(t)
	tenantID := seedTenant(t, seed, "resolverevoked")
	adminID := seedMember(t, seed, tenantID, "tenant_admin", "active")
	revokedID := seedMember(t, seed, tenantID, "tenant_admin", "revoked")
	attemptID, _, _ := stuckAttempt(t, seed, tenantID, adminID, "outcome_unknown", time.Hour)

	rec := callResolve(t, app, newResolveHandler(app, &fakeReconcileConnector{}), tenantID, revokedID, attemptID, tenancydomain.AccessSourceDirect, "resolve-revoked-1", notCreatedBody)
	if rec.Code == http.StatusOK {
		t.Fatalf("revoked membership resolved an attempt")
	}
	if got := loadAttemptRow(t, seed, attemptID); got.state != "outcome_unknown" {
		t.Fatalf("attempt changed by a revoked membership: %+v", got)
	}
}

func TestResolveRefusesHubDelegatedContext(t *testing.T) {
	seed, app := seedPool(t), appPool(t)
	tenantID := seedTenant(t, seed, "resolvehub")
	adminID := seedMember(t, seed, tenantID, "tenant_admin", "active")
	attemptID, _, _ := stuckAttempt(t, seed, tenantID, adminID, "outcome_unknown", time.Hour)

	rec := callResolve(t, app, newResolveHandler(app, &fakeReconcileConnector{}), tenantID, adminID, attemptID, tenancydomain.AccessSourceHubServe, "resolve-hub-1", notCreatedBody)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("hub delegated context: HTTP %d, want 403", rec.Code)
	}
	if got := loadAttemptRow(t, seed, attemptID); got.state != "outcome_unknown" {
		t.Fatalf("attempt changed through a delegated context: %+v", got)
	}
}

func TestResolveCrossTenantIsNotFound(t *testing.T) {
	seed, app := seedPool(t), appPool(t)
	tenantA := seedTenant(t, seed, "resolveA")
	tenantB := seedTenant(t, seed, "resolveB")
	adminA := seedMember(t, seed, tenantA, "tenant_admin", "active")
	adminB := seedMember(t, seed, tenantB, "tenant_admin", "active")
	attemptA, _, _ := stuckAttempt(t, seed, tenantA, adminA, "outcome_unknown", time.Hour)

	// B's admin, in B's session, names A's attempt: invisible.
	rec := callResolve(t, app, newResolveHandler(app, &fakeReconcileConnector{}), tenantB, adminB, attemptA, tenancydomain.AccessSourceDirect, "resolve-cross-1", notCreatedBody)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("cross tenant: HTTP %d, want 404: %s", rec.Code, rec.Body.String())
	}
	if got := loadAttemptRow(t, seed, attemptA); got.state != "outcome_unknown" || got.reconciled {
		t.Fatalf("tenant B changed tenant A's attempt: %+v", got)
	}
	if countReconcileAudits(t, seed, tenantA, attemptA)+countReconcileAudits(t, seed, tenantB, attemptA) != 0 {
		t.Fatalf("an audit event was written for a refused cross-tenant action")
	}
}

func TestResolveRefusesAttemptThatIsNotStuck(t *testing.T) {
	seed, app := seedPool(t), appPool(t)
	tenantID := seedTenant(t, seed, "resolvenotstuck")
	adminID := seedMember(t, seed, tenantID, "tenant_admin", "active")
	h := newResolveHandler(app, &fakeReconcileConnector{})

	recent, _, _ := stuckAttempt(t, seed, tenantID, adminID, "in_flight", time.Minute)
	rec := callResolve(t, app, h, tenantID, adminID, recent, tenancydomain.AccessSourceDirect, "resolve-recent-1", notCreatedBody)
	if rec.Code != http.StatusConflict {
		t.Fatalf("recent in_flight: HTTP %d, want 409: %s", rec.Code, rec.Body.String())
	}
	if got := loadAttemptRow(t, seed, recent); got.state != "in_flight" {
		t.Fatalf("recent in_flight changed: %+v", got)
	}

	conv := seedConversation(t, seed, tenantID)
	failed := seedCreateAttempt(t, seed, tenantID, conv, adminID, "confirmed_failure", createAttemptSeed{})
	rec = callResolve(t, app, h, tenantID, adminID, failed, tenancydomain.AccessSourceDirect, "resolve-failed-1", existsBody("T-1"))
	if rec.Code != http.StatusConflict {
		t.Fatalf("confirmed_failure: HTTP %d, want 409", rec.Code)
	}
	if got := loadAttemptRow(t, seed, failed); got.state != "confirmed_failure" {
		t.Fatalf("confirmed_failure changed: %+v", got)
	}

	conv2 := seedConversation(t, seed, tenantID)
	ok := seedCreateAttempt(t, seed, tenantID, conv2, adminID, "confirmed_success", createAttemptSeed{provider: strp("k3g"), externalTicketID: strp("55")})
	rec = callResolve(t, app, h, tenantID, adminID, ok, tenancydomain.AccessSourceDirect, "resolve-success-1", notCreatedBody)
	if rec.Code != http.StatusConflict {
		t.Fatalf("confirmed_success: HTTP %d, want 409", rec.Code)
	}
	if got := loadAttemptRow(t, seed, ok); got.state != "confirmed_success" || got.externalID != "55" {
		t.Fatalf("confirmed_success changed: %+v", got)
	}
}

func TestResolveValidatesRequest(t *testing.T) {
	seed, app := seedPool(t), appPool(t)
	tenantID := seedTenant(t, seed, "resolvevalidate")
	adminID := seedMember(t, seed, tenantID, "tenant_admin", "active")
	attemptID, _, _ := stuckAttempt(t, seed, tenantID, adminID, "outcome_unknown", time.Hour)
	h := newResolveHandler(app, &fakeReconcileConnector{})

	for name, c := range map[string]struct{ key, body string }{
		"no key":          {"", notCreatedBody},
		"bad key":         {"short", notCreatedBody},
		"bad resolution":  {"resolve-validate-1", `{"resolution":"retry"}`},
		"missing ext id":  {"resolve-validate-2", `{"resolution":"external_exists","note":"conferido no ERP agora"}`},
		"ext id on fail":  {"resolve-validate-3", `{"resolution":"not_created","external_ticket_id":"9","note":"conferido no ERP agora"}`},
		"fail no note":    {"resolve-validate-7", `{"resolution":"not_created"}`},
		"fail short note": {"resolve-validate-8", `{"resolution":"not_created","note":"  ok ok   "}`},
		"exists no note":  {"resolve-validate-9", `{"resolution":"external_exists","external_ticket_id":"12"}`},
		"skip verify":     {"resolve-validate-10", `{"resolution":"external_exists","external_ticket_id":"12","verify":false,"note":"conferido no ERP agora"}`},
		"note too long":   {"resolve-validate-4", `{"resolution":"not_created","note":"` + strings.Repeat("x", 501) + `"}`},
		"malformed json":  {"resolve-validate-5", `{"resolution":`},
		"control char id": {"resolve-validate-6", `{"resolution":"external_exists","external_ticket_id":"12\n3","note":"conferido no ERP agora"}`},
	} {
		rec := callResolve(t, app, h, tenantID, adminID, attemptID, tenancydomain.AccessSourceDirect, c.key, c.body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: HTTP %d, want 400", name, rec.Code)
		}
	}
	if got := loadAttemptRow(t, seed, attemptID); got.state != "outcome_unknown" {
		t.Fatalf("invalid requests changed the attempt: %+v", got)
	}
}

func TestResolveNotCreatedReleasesANewAttempt(t *testing.T) {
	seed, app := seedPool(t), appPool(t)
	tenantID := seedTenant(t, seed, "resolvefailure")
	adminID := seedMember(t, seed, tenantID, "tenant_admin", "active")
	conn := &fakeReconcileConnector{}
	attemptID, ticketID, conversationID := stuckAttempt(t, seed, tenantID, adminID, "outcome_unknown", time.Hour)

	acquire := func(key string) error {
		return platformdb.WithTenantSession(context.Background(), app, adminID, false, func(ctx context.Context) error {
			tc, _ := tenancydomain.NewTenantContext(tenantID, adminID, tenancydomain.AccessSourceDirect)
			_, _, err := NewAttemptStore(app).Acquire(tenancydomain.WithTenantContext(ctx, tc), conversationID, ticketID, adminID, key, "hash-new")
			return err
		})
	}
	if err := acquire("new-attempt-before"); !errors.Is(err, ports.ErrLocalTicketBlocked) {
		t.Fatalf("before reconciliation the stuck attempt must block a new one, got %v", err)
	}

	rec := callResolve(t, app, newResolveHandler(app, conn), tenantID, adminID, attemptID, tenancydomain.AccessSourceDirect, "resolve-failure-1", notCreatedBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("not_created: HTTP %d, want 200: %s", rec.Code, rec.Body.String())
	}
	got := loadAttemptRow(t, seed, attemptID)
	if got.state != "confirmed_failure" || !got.reconciled || got.reconciledBy == nil || *got.reconciledBy != adminID {
		t.Fatalf("attempt after not_created: %+v", got)
	}
	if conn.creates != 0 || conn.gets != 0 {
		t.Fatalf("provider was called: creates=%d gets=%d", conn.creates, conn.gets)
	}
	if err := acquire("new-attempt-after"); err != nil {
		t.Fatalf("after confirmed_failure a new attempt must be allowed: %v", err)
	}
	if n := countReconcileAudits(t, seed, tenantID, attemptID); n != 1 {
		t.Fatalf("audit events = %d, want 1", n)
	}
	var meta map[string]any
	var actor uuid.UUID
	var raw []byte
	if err := seed.QueryRow(context.Background(), `SELECT actor_id, metadata FROM audit_events WHERE resource_id=$1 AND action='ticket.create_attempt_reconciled'`, attemptID).Scan(&actor, &raw); err != nil {
		t.Fatalf("load audit: %v", err)
	}
	_ = json.Unmarshal(raw, &meta)
	if actor != adminID || meta["resolution"] != "not_created" || meta["from_state"] != "outcome_unknown" || meta["to_state"] != "confirmed_failure" {
		t.Fatalf("audit = actor %s meta %v", actor, meta)
	}
	if _, leaked := meta["note"]; leaked {
		t.Fatalf("the free-text note must not be copied into the audit metadata")
	}
}

func TestResolveExternalExistsLinksTheLocalTicket(t *testing.T) {
	seed, app := seedPool(t), appPool(t)
	tenantID := seedTenant(t, seed, "resolvesuccess")
	supervisorID := seedMember(t, seed, tenantID, "tenant_supervisor", "active")
	conn := &fakeReconcileConnector{}
	// a stale in_flight (the process died mid-call)
	attemptID, ticketID, _ := stuckAttempt(t, seed, tenantID, supervisorID, "in_flight", time.Hour)

	rec := callResolve(t, app, newResolveHandler(app, conn), tenantID, supervisorID, attemptID, tenancydomain.AccessSourceDirect, "resolve-success-1",
		existsBody(" 28181 "))
	if rec.Code != http.StatusOK {
		t.Fatalf("external_exists: HTTP %d, want 200: %s", rec.Code, rec.Body.String())
	}
	got := loadAttemptRow(t, seed, attemptID)
	if got.state != "confirmed_success" || got.provider != "k3g" || got.externalID != "28181" || !got.synced || !got.reconciled {
		t.Fatalf("attempt after external_exists: %+v", got)
	}
	var provider, ext, sync *string
	if err := seed.QueryRow(context.Background(), `SELECT provider, external_ticket_id, sync_status FROM tickets WHERE id=$1`, ticketID).Scan(&provider, &ext, &sync); err != nil {
		t.Fatalf("load ticket: %v", err)
	}
	if provider == nil || *provider != "k3g" || ext == nil || *ext != "28181" {
		t.Fatalf("local ticket not linked: provider=%v ext=%v", provider, ext)
	}
	if conn.creates != 0 || conn.gets != 1 {
		t.Fatalf("external_exists must read the ERP exactly once and never create: creates=%d gets=%d", conn.creates, conn.gets)
	}
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["state"] != "confirmed_success" || body["external_ticket_id"] != "28181" || body["verified"] != true {
		t.Fatalf("response = %v", body)
	}
}

func TestResolveExternalExistsWithVerification(t *testing.T) {
	seed, app := seedPool(t), appPool(t)
	tenantID := seedTenant(t, seed, "resolveverify")
	adminID := seedMember(t, seed, tenantID, "tenant_admin", "active")

	// the provider does not know the id: refused, nothing changes
	missing := &fakeReconcileConnector{getErr: &connectors.TicketingError{Code: connectors.TicketingNotFound, Message: "nope"}}
	attemptID, ticketID, _ := stuckAttempt(t, seed, tenantID, adminID, "outcome_unknown", time.Hour)
	rec := callResolve(t, app, newResolveHandler(app, missing), tenantID, adminID, attemptID, tenancydomain.AccessSourceDirect, "resolve-verify-1",
		existsBody("404"))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("verify not found: HTTP %d, want 422: %s", rec.Code, rec.Body.String())
	}
	if got := loadAttemptRow(t, seed, attemptID); got.state != "outcome_unknown" || got.reconciled {
		t.Fatalf("attempt changed after a failed verification: %+v", got)
	}

	// the provider answers: the snapshot's status lands on the local ticket
	found := &fakeReconcileConnector{snapshot: &connectors.ExternalTicket{ExternalID: "777", ExternalStatus: "2", ExternalStatusLabel: "Em andamento"}}
	rec = callResolve(t, app, newResolveHandler(app, found), tenantID, adminID, attemptID, tenancydomain.AccessSourceDirect, "resolve-verify-2",
		existsBody("777"))
	if rec.Code != http.StatusOK {
		t.Fatalf("verify found: HTTP %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if found.gets != 1 || found.creates != 0 {
		t.Fatalf("verification must be exactly one read: gets=%d creates=%d", found.gets, found.creates)
	}
	var status *string
	if err := seed.QueryRow(context.Background(), `SELECT external_status FROM tickets WHERE id=$1`, ticketID).Scan(&status); err != nil || status == nil || *status != "2" {
		t.Fatalf("ticket external_status = %v (%v), want 2", status, err)
	}
}

func TestResolveRefusesAnExternalIDLinkedToAnotherTicket(t *testing.T) {
	seed, app := seedPool(t), appPool(t)
	tenantID := seedTenant(t, seed, "resolvedupe")
	adminID := seedMember(t, seed, tenantID, "tenant_admin", "active")
	seedTicketWithProjection(t, seed, tenantID, "Outro", "open", "low", time.Now().UTC(),
		ticketProjection{Provider: "k3g", ExternalTicketID: "999", SyncStatus: "synced", LastSyncedAt: time.Now().UTC()})
	attemptID, _, _ := stuckAttempt(t, seed, tenantID, adminID, "outcome_unknown", time.Hour)

	rec := callResolve(t, app, newResolveHandler(app, &fakeReconcileConnector{}), tenantID, adminID, attemptID, tenancydomain.AccessSourceDirect, "resolve-dupe-1",
		existsBody("999"))
	if rec.Code != http.StatusConflict {
		t.Fatalf("external id of another ticket: HTTP %d, want 409: %s", rec.Code, rec.Body.String())
	}
	if got := loadAttemptRow(t, seed, attemptID); got.state != "outcome_unknown" {
		t.Fatalf("attempt changed: %+v", got)
	}
}

func TestResolveIsIdempotentPerKey(t *testing.T) {
	seed, app := seedPool(t), appPool(t)
	tenantID := seedTenant(t, seed, "resolveidem")
	adminID := seedMember(t, seed, tenantID, "tenant_admin", "active")
	attemptID, _, _ := stuckAttempt(t, seed, tenantID, adminID, "outcome_unknown", time.Hour)
	h := newResolveHandler(app, &fakeReconcileConnector{})
	body := existsBody("321")

	first := callResolve(t, app, h, tenantID, adminID, attemptID, tenancydomain.AccessSourceDirect, "resolve-idem-1", body)
	second := callResolve(t, app, h, tenantID, adminID, attemptID, tenancydomain.AccessSourceDirect, "resolve-idem-1", body)
	if first.Code != http.StatusOK || second.Code != http.StatusOK {
		t.Fatalf("same key twice: %d then %d, want 200/200", first.Code, second.Code)
	}
	var b map[string]any
	_ = json.Unmarshal(second.Body.Bytes(), &b)
	if b["replayed"] != true {
		t.Fatalf("second call must say replayed: %v", b)
	}
	// same key, same resolution and id, but a different note: a different request
	if rec := callResolve(t, app, h, tenantID, adminID, attemptID, tenancydomain.AccessSourceDirect, "resolve-idem-1",
		`{"resolution":"external_exists","external_ticket_id":"321","note":"outra conferencia, outro texto"}`); rec.Code != http.StatusConflict {
		t.Fatalf("same key, different note: HTTP %d, want 409", rec.Code)
	}
	// same key, different request
	if rec := callResolve(t, app, h, tenantID, adminID, attemptID, tenancydomain.AccessSourceDirect, "resolve-idem-1", notCreatedBody); rec.Code != http.StatusConflict {
		t.Fatalf("same key, different request: HTTP %d, want 409", rec.Code)
	}
	// another key on an attempt already reconciled
	if rec := callResolve(t, app, h, tenantID, adminID, attemptID, tenancydomain.AccessSourceDirect, "resolve-idem-2", notCreatedBody); rec.Code != http.StatusConflict {
		t.Fatalf("second action on a reconciled attempt: HTTP %d, want 409", rec.Code)
	}
	if n := countReconcileAudits(t, seed, tenantID, attemptID); n != 1 {
		t.Fatalf("audit events = %d, want exactly 1", n)
	}
	if got := loadAttemptRow(t, seed, attemptID); got.state != "confirmed_success" || got.externalID != "321" {
		t.Fatalf("attempt = %+v", got)
	}
}

func TestResolveConcurrentConfirmationsExactlyOneWins(t *testing.T) {
	seed, app := seedPool(t), appPool(t)
	tenantID := seedTenant(t, seed, "resolverace")
	adminID := seedMember(t, seed, tenantID, "tenant_admin", "active")
	supervisorID := seedMember(t, seed, tenantID, "tenant_supervisor", "active")
	attemptID, _, _ := stuckAttempt(t, seed, tenantID, adminID, "outcome_unknown", time.Hour)
	h := newResolveHandler(app, &fakeReconcileConnector{})

	const n = 6
	codes := make([]int, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			actor, body := adminID, existsBody("4242")
			if i%2 == 1 {
				actor, body = supervisorID, notCreatedBody
			}
			codes[i] = callResolve(t, app, h, tenantID, actor, attemptID, tenancydomain.AccessSourceDirect, "resolve-race-"+string(rune('a'+i))+"-key", body).Code
		}(i)
	}
	close(start)
	wg.Wait()
	ok, conflict := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusOK:
			ok++
		case http.StatusConflict:
			conflict++
		}
	}
	if ok != 1 || conflict != n-1 {
		t.Fatalf("codes = %v, want exactly one 200 and %d 409", codes, n-1)
	}
	if c := countReconcileAudits(t, seed, tenantID, attemptID); c != 1 {
		t.Fatalf("audit events = %d, want 1", c)
	}
}

func TestStuckAttemptsFunctionCountsWithoutIdentifiers(t *testing.T) {
	seed, app := seedPool(t), appPool(t)
	tenantID := seedTenant(t, seed, "resolvemetric")
	adminID := seedMember(t, seed, tenantID, "tenant_admin", "active")
	read := func() (int64, int64) {
		var u, s int64
		var oldest float64
		// as the unprivileged runtime role, with no tenant session at all (the worker's position)
		if err := app.QueryRow(context.Background(), `SELECT outcome_unknown, in_flight_stale, oldest_seconds FROM ticket_create_attempts_stuck(interval '10 minutes')`).Scan(&u, &s, &oldest); err != nil {
			t.Fatalf("stuck function: %v", err)
		}
		return u, s
	}
	u0, s0 := read()
	stuckAttempt(t, seed, tenantID, adminID, "outcome_unknown", time.Hour)
	stuckAttempt(t, seed, tenantID, adminID, "in_flight", time.Hour)
	stuckAttempt(t, seed, tenantID, adminID, "in_flight", time.Minute) // not stale yet
	u1, s1 := read()
	if u1-u0 != 1 || s1-s0 != 1 {
		t.Fatalf("stuck counts delta = (%d, %d), want (1, 1)", u1-u0, s1-s0)
	}
	n, err := ReportStuckCreateAttempts(context.Background(), app)
	if err != nil || n < 2 {
		t.Fatalf("ReportStuckCreateAttempts = %d, %v", n, err)
	}
}

func TestResolveSameKeyOnTwoAttemptsConcurrentlyIsAConflictNotAnError(t *testing.T) {
	seed, app := seedPool(t), appPool(t)
	tenantID := seedTenant(t, seed, "resolvekeyrace")
	adminID := seedMember(t, seed, tenantID, "tenant_admin", "active")
	h := newResolveHandler(app, &fakeReconcileConnector{})
	for round := 0; round < 5; round++ {
		first, _, _ := stuckAttempt(t, seed, tenantID, adminID, "outcome_unknown", time.Hour)
		second, _, _ := stuckAttempt(t, seed, tenantID, adminID, "outcome_unknown", time.Hour)
		key := "resolve-keyrace-" + uuid.NewString()[:8]
		codes := make([]int, 2)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i, id := range []uuid.UUID{first, second} {
			wg.Add(1)
			go func(i int, id uuid.UUID) {
				defer wg.Done()
				<-start
				codes[i] = callResolve(t, app, h, tenantID, adminID, id, tenancydomain.AccessSourceDirect, key, notCreatedBody).Code
			}(i, id)
		}
		close(start)
		wg.Wait()
		ok, conflict := 0, 0
		for _, c := range codes {
			if c == http.StatusOK {
				ok++
			} else if c == http.StatusConflict {
				conflict++
			}
		}
		if ok != 1 || conflict != 1 {
			t.Fatalf("round %d: codes = %v, want one 200 and one 409 (never 500)", round, codes)
		}
	}
}
