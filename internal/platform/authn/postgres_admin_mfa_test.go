package authn

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/omnira/omnira/internal/testhelpers"
)

// RequiresAdminMFA on a real Postgres (migrations, RLS, the app role): who administers something signs in with a second factor; an
// agent, a revoked/inactive administrator, a revoked operator, an expired/accepted/revoked invitation, or an invitation of another
// address does not. Tenants A and B: being an administrator in B makes the person an administrator, whatever they are in A.
func TestPostgresRequiresAdminMFA(t *testing.T) {
	seedURL, appURL := testhelpers.RequireIntegrationDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	seed, err := pgxpool.New(ctx, seedURL)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Close()
	app, err := pgxpool.New(ctx, appURL)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := seed.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	role := func(key string) uuid.UUID {
		var id uuid.UUID
		if err := seed.QueryRow(ctx, `SELECT id FROM roles WHERE key=$1 AND tenant_id IS NULL`, key).Scan(&id); err != nil {
			t.Fatalf("role %s: %v", key, err)
		}
		return id
	}
	tenantA, tenantB := uuid.New(), uuid.New()
	exec(`INSERT INTO tenants(id,legal_name,status) VALUES($1,'A','active'),($2,'B','active')`, tenantA, tenantB)
	user := func(email string) uuid.UUID {
		id := uuid.New()
		exec(`INSERT INTO users(id,external_subject,email,display_name,status) VALUES($1,$2,$3,$3,'active')`, id, "t|"+id.String(), email)
		return id
	}
	member := func(tenant, u uuid.UUID, key, status string) {
		exec(`INSERT INTO memberships(tenant_id,user_id,role_id,status) VALUES($1,$2,$3,$4)`, tenant, u, role(key), status)
	}
	creator := user("creator-" + uuid.NewString()[:8] + "@mfa.test")
	invite := func(tenant uuid.UUID, email, key, status string, expires time.Time) {
		exec(`INSERT INTO membership_invitations(tenant_id,email,role_id,token_hash,status,created_by,expires_at,revoked_at,accepted_at)
		      VALUES($1,$2,$3,$4,$5,$6,$7, CASE WHEN $5='revoked' THEN now() END, CASE WHEN $5='accepted' THEN now() END)`,
			tenant, email, role(key), uuid.NewString(), status, creator, expires)
	}
	future, past := time.Now().Add(72*time.Hour), time.Now().Add(-time.Hour)
	mail := func(tag string) string { return tag + "-" + uuid.NewString()[:8] + "@mfa.test" }

	agent := user(mail("agent"))
	member(tenantA, agent, "tenant_agent", "active")
	adminInB := user(mail("admin-b"))
	member(tenantA, adminInB, "tenant_agent", "active")
	member(tenantB, adminInB, "tenant_admin", "active")
	revokedAdmin := user(mail("revoked-admin"))
	member(tenantA, revokedAdmin, "tenant_admin", "revoked")
	inactiveAdmin := user(mail("inactive-admin"))
	member(tenantA, inactiveAdmin, "tenant_admin", "inactive")
	supervisor := user(mail("supervisor"))
	member(tenantA, supervisor, "tenant_supervisor", "active")
	operator := user(mail("operator"))
	exec(`INSERT INTO platform_operators(user_id,granted_by) VALUES($1,'test')`, operator)
	formerOperator := user(mail("former-operator"))
	exec(`INSERT INTO platform_operators(user_id,granted_by,status,revoked_at) VALUES($1,'test','revoked',now())`, formerOperator)
	hubAdmin := user(mail("hub-admin"))
	hubAgent := user(mail("hub-agent"))
	hub := uuid.New()
	exec(`INSERT INTO service_hubs(id,name) VALUES($1,'Hub')`, hub)
	exec(`INSERT INTO hub_memberships(hub_id,user_id,role_id) VALUES($1,$2,$3),($1,$4,$5)`, hub, hubAdmin, role("hub_admin"), hubAgent, role("hub_agent"))
	invitedEmail := mail("Invited")
	invited := user(invitedEmail)
	invite(tenantA, invitedEmail, "tenant_admin", "pending", future) // address compared case-insensitively below
	exec(`UPDATE users SET email=upper(email) WHERE id=$1`, invited)
	expiredEmail, acceptedEmail, revokedEmail, agentInviteEmail := mail("expired"), mail("accepted"), mail("revoked"), mail("agent-invite")
	expired, accepted, revokedInv, agentInv := user(expiredEmail), user(acceptedEmail), user(revokedEmail), user(agentInviteEmail)
	invite(tenantA, expiredEmail, "tenant_admin", "pending", past)
	invite(tenantA, acceptedEmail, "tenant_admin", "accepted", future)
	invite(tenantA, revokedEmail, "tenant_admin", "revoked", future)
	invite(tenantA, agentInviteEmail, "tenant_agent", "pending", future)

	r := NewPostgresIdentityResolver(app)
	for name, c := range map[string]struct {
		user uuid.UUID
		want bool
	}{
		"agent": {agent, false}, "admin of B, agent of A": {adminInB, true}, "revoked admin": {revokedAdmin, false},
		"inactive admin": {inactiveAdmin, false}, "supervisor": {supervisor, false}, "platform operator": {operator, true},
		"revoked operator": {formerOperator, false}, "hub admin": {hubAdmin, true}, "hub agent": {hubAgent, false},
		"pending admin invitation": {invited, true}, "expired invitation": {expired, false}, "accepted invitation": {accepted, false},
		"revoked invitation": {revokedInv, false}, "agent invitation": {agentInv, false}, "unknown user": {uuid.New(), false},
	} {
		got, err := r.RequiresAdminMFA(ctx, c.user)
		if err != nil || got != c.want {
			t.Errorf("%s: RequiresAdminMFA = %v, %v; want %v", name, got, err, c.want)
		}
	}
	// The membership revoked now: no longer an administrator (the Keycloak group stays; see docs/ops/KEYCLOAK-2FA.md).
	exec(`UPDATE memberships SET status='revoked' WHERE user_id=$1 AND tenant_id=$2`, adminInB, tenantB)
	if got, err := r.RequiresAdminMFA(ctx, adminInB); err != nil || got {
		t.Errorf("after the revocation in B: %v, %v; want false", got, err)
	}
}
