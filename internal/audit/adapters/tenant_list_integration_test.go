package adapters

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/omnira/omnira/internal/audit/application"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	"github.com/omnira/omnira/internal/testhelpers"
)

// The tenant audit screen (Configurações > Auditoria) reads GET /tenants/{t}/audit. These run against real PostgreSQL: the owner pool
// only seeds; every read goes through omnira_app under RLS with a TenantContext, like the application.

func auditPools(t *testing.T) (seed, app *pgxpool.Pool) {
	t.Helper()
	ownerURL, appURL := testhelpers.RequireIntegrationDatabase(t)
	open := func(u string) *pgxpool.Pool {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		p, err := pgxpool.New(ctx, u)
		if err != nil {
			t.Fatalf("pool: %v", err)
		}
		if err := p.Ping(ctx); err != nil {
			t.Fatalf("ping: %v", err)
		}
		t.Cleanup(p.Close)
		return p
	}
	return open(ownerURL), open(appURL)
}

func auditSeedTenant(t *testing.T, seed *pgxpool.Pool, name string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := seed.Exec(context.Background(), `INSERT INTO tenants (id, legal_name, isolation_profile, status) VALUES ($1,$2,'shared_strong_isolation','active')`,
		id, name+"-"+id.String()[:8]); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	t.Cleanup(func() { _, _ = seed.Exec(context.Background(), `DELETE FROM tenants WHERE id=$1`, id) })
	return id
}

func auditSeedMember(t *testing.T, seed *pgxpool.Pool, tenant uuid.UUID, role, status, name string) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	u := uuid.New()
	if _, err := seed.Exec(ctx, `INSERT INTO users (id, external_subject, email, display_name, status) VALUES ($1,$2,$3,$4,'active')`,
		u, u.String(), u.String()+"@example.com", name); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	var roleID uuid.UUID
	if err := seed.QueryRow(ctx, `SELECT id FROM roles WHERE key=$1 AND tenant_id IS NULL LIMIT 1`, role).Scan(&roleID); err != nil {
		t.Fatalf("role %s: %v", role, err)
	}
	if _, err := seed.Exec(ctx, `INSERT INTO memberships (id, tenant_id, user_id, role_id, status) VALUES ($1,$2,$3,$4,$5)`,
		uuid.New(), tenant, u, roleID, status); err != nil {
		t.Fatalf("membership: %v", err)
	}
	t.Cleanup(func() { _, _ = seed.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, u) })
	return u
}

func auditSeedEvent(t *testing.T, seed *pgxpool.Pool, tenant, actor uuid.UUID, action string, at time.Time, meta string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := seed.Exec(context.Background(), `INSERT INTO audit_events (id, tenant_id, actor_id, action, resource_type, resource_id, outcome, correlation_id, metadata, created_at)
		VALUES ($1,$2,$3,$4,'membership',$5,'success',$6,$7::jsonb,$8)`, id, tenant, actor, action, uuid.NewString(), uuid.NewString(), meta, at); err != nil {
		t.Fatalf("seed audit: %v", err)
	}
	return id
}

type auditPage struct {
	Items []struct {
		ID           string         `json:"id"`
		At           time.Time      `json:"at"`
		Action       string         `json:"action"`
		ResourceType string         `json:"resource_type"`
		Outcome      string         `json:"outcome"`
		ActorID      string         `json:"actor_id"`
		ActorName    string         `json:"actor_name"`
		Via          string         `json:"via"`
		Facts        map[string]any `json:"facts"`
	} `json:"items"`
	Next string `json:"next"`
}

func listAudit(t *testing.T, app *pgxpool.Pool, tenant, user uuid.UUID, query string) (int, auditPage, string) {
	t.Helper()
	h := NewAuditAPIHandler(application.NewAuditService(NewPostgresAuditEventRepository(app)), app)
	rec := httptest.NewRecorder()
	err := platformdb.WithTenantSession(context.Background(), app, user, false, func(ctx context.Context) error {
		tc, err := tenancydomain.NewTenantContext(tenant, user, tenancydomain.AccessSourceDirect)
		if err != nil {
			return err
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/tenants/"+tenant.String()+"/audit?"+query, nil).WithContext(tenancydomain.WithTenantContext(ctx, tc))
		h.ListTenantAuditEvents(rec, req)
		return nil
	})
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	var p auditPage
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
			t.Fatalf("decode: %v (%s)", err, rec.Body.String())
		}
	}
	return rec.Code, p, rec.Body.String()
}

func TestTenantAuditListIsTenantScopedAndOnlyForAuditRead(t *testing.T) {
	seed, app := auditPools(t)
	a, b := auditSeedTenant(t, seed, "aud-a"), auditSeedTenant(t, seed, "aud-b")
	adminA := auditSeedMember(t, seed, a, "tenant_admin", "active", "Ana Admin")
	supA := auditSeedMember(t, seed, a, "tenant_supervisor", "active", "Sara Sup")
	agentA := auditSeedMember(t, seed, a, "tenant_agent", "active", "Alan Agente")
	revokedA := auditSeedMember(t, seed, a, "tenant_admin", "revoked", "Rui Revogado")
	adminB := auditSeedMember(t, seed, b, "tenant_admin", "active", "Bia B")
	now := time.Now().UTC()
	evA := auditSeedEvent(t, seed, a, adminA, "membership.role_changed", now.Add(-time.Minute), `{"role":"tenant_agent"}`)
	evB := auditSeedEvent(t, seed, b, adminB, "membership.role_changed", now.Add(-time.Minute), `{}`)

	code, page, body := listAudit(t, app, a, adminA, "")
	if code != http.StatusOK {
		t.Fatalf("admin A = %d %s", code, body)
	}
	if len(page.Items) != 1 || page.Items[0].ID != evA.String() {
		t.Fatalf("admin A must see exactly A's event, got %+v", page.Items)
	}
	if strings.Contains(body, evB.String()) {
		t.Fatal("tenant B's event leaked into A's audit")
	}
	if code, _, _ := listAudit(t, app, a, supA, ""); code != http.StatusOK {
		t.Errorf("supervisor (audit.read) = %d, want 200", code)
	}
	for name, u := range map[string]uuid.UUID{"agent without audit.read": agentA, "revoked admin": revokedA, "admin of B in A's context": adminB} {
		if code, _, body := listAudit(t, app, a, u, ""); code != http.StatusForbidden || strings.Contains(body, evA.String()) {
			t.Errorf("%s = %d (%s), want 403 without data", name, code, body)
		}
	}
	// B's admin reading B sees only B
	if _, pb, _ := listAudit(t, app, b, adminB, ""); len(pb.Items) != 1 || pb.Items[0].ID != evB.String() {
		t.Errorf("admin B: %+v", pb.Items)
	}
	// a filter naming A's actor from B's context finds nothing (the tenant comes from the session, never the query)
	if _, pb, _ := listAudit(t, app, b, adminB, "actor="+adminA.String()); len(pb.Items) != 0 {
		t.Errorf("cross-tenant actor filter returned %+v", pb.Items)
	}
	// revoking the admin's membership takes the screen away on the next request
	if _, err := seed.Exec(context.Background(), `UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, a, adminA); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := listAudit(t, app, a, adminA, ""); code != http.StatusForbidden {
		t.Errorf("after revocation = %d, want 403", code)
	}
}

func TestTenantAuditListNeverReturnsRawMetadata(t *testing.T) {
	seed, app := auditPools(t)
	a := auditSeedTenant(t, seed, "aud-meta")
	admin := auditSeedMember(t, seed, a, "tenant_admin", "active", "Ana Admin")
	auditSeedEvent(t, seed, a, admin, "membership.invitation.created", time.Now().UTC(),
		`{"email":"secreta@cliente.com","login":"prepared","secret":"s3cr3t","token":"omn_ext_abc","phone":"+5592999990000","role":"tenant_agent","nested":{"x":1},"from":"a","to":"b","via":"hub","hub_id":"`+uuid.NewString()+`"}`)
	code, page, body := listAudit(t, app, a, admin, "")
	if code != http.StatusOK || len(page.Items) != 1 {
		t.Fatalf("= %d %s", code, body)
	}
	for _, leak := range []string{"secreta@cliente.com", "s3cr3t", "omn_ext_abc", "+5592999990000", "nested", "correlation", "hub_id", "metadata"} {
		if strings.Contains(body, leak) {
			t.Errorf("response carries %q: %s", leak, body)
		}
	}
	e := page.Items[0]
	if e.Facts["role"] != "tenant_agent" || e.Facts["from"] != "a" || e.Facts["to"] != "b" || e.Facts["login"] != "prepared" {
		t.Errorf("whitelisted facts missing: %v", e.Facts)
	}
	if e.Via != "hub" || e.ActorName != "Ana Admin" || e.ActorID != admin.String() || e.Outcome != "success" || e.ResourceType != "membership" {
		t.Errorf("projection: %+v", e)
	}
}

func TestTenantAuditListFiltersAndPages(t *testing.T) {
	seed, app := auditPools(t)
	a := auditSeedTenant(t, seed, "aud-filter")
	admin := auditSeedMember(t, seed, a, "tenant_admin", "active", "Ana Admin")
	other := auditSeedMember(t, seed, a, "tenant_supervisor", "active", "Otto")
	base := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	old := auditSeedEvent(t, seed, a, admin, "queue.created", base.Add(-48*time.Hour), `{}`)
	role := auditSeedEvent(t, seed, a, admin, "membership.role_changed", base, `{}`)
	rev := auditSeedEvent(t, seed, a, other, "membership.revoked", base.Add(time.Hour), `{}`)
	inv := auditSeedEvent(t, seed, a, other, "membership.invitation.created", base.Add(2*time.Hour), `{}`)

	ids := func(p auditPage) []string {
		var out []string
		for _, e := range p.Items {
			out = append(out, e.ID)
		}
		return out
	}
	eq := func(name string, got []string, want ...uuid.UUID) {
		t.Helper()
		if len(got) != len(want) {
			t.Errorf("%s: got %v, want %v", name, got, want)
			return
		}
		for i := range want {
			if got[i] != want[i].String() {
				t.Errorf("%s: got %v, want %v", name, got, want)
				return
			}
		}
	}
	q := func(v url.Values) auditPage {
		t.Helper()
		code, p, body := listAudit(t, app, a, admin, v.Encode())
		if code != http.StatusOK {
			t.Fatalf("%s = %d %s", v.Encode(), code, body)
		}
		return p
	}
	eq("all, newest first", ids(q(url.Values{})), inv, rev, role, old)
	eq("exact action", ids(q(url.Values{"action": {"membership.revoked"}})), rev)
	eq("action group (prefix)", ids(q(url.Values{"action": {"membership."}})), inv, rev, role)
	eq("person", ids(q(url.Values{"actor": {other.String()}})), inv, rev)
	eq("period", ids(q(url.Values{"from": {base.Add(-time.Minute).Format(time.RFC3339)}, "to": {base.Add(90 * time.Minute).Format(time.RFC3339)}})), rev, role)

	// pages of 2 by cursor: nothing repeated, nothing skipped
	p1 := q(url.Values{"limit": {"2"}})
	eq("page 1", ids(p1), inv, rev)
	if p1.Next == "" {
		t.Fatal("page 1 must carry a cursor")
	}
	p2 := q(url.Values{"limit": {"2"}, "before": {p1.Next}})
	eq("page 2", ids(p2), role, old)
	if p2.Next != "" {
		t.Errorf("last page has a cursor %q", p2.Next)
	}

	for _, bad := range []string{"actor=nao-e-uuid", "from=ontem", "to=2026-13-01", "before=xyz", "limit=0", "limit=abc", "action=DROP%20TABLE", "action=" + strings.Repeat("a", 90)} {
		if code, _, _ := listAudit(t, app, a, admin, bad); code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", bad, code)
		}
	}
}

// A whitelisted key is no guarantee: a future writer may put an e-mail, a phone or a token under "from"/"to"/"login". Those values are dropped.
func TestTenantAuditListDropsPIILookingValuesEvenUnderAllowedKeys(t *testing.T) {
	seed, app := auditPools(t)
	a := auditSeedTenant(t, seed, "aud-pii")
	admin := auditSeedMember(t, seed, a, "tenant_admin", "active", "Ana Admin")
	auditSeedEvent(t, seed, a, admin, "contact.updated", time.Now().UTC(),
		`{"from":"velho@cliente.com","to":"(92) 99999-0000","login":"eyJhbGciOiJIUzI1NiJ9abcdefghijklmnop","status":"+55 92 3232-1010","role":"tenant_agent","mode":"round_robin","op":"added"}`)
	code, page, body := listAudit(t, app, a, admin, "")
	if code != http.StatusOK || len(page.Items) != 1 {
		t.Fatalf("= %d %s", code, body)
	}
	for _, leak := range []string{"velho@cliente.com", "99999-0000", "eyJhbGciOiJIUzI1NiJ9", "3232-1010"} {
		if strings.Contains(body, leak) {
			t.Errorf("response carries %q: %s", leak, body)
		}
	}
	f := page.Items[0].Facts
	if f["role"] != "tenant_agent" || f["mode"] != "round_robin" || f["op"] != "added" {
		t.Errorf("harmless facts must stay: %v", f)
	}
}
