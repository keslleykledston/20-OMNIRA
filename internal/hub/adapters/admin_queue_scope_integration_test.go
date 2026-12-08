package adapters_test

// Migration 000216 through the Hub admin API: a company created by the Hub starts with NO queue in its contract (the Hub's agents see nothing
// until the operator chooses); the operator sees and chooses the scope explicitly (all | listed | none); legacy_all is shown for review and never
// chosen; an agent's grant follows the contract's scope.

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

func TestHubAdmin_QueueScopeIsExplicitAndStartsEmpty(t *testing.T) {
	w := newWorld(t)
	api := newAdminAPI(t, w)
	op := w.operator("op-scope", true, true)
	type scopeJSON struct {
		Mode        string   `json:"mode"`
		QueueIDs    []string `json:"queue_ids"`
		NeedsReview bool     `json:"needs_review"`
	}
	type co struct {
		ID         uuid.UUID `json:"id"`
		QueueScope scopeJSON `json:"queue_scope"`
	}
	code, body, _ := api.call("POST", "/api/v1/hubs/"+w.hub.String()+"/companies", op, map[string]any{"legal_name": "Escopo Ltda"}, map[string]string{"Idempotency-Key": "scope-create-0001"})
	if code != 201 {
		t.Fatalf("create: %d %s", code, body)
	}
	var created co
	w.must(json.Unmarshal([]byte(body), &created))
	if created.QueueScope.Mode != "none" {
		t.Fatalf("a new company's contract covers %+v; want none", created.QueueScope)
	}
	var q1 uuid.UUID
	w.must(w.owner.QueryRow(w.ctx, `SELECT id FROM queues WHERE tenant_id = $1 AND name = 'Suporte'`, created.ID).Scan(&q1))
	contact, conv := uuid.New(), uuid.New()
	w.exec(`INSERT INTO contacts (id, tenant_id, display_name, phone_e164) VALUES ($1, $2, 'C', '+5511900000001')`, contact, created.ID)
	w.exec(`INSERT INTO conversations (id, tenant_id, contact_id, queue_id) VALUES ($1, $2, $3, $4)`, conv, created.ID, contact, q1)
	agent := w.hubAgent("scope-agent")
	contract := uuid.Nil
	w.must(w.owner.QueryRow(w.ctx, `SELECT id FROM hub_tenant_service_contracts WHERE hub_id = $1 AND tenant_id = $2`, w.hub, created.ID).Scan(&contract))
	w.exec(`INSERT INTO effective_access_grants (hub_id, user_id, tenant_id, service_contract_id, valid_from) VALUES ($1, $2, $3, $4, now() - interval '1 day')`, w.hub, agent, created.ID, contract)
	sees := func() int { return w.n(agent, `SELECT count(*) FROM conversations WHERE tenant_id = $1`, created.ID) }
	if n := sees(); n != 0 {
		t.Fatalf("with the new contract's default scope the agent sees %d conversation(s)", n)
	}

	path := "/api/v1/hubs/" + w.hub.String() + "/companies/" + created.ID.String()
	patch := func(scope any) (int, co) {
		code, body, _ := api.call("PATCH", path, op, map[string]any{"queue_scope": scope}, nil)
		var out co
		if code == 200 {
			w.must(json.Unmarshal([]byte(body), &out))
		}
		return code, out
	}
	if code, out := patch(map[string]any{"mode": "all"}); code != 200 || out.QueueScope.Mode != "all" || sees() != 1 {
		t.Fatalf("all: %d %+v, sees %d", code, out.QueueScope, sees())
	}
	var other uuid.UUID
	w.must(w.owner.QueryRow(w.ctx, `SELECT id FROM queues WHERE tenant_id = $1 AND name = 'Comercial'`, created.ID).Scan(&other))
	if code, out := patch(map[string]any{"mode": "listed", "queue_ids": []string{other.String()}}); code != 200 || out.QueueScope.Mode != "listed" || sees() != 0 {
		t.Fatalf("listed (another queue): %d %+v, sees %d", code, out.QueueScope, sees())
	}
	for name, bad := range map[string]any{
		"legacy_all":          map[string]any{"mode": "legacy_all"},
		"listed without list": map[string]any{"mode": "listed"},
		"foreign queue":       map[string]any{"mode": "listed", "queue_ids": []string{w.queue1["A"].String()}},
		"unknown mode":        map[string]any{"mode": "everything"},
	} {
		if code, _ := patch(bad); code < 400 || code >= 500 {
			t.Errorf("%s: %d, want 4xx", name, code)
		}
	}
	if n := w.count(`SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND action = 'platform.company.queue_scope_changed'`, created.ID); n != 2 {
		t.Errorf("queue scope changes audited %d time(s), want 2", n)
	}
}
