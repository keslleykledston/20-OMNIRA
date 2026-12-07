package adapters_test

// ADR-0061 Fase 5 (Hub & Integrations): Operational Communities is deliberately tenant-scoped-only — the
// MVP persists it inside the tenant's own schema and explicitly does NOT reuse management_scopes/
// effective_access_grants (the mechanism ADR-0059's hub_group_catalog etc. use) to project it into the Hub.
// This file proves that restraint on real PostgreSQL: a Hub agent with the FULLEST possible delegation
// ADR-0059 offers (the 'groups' management scope AND can_manage on the grant) still cannot read a single
// row of operational_communities/community_item_links/community_classification_rules/
// community_classification_suggestions/community_user_preferences for that same tenant — because these
// tables' RLS is has_active_membership(tenant_id, current_user_id()), which a Hub-delegated grant alone
// never satisfies (that requires an actual row in `memberships`, a different table entirely).
//
// If a future ADR decides to project Communities into the Hub, it must do so the ADR-0059 way (an
// explicit SECURITY DEFINER-narrow function or a dedicated catalog table, never widening these tables'
// own RLS) — this test exists so that attempt cannot land without this file going red first.
//
// Run with: scripts/test-integration.sh ./internal/hub/adapters

import (
	"testing"

	"github.com/google/uuid"
)

func (w *world) operationalCommunity(tenantKey string, createdBy uuid.UUID) uuid.UUID {
	id := uuid.New()
	w.exec(`INSERT INTO operational_communities (id, tenant_id, name, created_by, updated_by) VALUES ($1,$2,'Fixture',$3,$3)`,
		id, w.tenant[tenantKey], createdBy)
	return id
}

func (w *world) communityGroupLink(tenantKey string, communityID, groupID uuid.UUID, createdBy uuid.UUID) uuid.UUID {
	id := uuid.New()
	w.exec(`INSERT INTO community_item_links (id, tenant_id, community_id, group_id, classification, origin, created_by)
	        VALUES ($1,$2,$3,$4,'primary','manual',$5)`, id, w.tenant[tenantKey], communityID, groupID, createdBy)
	return id
}

func TestHubAgent_CannotReadOperationalCommunitiesEvenWithFullGroupsDelegation(t *testing.T) {
	w := newWorld(t)
	tenantOwner := w.user("tenant-a-owner")
	community := w.operationalCommunity("A", tenantOwner)
	connA := w.channelConnection("A")
	groupA := w.waGroup("A", connA, "111110000000099@g.us", "Grupo A", true)
	w.communityGroupLink("A", community, groupA, tenantOwner)

	// alice has the STRONGEST delegation ADR-0059 offers on tenant A: 'groups' scope AND can_manage.
	alice := w.hubAgent("alice")
	w.canManage(w.grant(alice, "A"))
	w.groupsScope("A")

	// Sanity check: alice really IS the ADR-0059-equivalent of a fully-authorized Hub group organizer for
	// tenant A — she can read the catalog mechanism that DOES project across the boundary.
	w.catalogEntry("", "A", connA, "111110000000099@g.us", "Grupo A")
	if got := w.n(alice, `SELECT count(*) FROM hub_group_catalog WHERE source_tenant_id=$1`, w.tenant["A"]); got != 1 {
		t.Fatalf("fixture check: alice should see the ADR-0059 catalog entry she IS authorized for, got %d", got)
	}

	// But Communities (ADR-0061) never reuses that mechanism — alice sees NOTHING here.
	tables := []string{
		"operational_communities",
		"community_item_links",
		"community_classification_rules",
		"community_classification_suggestions",
		"community_user_preferences",
	}
	for _, table := range tables {
		if got := w.n(alice, `SELECT count(*) FROM `+table+` WHERE tenant_id=$1`, w.tenant["A"]); got != 0 {
			t.Fatalf("Hub agent with full ADR-0059 groups delegation read %d rows of %s — Communities must stay tenant-only", got, table)
		}
	}

	// A direct-but-REVOKED membership on tenant A must not leak access either (the general RLS guarantee,
	// not specific to Hub delegation) — belt-and-suspenders for the same table set.
	revoked := w.user("revoked-member")
	w.exec(`INSERT INTO memberships (tenant_id, user_id, role_id, status) VALUES ($1,$2,$3,'revoked')`, w.tenant["A"], revoked, w.roleTenantAgent)
	if got := w.n(revoked, `SELECT count(*) FROM operational_communities WHERE tenant_id=$1`, w.tenant["A"]); got != 0 {
		t.Fatalf("a revoked tenant membership still read %d operational_communities rows", got)
	}
}

// A grant with 'groups' delegated on the CONTRACT but this specific grant lacking can_manage, or a grant
// on a DIFFERENT tenant, must fare no better — same expectation as ADR-0059's own catalog test, just
// against Communities' tables instead.
func TestHubAgent_PartialOrWrongTenantDelegationStillSeesNoCommunities(t *testing.T) {
	w := newWorld(t)
	owner := w.user("tenant-a-owner")
	community := w.operationalCommunity("A", owner)
	_ = community

	bob := w.hubAgent("bob")
	w.canManage(w.grant(bob, "A")) // can_manage, but 'groups' never delegated on A's contract
	if got := w.n(bob, `SELECT count(*) FROM operational_communities WHERE tenant_id=$1`, w.tenant["A"]); got != 0 {
		t.Fatalf("can_manage without 'groups' still read %d rows", got)
	}

	dave := w.hubAgent("dave")
	w.canManage(w.grant(dave, "B"))
	w.groupsScope("B") // full delegation, but on tenant B, not A
	if got := w.n(dave, `SELECT count(*) FROM operational_communities WHERE tenant_id=$1`, w.tenant["A"]); got != 0 {
		t.Fatalf("full delegation on a DIFFERENT tenant still read %d rows of A's communities", got)
	}
}
