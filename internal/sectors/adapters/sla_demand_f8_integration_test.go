package adapters

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// group-operations F8/B4: the admin route of the SLA policy takes the additive demand_seconds (the target to treat a DEMAND of a group), with the same permission, validation,
// revision and isolation as every other metric of the policy.
func TestSLAPolicyDemandSecondsThroughTheAdminRoute(t *testing.T) {
	e := newEnv(t)
	a, b := e.tenant(t), e.tenant(t)
	admin := e.member(t, a, "tenant_admin")
	agent := e.member(t, a, "tenant_agent")
	adminB := e.member(t, b, "tenant_admin")
	q := e.queue(t, a, "Fila", false)
	put := func(tenant, actor uuid.UUID, body map[string]any) int {
		return e.call(t, tenant, actor, "PUT", "/", e.h.PutSLAPolicy, nil, body).Code
	}
	// a policy with ONLY the demand target is a policy (the "at least one metric" rule counts it)
	if code := put(a, agent, map[string]any{"scope_kind": "tenant", "demand_seconds": 3600}); code != 403 {
		t.Fatalf("a member without agent.manage = %d, want 403", code)
	}
	rec := e.call(t, a, admin, "PUT", "/", e.h.PutSLAPolicy, nil, map[string]any{"scope_kind": "tenant", "demand_seconds": 3600, "counting": "business"})
	if rec.Code != 200 {
		t.Fatalf("demand-only policy = %d %s", rec.Code, rec.Body.String())
	}
	if p := decode[SLAPolicy](t, rec); p.DemandSeconds == nil || *p.DemandSeconds != 3600 || p.Revision != 1 {
		t.Fatalf("saved: %+v", p)
	}
	var stored *int
	if err := e.seed.QueryRow(context.Background(), `SELECT demand_seconds FROM sla_policies WHERE tenant_id=$1 AND scope_kind='tenant'`, a).Scan(&stored); err != nil || stored == nil || *stored != 3600 {
		t.Fatalf("stored demand_seconds = %v %v", stored, err)
	}
	// a queue policy keeps its other metrics and gains the demand target; replacing without it clears it (a PUT replaces the policy, as before)
	rec = e.call(t, a, admin, "PUT", "/", e.h.PutSLAPolicy, nil, map[string]any{"scope_kind": "queue", "scope_id": q, "first_response_seconds": 300, "demand_seconds": 7200})
	if p := decode[SLAPolicy](t, rec); rec.Code != 200 || p.DemandSeconds == nil || *p.DemandSeconds != 7200 || p.FirstResponseSeconds == nil || *p.FirstResponseSeconds != 300 {
		t.Fatalf("queue policy: %d %+v", rec.Code, p)
	}
	rec = e.call(t, a, admin, "PUT", "/", e.h.PutSLAPolicy, nil, map[string]any{"scope_kind": "queue", "scope_id": q, "first_response_seconds": 300, "expected_revision": 1})
	if p := decode[SLAPolicy](t, rec); rec.Code != 200 || p.DemandSeconds != nil || p.Revision != 2 {
		t.Fatalf("replace without the demand target: %d %+v", rec.Code, p)
	}
	for name, v := range map[string]int{"zero": 0, "negative": -5, "over 90 days": 90*86400 + 1} {
		if code := put(a, admin, map[string]any{"scope_kind": "tenant", "demand_seconds": v}); code != 400 {
			t.Errorf("demand_seconds %s = %d, want 400", name, code)
		}
	}
	// the list says it, and another company never sees it
	list := e.call(t, a, admin, "GET", "/", e.h.ListSLAPolicies, nil, nil)
	var page struct {
		Items []SLAPolicy `json:"items"`
	}
	page = decode[struct {
		Items []SLAPolicy `json:"items"`
	}](t, list)
	found := false
	for _, p := range page.Items {
		if p.ScopeKind == "tenant" && p.DemandSeconds != nil && *p.DemandSeconds == 3600 {
			found = true
		}
	}
	if !found {
		t.Fatalf("the list does not carry demand_seconds: %+v", page.Items)
	}
	if code := put(b, adminB, map[string]any{"scope_kind": "tenant", "assignment_seconds": 60}); code != 200 {
		t.Fatal("B's own policy")
	}
	listB := decode[struct {
		Items []SLAPolicy `json:"items"`
	}](t, e.call(t, b, adminB, "GET", "/", e.h.ListSLAPolicies, nil, nil))
	for _, p := range listB.Items {
		if p.DemandSeconds != nil {
			t.Fatalf("B sees A's demand target: %+v", p)
		}
	}
}
