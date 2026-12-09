package adapters

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/omnira/omnira/internal/aiusage"
	aiusageadapters "github.com/omnira/omnira/internal/aiusage/adapters"
)

// The organization's view of the PLATFORM AI budget: admin-only, scoped to the path's tenant by the server, own limit never
// above the operator's ceiling, and tenant B never sees nor changes A.
func TestPlatformAIBudgetEndpointsAreAdminOnlyTenantScopedAndUnderTheCeiling(t *testing.T) {
	seed, app := teamSeedPool(t), teamAppPool(t)
	a, b := seedTeamTenant(t, seed), seedTeamTenant(t, seed)
	admin := seedTeamMember(t, seed, a.tenantID, "tenant_admin", "active")
	agent := seedTeamMember(t, seed, a.tenantID, "tenant_agent", "active")
	adminB := seedTeamMember(t, seed, b.tenantID, "tenant_admin", "active")
	store := aiusageadapters.NewPostgresBudget(app).WithRequireBudget(false)
	h := aiHandler(t, app).WithPlatformBudget(store)
	// the operator's ceiling for A (written directly: the operator path is covered in internal/aiusage/adapters)
	if _, err := seed.Exec(t.Context(), `INSERT INTO ai_budget_limits(tenant_id,set_by,period,max_tokens) VALUES($1,'operator','month',1000)`, a.tenantID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = seed.Exec(t.Context(), `DELETE FROM ai_budget_limits WHERE tenant_id=ANY($1)`, []uuid.UUID{a.tenantID, b.tenantID}) })
	res, err := store.Reserve(t.Context(), aiusage.ReserveRequest{TenantID: a.tenantID, Feature: "copilot_reply", Provider: "gemini", Model: "m", EstInputTokens: 10, MaxOutputTokens: 10})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Settle(t.Context(), res.ID, 300, 20, nil); err != nil {
		t.Fatal(err)
	}

	type body struct {
		Budget aiusage.TenantOverview `json:"budget"`
		Notice string                 `json:"notice"`
	}
	read := func(tenant, actor uuid.UUID) (int, body) {
		rec := callAI(t, app, h.Budget, tenant, actor, http.MethodGet, "")
		var b body
		_ = json.Unmarshal(rec.Body.Bytes(), &b)
		return rec.Code, b
	}
	code, got := read(a.tenantID, admin)
	if code != 200 || got.Budget.Month.UsedTokens != 320 || len(got.Budget.Limits) != 1 || got.Notice == "" {
		t.Fatalf("A = %d %+v", code, got)
	}
	// B's admin on B: nothing of A
	if code, gotB := read(b.tenantID, adminB); code != 200 || gotB.Budget.Month.UsedTokens != 0 || len(gotB.Budget.Limits) != 0 {
		t.Fatalf("B = %d %+v", code, gotB)
	}
	// B's admin pointing at A's path: refused by the tenant session (not a member)
	if rec := callAI(t, app, h.Budget, a.tenantID, adminB, http.MethodGet, ""); rec.Code == 200 {
		t.Fatalf("cross-tenant read = %d %s", rec.Code, rec.Body.String())
	}
	if rec := callAI(t, app, h.PutBudgetLimit, a.tenantID, adminB, http.MethodPut, `{"period":"month","max_tokens":1}`); rec.Code == 200 {
		t.Fatalf("cross-tenant write = %d", rec.Code)
	}
	// an agent cannot read nor write
	if rec := callAI(t, app, h.Budget, a.tenantID, agent, http.MethodGet, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("agent read = %d", rec.Code)
	}
	if rec := callAI(t, app, h.PutBudgetLimit, a.tenantID, agent, http.MethodPut, `{"period":"month","max_tokens":1}`); rec.Code != http.StatusForbidden {
		t.Fatalf("agent write = %d", rec.Code)
	}
	// above the ceiling: 422; under it: saved
	if rec := callAI(t, app, h.PutBudgetLimit, a.tenantID, admin, http.MethodPut, `{"period":"month","max_tokens":5000}`); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("above ceiling = %d", rec.Code)
	}
	if rec := callAI(t, app, h.PutBudgetLimit, a.tenantID, admin, http.MethodPut, `{"period":"month","max_tokens":-1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("negative = %d", rec.Code)
	}
	if rec := callAI(t, app, h.PutBudgetLimit, a.tenantID, admin, http.MethodPut, `{"period":"day","max_tokens":200}`); rec.Code != 200 {
		t.Fatalf("own limit = %d %s", rec.Code, rec.Body.String())
	}
	var setBy string
	if err := seed.QueryRow(t.Context(), `SELECT set_by FROM ai_budget_limits WHERE tenant_id=$1 AND period='day'`, a.tenantID).Scan(&setBy); err != nil || setBy != "tenant" {
		t.Fatalf("stored = %q %v", setBy, err)
	}
	// both null removes the organization's own limit (never the operator's ceiling)
	if rec := callAI(t, app, h.PutBudgetLimit, a.tenantID, admin, http.MethodPut, `{"period":"month","max_tokens":null,"max_cost_usd":null}`); rec.Code != 200 {
		t.Fatalf("remove = %d", rec.Code)
	}
	var n int
	_ = seed.QueryRow(t.Context(), `SELECT count(*) FROM ai_budget_limits WHERE tenant_id=$1 AND set_by='operator'`, a.tenantID).Scan(&n)
	if n != 1 {
		t.Fatal("the operator's ceiling must survive")
	}
	// membership revoked: refused
	if _, err := seed.Exec(t.Context(), `UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, a.tenantID, admin); err != nil {
		t.Fatal(err)
	}
	if rec := callAI(t, app, h.Budget, a.tenantID, admin, http.MethodGet, ""); rec.Code == 200 {
		t.Fatalf("revoked admin read = %d", rec.Code)
	}
}
