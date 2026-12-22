package adapters

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
)

// The settings area lists every stored group of the company, read or not, with the status of its line.
// Only who manages groups gets that list; everyone else keeps the enabled-only one.
func TestGroupSettingsListShowsEveryGroupOnlyToWhoManagesGroups(t *testing.T) {
	e := newEnv(t)
	tenantA, connA := e.tenant()
	tenantB, connB := e.tenant()
	admin := e.member(tenantA, "tenant_admin", "active")
	agent := e.member(tenantA, "tenant_agent", "active")
	revoked := e.member(tenantA, "tenant_admin", "inactive")
	adminB := e.member(tenantB, "tenant_admin", "active")

	reading := e.group(tenantA, connA, jid1, "Suporte ClienteX", true)
	pending := e.group(tenantA, connA, jid2, "Grupo novo", false)
	oldLine := e.connection(tenantA)
	e.exec(`UPDATE channel_connections SET status='failed' WHERE id=$1`, oldLine.ID)
	stale := e.group(tenantA, oldLine, jid3, "Grupo da linha antiga", true)
	other := e.group(tenantB, connB, jid1, "Grupo da outra empresa", false)

	h := NewHandler(e.app, auditadapters.NewPostgresAuditEventRepository(e.app), &fakeDir{})
	list := func(tenant, user uuid.UUID, target string) (*httptest.ResponseRecorder, map[uuid.UUID]groupItem) {
		rec := call(t, e.app, tenant, user, http.MethodGet, target, "", nil, h.List)
		var body struct {
			Items []groupItem `json:"items"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		byID := map[uuid.UUID]groupItem{}
		for _, it := range body.Items {
			byID[it.ID] = it
		}
		return rec, byID
	}

	// Without the parameter nothing changes: only the groups being read.
	rec, items := list(tenantA, admin, "/")
	if _, ok := items[pending]; rec.Code != http.StatusOK || ok || len(items) != 2 {
		t.Fatalf("default list = %d with %d items, want the 2 enabled groups", rec.Code, len(items))
	}

	rec, items = list(tenantA, admin, "/?reading_state=all")
	if rec.Code != http.StatusOK || len(items) != 3 {
		t.Fatalf("settings list = %d with %d items, want 3", rec.Code, len(items))
	}
	if items[pending].ReadingState != readingPending || items[pending].Enabled {
		t.Fatalf("pending group = %+v", items[pending])
	}
	if items[reading].ConnectionStatus != "active" || items[stale].ConnectionStatus != "failed" {
		t.Fatalf("line status: reading=%q stale=%q", items[reading].ConnectionStatus, items[stale].ConnectionStatus)
	}
	if _, ok := items[other]; ok {
		t.Fatal("tenant A's settings list must not carry tenant B's group")
	}

	// group.read alone, a revoked membership and an unknown value are all refused.
	if rec, _ := list(tenantA, agent, "/?reading_state=all"); rec.Code != http.StatusForbidden {
		t.Fatalf("agent asking for every group: %d, want 403", rec.Code)
	}
	if rec, _ := list(tenantA, revoked, "/?reading_state=all"); rec.Code != http.StatusForbidden {
		t.Fatalf("revoked membership: %d, want 403", rec.Code)
	}
	if rec, _ := list(tenantA, admin, "/?reading_state=pending"); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown reading_state: %d, want 400", rec.Code)
	}

	// Tenant B's administrator, in tenant A: not a member, so nothing. In its own tenant: only its own group.
	if rec, _ := list(tenantA, adminB, "/?reading_state=all"); rec.Code != http.StatusForbidden {
		t.Fatalf("B's admin listing A's groups: %d, want 403", rec.Code)
	}
	if rec, items := list(tenantB, adminB, "/?reading_state=all"); rec.Code != http.StatusOK || len(items) != 1 || items[other].ID != other {
		t.Fatalf("B's own settings list = %d with %d items", rec.Code, len(items))
	}
}

// 'client_indirect' (migration 000247): accepted like any other purpose, and classifying a pending group
// with it starts the reading, same as the other purposes.
func TestGroupCanBeClassifiedAsIndirectClient(t *testing.T) {
	e := newEnv(t)
	tenantA, connA := e.tenant()
	tenantB, _ := e.tenant()
	admin := e.member(tenantA, "tenant_admin", "active")
	adminB := e.member(tenantB, "tenant_admin", "active")
	gid := e.group(tenantA, connA, jid1, "Uplink (cliente da 4WNET)", false)

	h := NewHandler(e.app, auditadapters.NewPostgresAuditEventRepository(e.app), &fakeDir{})
	path := map[string]string{"group_id": gid.String()}

	if rec := call(t, e.app, tenantB, adminB, http.MethodPatch, "/", `{"purpose":"client_indirect"}`, path, h.SetEnabled); rec.Code != http.StatusNotFound {
		t.Fatalf("B classifying A's group: %d, want 404", rec.Code)
	}
	var it groupItem
	rec := call(t, e.app, tenantA, admin, http.MethodPatch, "/", `{"purpose":"client_indirect"}`, path, h.SetEnabled)
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &it) != nil || it.Purpose != "client_indirect" || !it.Enabled {
		t.Fatalf("classify as indirect client = %d %s", rec.Code, rec.Body.String())
	}
	// An indirect client is still a client: never the alert channel.
	if rec := call(t, e.app, tenantA, admin, http.MethodPatch, "/", `{"is_alert_channel":true}`, path, h.SetEnabled); rec.Code != http.StatusConflict {
		t.Fatalf("indirect client group as alert channel: %d, want 409", rec.Code)
	}
}
