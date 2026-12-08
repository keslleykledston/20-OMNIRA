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
