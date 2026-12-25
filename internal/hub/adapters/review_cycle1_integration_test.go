package adapters_test

// Group-operations, review cycle 1 (C4, C5) on a real PostgreSQL with the application's own role, the real handlers and the FIXTURE ERP / simulated model of the F6 / F7 tests.
// A pass here is a contract test against fixtures, never "integration validated".

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// C4: two previews of the SAME comment (two tokens, two keys, even two people) confirmed at the same time write ONCE; the other is refused with 409
// equivalent_write_in_progress; a definitive failure does not block a new attempt.
func TestReviewC4EquivalentConfirmationsWriteOnce(t *testing.T) {
	f := newF6(t, "")
	f.queueScope("A", f.queue1["A"])
	ana := f.tenantMember("A", "tenant_agent", "active")
	bruno := f.tenantMember("A", "tenant_agent", "active")
	f.erpTicket("50001", "co-1", 1)
	kase := f.demand("A", f.conv, "Assunto")
	f.flag(true)
	if code, _, b := f.call(ana, "POST", f.base+"/subjects/"+kase.String()+"/erp-ticket/link", `{"external_ticket_id":"50001"}`); code != 201 {
		t.Fatalf("link = %d %s", code, b)
	}
	payload := func(text string) string {
		b, _ := json.Marshal(map[string]any{"service_case_id": kase, "content": text, "private": true})
		return string(b)
	}
	withToken := func(p, token, key string) string {
		var m map[string]any
		_ = json.Unmarshal([]byte(p), &m)
		m["confirmation_token"], m["idempotency_key"] = token, key
		b, _ := json.Marshal(m)
		return string(b)
	}
	preview := func(user uuid.UUID, text string) string {
		t.Helper()
		code, m, b := f.call(user, "POST", f.base+"/erp/preview", payload(text))
		if code != 200 || jstr(m, "confirmation_token") == "" {
			t.Fatalf("preview = %d %s", code, b)
		}
		return jstr(m, "confirmation_token")
	}
	send := func(user uuid.UUID, text, token, key string) (int, string) {
		code, m, b := f.call(user, "POST", f.base+"/erp/followup", withToken(payload(text), token, key))
		return code, jstr(m, "code") + "|" + b
	}

	// ten rounds of two simultaneous confirmations of two equivalent previews (the same person, then two people): exactly one reaches the ERP each time
	for round, users := range [][2]uuid.UUID{{ana, ana}, {ana, bruno}, {bruno, ana}} {
		text := fmt.Sprintf("Cliente confirma queda, rodada %d", round)
		notes := f.fu.nTimeline()
		t1, t2 := preview(users[0], text), preview(users[1], text)
		var wg sync.WaitGroup
		codes, bodies := make([]int, 2), make([]string, 2)
		for i, tok := range []string{t1, t2} {
			wg.Add(1)
			go func(i int, tok string) {
				defer wg.Done()
				codes[i], bodies[i] = send(users[i], text, tok, fmt.Sprintf("c4-r%d-k%d-0001", round, i))
			}(i, tok)
		}
		wg.Wait()
		ok, refused := 0, 0
		for i := range codes {
			switch {
			case codes[i] == 200:
				ok++
			case codes[i] == 409 && strings.HasPrefix(bodies[i], "equivalent_write_in_progress|"):
				refused++
			default:
				t.Errorf("round %d: confirmation %d = %d %s", round, i, codes[i], bodies[i])
			}
		}
		if ok != 1 || refused != 1 || f.fu.nTimeline() != notes+1 {
			t.Fatalf("round %d: %d sent, %d refused, ERP comments %d, want 1, 1 and exactly 1", round, ok, refused, f.fu.nTimeline()-notes)
		}
		// right after the success the same comment is still blocked (10 minutes), with a NEW preview, token and key
		tok := preview(ana, text)
		if code, b := send(ana, text, tok, fmt.Sprintf("c4-r%d-k9-0001", round)); code != 409 || !strings.HasPrefix(b, "equivalent_write_in_progress|") || f.fu.nTimeline() != notes+1 {
			t.Fatalf("round %d: a repeat right after the success = %d %s (ERP comments %d)", round, code, b, f.fu.nTimeline()-notes)
		}
	}

	// a definitive failure of the ERP (401: nothing was written) never blocks the next attempt of the same comment
	text := "Texto que o ERP recusa uma vez"
	notes := f.fu.nTimeline()
	f.fu.set("401", "ok")
	tok := preview(ana, text)
	code, b := send(ana, text, tok, "c4-fail-0001-aa")
	if code == 200 || strings.HasPrefix(b, "equivalent_write_in_progress|") {
		t.Fatalf("the failing send = %d %s", code, b)
	}
	f.fu.set("ok", "ok")
	tok = preview(bruno, text)
	if code, b := send(bruno, text, tok, "c4-fail-0002-bb"); code != 200 || f.fu.nTimeline() != notes+2 { // one refused call reached the fixture, one accepted
		t.Fatalf("after a definitive failure the new attempt = %d %s (fixture calls %d)", code, b, f.fu.nTimeline()-notes)
	}

	// an uncertain outcome of an equivalent send blocks with write_outcome_uncertain (the existing code and attempt id)
	text = "Texto cuja resposta se perde"
	f.fu.set("lost", "ok")
	tok = preview(ana, text)
	if code, b := send(ana, text, tok, "c4-lost-0001-aa"); code == 200 {
		t.Fatalf("the lost answer was reported as sent: %s", b)
	}
	f.fu.set("ok", "ok")
	tok = preview(bruno, text)
	if code, b := send(bruno, text, tok, "c4-lost-0002-bb"); code != 409 || !strings.HasPrefix(b, "write_outcome_uncertain|") {
		t.Fatalf("an equivalent send after an uncertain one = %d %s", code, b)
	}
}

// C5: a message committed LATE (created_at behind the watermark, inside the overlap window) is analyzed exactly once; what was analyzed never comes back as new.
func TestReviewC5LateCommittedMessageIsNotSkipped(t *testing.T) {
	f := newF7(t)
	base := time.Now()
	f.msg("inbound", "primeira mensagem do grupo", base.Add(-40*time.Second))
	f.msg("inbound", "segunda mensagem do grupo", base.Add(-30*time.Second))
	f.clock(base.Add(60 * time.Second))
	if n := f.tick(); n != 1 || f.model.calls.Load() != 1 {
		t.Fatalf("first run: %d jobs, %d model calls", n, f.model.calls.Load())
	}
	if n := f.n(`SELECT jsonb_array_length(analyzed_ids) FROM group_copilot_watermarks WHERE tenant_id = $1`, f.a); n != 2 {
		t.Fatalf("the analyzed set holds %d ids, want the 2 messages of the run", n)
	}

	// a message of a transaction that committed late: created 35 s ago, i.e. BEHIND the watermark (30 s ago)
	f.msg("inbound", "mensagem que chegou atrasada", base.Add(-35*time.Second))
	f.clock(base.Add(150 * time.Second))
	if n := f.tick(); n != 1 || f.model.calls.Load() != 2 {
		t.Fatalf("the late message did not run: %d jobs, %d model calls", n, f.model.calls.Load())
	}
	in := f.model.lastInput()
	if !strings.Contains(in, "mensagem que chegou atrasada") || strings.Contains(in, "primeira mensagem do grupo") || strings.Contains(in, "segunda mensagem do grupo") {
		t.Fatalf("the second reading must carry ONLY the late message:\n%s", in)
	}
	var at time.Time
	f.must(f.owner.QueryRow(f.ctx, `SELECT last_message_at FROM group_copilot_watermarks WHERE tenant_id = $1`, f.a).Scan(&at))
	if !at.Equal(base.Add(-30*time.Second).Truncate(time.Microsecond)) && at.Before(base.Add(-31*time.Second)) {
		t.Fatalf("the watermark moved backwards: %v", at)
	}
	if n := f.n(`SELECT jsonb_array_length(analyzed_ids) FROM group_copilot_watermarks WHERE tenant_id = $1`, f.a); n != 3 {
		t.Fatalf("the analyzed set holds %d ids, want 3", n)
	}

	// nothing left: the next pass costs nothing and the late message is not read again
	f.clock(base.Add(400 * time.Second))
	if n := f.tick(); n != 0 || f.model.calls.Load() != 2 {
		t.Fatalf("a quiet group was read again: %d jobs, %d calls", n, f.model.calls.Load())
	}
	// a late message older than the overlap window is history (an import), never live work
	f.msg("inbound", "mensagem antiga demais", base.Add(-30*time.Minute))
	f.clock(base.Add(600 * time.Second))
	f.tick()
	if f.model.calls.Load() != 2 {
		t.Fatalf("a message older than the overlap window was analyzed: %d calls", f.model.calls.Load())
	}
}

// The Hub's Todos follows the same rules as the tenant inbox: C1 (the unread of a person without a cursor is pinned to the activation, not to the clock) and C3 (a subject
// waiting for the team keeps the group in Todos; waiting for the customer does not).
func TestReviewHubTodosPinsUnreadToTheActivationAndSeesPendingSubjects(t *testing.T) {
	g := newGroupConvWorld(t)
	w := g.world
	g.queueScope("A", g.queue1["A"])
	g.ceiling("A", groupKeys...)
	agent := g.hubAgent("review-agent")
	g.grantKeys(g.grant(agent, "A"), groupKeys...)
	g.exec(`INSERT INTO hub_inbox_items (hub_id, tenant_id, conversation_id, queue_id, last_activity_at) VALUES ($1,$2,$3,$4, now() - interval '30 hours')`, g.hub, w.tenant["A"], g.conv, w.queue1["A"])
	tenantA := w.tenant["A"]
	// the company turned the views ON 72 hours ago (the window is 24h): C1 pins the unread baseline there
	for _, k := range []string{"inbox_group_views", "group_reply_obligations", "group_case_subjects"} {
		g.exec(`INSERT INTO tenant_entitlements(tenant_id, capability, enabled, updated_at) VALUES ($1,$2,true, now() - interval '72 hours') ON CONFLICT (tenant_id, capability) DO UPDATE SET enabled = true, updated_at = EXCLUDED.updated_at`, tenantA, k)
	}
	msg := func(ago string) uuid.UUID {
		id := uuid.New()
		g.exec(`INSERT INTO messages(id,tenant_id,conversation_id,direction,message_type,body,status,created_at) VALUES ($1,$2,$3,'inbound','text','x','received', now() - $4::interval)`, id, tenantA, g.conv, ago)
		return id
	}
	api := newHubAPI(t, w)
	inTodos := func() bool {
		code, p := api.segment(agent, "?view=all")
		if code != 200 {
			t.Fatalf("hub list: %d", code)
		}
		for _, it := range p.Items {
			if it.ConversationID == g.conv {
				return true
			}
		}
		return false
	}

	// the world's fixture already holds subjects of this group: they wait for the customer (not the team's action) so that they are no reason
	g.sys(func(ctx context.Context, q platformdb.Querier) {
		if _, err := q.Exec(ctx, `UPDATE service_cases SET status = 'waiting' WHERE tenant_id = $1 AND status IN ('open', 'investigating')`, tenantA); err != nil {
			t.Fatal(err)
		}
	})
	msg("100 hours") // history from before the activation: never unread
	if inTodos() {
		t.Fatal("history from before the activation must not hold an old group in Todos")
	}
	msg("30 hours") // arrived after the activation, older than the window, never read by this agent
	if !inTodos() {
		t.Fatal("a message that arrived after the activation and was never read must keep the group in Todos after the window (C1)")
	}
	// the agent reads everything: the group leaves Todos again
	last := uuid.MustParse(g.ownerOne(`SELECT id FROM messages WHERE conversation_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1`, g.conv))
	g.exec(`INSERT INTO conversation_read_cursors(tenant_id, conversation_id, user_id, last_read_message_id, last_read_at) SELECT $1,$2,$3,id,created_at FROM messages WHERE id = $4`, tenantA, g.conv, agent, last)
	if inTodos() {
		t.Fatal("after reading, the old group leaves Todos")
	}

	// C3: a subject waiting for the team keeps it; waiting for the customer does not
	g.sys(func(ctx context.Context, q platformdb.Querier) {
		if _, err := q.Exec(ctx, `INSERT INTO service_cases (id, tenant_id, case_number, case_sequence, title, conversation_id, status) VALUES ($1,$2,'GR-777',777,'Link caiu',$3,'investigating')`, uuid.New(), tenantA, g.conv); err != nil {
			t.Fatal(err)
		}
	})
	if !inTodos() {
		t.Fatal("an investigating subject must keep the group in Todos (C3)")
	}
	g.sys(func(ctx context.Context, q platformdb.Querier) {
		if _, err := q.Exec(ctx, `UPDATE service_cases SET status = 'waiting' WHERE tenant_id = $1 AND conversation_id = $2`, tenantA, g.conv); err != nil {
			t.Fatal(err)
		}
	})
	if inTodos() {
		t.Fatal("a subject waiting for the customer must not keep the group in Todos")
	}

	// C2: a group an older version left `closed` stays in the open segment of the views when group_lifecycle_policy is ON too; with it OFF it is out as before
	g.exec(`UPDATE conversations SET status = 'closed' WHERE id = $1`, g.conv)
	listed := func(q string) bool {
		code, p := api.segment(agent, q)
		if code != 200 {
			t.Fatalf("hub list %s: %d", q, code)
		}
		for _, it := range p.Items {
			if it.ConversationID == g.conv {
				return true
			}
		}
		return false
	}
	if listed("?view=group&segment=open") {
		t.Fatal("without the lifecycle switch a closed group stays out of the open segment (as before)")
	}
	g.exec(`INSERT INTO tenant_entitlements(tenant_id, capability, enabled) VALUES ($1,'group_lifecycle_policy',true) ON CONFLICT (tenant_id, capability) DO UPDATE SET enabled = true`, tenantA)
	if !listed("?view=group&segment=open") {
		t.Fatal("with views and lifecycle ON a legacy closed group must stay in the open segment of Grupos (C2)")
	}
	if listed("?view=private&segment=open") {
		t.Fatal("the private view never lists a group")
	}
}
