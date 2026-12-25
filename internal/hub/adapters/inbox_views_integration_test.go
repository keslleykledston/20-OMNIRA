package adapters_test

import (
	"testing"

	"github.com/google/uuid"
)

// group-operations F2 (P02/P03) on the Hub tab: `view` has the semantics of the tenant inbox, per company switch (inbox_group_views, read by
// inbox_group_views_enabled(), migration 000252), under the caller's own RLS. A group item is listed in Todos only with a recent last message or a known
// pendency (unread_count > 0); Grupos lists them all; Individuais none; a company whose switch is OFF is listed as before; one company's switch never reaches another's.
func TestHubInbox_ViewsFollowTheCompanysSwitch(t *testing.T) {
	g := newGroupConvWorld(t)
	api := newHubAPI(t, g.world)
	w := g.world
	g.queueScope("A", g.queue1["A"])
	g.ceiling("A", groupKeys...)
	agent := w.hubAgent("views-agent")
	grantA := w.grant(agent, "A")
	g.grantKeys(grantA, groupKeys...)
	w.grant(agent, "B")
	// the other company's agent-less view: only what the agent may read exists for the agent

	w.exec(`INSERT INTO hub_inbox_items (hub_id, tenant_id, conversation_id, queue_id) VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`, w.hub, w.tenant["A"], g.conv, w.queue1["A"])
	ordA, ordB := w.conv["A"], w.conv["B"]
	set := func(conv uuid.UUID, ago string, unread int) {
		w.exec(`UPDATE hub_inbox_items SET last_activity_at = now() - $2::interval, unread_count = $3 WHERE conversation_id = $1`, conv, ago, unread)
	}
	set(g.conv, "48 hours", 0)
	set(ordA, "72 hours", 0)
	set(ordB, "72 hours", 0)

	ids := func(q string) map[uuid.UUID]bool {
		t.Helper()
		code, p := api.segment(agent, q)
		if code != 200 {
			t.Fatalf("%s: %d", q, code)
		}
		out := map[uuid.UUID]bool{}
		for _, it := range p.Items {
			out[it.ConversationID] = true
		}
		return out
	}
	same := func(name string, got map[uuid.UUID]bool, want ...uuid.UUID) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: got %v, want %v", name, got, want)
		}
		for _, id := range want {
			if !got[id] {
				t.Fatalf("%s: missing %s in %v", name, id, got)
			}
		}
	}
	all := ids("")
	if !all[g.conv] || !all[ordA] || !all[ordB] {
		t.Fatalf("fixture: the agent must see the group item and both ordinary ones: %v", all)
	}

	// switch OFF everywhere: `view` is ignored
	for _, v := range []string{"all", "group", "private"} {
		same("off, view="+v, ids("?view="+v), keys(all)...)
	}

	// A turns it on: A's old group item leaves Todos and Individuais, stays in Grupos; B (OFF) is listed as before
	w.exec(`INSERT INTO tenant_entitlements (tenant_id, capability, enabled, updated_at) VALUES ($1, 'inbox_group_views', true, now() - interval '24 hours')`, w.tenant["A"])
	same("A on, Todos", ids("?view=all"), ordA, ordB)
	same("A on, Individuais", ids("?view=private"), ordA, ordB)
	same("A on, Grupos", ids("?view=group"), g.conv, ordB) // B keeps everything while its switch is off
	// no `view`: still the plain list
	same("A on, no view", ids(""), keys(all)...)

	// a known pendency keeps the old group in Todos; a recent message too
	set(g.conv, "48 hours", 2)
	same("pendency", ids("?view=all"), g.conv, ordA, ordB)
	set(g.conv, "2 hours", 0)
	same("recent", ids("?view=all"), g.conv, ordA, ordB)
	set(g.conv, "48 hours", 0)

	// the search and the company filter are the same in every view
	w.exec(`UPDATE hub_inbox_items SET customer_name = 'Grupo Antigo' WHERE conversation_id = $1`, g.conv)
	same("search in Grupos", ids("?view=group&q=antigo"), g.conv)
	same("search in Todos does not see the old group", ids("?view=all&q=antigo"))
	same("company B narrowed", ids("?view=group&companies="+w.tenant["B"].String()), ordB)

	// without the key the agent never sees the group item, whatever the view
	g.grantKeys(grantA, "conversation.read", "service.read")
	if ids("?view=group")[g.conv] {
		t.Fatal("the group item leaked to a grant without group.read")
	}
	g.grantKeys(grantA, groupKeys...)

	// a bad or repeated view is a 400, never "everything"
	for _, bad := range []string{"?view=nope", "?view=ALL", "?view=all&view=group"} {
		if code, _ := api.segment(agent, bad); code != 400 {
			t.Errorf("%s: %d, want 400", bad, code)
		}
	}
	// A's switch off again: back to the plain list
	w.exec(`UPDATE tenant_entitlements SET enabled = false WHERE tenant_id = $1 AND capability = 'inbox_group_views'`, w.tenant["A"])
	same("A off again", ids("?view=all"), keys(all)...)
}

func keys(m map[uuid.UUID]bool) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
