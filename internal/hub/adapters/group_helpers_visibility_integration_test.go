package adapters_test

// The boolean/timestamp/calendar helpers of group-operations answer only to who SEES the conversation (migration 000259), not to everybody of the company.

import (
	"context"
	"testing"

	"github.com/google/uuid"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

func TestGroupHelpersAnswerOnlyWhoSeesTheConversation(t *testing.T) {
	g := newGroupConvWorld(t)
	w := g.world
	a := w.tenant["A"]
	g.queueScope("A", w.queue1["A"])
	g.ceiling("A", groupKeys...)
	agent := g.hubAgent("helpers-agent")
	g.grantKeys(g.grant(agent, "A"), groupKeys...)
	member := w.tenantMember("A", "tenant_admin", "active")
	noGroups := w.memberWithoutGroups("A")
	outsider := w.tenantMember("B", "tenant_admin", "active")

	msg, topic := uuid.New(), uuid.New()
	g.exec(`INSERT INTO messages(id,tenant_id,conversation_id,direction,message_type,body,status,created_at) VALUES ($1,$2,$3,'inbound','text','x','received',now())`, msg, a, g.conv)
	g.exec(`INSERT INTO topic_threads(id,tenant_id,origin_conversation_id,title,source) VALUES($1,$2,$3,'t','manual')`, topic, a, g.conv)
	g.exec(`INSERT INTO tenant_entitlements(tenant_id, capability, enabled) VALUES ($1,'group_case_subjects',true) ON CONFLICT (tenant_id, capability) DO UPDATE SET enabled = true`, a)

	questions := map[string]struct {
		sql  string
		args []any
	}{
		"service_case_in_conversation":       {`SELECT service_case_in_conversation($1,$2,$3)`, []any{a, g.caseID, g.conv}},
		"service_case_message_in_scope":      {`SELECT service_case_message_in_scope($1,$2,$3)`, []any{a, g.caseID, msg}},
		"topic_in_conversation":              {`SELECT topic_in_conversation($1,$2,$3)`, []any{a, topic, g.conv}},
		"message_created_at_in_conversation": {`SELECT message_created_at_in_conversation($1,$2,$3) IS NOT NULL`, []any{a, g.conv, msg}},
		"group_open_subject_pending":         {`SELECT group_open_subject_pending($1,$2)`, []any{a, g.conv}},
		"group_calendar_spec":                {`SELECT group_calendar_spec($1,$2,$3) IS NOT NULL`, []any{a, g.conv, w.queue1["A"]}},
	}
	check := func(who string, user uuid.UUID, want bool) {
		t.Helper()
		g.inSession(user, func(ctx context.Context, q platformdb.Querier) {
			for name, c := range questions {
				var got *bool
				g.must(q.QueryRow(ctx, c.sql, c.args...).Scan(&got))
				if (got != nil && *got) != want {
					t.Errorf("%s as %s = %v, want %v", name, who, got != nil && *got, want)
				}
			}
		})
	}

	check("a member who reads groups", member, true)
	check("a member without group.read", noGroups, false)
	check("another company's admin", outsider, false)
	check("a Hub agent of this queue", agent, true)
	g.queueScope("A", uuid.New())
	check("a Hub agent restricted to another queue", agent, false)
}
