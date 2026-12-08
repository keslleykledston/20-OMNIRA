package provisioning_test

// Migration 000216 through the operator's service (hubctl): a new contract covers NO queue unless the operator says so; every queue is an explicit
// choice; a listed scope covers only its queues; changing the scope is audited; legacy_all can never be chosen; the grant never widens the contract.

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/hub/provisioning"
)

func TestContractQueueScopeIsExplicit(t *testing.T) {
	f := newFx(t)
	a := f.tenant("A")
	agent := f.user("agent")
	hub, err := f.svc.CreateHub(f.ctx, "Hub", "")
	f.must(err)
	f.must(f.svc.AddMember(f.ctx, hub, agent, provisioning.RoleAgent))
	contract, err := f.svc.CreateContract(f.ctx, provisioning.ContractSpec{Hub: hub, Tenant: a.id}) // no scope given
	f.must(err)
	_, err = f.svc.Grant(f.ctx, provisioning.GrantSpec{Hub: hub, Tenant: a.id, User: agent})
	f.must(err)
	mode := func() string {
		var m string
		f.must(f.owner.QueryRow(f.ctx, `SELECT COALESCE(service_scope->>'queues','') FROM hub_tenant_service_contracts WHERE id = $1`, contract).Scan(&m))
		return m
	}

	if got := f.reads(agent, a); got != 0 || mode() != "none" {
		t.Fatalf("a contract created without a scope: mode %q, the agent reads %d conversation(s); want none and 0", mode(), got)
	}
	f.must(f.svc.SetContractScope(f.ctx, hub, a.id, "all", nil))
	if got := f.reads(agent, a); got != 2 || mode() != "all" {
		t.Fatalf("all: mode %q, reads %d; want 2", mode(), got)
	}
	f.must(f.svc.SetContractScope(f.ctx, hub, a.id, "listed", []uuid.UUID{a.queue2}))
	if got := f.reads(agent, a); got != 1 || mode() != "listed" {
		t.Fatalf("listed q2: mode %q, reads %d; want 1", mode(), got)
	}
	f.must(f.svc.SetContractScope(f.ctx, hub, a.id, "none", nil))
	if got := f.reads(agent, a); got != 0 {
		t.Fatalf("none: reads %d", got)
	}
	if n := f.audits("hub.contract.scope_changed", contract); n != 3 {
		t.Errorf("scope changes audited %d time(s), want 3", n)
	}
	for name, try := range map[string]func() error{
		"no choice":           func() error { return f.svc.SetContractScope(f.ctx, hub, a.id, "", nil) },
		"legacy_all":          func() error { return f.svc.SetContractScope(f.ctx, hub, a.id, "legacy_all", nil) },
		"listed without list": func() error { return f.svc.SetContractScope(f.ctx, hub, a.id, "listed", nil) },
		"all with a list":     func() error { return f.svc.SetContractScope(f.ctx, hub, a.id, "all", []uuid.UUID{a.queue1}) },
		"a foreign queue":     func() error { return f.svc.SetContractScope(f.ctx, hub, a.id, "listed", []uuid.UUID{uuid.New()}) },
	} {
		if err := try(); !errors.Is(err, provisioning.ErrInvalid) {
			t.Errorf("%s: got %v, want ErrInvalid", name, err)
		}
	}
	// the database refuses what the service would: legacy_all is only what migration 000216 found; ambiguous shapes are refused
	for _, raw := range []string{`{"queues":"legacy_all"}`, `{"queues":"all","queue_ids":[]}`, `{"queues":"listed","queue_ids":[]}`, `{"queues":"none","queue_ids":["x"]}`, `{"queues":"ALL"}`} {
		if _, err := f.owner.Exec(f.ctx, `UPDATE hub_tenant_service_contracts SET service_scope = $2::jsonb WHERE id = $1`, contract, raw); err == nil {
			t.Errorf("the database accepted %s", raw)
		}
	}
}
