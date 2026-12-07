package adapters

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

func TestRuleLifecycleAndApply(t *testing.T) {
	e := newEnv(t)
	tenant := e.tenant()
	admin := e.member(tenant, "tenant_admin", "active")
	conn := e.connection(tenant)
	matching := e.group(tenant, conn) // name/channel will be set below
	other := e.group(tenant, conn)
	community := e.community(tenant, admin, "Eletrochip")

	// A rule that matches by channel connection alone.
	rec := call(t, e.app, tenant, admin, "POST", "/x",
		ruleRequest{Name: "Por conexão", MatchChannelConnectionID: strPtr(conn.String()), TargetCommunityID: community.String(), TargetClassification: "primary"},
		nil, e.h.CreateRule)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create rule: status=%d body=%s", rec.Code, rec.Body)
	}
	rule := decodeBody[classificationRuleItem](t, rec)
	if rule.Priority != 100 || !rule.IsActive {
		t.Fatalf("unexpected rule defaults: %+v", rule)
	}

	rec = call(t, e.app, tenant, admin, "GET", "/x", nil, nil, e.h.ListRules)
	if list := decodeBody[[]classificationRuleItem](t, rec); len(list) != 1 {
		t.Fatalf("expected 1 rule, got %+v", list)
	}

	// Apply: both groups are on the SAME connection, so both match and get classified.
	rec = call(t, e.app, tenant, admin, "POST", "/x", nil, nil, e.h.ApplyRules)
	if rec.Code != http.StatusOK {
		t.Fatalf("apply rules: status=%d body=%s", rec.Code, rec.Body)
	}
	if result := decodeBody[applyRulesResult](t, rec); result.Classified != 2 {
		t.Fatalf("expected 2 groups classified, got %+v", result)
	}

	for _, g := range []uuid.UUID{matching, other} {
		var classification, origin string
		if err := e.seed.QueryRow(e.ctx,
			`SELECT classification, origin FROM community_item_links WHERE tenant_id=$1 AND group_id=$2 AND status='active'`,
			tenant, g).Scan(&classification, &origin); err != nil {
			t.Fatalf("read link for %s: %v", g, err)
		}
		if classification != "primary" || origin != "rule" {
			t.Fatalf("unexpected link for %s: classification=%s origin=%s", g, classification, origin)
		}
	}

	// Re-applying must be a no-op: both groups already have a primary community now.
	rec = call(t, e.app, tenant, admin, "POST", "/x", nil, nil, e.h.ApplyRules)
	if result := decodeBody[applyRulesResult](t, rec); result.Classified != 0 {
		t.Fatalf("re-applying rules should classify nothing new, got %+v", result)
	}

	// Deleting the rule is a hard delete (pure config, no history requirement).
	rec = call(t, e.app, tenant, admin, "DELETE", "/x/"+rule.ID.String(), nil, map[string]string{"rule_id": rule.ID.String()}, e.h.DeleteRule)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete rule: status=%d body=%s", rec.Code, rec.Body)
	}
	rec = call(t, e.app, tenant, admin, "GET", "/x", nil, nil, e.h.ListRules)
	if list := decodeBody[[]classificationRuleItem](t, rec); len(list) != 0 {
		t.Fatalf("expected 0 rules after delete, got %+v", list)
	}
}

func TestCreateRuleRequiresAtLeastOneCriterion(t *testing.T) {
	e := newEnv(t)
	tenant := e.tenant()
	admin := e.member(tenant, "tenant_admin", "active")
	community := e.community(tenant, admin, "Fixture")

	rec := call(t, e.app, tenant, admin, "POST", "/x", ruleRequest{Name: "Sem critério", TargetCommunityID: community.String()}, nil, e.h.CreateRule)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("rule without any match criterion should 400, got status=%d body=%s", rec.Code, rec.Body)
	}
}

// A rule never reclassifies a group that already has a primary community — manual classification always
// wins over a later rule, and applying rules twice is idempotent (tested above too, this is the narrower
// case: manual FIRST, rule SECOND).
func TestApplyRulesNeverOverridesManualClassification(t *testing.T) {
	e := newEnv(t)
	tenant := e.tenant()
	admin := e.member(tenant, "tenant_admin", "active")
	conn := e.connection(tenant)
	group := e.group(tenant, conn)
	manualCommunity := e.community(tenant, admin, "Manual")
	ruleCommunity := e.community(tenant, admin, "Via regra")

	call(t, e.app, tenant, admin, "POST", "/x", linkItemRequest{GroupID: strPtr(group.String()), Classification: "primary"},
		map[string]string{"community_id": manualCommunity.String()}, e.h.LinkItem)
	call(t, e.app, tenant, admin, "POST", "/x",
		ruleRequest{Name: "Por conexão", MatchChannelConnectionID: strPtr(conn.String()), TargetCommunityID: ruleCommunity.String(), TargetClassification: "primary"},
		nil, e.h.CreateRule)

	call(t, e.app, tenant, admin, "POST", "/x", nil, nil, e.h.ApplyRules)

	var communityID uuid.UUID
	if err := e.seed.QueryRow(e.ctx,
		`SELECT community_id FROM community_item_links WHERE tenant_id=$1 AND group_id=$2 AND classification='primary' AND status='active'`,
		tenant, group).Scan(&communityID); err != nil {
		t.Fatal(err)
	}
	if communityID != manualCommunity {
		t.Fatalf("rule overrode a manual classification: got community %s, want %s", communityID, manualCommunity)
	}
}
