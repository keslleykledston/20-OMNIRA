package adapters_test

// Migration 000216 in the delegated context and on the Hub's own tab: the three explicit modes decide the same for private and group conversations
// and for what hangs from them (messages, service sessions). A conversation without a queue is seen only under "all". The grant never widens it.

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

func TestContractQueueModesDecideTheSameForPrivateAndGroup(t *testing.T) {
	g := newGroupConvWorld(t)
	keys := []string{"conversation.read", "group.read", "service.read"}
	g.ceiling("A", keys...)
	agent := g.hubAgent("modes-delegate")
	g.grantKeys(g.grant(agent, "A"), keys...)
	setScope := func(raw string) {
		g.exec(`UPDATE hub_tenant_service_contracts SET service_scope = $2::jsonb WHERE id = $1`, g.contract["A"], raw)
	}
	ids := map[string]uuid.UUID{"private q1": g.world.conv["A"], "private q2": g.world.conv["A2"], "private no queue": g.world.conv["A0"], "group q1": g.conv}

	visible := func(acting bool) map[string]bool {
		out := map[string]bool{}
		g.inSession(agent, func(ctx context.Context, q platformdb.Querier) {
			if acting && !g.enter(ctx, q, agent, "A") {
				return
			}
			for name, id := range ids {
				var conv, msgs int
				g.must(q.QueryRow(ctx, `SELECT count(*) FROM conversations WHERE id = $1`, id).Scan(&conv))
				g.must(q.QueryRow(ctx, `SELECT count(*) FROM messages WHERE conversation_id = $1`, id).Scan(&msgs))
				if conv > 0 {
					out[name] = true
				}
				if conv == 0 && msgs > 0 {
					t.Errorf("acting=%v: messages of %s visible without the conversation", acting, name)
				}
			}
			if acting {
				var s int
				g.must(q.QueryRow(ctx, `SELECT count(*) FROM service_sessions WHERE id = $1`, g.session).Scan(&s))
				if (s > 0) != out["group q1"] {
					t.Errorf("the group's service session (%d) does not follow its conversation (%v)", s, out["group q1"])
				}
			}
		})
		return out
	}
	for _, c := range []struct {
		name, scope string
		want        []string
	}{
		{"all", `{"queues":"all"}`, []string{"private q1", "private q2", "private no queue", "group q1"}},
		{"listed q1", fmt.Sprintf(`{"queues":"listed","queue_ids":["%s"]}`, g.queue1["A"]), []string{"private q1", "group q1"}},
		{"listed q2", fmt.Sprintf(`{"queues":"listed","queue_ids":["%s"]}`, g.queue2["A"]), []string{"private q2"}},
		{"none", `{"queues":"none"}`, nil},
		{"no marker (default)", `{}`, nil},
	} {
		setScope(c.scope)
		for _, acting := range []bool{true, false} {
			got := visible(acting)
			if !sameSet(got, setOf(c.want...)) {
				t.Errorf("%s (acting=%v): visible %v, want %v", c.name, acting, got, c.want)
			}
		}
	}
}
