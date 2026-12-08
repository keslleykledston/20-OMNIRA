package adapters_test

// Migration 000221 on a real PostgreSQL, application role: the group guards test membership in a set computed once per statement
// (group_readable_tenants) instead of calling group_conversation_readable / group_conversation_access per row. The set must answer EXACTLY what the
// per-row predicate answers, for every kind of person and context, in every company, before and after each change of the chain (revoked grant,
// key removed from the grant or from the ceiling, queue outside the contract, membership inactive). And the guards still decide reads and writes.

import (
	"context"
	"testing"

	"github.com/google/uuid"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

func TestGroupReadableSetAnswersLikeThePerRowPredicate(t *testing.T) {
	g := newGroupConvWorld(t)
	g.queueScope("A", g.queue1["A"])
	g.ceiling("A", groupKeys...)
	g.ceiling("B", groupKeys...)
	delegate := g.hubAgent("set-delegate")
	grantA := g.grant(delegate, "A")
	g.grantKeys(grantA, groupKeys...)
	g.grantKeys(g.grant(delegate, "B"), "conversation.read")
	noKey := g.hubAgent("set-delegate-no-group")
	g.grantKeys(g.grant(noKey, "A"), "conversation.read", "service.read")
	agentA := g.tenantMember("A", "tenant_agent", "active")
	suspended := g.tenantMember("A", "tenant_agent", "inactive")
	noGroups := g.memberWithoutGroups("A")
	memberAndDelegate := g.hubAgent("set-member-and-delegate")
	g.directMember(memberAndDelegate, "B")
	g.grantKeys(g.grant(memberAndDelegate, "A"), groupKeys...)
	stranger := g.user("set-stranger")

	type subject struct {
		name   string
		user   uuid.UUID
		acting bool
	}
	subjects := []subject{
		{"delegate acting (group.read in scope)", delegate, true},
		{"delegate on the Hub tab", delegate, false},
		{"delegate without group.read acting", noKey, true},
		{"delegate without group.read on the Hub tab", noKey, false},
		{"tenant_agent member", agentA, false},
		{"inactive member", suspended, false},
		{"member without group.read", noGroups, false},
		{"member of B, delegate of A, as themself", memberAndDelegate, false},
		{"member of B, delegate of A, acting for A", memberAndDelegate, true},
		{"stranger", stranger, false},
	}
	queues := []struct {
		name string
		id   *uuid.UUID
	}{{"queue1", &[]uuid.UUID{g.queue1["A"]}[0]}, {"queue2", &[]uuid.UUID{g.queue2["A"]}[0]}, {"no queue", nil}}

	compare := func(stage string) {
		t.Helper()
		for _, s := range subjects {
			g.inSession(s.user, func(ctx context.Context, q platformdb.Querier) {
				if s.acting && !g.enter(ctx, q, s.user, "A") {
					return // no delegated context at this stage (revoked, no key): nothing to compare in it
				}
				for _, tk := range []string{"A", "B", "C"} {
					var oldR, newR bool
					g.must(q.QueryRow(ctx, `SELECT COALESCE(group_conversation_readable($1), false),
						COALESCE(is_system_admin() OR $1 = ANY (group_readable_tenants(true)), false)`, g.tenant[tk]).Scan(&oldR, &newR))
					if oldR != newR {
						t.Errorf("%s / %s / tenant %s: readable per row %v, set %v", stage, s.name, tk, oldR, newR)
					}
					for _, qu := range queues {
						var oldA, newA bool
						g.must(q.QueryRow(ctx, `SELECT COALESCE(group_conversation_access($1, $2, true), false),
							COALESCE(is_system_admin() OR $1 = ANY (group_readable_tenants(false)) OR group_conversation_hub_reach($1, $2, true), false)`,
							g.tenant[tk], qu.id).Scan(&oldA, &newA))
						if oldA != newA {
							t.Errorf("%s / %s / tenant %s / %s: access per row %v, split %v", stage, s.name, tk, qu.name, oldA, newA)
						}
					}
				}
			})
		}
	}
	reset := func() {
		g.queueScope("A", g.queue1["A"])
		g.ceiling("A", groupKeys...)
		g.grantKeys(grantA, groupKeys...)
		g.exec(`UPDATE effective_access_grants SET status = 'active' WHERE id = $1`, grantA)
		g.exec(`UPDATE memberships SET status = 'active' WHERE user_id = $1`, agentA)
	}
	for _, st := range []struct {
		name   string
		change func()
	}{
		{"live chain", func() {}},
		{"grant revoked", func() { g.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, grantA) }},
		{"group.read removed from the grant", func() { g.grantKeys(grantA, "conversation.read", "service.read") }},
		{"group.read removed from the ceiling", func() { g.ceiling("A", "conversation.read", "service.read") }},
		{"queue outside the contract", func() { g.queueScope("A", g.queue2["A"]) }},
		{"membership inactive", func() { g.exec(`UPDATE memberships SET status = 'inactive' WHERE user_id = $1`, agentA) }},
	} {
		reset()
		st.change()
		compare(st.name)
	}
	reset()

	// a system session: the set is not consulted, the guard's first term answers
	g.sys(func(ctx context.Context, q platformdb.Querier) {
		var n int
		g.must(q.QueryRow(ctx, `SELECT count(*) FROM conversations WHERE id = $1`, g.conv).Scan(&n))
		if n != 1 {
			t.Error("a system session lost the group conversation")
		}
	})

	// the guards still decide: the in-scope delegate reads the group world; the one without the key, revoked, or tenant B read nothing
	if s := g.seen(delegate, true); s != (groupSeen{1, 1, 1, 1, 1, 1, 1, 1}) {
		t.Fatalf("in scope: %+v", s)
	}
	g.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, grantA)
	if conv, wg := g.groupConvVisible(delegate, false); conv || wg {
		t.Errorf("revoked, Hub tab: conversation %v, wa_groups %v", conv, wg)
	}
	reset()
	if s := g.seen(noKey, true); s.conv != 0 || s.sessions != 0 || s.cases != 0 || s.caseLinks != 0 || s.tasks != 0 || s.events != 0 || s.plainConv != 1 || s.plainSessions != 1 {
		t.Errorf("without group.read: %+v", s)
	}
	if s := g.seen(noGroups, false); s.conv != 0 || s.sessions != 0 || s.tasks != 0 || s.events != 0 || s.plainConv != 1 {
		t.Errorf("member without group.read: %+v", s)
	}
	// writes: the delegate without the key cannot write a message into the group conversation (the guard is the WITH CHECK too)
	g.inSession(noKey, func(ctx context.Context, q platformdb.Querier) {
		if !g.enter(ctx, q, noKey, "A") {
			t.Fatal("could not enter")
		}
		if err := g.try(ctx, q, `INSERT INTO messages (tenant_id, conversation_id, direction, body) VALUES ($1,$2,'outbound','x')`, g.tenant["A"], g.conv); err == nil {
			t.Error("a delegate without group.read wrote into the group conversation")
		}
	})
	// tenant B's group conversation: nobody of A's world sees it
	convB := uuid.New()
	g.sys(func(ctx context.Context, q platformdb.Querier) {
		_, err := q.Exec(ctx, `INSERT INTO conversations (id, tenant_id, wa_group_id, conversation_kind, title, queue_id) VALUES ($1,$2,$3,'group','B',$4)`,
			convB, g.tenant["B"], g.groupB, g.queue1["B"])
		g.must(err)
	})
	for _, s := range []subject{{"delegate acting for A", delegate, true}, {"delegate (B grant without group.read)", delegate, false}, {"tenant_agent of A", agentA, false}} {
		var n int
		g.inSession(s.user, func(ctx context.Context, q platformdb.Querier) {
			if s.acting && !g.enter(ctx, q, s.user, "A") {
				t.Fatal("could not enter")
			}
			g.must(q.QueryRow(ctx, `SELECT count(*) FROM conversations WHERE id = $1`, convB).Scan(&n))
		})
		if n != 0 {
			t.Errorf("%s sees tenant B's group conversation", s.name)
		}
	}
	// the member of B (tenant_agent, group.read on the membership) does see it, as themself, and not while acting for A
	for _, acting := range []bool{false, true} {
		var n int
		g.inSession(memberAndDelegate, func(ctx context.Context, q platformdb.Querier) {
			if acting && !g.enter(ctx, q, memberAndDelegate, "A") {
				t.Fatal("could not enter")
			}
			g.must(q.QueryRow(ctx, `SELECT count(*) FROM conversations WHERE id = $1`, convB).Scan(&n))
		})
		if want := map[bool]int{false: 1, true: 0}[acting]; n != want {
			t.Errorf("member of B, acting=%v: %d, want %d", acting, n, want)
		}
	}
}
