package adapters_test

// GROUPCONV.2b (migration 000212) on a real PostgreSQL, runtime role under RLS: an outbound row in a group conversation is written only by a
// person of the tenant who may read groups, or as the copy of a message typed on the phone (no person, no key, never queued). The bot and
// notices (a key, no person), an external application, a queued row without a person, an agent without group.read, tenant B and a Hub
// delegate whose contract covers the queue (group.read delegated) are all refused.

import (
	"context"
	"testing"

	"github.com/google/uuid"

	platformdb "github.com/omnira/omnira/internal/platform/db"
)

func TestOnlyAPersonOrThePhoneWritesOutboundIntoAGroupConversation(t *testing.T) {
	g := newGroupConvWorld(t)
	a := g.tenant["A"]
	supervisor := g.tenantMember("A", "tenant_supervisor", "active")
	agent := g.memberWithoutGroups("A") // custom role without group.read (tenant_agent holds it since 000211)
	plainAgent := g.tenantMember("A", "tenant_agent", "active")
	outsider := g.tenantMember("B", "tenant_admin", "active")

	asUser := func(user uuid.UUID, acting bool, sql string, args ...any) error {
		t.Helper()
		var out error
		g.inSession(user, func(ctx context.Context, q platformdb.Querier) {
			if acting && !g.enter(ctx, q, user, "A") {
				t.Fatal("could not enter the delegated context")
			}
			out = g.try(ctx, q, sql, args...)
		})
		return out
	}
	asSystem := func(sql string, args ...any) error {
		t.Helper()
		var out error
		g.sys(func(ctx context.Context, q platformdb.Querier) { out = g.try(ctx, q, sql, args...) })
		return out
	}
	person := `INSERT INTO messages (tenant_id, conversation_id, channel_connection_id, direction, body, status, sent_by_user_id, idempotency_key)
	           VALUES ($1,$2,$3,'outbound','bom dia, grupo','queued',$4,$5)`

	if err := asUser(supervisor, false, person, a, g.conv, g.conn, supervisor, "g2b-person-1"); err != nil {
		t.Fatalf("a person who may read groups: %v", err)
	}
	if err := asUser(agent, false, person, a, g.conv, g.conn, agent, "g2b-person-2"); err == nil {
		t.Fatal("an agent without group.read wrote into a group conversation")
	}
	if err := asUser(plainAgent, false, person, a, g.conv, g.conn, plainAgent, "g2b-person-4"); err != nil {
		t.Fatalf("a tenant_agent (group.read since 000211) answers the group: %v", err)
	}
	if err := asUser(outsider, false, person, a, g.conv, g.conn, outsider, "g2b-person-3"); err == nil {
		t.Fatal("tenant B's admin wrote into tenant A's group conversation")
	}

	// the phone of the tenant's own number (copied from the provider's echo by the system intake)
	if err := asSystem(`INSERT INTO messages (tenant_id, conversation_id, channel_connection_id, direction, body, status, provider_message_id)
		VALUES ($1,$2,$3,'outbound','digitado no celular','sent','true_120363000000000099@g.us_DEV1')`, a, g.conv, g.conn); err != nil {
		t.Fatalf("a device copy: %v", err)
	}
	for name, st := range map[string]struct {
		sql  string
		args []any
	}{
		"bot/notice (a key, no person)": {`INSERT INTO messages (tenant_id, conversation_id, direction, body, status, idempotency_key) VALUES ($1,$2,'outbound','aviso','queued','routing-opened:x')`, []any{a, g.conv}},
		"external application":          {`INSERT INTO messages (tenant_id, conversation_id, direction, body, status, sent_by_installation_id) VALUES ($1,$2,'outbound','crm','queued',$3)`, []any{a, g.conv, uuid.New()}},
		"queued without a person":       {`INSERT INTO messages (tenant_id, conversation_id, direction, body, status, provider_message_id) VALUES ($1,$2,'outbound','x','queued','true_x@g.us_Q1')`, []any{a, g.conv}},
		"device without provider id":    {`INSERT INTO messages (tenant_id, conversation_id, direction, body, status) VALUES ($1,$2,'outbound','x','sent')`, []any{a, g.conv}},
	} {
		if err := asSystem(st.sql, st.args...); pgErrCode(err) != "42501" {
			t.Errorf("%s: want 42501, got %v", name, err)
		}
	}

	// a Hub delegate whose contract covers the group's queue, with group.read delegated, acting or not
	g.queueScope("A", g.queue1["A"])
	keys := []string{"conversation.read", "service.read", "group.read", "group.manage"}
	g.ceiling("A", keys...)
	delegate := g.hubAgent("group-send-delegate")
	g.grantKeys(g.grant(delegate, "A"), keys...)
	for _, acting := range []bool{true, false} {
		if err := asUser(delegate, acting, person, a, g.conv, g.conn, delegate, "g2b-hub"); err == nil {
			t.Fatalf("a Hub delegate (acting=%v) wrote into a group conversation", acting)
		}
	}

	var n int
	g.must(g.owner.QueryRow(g.ctx, `SELECT count(*) FROM messages WHERE tenant_id=$1 AND conversation_id=$2 AND direction='outbound'`, a, g.conv).Scan(&n))
	if n != 3 {
		t.Fatalf("outbound rows in the group conversation: %d, want 3 (the supervisor's, the tenant_agent's and the device copy)", n)
	}
}
