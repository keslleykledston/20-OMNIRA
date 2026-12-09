package iam3_test

import (
	"context"
	"reflect"
	"sort"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/omnira/omnira/internal/testhelpers"
)

// Pins the exact permission set of each system role. Runtime authorization is an exact
// permission_key match on role_permissions (no wildcard, prefix or inheritance), so holding
// membership.manage never implies channel.manage. Revocation, cross-tenant isolation and
// privilege-escalation behavior are covered against real fixtures in
// internal/tenancy/adapters/team_http_test.go.
var systemRolePermissions = map[string][]string{
	"tenant_admin": {
		"account.manage", "account.read", "agent.manage", "agent.read", "audit.read", "channel.manage", "community.manage", "community.read", "contact.classify", "conversation.claim", "conversation.manage", "conversation.read_all_queues", "conversation.read_internal", "conversation.takeover_external",
		"dashboard.read", "group.ai.manage", "group.ai.read", "group.import", "group.manage", "group.memory.erase", "group.read", "identity.manage", "integration.manage", "integration.read", "membership.manage", "membership.read", "routing.override", "ticket.create", "ticket.read", "ticket.reconcile", "ticket.update", "tenant.manage", "tenant.read", "topic.manage", "topic.read",
		// OMNIRA Copilot (migration 000238): granted by default to every role that can already attend (conversation.claim); an administrator may take it away from a role.
		"copilot.use",
		// Flow Builder (ADR-0019, migration 000083). Editing and publishing are separate keys on purpose.
		"flow.archive", "flow.create", "flow.edit", "flow.publish", "flow.test", "flow.view", "flow_run.view", "flow_template.install", "flow_template.view",
		// Service Context & Operations (ADR-0049, migration 000150): administrators hold every service key.
		"service.assign", "service.close", "service.create", "service.link_external", "service.read", "service.request_external", "service.update",
	},
	"tenant_supervisor": {
		"account.manage", "account.read", "agent.manage", "agent.read", "audit.read", "community.manage", "community.read", "contact.classify", "conversation.claim", "conversation.manage", "conversation.read_all_queues", "conversation.read_internal", "conversation.takeover_external", "dashboard.read", "group.ai.manage", "group.ai.read", "group.import", "group.manage", "group.memory.erase", "group.read", "integration.read", "membership.read", "ticket.create", "ticket.read", "ticket.reconcile", "ticket.update", "tenant.read", "topic.manage", "topic.read",
		"copilot.use", // migration 000238, as for tenant_admin
		// Flow Builder (ADR-0019): may look and simulate, never edit or publish.
		"flow.test", "flow.view", "flow_run.view", "flow_template.view",
		// Service Context & Operations (ADR-0049): supervisors hold every service key (they assign work and may ask the ERP for a service order).
		"service.assign", "service.close", "service.create", "service.link_external", "service.read", "service.request_external", "service.update",
	},
	// PRODUCT.6-F: ticket.create does NOT imply ticket.read — an agent may
	// create a ticket from a conversation they are already authorized to
	// operate, but tenant-wide ticket visibility remains a separate grant
	// (see migration 000043's own rationale, unchanged by this one).
	// PRODUCT.6-O2B1: ticket.update follows the exact same rationale as
	// ticket.create (migration 000049) — mutate the lifecycle of an
	// already-linked ticket from a conversation the actor is authorized to
	// operate, still never implying tenant-wide ticket.read.
	// PRODUCT.7A1: ticket.reconcile (migration 000051) is never granted to
	// tenant_agent — it is a support/admin operational-visibility
	// capability, not an operating-agent one.
	// ADR-0049: an attendant reads, opens, classifies, closes and links ERP records, but does not assign work to others nor ask the ERP to create anything.
	// ADR-0061 (Comunidades): community.read; ADR-0062 (migration 000214, grupos no núcleo): group.read — never group.manage. Copilot (migration 000238): copilot.use, as every role that attends.
	"tenant_agent": {"account.read", "community.read", "contact.classify", "conversation.claim", "copilot.use", "group.read", "service.close", "service.create", "service.link_external", "service.read", "service.update", "tenant.read", "ticket.create", "ticket.update", "topic.manage", "topic.read"},
	"hub_admin":    {"hub.manage", "hub.read"},
}

func seedPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url, _ := testhelpers.RequireIntegrationDatabase(t)
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestSystemRolePermissionMatrix(t *testing.T) {
	pool := seedPool(t)
	ctx := context.Background()

	for role, want := range systemRolePermissions {
		rows, err := pool.Query(ctx, `
			SELECT rp.permission_key
			FROM roles r JOIN role_permissions rp ON rp.role_id = r.id
			WHERE r.tenant_id IS NULL AND r.key = $1`, role)
		if err != nil {
			t.Fatalf("%s: query: %v", role, err)
		}
		var got []string
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				t.Fatalf("%s: scan: %v", role, err)
			}
			got = append(got, k)
		}
		rows.Close()
		sort.Strings(got)
		wantSorted := append([]string(nil), want...)
		sort.Strings(wantSorted)
		if !reflect.DeepEqual(got, wantSorted) {
			t.Errorf("%s permissions = %v, want %v", role, got, wantSorted)
		}
	}
}

func TestManageDoesNotImplyOtherManage(t *testing.T) {
	// A role holding membership.manage must not gain channel.manage unless granted explicitly:
	// supervisor has neither *.manage on membership/channel/tenant; agent has none.
	for _, role := range []string{"tenant_supervisor", "tenant_agent"} {
		for _, p := range systemRolePermissions[role] {
			switch p {
			case "membership.manage", "channel.manage", "tenant.manage":
				t.Errorf("%s must not hold %s", role, p)
			}
		}
	}
}
