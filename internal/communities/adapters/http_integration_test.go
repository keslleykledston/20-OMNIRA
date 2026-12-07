package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	"github.com/omnira/omnira/internal/testhelpers"
)

// Real Postgres, runtime role under RLS (same harness shape as internal/groups/adapters/groups_test.go).

type env struct {
	t    *testing.T
	ctx  context.Context
	seed *pgxpool.Pool
	app  *pgxpool.Pool
	h    *Handler
}

func newEnv(t *testing.T) *env {
	seedURL, appURL := testhelpers.RequireIntegrationDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	seed, err := pgxpool.New(ctx, seedURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(seed.Close)
	app, err := pgxpool.New(ctx, appURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	return &env{t: t, ctx: ctx, seed: seed, app: app, h: NewHandler(app, nil)}
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.seed.Exec(e.ctx, sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

var communitiesTestSeq int64

func nextTestProviderGroupID() string {
	communitiesTestSeq++
	return fmt.Sprintf("%015d@g.us", communitiesTestSeq+time.Now().Unix()%100000)
}

func (e *env) tenant() uuid.UUID {
	tenant := uuid.New()
	e.exec(`INSERT INTO tenants(id,legal_name,status) VALUES($1,$2,'active')`, tenant, tenant.String())
	e.t.Cleanup(func() {
		bg := context.Background()
		_, _ = e.seed.Exec(bg, `DELETE FROM tenants WHERE id=$1`, tenant)
	})
	return tenant
}

func (e *env) connection(tenant uuid.UUID) uuid.UUID {
	id := uuid.New()
	e.exec(`INSERT INTO channel_connections(id,tenant_id,channel,provider,provider_kind,external_number_id,status,capabilities)
		VALUES($1,$2,'whatsapp','waha','unofficial',$3,'active','["text"]')`, id, tenant, id.String())
	return id
}

func (e *env) member(tenant uuid.UUID, role, status string) uuid.UUID {
	u := uuid.New()
	e.exec(`INSERT INTO users(id,external_subject,email,status) VALUES($1,$2,$3,'active')`, u, u, u.String()+"@invalid")
	e.t.Cleanup(func() { _, _ = e.seed.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, u) })
	var roleID uuid.UUID
	if err := e.seed.QueryRow(e.ctx, `SELECT id FROM roles WHERE key=$1 AND tenant_id IS NULL`, role).Scan(&roleID); err != nil {
		e.t.Fatal(err)
	}
	e.exec(`INSERT INTO memberships(tenant_id,user_id,role_id,status) VALUES($1,$2,$3,$4)`, tenant, u, roleID, status)
	return u
}

// addMembership gives an EXISTING user a second active membership, in a DIFFERENT tenant — this is
// exactly the real-world shape (one person on two accounts) that has_active_membership(tenant_id, ...)
// alone cannot distinguish between: it is true for the row's tenant whenever the user belongs to it, not
// specifically to the tenant named in the request's own URL (see cross_tenant_via_rls_test.go).
func (e *env) addMembership(user, tenant uuid.UUID, role, status string) {
	var roleID uuid.UUID
	if err := e.seed.QueryRow(e.ctx, `SELECT id FROM roles WHERE key=$1 AND tenant_id IS NULL`, role).Scan(&roleID); err != nil {
		e.t.Fatal(err)
	}
	e.exec(`INSERT INTO memberships(tenant_id,user_id,role_id,status) VALUES($1,$2,$3,$4)`, tenant, user, roleID, status)
}

func (e *env) group(tenant, conn uuid.UUID) uuid.UUID {
	id := uuid.New()
	e.exec(`INSERT INTO wa_groups(id,tenant_id,channel_connection_id,provider_group_id,name,enabled) VALUES($1,$2,$3,$4,'Fixture group',true)`,
		id, tenant, conn, nextTestProviderGroupID())
	return id
}

func (e *env) community(tenant, creator uuid.UUID, name string) uuid.UUID {
	id := uuid.New()
	e.exec(`INSERT INTO operational_communities(id,tenant_id,name,created_by,updated_by) VALUES($1,$2,$3,$4,$4)`, id, tenant, name, creator)
	return id
}

// call runs fn inside a real RLS session for (tenant,user), the same shape internal/groups/adapters uses.
func call(t *testing.T, pool *pgxpool.Pool, tenant, user uuid.UUID, method, target string, body any, path map[string]string, fn http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	err := platformdb.WithTenantSession(context.Background(), pool, user, false, func(sessionCtx context.Context) error {
		tc, tcErr := tenancydomain.NewTenantContext(tenant, user, tenancydomain.AccessSourceDirect)
		if tcErr != nil {
			return tcErr
		}
		req := httptest.NewRequest(method, target, bytes.NewReader(buf.Bytes())).WithContext(tenancydomain.WithTenantContext(sessionCtx, tc))
		for k, v := range path {
			req.SetPathValue(k, v)
		}
		fn(rec, req)
		return nil
	})
	if err != nil {
		t.Fatalf("tenant session: %v", err)
	}
	return rec
}

func decodeBody[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	return out
}

// ---- lifecycle & permissions

func TestCommunityLifecycle(t *testing.T) {
	e := newEnv(t)
	tenant := e.tenant()
	admin := e.member(tenant, "tenant_admin", "active")

	rec := call(t, e.app, tenant, admin, "POST", "/x", createCommunityRequest{Name: "Eletrochip", OperationalType: "outsourced_isp"}, nil, e.h.Create)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: status=%d body=%s", rec.Code, rec.Body)
	}
	created := decodeBody[communityItem](t, rec)
	if created.OperationalType != "outsourced_isp" || created.Status != "active" {
		t.Fatalf("unexpected created community: %+v", created)
	}

	rec = call(t, e.app, tenant, admin, "GET", "/x/"+created.ID.String(), nil, map[string]string{"community_id": created.ID.String()}, e.h.Get)
	if rec.Code != http.StatusOK {
		t.Fatalf("get: status=%d body=%s", rec.Code, rec.Body)
	}

	newName := "Eletrochip BPO"
	rec = call(t, e.app, tenant, admin, "PATCH", "/x/"+created.ID.String(), updateCommunityRequest{Name: &newName}, map[string]string{"community_id": created.ID.String()}, e.h.Update)
	if rec.Code != http.StatusOK {
		t.Fatalf("update: status=%d body=%s", rec.Code, rec.Body)
	}
	if updated := decodeBody[communityItem](t, rec); updated.Name != newName {
		t.Fatalf("name not updated: %+v", updated)
	}

	rec = call(t, e.app, tenant, admin, "GET", "/x", nil, nil, e.h.List)
	if rec.Code != http.StatusOK {
		t.Fatalf("list: status=%d body=%s", rec.Code, rec.Body)
	}
	if list := decodeBody[[]communityItem](t, rec); len(list) != 1 {
		t.Fatalf("expected 1 community, got %d", len(list))
	}

	rec = call(t, e.app, tenant, admin, "POST", "/x/"+created.ID.String()+"/archive", nil, map[string]string{"community_id": created.ID.String()}, e.h.Archive)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("archive: status=%d body=%s", rec.Code, rec.Body)
	}
	rec = call(t, e.app, tenant, admin, "GET", "/x", nil, nil, e.h.List)
	if list := decodeBody[[]communityItem](t, rec); len(list) != 0 {
		t.Fatalf("archived community still listed by default (active) filter: %+v", list)
	}
}

// tenant_agent has community.read (unlike group.read) but not community.manage — the agent-facing
// navigation stays readable while admin-only actions stay blocked.
func TestCommunityPermissions_AgentCanReadButNotManage(t *testing.T) {
	e := newEnv(t)
	tenant := e.tenant()
	admin := e.member(tenant, "tenant_admin", "active")
	agent := e.member(tenant, "tenant_agent", "active")
	community := e.community(tenant, admin, "Fixture")

	rec := call(t, e.app, tenant, agent, "GET", "/x", nil, nil, e.h.List)
	if rec.Code != http.StatusOK {
		t.Fatalf("agent should be able to list communities: status=%d body=%s", rec.Code, rec.Body)
	}

	rec = call(t, e.app, tenant, agent, "POST", "/x", createCommunityRequest{Name: "Hostile"}, nil, e.h.Create)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("agent must not be able to create a community: status=%d body=%s", rec.Code, rec.Body)
	}
	newName := "Hostile rename"
	rec = call(t, e.app, tenant, agent, "PATCH", "/x/"+community.String(), updateCommunityRequest{Name: &newName}, map[string]string{"community_id": community.String()}, e.h.Update)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("agent must not be able to update a community: status=%d body=%s", rec.Code, rec.Body)
	}
}

// ---- item links

func TestItemLink_LinkPromoteDemoteUnlink(t *testing.T) {
	e := newEnv(t)
	tenant := e.tenant()
	admin := e.member(tenant, "tenant_admin", "active")
	conn := e.connection(tenant)
	group := e.group(tenant, conn)
	communityOne := e.community(tenant, admin, "One")
	communityTwo := e.community(tenant, admin, "Two")

	rec := call(t, e.app, tenant, admin, "POST", "/x", linkItemRequest{GroupID: strPtr(group.String()), Classification: "primary"},
		map[string]string{"community_id": communityOne.String()}, e.h.LinkItem)
	if rec.Code != http.StatusCreated {
		t.Fatalf("link primary: status=%d body=%s", rec.Code, rec.Body)
	}
	linkOne := decodeBody[itemLinkItem](t, rec)

	// A second primary for the SAME group, in a DIFFERENT community, must be rejected by the partial
	// unique index (migration 000208) — surfaced as 409.
	rec = call(t, e.app, tenant, admin, "POST", "/x", linkItemRequest{GroupID: strPtr(group.String()), Classification: "primary"},
		map[string]string{"community_id": communityTwo.String()}, e.h.LinkItem)
	if rec.Code != http.StatusConflict {
		t.Fatalf("second primary should conflict: status=%d body=%s", rec.Code, rec.Body)
	}

	// Secondary into communityTwo is fine (a group may have several secondary communities).
	rec = call(t, e.app, tenant, admin, "POST", "/x", linkItemRequest{GroupID: strPtr(group.String()), Classification: "secondary"},
		map[string]string{"community_id": communityTwo.String()}, e.h.LinkItem)
	if rec.Code != http.StatusCreated {
		t.Fatalf("link secondary: status=%d body=%s", rec.Code, rec.Body)
	}
	linkTwo := decodeBody[itemLinkItem](t, rec)

	// Promote linkTwo to primary: must demote linkOne in the same statement, never leaving two actives.
	rec = call(t, e.app, tenant, admin, "PATCH", "/x/"+linkTwo.ID.String(), reclassifyItemRequest{Classification: "primary"},
		map[string]string{"item_link_id": linkTwo.ID.String()}, e.h.Reclassify)
	if rec.Code != http.StatusOK {
		t.Fatalf("promote: status=%d body=%s", rec.Code, rec.Body)
	}
	var demoted string
	if err := e.seed.QueryRow(e.ctx, `SELECT classification FROM community_item_links WHERE id=$1`, linkOne.ID).Scan(&demoted); err != nil {
		t.Fatal(err)
	}
	if demoted != "secondary" {
		t.Fatalf("old primary was not demoted, got %q", demoted)
	}

	// Unlink is soft: the group row survives, and a reclassify/relink of an already-removed link 404s.
	rec = call(t, e.app, tenant, admin, "DELETE", "/x/"+linkTwo.ID.String(), nil, map[string]string{"item_link_id": linkTwo.ID.String()}, e.h.Unlink)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("unlink: status=%d body=%s", rec.Code, rec.Body)
	}
	var groupAlive bool
	if err := e.seed.QueryRow(e.ctx, `SELECT EXISTS(SELECT 1 FROM wa_groups WHERE id=$1)`, group).Scan(&groupAlive); err != nil {
		t.Fatal(err)
	}
	if !groupAlive {
		t.Fatal("unlinking deleted the underlying group")
	}
}

func TestListItems_ReflectsLinksAndSoftRemoval(t *testing.T) {
	e := newEnv(t)
	tenant := e.tenant()
	admin := e.member(tenant, "tenant_admin", "active")
	conn := e.connection(tenant)
	group := e.group(tenant, conn)
	community := e.community(tenant, admin, "Fixture")

	linkRec := call(t, e.app, tenant, admin, "POST", "/x", linkItemRequest{GroupID: strPtr(group.String()), Classification: "primary"},
		map[string]string{"community_id": community.String()}, e.h.LinkItem)
	link := decodeBody[itemLinkItem](t, linkRec)

	rec := call(t, e.app, tenant, admin, "GET", "/x", nil, map[string]string{"community_id": community.String()}, e.h.ListItems)
	if rec.Code != http.StatusOK {
		t.Fatalf("list items: status=%d body=%s", rec.Code, rec.Body)
	}
	items := decodeBody[[]communityItemView](t, rec)
	if len(items) != 1 || items[0].Kind != "group" || items[0].ItemID != group || items[0].Name != "Fixture group" {
		t.Fatalf("unexpected items: %+v", items)
	}

	call(t, e.app, tenant, admin, "DELETE", "/x", nil, map[string]string{"item_link_id": link.ID.String()}, e.h.Unlink)
	rec = call(t, e.app, tenant, admin, "GET", "/x", nil, map[string]string{"community_id": community.String()}, e.h.ListItems)
	if items := decodeBody[[]communityItemView](t, rec); len(items) != 0 {
		t.Fatalf("removed link should disappear from the item list, got %+v", items)
	}
}

func TestItemLink_CrossTenantGroupIsRejected(t *testing.T) {
	e := newEnv(t)
	tenantA := e.tenant()
	tenantB := e.tenant()
	adminA := e.member(tenantA, "tenant_admin", "active")
	connB := e.connection(tenantB)
	groupB := e.group(tenantB, connB)
	communityA := e.community(tenantA, adminA, "A's community")

	rec := call(t, e.app, tenantA, adminA, "POST", "/x", linkItemRequest{GroupID: strPtr(groupB.String()), Classification: "primary"},
		map[string]string{"community_id": communityA.String()}, e.h.LinkItem)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("linking to another tenant's group should 404 (FK violation), got status=%d body=%s", rec.Code, rec.Body)
	}
}

func TestListUnclassified(t *testing.T) {
	e := newEnv(t)
	tenant := e.tenant()
	admin := e.member(tenant, "tenant_admin", "active")
	conn := e.connection(tenant)
	group := e.group(tenant, conn)
	community := e.community(tenant, admin, "Fixture")

	rec := call(t, e.app, tenant, admin, "GET", "/x", nil, nil, e.h.ListUnclassified)
	list := decodeBody[[]unclassifiedItem](t, rec)
	found := false
	for _, it := range list {
		if it.GroupID == group {
			found = true
		}
	}
	if !found {
		t.Fatalf("newly created group should appear as unclassified: %+v", list)
	}

	call(t, e.app, tenant, admin, "POST", "/x", linkItemRequest{GroupID: strPtr(group.String()), Classification: "primary"},
		map[string]string{"community_id": community.String()}, e.h.LinkItem)

	rec = call(t, e.app, tenant, admin, "GET", "/x", nil, nil, e.h.ListUnclassified)
	list = decodeBody[[]unclassifiedItem](t, rec)
	for _, it := range list {
		if it.GroupID == group {
			t.Fatalf("group with a primary community link should not be listed as unclassified: %+v", list)
		}
	}
}

// ---- preferences

func TestPreferences_ScopedToOwnUser(t *testing.T) {
	e := newEnv(t)
	tenant := e.tenant()
	admin := e.member(tenant, "tenant_admin", "active")
	other := e.member(tenant, "tenant_admin", "active")
	community := e.community(tenant, admin, "Fixture")

	favorite := true
	rec := call(t, e.app, tenant, admin, "PUT", "/x", upsertPreferenceRequest{IsFavorite: &favorite},
		map[string]string{"community_id": community.String()}, e.h.UpsertPreference)
	if rec.Code != http.StatusOK {
		t.Fatalf("upsert preference: status=%d body=%s", rec.Code, rec.Body)
	}

	rec = call(t, e.app, tenant, admin, "GET", "/x", nil, nil, e.h.ListPreferences)
	if list := decodeBody[[]preferenceItem](t, rec); len(list) != 1 || !list[0].IsFavorite {
		t.Fatalf("owner should see 1 favorited preference, got %+v", list)
	}

	rec = call(t, e.app, tenant, other, "GET", "/x", nil, nil, e.h.ListPreferences)
	if list := decodeBody[[]preferenceItem](t, rec); len(list) != 0 {
		t.Fatalf("a different member of the SAME tenant must not see this preference, got %+v", list)
	}
}

// ---- resolve-context

func TestResolveContext_ThreeStates(t *testing.T) {
	e := newEnv(t)
	tenantA := e.tenant()
	tenantB := e.tenant()
	adminA := e.member(tenantA, "tenant_admin", "active")
	connA := e.connection(tenantA)
	connB := e.connection(tenantB)
	groupA := e.group(tenantA, connA)
	groupB := e.group(tenantB, connB)
	communityA := e.community(tenantA, adminA, "A's community")
	accountA := uuid.New()
	e.exec(`INSERT INTO customer_accounts(id,tenant_id,name) VALUES($1,$2,'Account A')`, accountA, tenantA)
	accountOther := uuid.New()
	e.exec(`INSERT INTO customer_accounts(id,tenant_id,name) VALUES($1,$2,'Account Other')`, accountOther, tenantA)

	// no_access: a group belonging to tenant B, looked up from tenant A's session.
	rec := call(t, e.app, tenantA, adminA, "GET", "/x?group_id="+groupB.String(), nil, nil, e.h.ResolveContext)
	if got := decodeBody[resolveContextResponse](t, rec).Status; got != "no_access" {
		t.Fatalf("expected no_access, got %q", got)
	}

	// resolved: group has no community yet -> still "resolved", just with a nil community.
	rec = call(t, e.app, tenantA, adminA, "GET", "/x?group_id="+groupA.String(), nil, nil, e.h.ResolveContext)
	resp := decodeBody[resolveContextResponse](t, rec)
	if resp.Status != "resolved" || resp.CommunityID != nil {
		t.Fatalf("expected resolved with no community yet, got %+v", resp)
	}

	// link the group to communityA (no account on either side) -> still resolved, now with the community.
	call(t, e.app, tenantA, adminA, "POST", "/x", linkItemRequest{GroupID: strPtr(groupA.String()), Classification: "primary"},
		map[string]string{"community_id": communityA.String()}, e.h.LinkItem)
	rec = call(t, e.app, tenantA, adminA, "GET", "/x?group_id="+groupA.String(), nil, nil, e.h.ResolveContext)
	resp = decodeBody[resolveContextResponse](t, rec)
	if resp.Status != "resolved" || resp.CommunityID == nil || *resp.CommunityID != communityA {
		t.Fatalf("expected resolved with communityA, got %+v", resp)
	}

	// ambiguous: the group's OWN account disagrees with the community's primary account.
	e.exec(`UPDATE wa_groups SET account_id=$1 WHERE id=$2`, accountOther, groupA)
	e.exec(`UPDATE operational_communities SET primary_account_id=$1 WHERE id=$2`, accountA, communityA)
	rec = call(t, e.app, tenantA, adminA, "GET", "/x?group_id="+groupA.String(), nil, nil, e.h.ResolveContext)
	if got := decodeBody[resolveContextResponse](t, rec).Status; got != "ambiguous" {
		t.Fatalf("expected ambiguous, got %q (body=%s)", got, rec.Body)
	}
}

func strPtr(s string) *string { return &s }
