package adapters_test

// W3/W4 (docs/product/PRODUCT-RECOVERY.md §5.1): the Workspace operations panel reads every operation of a person by calling the EXISTING
// tenant route once per operation, with that operation's own X-Omnira-Acting-As. Nothing new on the server; this proves, on a real
// PostgreSQL with the application's role and the real middleware + handler, the contract the panel relies on:
//   - each operation listed by /me/operations answers with its acting value, and only with its own tenant's conversations;
//   - a request with another operation's acting value (member header on a delegated tenant, hub header on an own tenant or on a
//     tenant without grant) is refused: the browser cannot borrow one operation's authority for another;
//   - a Hub-acting operation never lists a group conversation (G4 not done), while the member of the same kind of tenant does;
//   - revoking the grant or the membership refuses that operation's next request and drops it from /me/operations, while the other
//     operation keeps answering (the panel degrades per operation).

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
)

// Scope (Codex LOW): fan-out AUTHORIZATION through the inbox handler + middleware only; the flag-off route mounting and UI are proven by
// web/src/__tests__/ConversationsTabs.test.tsx and web/e2e/workspace-ops.mock.spec.ts ("flag off shows today's tabs").
func TestWorkspaceFanOutReadsEachOperationOnlyInItsOwnContext(t *testing.T) {
	g := newGroupConvWorld(t) // tenant A has a group conversation (queue 1) besides its 1:1 ones
	w := g.world
	tenancyadapters.EnableDelegatedServing(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false) })

	// a group conversation in B too: the member's positive control
	groupConvB := uuid.New()
	connB := w.channelConnection("B")
	groupB := w.waGroup("B", connB, "120363000000000093@g.us", "Grupo B2", true)
	w.sys(func(ctx context.Context, q platformdb.Querier) {
		_, err := q.Exec(ctx, `INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, queue_id)
			VALUES ($1,$2,$3,$4,'group','Grupo B2',$5)`, groupConvB, w.tenant["B"], groupB, connB, w.queue1["B"])
		w.must(err)
	})

	// the real list handler (group conversations ON, as the flag would) behind the real authorization middleware
	inbox := inboxadapters.NewInboxAPIHandler(w.app).WithGroupConversations(true)
	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(w.app), tenancyadapters.NewPostgresTenantRepository(w.app))
	session := tenancyadapters.AuthorizationMiddleware(w.app, authz)
	api := &readsAPI{w: w}
	mux := http.NewServeMux()
	mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/conversations",
		tenancyadapters.Delegable("conversation.read", testUser(session(http.HandlerFunc(inbox.ListConversations)))))
	api.h = mux

	person := w.hubAgent("both")
	w.directMember(person, "B") // own operation: B (tenant_agent holds group.read since 000211)
	grant := w.grant(person, "A")
	w.ceiling("A", "conversation.read")
	w.grantKeys(grant, "conversation.read") // delegated operation: A through the hub
	stranger := w.hubAgent("no-grant")      // hub agent without any grant

	hub := "hub:" + w.hub.String()
	list := func(user uuid.UUID, tenantKey, acting string) (int, string) {
		code, body, _ := api.get(user, "/api/v1/tenants/"+w.tenant[tenantKey].String()+"/inbox/conversations?status=all&limit=100", acting)
		return code, body
	}
	has := func(body string, ids ...uuid.UUID) bool {
		for _, id := range ids {
			if !strings.Contains(body, id.String()) {
				return false
			}
		}
		return true
	}
	none := func(body string, ids ...uuid.UUID) bool {
		for _, id := range ids {
			if strings.Contains(body, id.String()) {
				return false
			}
		}
		return true
	}
	opMember := "m:" + w.tenant["B"].String()
	opHub := "h:" + w.hub.String() + ":" + w.tenant["A"].String()

	t.Run("each listed operation answers with its own acting value and only its tenant", func(t *testing.T) {
		acting := w.operationActing(person) // the requests use the acting values the server returned (Codex LOW), not hard-coded ones
		if acting[opMember] != "member" || acting[opHub] != hub {
			t.Fatalf("operations %v, want %s=member and %s=%s", acting, opMember, opHub, hub)
		}
		code, body := list(person, "B", acting[opMember])
		if code != 200 || !has(body, w.conv["B"], groupConvB) || !none(body, w.conv["A"], w.conv["A2"], w.conv["C"], g.conv) {
			t.Errorf("member operation B: %d %s", code, body)
		}
		code, body = list(person, "A", acting[opHub])
		if code != 200 || !has(body, w.conv["A"]) || !none(body, w.conv["B"], groupConvB, w.conv["C"]) {
			t.Errorf("hub operation A: %d %s", code, body)
		}
		if strings.Contains(body, g.conv.String()) || strings.Contains(body, `"conversation_kind":"group"`) {
			t.Errorf("a Hub-acting operation must never list a group conversation (G4 not done): %s", body)
		}
	})

	t.Run("one operation's acting value never opens another operation", func(t *testing.T) {
		for _, c := range []struct {
			why            string
			user           uuid.UUID
			tenant, acting string
		}{
			{"member header on the delegated tenant (not a member of A)", person, "A", "member"},
			{"no header on the delegated tenant", person, "A", ""},
			{"hub header on the own tenant (no grant on B)", person, "B", hub},
			{"hub header on a tenant without grant", person, "C", hub},
			{"member header on a tenant of nobody's", person, "C", "member"},
			{"hub agent without a grant", stranger, "A", hub},
		} {
			if code, body := list(c.user, c.tenant, c.acting); code == 200 {
				t.Errorf("%s: 200 %s", c.why, body)
			}
		}
	})

	t.Run("revoking the grant refuses only the delegated operation", func(t *testing.T) {
		w.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, grant)
		if code, _ := list(person, "A", hub); code == 200 {
			t.Error("the delegated operation must be refused after the grant is revoked")
		}
		if code, body := list(person, "B", "member"); code != 200 || !has(body, w.conv["B"]) {
			t.Errorf("the own operation must keep answering: %d %s", code, body)
		}
		if got := strings.Join(w.operationsOf(person), ","); strings.Contains(got, opHub) || !strings.Contains(got, opMember) {
			t.Errorf("operations after revoking the grant: %s", got)
		}
		w.exec(`UPDATE effective_access_grants SET status = 'active' WHERE id = $1`, grant)
	})

	t.Run("revoking the membership refuses only the own operation", func(t *testing.T) {
		w.exec(`UPDATE memberships SET status = 'revoked' WHERE tenant_id = $1 AND user_id = $2`, w.tenant["B"], person)
		if code, _ := list(person, "B", "member"); code == 200 {
			t.Error("the own operation must be refused after the membership is revoked")
		}
		if code, body := list(person, "A", hub); code != 200 || !has(body, w.conv["A"]) {
			t.Errorf("the delegated operation must keep answering: %d %s", code, body)
		}
		if got := strings.Join(w.operationsOf(person), ","); strings.Contains(got, opMember) || !strings.Contains(got, opHub) {
			t.Errorf("operations after revoking the membership: %s", got)
		}
	})
}

// testUser stands in for authentication, as readsAPI does: the test user comes from a header.
func testUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if u, err := uuid.Parse(r.Header.Get("X-Test-User")); err == nil {
			r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{UserID: u}))
		}
		next.ServeHTTP(rw, r)
	})
}
