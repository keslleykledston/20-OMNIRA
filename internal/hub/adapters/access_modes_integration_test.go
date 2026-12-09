package adapters_test

// The Access panel's two modes as KEYS (W5/W6 passo 2, decisão do dono 2026-12-08), on a real PostgreSQL through the real handler: "ler" writes
// preset leitura and "responder" preset atendimento, always inside the contract's ceiling; keys chosen before by hubctl are never narrowed by
// "responder" and are cut to their reading part by "ler"; a grant coming back from revocation starts from the preset; the review left by
// migration 000229 is answered by choosing a mode or by "keep as it is" (audited); the overview says what each instance's contract covers.

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/hub/access"
	"github.com/omnira/omnira/internal/hub/provisioning"
)

func (a *accessAPI) keep(user, agent uuid.UUID, tenantKey string) int {
	code, _ := a.call("POST", a.base()+"/agents/"+agent.String()+"/instances/"+a.w.tenant[tenantKey].String()+"/review/keep", user, nil)
	return code
}

func (w *world) grantOf(user uuid.UUID, tenantKey string) uuid.UUID {
	var id uuid.UUID
	w.must(w.owner.QueryRow(w.ctx, `SELECT id FROM effective_access_grants WHERE hub_id = $1 AND user_id = $2 AND tenant_id = $3`, w.hub, user, w.tenant[tenantKey]).Scan(&id))
	return id
}

func grantIn(ov access.Overview, user uuid.UUID, tenant uuid.UUID) *access.Grant {
	for _, a := range ov.Agents {
		if a.UserID != user {
			continue
		}
		for i := range a.Grants {
			if a.Grants[i].TenantID == tenant {
				return &a.Grants[i]
			}
		}
	}
	return nil
}

func TestAccessPanelModesWriteThePresetsInsideTheCeiling(t *testing.T) {
	w := newWorld(t)
	api := newAccessAPI(t, w)
	admin := w.hubAdmin("admin")
	agent := w.hubAgent("agent")
	full := provisioning.ServingPresets["completo_fin"]
	w.ceiling("A", append(append([]string{}, full...), "group.read")...)
	w.ceiling("B", "conversation.read")
	// "responder" = atendimento + conversation.transfer (the legacy inbox let a replier hand over; decisão do orquestrador 2026-12-08)
	replyKeys := append(slices.Clone(provisioning.ServingPresets["atendimento"]), "conversation.transfer")

	t.Run("ler = leitura, responder = atendimento + transfer; can_reply follows the mode", func(t *testing.T) {
		if code := api.set(admin, agent, "A", "read", nil); code != 204 {
			t.Fatalf("read: %d", code)
		}
		k, _, _, _ := w.keysOf(w.grantOf(agent, "A"))
		if !eq(k, provisioning.ServingPresets["leitura"]...) {
			t.Errorf("read keys = %v", k)
		}
		if code := api.set(admin, agent, "A", "reply", nil); code != 204 {
			t.Fatalf("reply: %d", code)
		}
		k, _, _, _ = w.keysOf(w.grantOf(agent, "A"))
		if !eq(k, replyKeys...) {
			t.Errorf("reply keys = %v", k)
		}
		if w.count(`SELECT count(*) FROM effective_access_grants WHERE id = $1 AND can_reply`, w.grantOf(agent, "A")) != 1 {
			t.Error("reply must keep can_reply (the Hub inbox still reads it)")
		}
		for _, key := range []string{"group.read", "conversation.finalize", "ticket.create"} {
			if slices.Contains(k, key) {
				t.Errorf("the panel's reply mode granted %s, which no mode means", key)
			}
		}
		if w.count(`SELECT count(*) FROM audit_events WHERE action = 'hub.grant.granted' AND actor_id = $1 AND metadata ? 'permissions'`, admin) < 2 {
			t.Error("the keys written by the panel are not on the audit trail")
		}
	})

	t.Run("hubctl keys: responder never narrows them, ler keeps only their reading part", func(t *testing.T) {
		g := w.grantOf(agent, "A")
		w.grantKeys(g, full...)
		if code := api.set(admin, agent, "A", "reply", nil); code != 204 {
			t.Fatalf("reply: %d", code)
		}
		k, _, _, _ := w.keysOf(g)
		if !eq(k, full...) {
			t.Errorf("reply over completo_fin = %v (must keep every key)", k)
		}
		if code := api.set(admin, agent, "A", "read", nil); code != 204 {
			t.Fatalf("read: %d", code)
		}
		k, _, _, _ = w.keysOf(g)
		if !eq(k, "account.read", "contact.read", "conversation.read", "media.read", "ticket.read") {
			t.Errorf("read over completo_fin = %v (reading part + leitura)", k)
		}
	})

	t.Run("a grant coming back from revocation starts from the preset, never from its old keys", func(t *testing.T) {
		g := w.grantOf(agent, "A")
		w.grantKeys(g, full...)
		if code := api.set(admin, agent, "A", "none", nil); code != 204 {
			t.Fatalf("none: %d", code)
		}
		if code := api.set(admin, agent, "A", "reply", nil); code != 204 {
			t.Fatalf("reply: %d", code)
		}
		if k, _, _, _ := w.keysOf(g); !eq(k, replyKeys...) {
			t.Errorf("renewed keys = %v (old finalize must not come back)", k)
		}
	})

	t.Run("the ceiling cuts the mode, and the overview says what is missing", func(t *testing.T) {
		if code := api.set(admin, agent, "B", "reply", nil); code != 204 {
			t.Fatalf("reply on B: %d", code)
		}
		if k, _, _, _ := w.keysOf(w.grantOf(agent, "B")); !eq(k, "conversation.read") {
			t.Errorf("keys on B = %v (only what the ceiling holds)", k)
		}
		code, ov := api.overview(admin)
		if code != 200 {
			t.Fatalf("overview: %d", code)
		}
		for _, in := range ov.Instances {
			switch in.TenantID {
			case w.tenant["B"]:
				if !eq(in.CeilingMissing, "contact.read", "conversation.claim", "conversation.reply", "conversation.transfer", "media.read") {
					t.Errorf("B ceiling_missing = %v", in.CeilingMissing)
				}
			case w.tenant["A"]:
				if len(in.CeilingMissing) != 0 || in.QueueScope.Mode != "all" {
					t.Errorf("A ceiling_missing = %v, scope %+v", in.CeilingMissing, in.QueueScope)
				}
			}
		}
	})

	t.Run("the overview names the queues of a listed contract", func(t *testing.T) {
		raw, _ := json.Marshal(map[string]any{"queues": "listed", "queue_ids": []string{w.queue2["A"].String()}})
		w.exec(`UPDATE hub_tenant_service_contracts SET service_scope = $2::jsonb WHERE id = $1`, w.contract["A"], string(raw))
		_, ov := api.overview(admin)
		for _, in := range ov.Instances {
			if in.TenantID == w.tenant["A"] && (in.QueueScope.Mode != "listed" || len(in.Queues) != 1 || in.Queues[0].ID != w.queue2["A"] || in.Queues[0].Name != "q2") {
				t.Errorf("A queues = %+v scope %+v", in.Queues, in.QueueScope)
			}
		}
		w.exec(`UPDATE hub_tenant_service_contracts SET service_scope = '{"queues":"all"}' WHERE id = $1`, w.contract["A"])
	})

	t.Run("review of migration 000229: shown, kept as it is (audited) or answered by a mode", func(t *testing.T) {
		kept := w.hubAgent("kept")
		gk := w.grant(kept, "A")
		answered := w.hubAgent("answered")
		ga := w.grantReply(answered, "A")
		w.exec(`UPDATE effective_access_grants SET can_reply = false WHERE id = $1`, gk)
		var back, marked int
		w.must(w.owner.QueryRow(w.ctx, `SELECT backfilled, marked FROM hub_backfill_legacy_serving()`).Scan(&back, &marked))
		_, ov := api.overview(admin)
		g := grantIn(ov, kept, w.tenant["A"])
		if g == nil || !g.ReviewPending || !eq(g.Keys, "conversation.read") || !eq(g.ReviewWithheld, "contact.read", "media.read") || g.Mode != "read" {
			t.Fatalf("overview of a marked grant: %+v", g)
		}
		if code := api.keep(agent, kept, "A"); code != 404 {
			t.Errorf("an agent answering a review: %d, want 404", code)
		}
		if code := api.keep(admin, kept, "A"); code != 204 {
			t.Fatalf("keep: %d", code)
		}
		k, wh, _, p := w.keysOf(gk)
		if p || len(wh) != 0 || !eq(k, "conversation.read") {
			t.Errorf("after keep: keys=%v withheld=%v pending=%v", k, wh, p)
		}
		if w.count(`SELECT count(*) FROM audit_events WHERE action = 'hub.grant.review_kept' AND actor_id = $1 AND resource_id = $2`, admin, gk.String()) != 1 {
			t.Error("keeping a review is not audited")
		}
		if code := api.keep(admin, kept, "A"); code != 204 {
			t.Errorf("keep again (idempotent): %d", code)
		}
		if code := api.set(admin, answered, "A", "reply", nil); code != 204 {
			t.Fatalf("reply: %d", code)
		}
		if k, wh, _, p := w.keysOf(ga); p || len(wh) != 0 || !eq(k, replyKeys...) {
			t.Errorf("a mode answers the review: keys=%v withheld=%v pending=%v", k, wh, p)
		}
	})

	// Codex MEDIUM: the down of 000229 gives '{}' back to a grant whose keys are still the backfill's; a person's later choice that lands on the
	// very same keys is a decision and must survive the rollback. Every write by the panel/hubctl/review clears the backfill's mark.
	t.Run("an explicit choice equal to the backfilled keys survives the 000229 down; an untouched backfilled grant goes back to no keys", func(t *testing.T) {
		chosen := w.hubAgent("chosen")
		gc := w.grant(chosen, "B") // B's ceiling holds only conversation.read: backfill "ler" and panel "ler" both give {conversation.read}
		keptB := w.hubAgent("keptB")
		gkB := w.grant(keptB, "B")
		untouched := w.hubAgent("untouched")
		gu := w.grant(untouched, "B")
		var back, marked int
		w.must(w.owner.QueryRow(w.ctx, `SELECT backfilled, marked FROM hub_backfill_legacy_serving()`).Scan(&back, &marked))
		for _, g := range []uuid.UUID{gc, gkB, gu} {
			if k, _, bf, _ := w.keysOf(g); !eq(k, "conversation.read") || !eq(bf, "conversation.read") {
				t.Fatalf("backfill on B: keys=%v backfilled=%v", k, bf)
			}
		}
		if code := api.set(admin, chosen, "B", "read", nil); code != 204 {
			t.Fatalf("read: %d", code)
		}
		if code := api.keep(admin, keptB, "B"); code != 204 {
			t.Fatalf("keep: %d", code)
		}
		for name, g := range map[string]uuid.UUID{"panel mode": gc, "review keep": gkB} {
			if k, _, bf, _ := w.keysOf(g); !eq(k, "conversation.read") || bf != nil {
				t.Errorf("%s: keys=%v backfilled=%v (an explicit write must clear the backfill's mark)", name, k, bf)
			}
		}
		down, err := os.ReadFile("../../../migrations/000229_hub_grant_serving_backfill.down.sql")
		w.must(err)
		tx, err := w.owner.Begin(w.ctx)
		w.must(err)
		defer func() { _ = tx.Rollback(w.ctx) }()
		_, err = tx.Exec(w.ctx, string(down))
		w.must(err)
		after := map[uuid.UUID][]string{}
		for _, g := range []uuid.UUID{gc, gkB, gu} {
			var k []string
			w.must(tx.QueryRow(w.ctx, `SELECT permissions FROM effective_access_grants WHERE id = $1`, g).Scan(&k))
			after[g] = k
		}
		w.must(tx.Rollback(w.ctx))
		if !eq(after[gc], "conversation.read") || !eq(after[gkB], "conversation.read") {
			t.Errorf("the down erased explicit choices: panel mode=%v, review keep=%v", after[gc], after[gkB])
		}
		if len(after[gu]) != 0 {
			t.Errorf("the down must give an untouched backfilled grant its '{}' back: %v", after[gu])
		}
	})
}
