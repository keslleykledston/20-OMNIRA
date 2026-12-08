package adapters

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// "Pronto para atender?" (Dashboard of the company administrator): each item is read in the administrator's own RLS session.

func readiness(t *testing.T, app *pgxpool.Pool, tenant, user uuid.UUID) (int, Readiness) {
	t.Helper()
	rec := callAsTenant(t, app, tenant, user, "/api/v1/tenants/"+tenant.String()+"/dashboard/readiness", NewHandler(app).GetReadiness)
	var r Readiness
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
			t.Fatalf("decode: %v (%s)", err, rec.Body.String())
		}
	}
	return rec.Code, r
}

func exec(t *testing.T, seed *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := seed.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// seedReadyTenant gives a tenant every item of the checklist, so a leak from it into another tenant would show.
func seedReadyTenant(t *testing.T, seed *pgxpool.Pool, tenant uuid.UUID) {
	t.Helper()
	agent := seedMember(t, seed, tenant, "tenant_agent", "active")
	queue, cal, sector, conn, inst := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(t, seed, `INSERT INTO channel_connections(id,tenant_id,channel,provider,provider_kind,external_number_id,status,capabilities) VALUES($1,$2,'whatsapp','k3g','official',$3,'active','{}')`, conn, tenant, "n-"+conn.String())
	exec(t, seed, `INSERT INTO calendars(id,tenant_id,name,timezone,kind) VALUES($1,$2,'Comercial','America/Manaus','24x7')`, cal, tenant)
	exec(t, seed, `INSERT INTO sectors(id,tenant_id,name,calendar_id) VALUES($1,$2,'Suporte',$3)`, sector, tenant, cal)
	exec(t, seed, `INSERT INTO queues(id,tenant_id,name,is_default,sector_id) VALUES($1,$2,'Geral',true,$3)`, queue, tenant, sector)
	exec(t, seed, `INSERT INTO agent_profiles(tenant_id,membership_id,status) SELECT $1, m.id, 'active' FROM memberships m WHERE m.tenant_id=$1 AND m.user_id=$2`, tenant, agent)
	exec(t, seed, `INSERT INTO queue_members(tenant_id,queue_id,user_id,active) VALUES($1,$2,$3,true)`, tenant, queue, agent)
	exec(t, seed, `INSERT INTO external_app_installations(id,tenant_id,name,scopes) VALUES($1,$2,'CRM',ARRAY['conversation.read'])`, inst, tenant)
	exec(t, seed, `INSERT INTO external_app_credentials(tenant_id,installation_id,key_id,secret_digest,expires_at,last_used_at) VALUES($1,$2,$3,decode(repeat('ab',32),'hex'),now()+interval '30 days',now())`,
		tenant, inst, uuid.NewString()[:8]+uuid.NewString()[:8])
	seedConversation(t, seed, tenant, seedContact(t, seed, tenant), "closed")
}

func TestReadinessIsForTheAdministratorOnly(t *testing.T) {
	seed, app := seedPool(t), appPool(t)
	a, b := seedTenant(t, seed, "ready-auth-a"), seedTenant(t, seed, "ready-auth-b")
	admin := seedMember(t, seed, a, "tenant_admin", "active")
	for name, u := range map[string]uuid.UUID{
		"agent":           seedMember(t, seed, a, "tenant_agent", "active"),
		"supervisor":      seedMember(t, seed, a, "tenant_supervisor", "active"),
		"revoked admin":   seedMember(t, seed, a, "tenant_admin", "revoked"),
		"admin of B in A": seedMember(t, seed, b, "tenant_admin", "active"),
		"inactive admin":  seedMember(t, seed, a, "tenant_admin", "inactive"),
	} {
		if code, _ := readiness(t, app, a, u); code != http.StatusForbidden {
			t.Errorf("%s = %d, want 403", name, code)
		}
	}
	if code, _ := readiness(t, app, a, admin); code != http.StatusOK {
		t.Fatalf("admin = %d", code)
	}
	exec(t, seed, `UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, a, admin)
	if code, _ := readiness(t, app, a, admin); code != http.StatusForbidden {
		t.Errorf("after revocation = %d, want 403", code)
	}
}

func TestReadinessReadsOnlyTheSessionTenant(t *testing.T) {
	seed, app := seedPool(t), appPool(t)
	a, b := seedTenant(t, seed, "ready-a"), seedTenant(t, seed, "ready-b")
	adminA, adminB := seedMember(t, seed, a, "tenant_admin", "active"), seedMember(t, seed, b, "tenant_admin", "active")
	seedReadyTenant(t, seed, b)

	_, ra := readiness(t, app, a, adminA)
	if ra != (Readiness{}) {
		t.Fatalf("an empty tenant must have nothing done, got %+v (B's setup leaked?)", ra)
	}
	_, rb := readiness(t, app, b, adminB)
	want := Readiness{ChannelActive: true, AgentWithQueue: true, SectorWithHours: true, DefaultQueue: true, CRMConfigured: true, CRMTested: true, FirstConversation: true}
	if rb != want {
		t.Fatalf("B fully set up: got %+v", rb)
	}
}

func TestReadinessItems(t *testing.T) {
	seed, app := seedPool(t), appPool(t)
	a := seedTenant(t, seed, "ready-items")
	admin := seedMember(t, seed, a, "tenant_admin", "active")
	get := func() Readiness {
		t.Helper()
		code, r := readiness(t, app, a, admin)
		if code != http.StatusOK {
			t.Fatalf("= %d", code)
		}
		return r
	}

	// channel: only an active connection counts
	conn := uuid.New()
	exec(t, seed, `INSERT INTO channel_connections(id,tenant_id,channel,provider,provider_kind,external_number_id,status,capabilities) VALUES($1,$2,'whatsapp','waha','unofficial',$3,'disconnected','{}')`, conn, a, "n-"+conn.String())
	if get().ChannelActive {
		t.Error("a disconnected line is not a connected channel")
	}
	exec(t, seed, `UPDATE channel_connections SET status='active' WHERE id=$1`, conn)
	if !get().ChannelActive {
		t.Error("active line not seen")
	}

	// default queue
	queue := uuid.New()
	exec(t, seed, `INSERT INTO queues(id,tenant_id,name,is_default) VALUES($1,$2,'Geral',false)`, queue, a)
	if get().DefaultQueue {
		t.Error("a queue that is not the default")
	}
	exec(t, seed, `UPDATE queues SET is_default=true WHERE id=$1`, queue)
	if !get().DefaultQueue {
		t.Error("default queue not seen")
	}

	// agent with a queue: an active agent profile AND an active queue membership AND an active company membership
	agent := seedMember(t, seed, a, "tenant_agent", "active")
	exec(t, seed, `INSERT INTO queue_members(tenant_id,queue_id,user_id,active) VALUES($1,$2,$3,true)`, a, queue, agent)
	if get().AgentWithQueue {
		t.Error("a queue member without an agent profile is not an agent")
	}
	exec(t, seed, `INSERT INTO agent_profiles(tenant_id,membership_id,status) SELECT $1, m.id, 'disabled' FROM memberships m WHERE m.tenant_id=$1 AND m.user_id=$2`, a, agent)
	if get().AgentWithQueue {
		t.Error("a disabled agent")
	}
	exec(t, seed, `UPDATE agent_profiles SET status='active' WHERE tenant_id=$1`, a)
	if !get().AgentWithQueue {
		t.Error("agent with queue not seen")
	}
	exec(t, seed, `UPDATE queue_members SET active=false WHERE tenant_id=$1`, a)
	if get().AgentWithQueue {
		t.Error("an inactive queue membership")
	}
	exec(t, seed, `UPDATE queue_members SET active=true WHERE tenant_id=$1`, a)
	exec(t, seed, `UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, a, agent)
	if get().AgentWithQueue {
		t.Error("a revoked person is not an agent")
	}

	// sector with hours: its own calendar, or the company's default calendar
	sector, cal := uuid.New(), uuid.New()
	exec(t, seed, `INSERT INTO sectors(id,tenant_id,name) VALUES($1,$2,'Suporte')`, sector, a)
	if get().SectorWithHours {
		t.Error("a sector without any calendar")
	}
	exec(t, seed, `INSERT INTO calendars(id,tenant_id,name,timezone,kind) VALUES($1,$2,'Comercial','America/Manaus','business')`, cal, a)
	exec(t, seed, `UPDATE tenants SET default_calendar_id=$2 WHERE id=$1`, a, cal)
	if !get().SectorWithHours {
		t.Error("the company's default calendar gives the sector hours")
	}
	exec(t, seed, `UPDATE tenants SET default_calendar_id=NULL WHERE id=$1`, a)
	exec(t, seed, `UPDATE sectors SET calendar_id=$2 WHERE id=$1`, sector, cal)
	if !get().SectorWithHours {
		t.Error("sector calendar not seen")
	}
	exec(t, seed, `UPDATE sectors SET active=false WHERE id=$1`, sector)
	if get().SectorWithHours {
		t.Error("an inactive sector")
	}

	// CRM/ERP application: configured when alive; tested once a live credential was really used
	inst := uuid.New()
	exec(t, seed, `INSERT INTO external_app_installations(id,tenant_id,name,scopes) VALUES($1,$2,'CRM',ARRAY['conversation.read'])`, inst, a)
	exec(t, seed, `INSERT INTO external_app_credentials(tenant_id,installation_id,key_id,secret_digest,expires_at) VALUES($1,$2,$3,decode(repeat('ab',32),'hex'),now()+interval '30 days')`,
		a, inst, "abcdefgh12345678")
	if r := get(); !r.CRMConfigured || r.CRMTested {
		t.Errorf("configured, never used: %+v", r)
	}
	exec(t, seed, `UPDATE external_app_credentials SET last_used_at=now() WHERE installation_id=$1`, inst)
	if r := get(); !r.CRMTested {
		t.Errorf("used credential: %+v", r)
	}
	exec(t, seed, `UPDATE external_app_credentials SET revoked_at=now() WHERE installation_id=$1`, inst)
	if r := get(); r.CRMTested {
		t.Errorf("a revoked credential no longer proves the integration: %+v", r)
	}
	exec(t, seed, `UPDATE external_app_installations SET status='revoked', revoked_at=now() WHERE id=$1`, inst)
	if r := get(); r.CRMConfigured {
		t.Errorf("a revoked application is not configured: %+v", r)
	}

	// first attendance: a customer conversation, never a staff (internal) one
	exec(t, seed, `INSERT INTO conversations (tenant_id, contact_id, internal_user_id, conversation_kind, status) VALUES ($1, NULL, $2, 'internal', 'open')`, a, admin)
	if get().FirstConversation {
		t.Error("a staff conversation is not an attendance")
	}
	seedConversation(t, seed, a, seedContact(t, seed, a), "closed")
	if !get().FirstConversation {
		t.Error("first attendance not seen")
	}
}
