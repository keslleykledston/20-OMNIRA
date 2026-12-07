package adapters

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

// Found by an independent adversarial review (2026-12-07): has_active_membership(tenant_id, current_user_id())
// — the predicate every new table's RLS policy uses — checks the ROW's tenant against every tenant the
// SESSION'S USER belongs to, not specifically the tenant named in the request's own URL
// (platformdb.WithTenantSession only ever pins the user, never a "current tenant" GUC). A handler that
// omits an explicit `tenant_id = $N` filter and relies on RLS alone is therefore exploitable by a real,
// unremarkable scenario the project's schema and middleware both anticipate: one person holding active
// memberships in two different tenants (memberships is UNIQUE(tenant_id, user_id), not UNIQUE(user_id)).
//
// Every test here uses exactly that shape: `admin` has community.manage in tenant A (named in the URL /
// session) AND a plain active membership in tenant B (any role is enough for RLS) — then tries to
// read/mutate a resource that only exists in tenant B, through tenant A's session. Every one of these
// regressed to leaking or mutating tenant B's row before the tenant_id filters were added to
// http.go/items_http.go/rules_http.go/suggestions_http.go.
func TestCrossTenantMutation_RequiresBothURLTenantAndRowTenantToMatch(t *testing.T) {
	e := newEnv(t)
	tenantA := e.tenant()
	tenantB := e.tenant()
	admin := e.member(tenantA, "tenant_admin", "active")
	e.addMembership(admin, tenantB, "tenant_agent", "active")

	connB := e.connection(tenantB)
	groupB := e.group(tenantB, connB)
	communityB := e.community(tenantB, admin, "Tenant B's community")

	// --- Get: tenant A's session must not read tenant B's community ---
	rec := call(t, e.app, tenantA, admin, "GET", "/x", nil, map[string]string{"community_id": communityB.String()}, e.h.Get)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("Get leaked tenant B's community through tenant A's session: status=%d body=%s", rec.Code, rec.Body)
	}

	// --- Update: must not rename it either ---
	hostileName := "renamed by tenant A"
	rec = call(t, e.app, tenantA, admin, "PATCH", "/x", updateCommunityRequest{Name: &hostileName}, map[string]string{"community_id": communityB.String()}, e.h.Update)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("Update mutated tenant B's community through tenant A's session: status=%d body=%s", rec.Code, rec.Body)
	}
	var name string
	if err := e.seed.QueryRow(e.ctx, `SELECT name FROM operational_communities WHERE id=$1`, communityB).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != "Tenant B's community" {
		t.Fatalf("tenant B's community was renamed: %q", name)
	}

	// --- Archive: must not archive it ---
	rec = call(t, e.app, tenantA, admin, "POST", "/x", nil, map[string]string{"community_id": communityB.String()}, e.h.Archive)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("Archive touched tenant B's community through tenant A's session: status=%d body=%s", rec.Code, rec.Body)
	}

	// --- ListItems / Indicators: must not read tenant B's linked group or counts ---
	linkID := uuid.New()
	if _, err := e.seed.Exec(e.ctx, `INSERT INTO community_item_links (id, tenant_id, community_id, group_id, classification, origin, created_by)
		VALUES ($1,$2,$3,$4,'primary','manual',$5)`, linkID, tenantB, communityB, groupB, admin); err != nil {
		t.Fatal(err)
	}
	rec = call(t, e.app, tenantA, admin, "GET", "/x", nil, map[string]string{"community_id": communityB.String()}, e.h.ListItems)
	if items := decodeBody[[]communityItemView](t, rec); len(items) != 0 {
		t.Fatalf("ListItems leaked tenant B's items through tenant A's session: %+v", items)
	}
	rec = call(t, e.app, tenantA, admin, "GET", "/x", nil, map[string]string{"community_id": communityB.String()}, e.h.Indicators)
	ind := decodeBody[indicatorsResponse](t, rec)
	if ind.LinkedGroups != 0 {
		t.Fatalf("Indicators leaked tenant B's linked-group count through tenant A's session: %+v", ind)
	}

	// --- Reclassify: must not touch tenant B's link ---
	rec = call(t, e.app, tenantA, admin, "PATCH", "/x", reclassifyItemRequest{Classification: "secondary"}, map[string]string{"item_link_id": linkID.String()}, e.h.Reclassify)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("Reclassify mutated tenant B's link through tenant A's session: status=%d body=%s", rec.Code, rec.Body)
	}

	// --- Unlink: must not remove tenant B's link ---
	rec = call(t, e.app, tenantA, admin, "DELETE", "/x", nil, map[string]string{"item_link_id": linkID.String()}, e.h.Unlink)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("Unlink removed tenant B's link through tenant A's session: status=%d body=%s", rec.Code, rec.Body)
	}
	var linkStatus string
	if err := e.seed.QueryRow(e.ctx, `SELECT status FROM community_item_links WHERE id=$1`, linkID).Scan(&linkStatus); err != nil {
		t.Fatal(err)
	}
	if linkStatus != "active" {
		t.Fatalf("tenant B's link was unlinked: status=%q", linkStatus)
	}

	// --- UpdateRule / DeleteRule: must not touch tenant B's rule ---
	ruleID := uuid.New()
	if _, err := e.seed.Exec(e.ctx, `INSERT INTO community_classification_rules
		(id, tenant_id, name, match_channel_connection_id, target_community_id, created_by, updated_by)
		VALUES ($1,$2,'Tenant B rule',$3,$4,$5,$5)`, ruleID, tenantB, connB, communityB, admin); err != nil {
		t.Fatal(err)
	}
	newRuleName := "renamed by tenant A"
	rec = call(t, e.app, tenantA, admin, "PATCH", "/x", map[string]any{"name": newRuleName}, map[string]string{"rule_id": ruleID.String()}, e.h.UpdateRule)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("UpdateRule mutated tenant B's rule through tenant A's session: status=%d body=%s", rec.Code, rec.Body)
	}
	rec = call(t, e.app, tenantA, admin, "DELETE", "/x", nil, map[string]string{"rule_id": ruleID.String()}, e.h.DeleteRule)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("DeleteRule deleted tenant B's rule through tenant A's session: status=%d body=%s", rec.Code, rec.Body)
	}
	var ruleStillThere bool
	if err := e.seed.QueryRow(e.ctx, `SELECT EXISTS(SELECT 1 FROM community_classification_rules WHERE id=$1)`, ruleID).Scan(&ruleStillThere); err != nil {
		t.Fatal(err)
	}
	if !ruleStillThere {
		t.Fatal("tenant B's rule was deleted through tenant A's session")
	}

	// --- ApproveSuggestion / RejectSuggestion: must not read or decide tenant B's suggestion ---
	suggestionID := uuid.New()
	if _, err := e.seed.Exec(e.ctx, `INSERT INTO community_classification_suggestions
		(id, tenant_id, group_id, suggested_community_id, evidence, reason)
		VALUES ($1,$2,$3,$4,'x','y')`, suggestionID, tenantB, groupB, communityB); err != nil {
		t.Fatal(err)
	}
	rec = call(t, e.app, tenantA, admin, "POST", "/x", nil, map[string]string{"suggestion_id": suggestionID.String()}, e.h.ApproveSuggestion)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("ApproveSuggestion acted on tenant B's suggestion through tenant A's session: status=%d body=%s", rec.Code, rec.Body)
	}
	rec = call(t, e.app, tenantA, admin, "POST", "/x", nil, map[string]string{"suggestion_id": suggestionID.String()}, e.h.RejectSuggestion)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("RejectSuggestion acted on tenant B's suggestion through tenant A's session: status=%d body=%s", rec.Code, rec.Body)
	}
	var suggestionStatus string
	if err := e.seed.QueryRow(e.ctx, `SELECT status FROM community_classification_suggestions WHERE id=$1`, suggestionID).Scan(&suggestionStatus); err != nil {
		t.Fatal(err)
	}
	if suggestionStatus != "pending" {
		t.Fatalf("tenant B's suggestion was decided through tenant A's session: status=%q", suggestionStatus)
	}
}
