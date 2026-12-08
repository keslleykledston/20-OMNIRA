package adapters_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
	hubadapters "github.com/omnira/omnira/internal/hub/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
)

// operationsOf calls GET /api/v1/me/operations as the user, in the same request transaction UserSessionMiddleware opens.
func (w *world) operationsOf(user uuid.UUID) []string {
	w.t.Helper()
	acting := w.operationActing(user)
	keys := make([]string, 0, len(acting))
	for k := range acting {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// operationActing: key -> the acting value GET /me/operations returns for it, after checking key, tenant and acting (hub included) describe
// the same operation (Codex LOW: a delegated operation naming the wrong Hub must fail here).
func (w *world) operationActing(user uuid.UUID) map[string]string {
	w.t.Helper()
	h := hubadapters.NewHTTPHandler(w.app)
	out := map[string]string{}
	w.inSession(user, func(ctx context.Context, _ platformdb.Querier) {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/me/operations", nil).
			WithContext(authn.WithPrincipal(ctx, &authn.Principal{UserID: user, Subject: "u"}))
		h.ListMyOperations(rec, r)
		if rec.Code != http.StatusOK {
			w.t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
		var ops []struct {
			Key, Acting string
			TenantID    uuid.UUID `json:"tenant_id"`
		}
		w.must(json.Unmarshal(rec.Body.Bytes(), &ops))
		for _, op := range ops {
			// the key and the acting value must describe the same operation
			if (op.Acting == "member") != strings.HasPrefix(op.Key, "m:") || !strings.HasSuffix(op.Key, op.TenantID.String()) {
				w.t.Fatalf("incoherent operation %+v", op)
			}
			if op.Acting != "member" {
				parts := strings.Split(op.Key, ":") // h:<hub>:<tenant>
				if len(parts) != 3 || op.Acting != "hub:"+parts[1] {
					w.t.Fatalf("delegated operation names another Hub: %+v", op)
				}
			}
			out[op.Key] = op.Acting
		}
	})
	return out
}

func TestMyOperationsListsOwnAndDelegatedSeparately(t *testing.T) {
	tenancyadapters.EnableDelegatedServing(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false) })
	w := newWorld(t)
	m := func(k string) string { return "m:" + w.tenant[k].String() }
	d := func(k string) string { return "h:" + w.hub.String() + ":" + w.tenant[k].String() }
	expect := func(user uuid.UUID, why string, want ...string) {
		t.Helper()
		sort.Strings(want)
		got := w.operationsOf(user)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s: got %v want %v", why, got, want)
		}
	}

	agent := w.hubAgent("ops-agent")
	w.directMember(agent, "A")
	gB := w.grant(agent, "B")
	w.grantKeys(gB, "conversation.read")
	w.ceiling("B", "conversation.read")
	// member of C AND serving C through the hub: two operations, never merged
	w.directMember(agent, "C")
	gC := w.grant(agent, "C")
	w.grantKeys(gC, "conversation.read")
	w.ceiling("C", "conversation.read")
	expect(agent, "own A, delegated B, own and delegated C", m("A"), d("B"), m("C"), d("C"))

	stranger := w.user("ops-stranger")
	expect(stranger, "no membership, no grant")

	// a grant without conversation.read is not a place to work in
	w.grantKeys(gC, "contact.read")
	expect(agent, "grant without conversation.read", m("A"), d("B"), m("C"))
	w.grantKeys(gC, "conversation.read")

	// the contract ceiling decides too
	w.ceiling("B")
	expect(agent, "contract delegates nothing", m("A"), m("C"), d("C"))
	w.ceiling("B", "conversation.read")

	w.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, gB)
	expect(agent, "grant revoked", m("A"), m("C"), d("C"))
	w.exec(`UPDATE effective_access_grants SET status = 'active' WHERE id = $1`, gB)

	w.exec(`UPDATE hub_tenant_service_contracts SET valid_until = now() - interval '1 minute' WHERE id = $1`, w.contract["B"])
	expect(agent, "contract expired", m("A"), m("C"), d("C"))
	w.exec(`UPDATE hub_tenant_service_contracts SET valid_until = NULL WHERE id = $1`, w.contract["B"])

	w.exec(`UPDATE memberships SET status = 'revoked' WHERE tenant_id = $1 AND user_id = $2`, w.tenant["A"], agent)
	expect(agent, "own membership revoked", d("B"), m("C"), d("C"))

	w.exec(`UPDATE tenants SET status = 'suspended' WHERE id = $1`, w.tenant["C"])
	expect(agent, "tenant suspended", d("B"))
	w.exec(`UPDATE tenants SET status = 'active' WHERE id = $1`, w.tenant["C"])

	tenancyadapters.EnableDelegatedServing(false)
	expect(agent, "delegated serving off: only own memberships", m("C"))
	tenancyadapters.EnableDelegatedServing(true)

	// leaving the hub deletes the person's grants (FK ON DELETE CASCADE): nothing delegated is left, ever, until granted again
	w.exec(`DELETE FROM hub_memberships WHERE hub_id = $1 AND user_id = $2`, w.hub, agent)
	expect(agent, "left the hub", m("C"))
}

type opView struct {
	Key     string  `json:"key"`
	Acting  string  `json:"acting"`
	Waiting *int    `json:"waiting"`
	Limited bool    `json:"limited"`
	HubName *string `json:"hub_name"`
}

// operationsWith calls GET /api/v1/me/operations?<query> as the user and returns the body by key (status asserted by the caller).
func (w *world) operationsWith(user uuid.UUID, query string) (int, map[string]opView) {
	w.t.Helper()
	h := hubadapters.NewHTTPHandler(w.app)
	out := map[string]opView{}
	code := 0
	w.inSession(user, func(ctx context.Context, _ platformdb.Querier) {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/me/operations"+query, nil).
			WithContext(authn.WithPrincipal(ctx, &authn.Principal{UserID: user, Subject: "u"}))
		h.ListMyOperations(rec, r)
		code = rec.Code
		if rec.Code != http.StatusOK {
			return
		}
		var ops []opView
		w.must(json.Unmarshal(rec.Body.Bytes(), &ops))
		for _, op := range ops {
			out[op.Key] = op
		}
	})
	return code, out
}

// W5/W6 step 1: what waits for an answer, per operation, counted by the server under the caller's own session. A delegated operation counts
// the Hub's projection of its (hub, instance) pair, inside the contract's queue scope; an instance reached through the Hub without the full
// context is a LIMITED operation (include=limited) with its own count; a member operation carries no count (its list filters are the
// instance's own; the screen keeps reading them from the instance's list). Without include the answer is exactly the previous one.
func TestMyOperationsWaitingPerOperation(t *testing.T) {
	tenancyadapters.EnableDelegatedServing(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false) })
	w := newWorld(t)
	m := func(k string) string { return "m:" + w.tenant[k].String() }
	d := func(k string) string { return "h:" + w.hub.String() + ":" + w.tenant[k].String() }
	unread := func(convKey string, n int) {
		w.exec(`UPDATE hub_inbox_items SET unread_count = $2 WHERE conversation_id = $1`, w.conv[convKey], n)
	}
	waiting := func(ops map[string]opView, key string) int {
		t.Helper()
		op, ok := ops[key]
		if !ok {
			t.Fatalf("operation %s missing: %v", key, ops)
		}
		if op.Waiting == nil {
			t.Fatalf("operation %s has no waiting count", key)
		}
		return *op.Waiting
	}
	const both = "?include=waiting,limited"

	agent := w.hubAgent("wait-agent")
	w.directMember(agent, "A")
	gB := w.grant(agent, "B")
	w.grantKeys(gB, "conversation.read")
	w.ceiling("B", "conversation.read")
	gC := w.grant(agent, "C") // a grant without serving keys (what the Access panel's read/reply gives): the Hub's text view only
	unread("A", 3)
	unread("B", 1)
	unread("C", 2)
	unread("A2", 1)

	// no include: the previous answer (no counts, no limited operation)
	code, ops := w.operationsWith(agent, "")
	if code != 200 || len(ops) != 2 || ops[d("B")].Waiting != nil || ops[m("A")].Waiting != nil {
		t.Fatalf("plain list changed: %d %v", code, ops)
	}
	if code, _ := w.operationsWith(agent, "?include=everything"); code != http.StatusBadRequest {
		t.Fatalf("unknown include: got %d want 400", code)
	}

	code, ops = w.operationsWith(agent, both)
	if code != 200 || len(ops) != 3 {
		t.Fatalf("got %d %v", code, ops)
	}
	if ops[m("A")].Waiting != nil || ops[m("A")].Limited {
		t.Errorf("a member operation carries no Hub count: %+v", ops[m("A")])
	}
	if got := waiting(ops, d("B")); got != 1 || ops[d("B")].Limited {
		t.Errorf("delegated B: waiting %d limited %v, want 1 false", got, ops[d("B")].Limited)
	}
	if got := waiting(ops, d("C")); got != 1 || !ops[d("C")].Limited || ops[d("C")].Acting != "hub:"+w.hub.String() {
		// conv C counts once (an item is one conversation, whatever its unread count)
		t.Errorf("limited C: waiting %d %+v", got, ops[d("C")])
	}

	// a finalized conversation or one already answered does not wait
	w.setItem(w.conv["B"], "Cliente B", nil, "closed")
	if _, ops = w.operationsWith(agent, both); waiting(ops, d("B")) != 0 {
		t.Errorf("finalized conversation counted")
	}
	w.setItem(w.conv["B"], "Cliente B", nil, "open")
	unread("B", 0)
	if _, ops = w.operationsWith(agent, both); waiting(ops, d("B")) != 0 {
		t.Errorf("answered conversation counted")
	}
	unread("B", 1)

	// the contract's queue scope: a conversation in a queue outside the contract is neither visible nor counted
	w.exec(`UPDATE hub_tenant_service_contracts SET service_scope = jsonb_build_object('queues', 'listed', 'queue_ids', jsonb_build_array($2::text)) WHERE id = $1`, w.contract["B"], w.queue2["B"].String())
	if _, ops = w.operationsWith(agent, both); waiting(ops, d("B")) != 0 {
		t.Errorf("queue outside the contract counted")
	}
	// ... even for a person who is ALSO a member of B (the member reads it as a member, never as the delegated operation)
	w.directMember(agent, "B")
	if _, ops = w.operationsWith(agent, both); waiting(ops, d("B")) != 0 || ops[m("B")].Waiting != nil {
		t.Errorf("member and delegate of B: delegated count leaked the member's view: %+v %+v", ops[d("B")], ops[m("B")])
	}
	w.exec(`DELETE FROM memberships WHERE tenant_id = $1 AND user_id = $2`, w.tenant["B"], agent)
	// back to every queue (000216: an empty scope now means NO queue; "all" is the explicit choice)
	w.exec(`UPDATE hub_tenant_service_contracts SET service_scope = '{"queues":"all"}'::jsonb WHERE id = $1`, w.contract["B"])

	// tenant A/B: a second delegate of B only, and a stranger, see nothing of A or C
	other := w.hubAgent("wait-other")
	gO := w.grant(other, "B")
	w.grantKeys(gO, "conversation.read")
	if _, ops = w.operationsWith(other, both); len(ops) != 1 || waiting(ops, d("B")) != 1 {
		t.Errorf("delegate of B only: %v", ops)
	}
	stranger := w.user("wait-stranger")
	if _, ops = w.operationsWith(stranger, both); len(ops) != 0 {
		t.Errorf("stranger: %v", ops)
	}

	// a member of the instance is not also offered the limited Hub view of it (the member workspace already opens it)
	w.directMember(agent, "C")
	if _, ops = w.operationsWith(agent, both); ops[d("C")].Key != "" {
		t.Errorf("limited operation offered to a member of the same instance: %v", ops)
	}
	w.exec(`DELETE FROM memberships WHERE tenant_id = $1 AND user_id = $2`, w.tenant["C"], agent)

	// revoked grants take their operations and counts with them
	w.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = ANY($1)`, []uuid.UUID{gB, gC})
	if _, ops = w.operationsWith(agent, both); len(ops) != 1 || ops[m("A")].Key == "" {
		t.Errorf("grants revoked: %v", ops)
	}
	w.exec(`UPDATE effective_access_grants SET status = 'active' WHERE id = ANY($1)`, []uuid.UUID{gB, gC})

	// serving off: every Hub instance is the text view (limited), with its count
	tenancyadapters.EnableDelegatedServing(false)
	if _, ops = w.operationsWith(agent, both); !ops[d("B")].Limited || waiting(ops, d("B")) != 1 || !ops[d("C")].Limited {
		t.Errorf("serving off: %v", ops)
	}
	tenancyadapters.EnableDelegatedServing(true)

	// leaving the hub: nothing delegated nor limited is left
	w.exec(`DELETE FROM hub_memberships WHERE hub_id = $1 AND user_id = $2`, w.hub, agent)
	if _, ops = w.operationsWith(agent, both); len(ops) != 1 {
		t.Errorf("left the hub: %v", ops)
	}
}
