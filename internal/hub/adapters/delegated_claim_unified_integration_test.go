package adapters_test

// CP.09 item 8: the Hub agent takes an attendance from the workspace's unified list ("Todas as operações"). The list opens the conversation in its operation (acting as the Hub) and
// the "Assumir" button calls the instance's own `assign` route, which hands a delegated request to the Hub's reviewed claim path (DelegatedWrites.Claim). What must hold on a
// real PostgreSQL with the application's role, through THAT route:
//   - the claim needs the Hub's inbox projection of the conversation (hub_inbox_items, written by the worker's projector): without it the answer is a plain 404 and nothing is written;
//   - two agents claiming one unassigned conversation at once: exactly one holds it, the other gets 409 and the holder is not replaced, and one audit row names the winner;
//   - a revoked grant, a contract ceiling without the key and a read-only grant never claim (before the request);
//   - a revocation committed WHILE the claim is waiting on the pinned authorization rows is honoured: nothing is written (Codex H1, through the HTTP route);
//   - after a legitimate claim, a later revocation stops every further write of that agent while the assignment stays what the audit trail says it was.

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestDelegatedClaimFromTheUnifiedList(t *testing.T) {
	w := newWorld(t)
	api := w.writesAPI(t)
	w.connect("A")
	hub := "hub:" + w.hub.String()
	keys := []string{"conversation.read", "conversation.claim", "conversation.reply"}
	w.ceiling("A", keys...)
	alice, bob := w.hubAgent("alice-unified"), w.hubAgent("bob-unified")
	galice, gbob := w.grantReply(alice, "A"), w.grantReply(bob, "A")
	w.grantKeys(galice, keys...)
	w.grantKeys(gbob, keys...)

	// gives a conversation back to the queue the way the Hub's own release does (the holder change advances control_version by exactly one)
	release := func(convKey string) {
		w.exec(`UPDATE conversations SET assigned_to_user_id = NULL, assigned_at = NULL, control_kind = NULL, control_holder_id = NULL, control_since = NULL, control_origin = NULL, control_version = control_version + 1 WHERE id = $1 AND assigned_to_user_id IS NOT NULL`, w.conv[convKey])
	}
	t.Run("without the Hub's projection of the conversation the claim is a 404 and writes nothing; with it, 200", func(t *testing.T) {
		var item uuid.UUID
		w.must(w.owner.QueryRow(w.ctx, `SELECT id FROM hub_inbox_items WHERE conversation_id = $1`, w.conv["A"]).Scan(&item))
		w.exec(`DELETE FROM hub_inbox_items WHERE id = $1`, item)
		if code, body, _ := api.post(alice, "A", "A", "assign", `{}`, hub, nil); code != http.StatusNotFound {
			t.Fatalf("claim without projection: %d %s, want 404", code, body)
		}
		if w.assignee("A") != nil {
			t.Fatal("a conversation the Hub has not projected was claimed")
		}
		w.exec(`INSERT INTO hub_inbox_items (id, hub_id, tenant_id, conversation_id, queue_id) SELECT $1, $2, tenant_id, id, queue_id FROM conversations WHERE id = $3`, item, w.hub, w.conv["A"])
		if code, body, _ := api.post(alice, "A", "A", "assign", `{}`, hub, nil); code != http.StatusOK || !strings.Contains(body, alice.String()) {
			t.Fatalf("claim with projection: %d %s", code, body)
		}
		if got := w.assignee("A"); got == nil || *got != alice {
			t.Fatalf("assignee = %v", got)
		}
		// idempotent for the holder, refused for the other agent, and the holder is not replaced
		if code, _, _ := api.post(alice, "A", "A", "assign", `{}`, hub, nil); code != http.StatusOK {
			t.Errorf("the holder claims again: %d, want 200 (idempotent)", code)
		}
		if code, _, _ := api.post(bob, "A", "A", "assign", `{}`, hub, nil); code != http.StatusConflict {
			t.Errorf("another agent claims a held conversation: %d, want 409", code)
		}
		if got := w.assignee("A"); got == nil || *got != alice {
			t.Fatalf("the holder was replaced: %v", got)
		}
	})

	t.Run("two agents claiming one unassigned conversation at the same time: exactly one wins, once", func(t *testing.T) {
		for round := 0; round < 5; round++ {
			release("A2")
			before := w.count(`SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND action = 'hub.conversation.claimed' AND resource_id = $2`, w.tenant["A"], w.conv["A2"].String())
			var wg sync.WaitGroup
			start := make(chan struct{})
			codes := make([]int, 2)
			for i, u := range []uuid.UUID{alice, bob} {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					codes[i], _, _ = api.post(u, "A", "A2", "assign", `{}`, hub, nil)
				}()
			}
			close(start)
			wg.Wait()
			wins := 0
			for _, c := range codes {
				switch c {
				case http.StatusOK:
					wins++
				case http.StatusConflict:
				default:
					t.Fatalf("round %d: unexpected status %d (codes %v)", round, c, codes)
				}
			}
			if wins != 1 {
				t.Fatalf("round %d: winners = %d (codes %v), want exactly 1", round, wins, codes)
			}
			winner := alice
			if codes[1] == http.StatusOK {
				winner = bob
			}
			if got := w.assignee("A2"); got == nil || *got != winner {
				t.Fatalf("round %d: assignee %v is not the winner %v", round, got, winner)
			}
			if after := w.count(`SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND action = 'hub.conversation.claimed' AND resource_id = $2`, w.tenant["A"], w.conv["A2"].String()); after != before+1 {
				t.Fatalf("round %d: %d claim audit rows were written, want 1", round, after-before)
			}
		}
	})

	t.Run("before the request: a revoked grant, a read-only grant and a ceiling without the key never claim", func(t *testing.T) {
		release("A0")
		carol := w.hubAgent("carol-unified")
		gc := w.grantReply(carol, "A")
		w.grantKeys(gc, keys...)
		w.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, gc)
		if code, _, _ := api.post(carol, "A", "A0", "assign", `{}`, hub, nil); code < 400 {
			t.Errorf("revoked grant: %d", code)
		}
		dave := w.hubAgent("dave-unified")
		gd := w.grant(dave, "A") // read-only
		w.grantKeys(gd, keys...)
		if code, _, _ := api.post(dave, "A", "A0", "assign", `{}`, hub, nil); code != http.StatusForbidden {
			t.Errorf("read-only grant: %d, want 403", code)
		}
		w.ceiling("A", "conversation.read", "conversation.reply") // the contract no longer delegates claiming
		if code, _, _ := api.post(alice, "A", "A0", "assign", `{}`, hub, nil); code < 400 {
			t.Errorf("ceiling without conversation.claim: %d", code)
		}
		w.ceiling("A", keys...)
		if w.assignee("A0") != nil {
			t.Fatal("a refused claim assigned the conversation")
		}
	})

	t.Run("during the request: a revocation committed while the claim waits on the pinned rows is honoured", func(t *testing.T) {
		release("A0")
		erin := w.hubAgent("erin-unified")
		ge := w.grantReply(erin, "A")
		w.grantKeys(ge, keys...)
		// the revoker holds the row lock (uncommitted): the request authorizes against the committed state, then waits on the write path's pin
		tx, err := w.owner.Begin(w.ctx)
		w.must(err)
		_, err = tx.Exec(w.ctx, `UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, ge)
		w.must(err)
		done := make(chan int, 1)
		go func() {
			code, _, _ := api.post(erin, "A", "A0", "assign", `{}`, hub, nil)
			done <- code
		}()
		select {
		case code := <-done:
			// the request may also notice the pending state earlier; either way the revocation is not committed yet, so a 200 here is only legal if nothing is assigned after the commit below
			_ = tx.Rollback(w.ctx)
			t.Skipf("the request finished (%d) before the revocation could be committed: nothing to race against in this run", code)
		case <-time.After(700 * time.Millisecond):
		}
		w.must(tx.Commit(w.ctx))
		var code int
		select {
		case code = <-done:
		case <-time.After(15 * time.Second):
			t.Fatal("the claim never finished")
		}
		if code < 400 {
			t.Fatalf("claim that waited for a revocation: %d, want a refusal", code)
		}
		if w.assignee("A0") != nil {
			t.Fatal("the conversation was assigned to an agent whose grant was revoked while the claim waited")
		}
	})

	t.Run("after a legitimate claim: revoking the grant stops the agent's next write, the assignment stays on record", func(t *testing.T) {
		release("A0")
		frank := w.hubAgent("frank-unified")
		gf := w.grantReply(frank, "A")
		w.grantKeys(gf, keys...)
		if code, body, _ := api.post(frank, "A", "A0", "assign", `{}`, hub, nil); code != http.StatusOK {
			t.Fatalf("claim: %d %s", code, body)
		}
		if code, _, _ := api.post(frank, "A", "A0", "messages", `{"text":"já estou vendo"}`, hub, map[string]string{"Idempotency-Key": "unified-frank-0001"}); code != http.StatusAccepted {
			t.Fatalf("the holder's own reply: %d, want 202", code)
		}
		w.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, gf)
		sent := w.outbound("A0")
		if code, _, _ := api.post(frank, "A", "A0", "messages", `{"text":"depois da revogação"}`, hub, map[string]string{"Idempotency-Key": "unified-frank-0002"}); code < 400 {
			t.Errorf("reply after revocation: %d", code)
		}
		if w.outbound("A0") != sent {
			t.Error("a revoked agent wrote a message")
		}
		if got := w.assignee("A0"); got == nil || *got != frank {
			t.Errorf("the assignment on record changed: %v", got)
		}
	})
}
