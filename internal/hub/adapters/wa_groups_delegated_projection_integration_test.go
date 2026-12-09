package adapters_test

// Review finding L2 (wa_groups): a Hub delegate reads, under RLS (000217), the wa_groups row of a group whose conversation it sees, because the
// conversation's reads join it (name, linked company). What reaches the delegate is the API's projection: the group's name and its linked company
// (group_name, group_account_id, group_account_name). Nothing else of the row — the WhatsApp address, the reading/AI/alert configuration, who enabled
// what — leaves through the delegated routes. This pins that projection on the real handlers.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
)

// groupReadsAPI: the delegable inbox reads, with group conversations on (OMNIRA_GROUP_CONVERSATIONS_ENABLED).
func (w *world) groupReadsAPI(t *testing.T) func(user uuid.UUID, path, acting string) (int, string) {
	t.Helper()
	tenancyadapters.EnableDelegatedServing(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false) })
	inbox := inboxadapters.NewInboxAPIHandler(w.app).WithGroupConversations(true)
	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(w.app), tenancyadapters.NewPostgresTenantRepository(w.app))
	session := tenancyadapters.AuthorizationMiddleware(w.app, authz)
	who := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if u, err := uuid.Parse(r.Header.Get("X-Test-User")); err == nil {
				r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{UserID: u}))
			}
			next.ServeHTTP(rw, r)
		})
	}
	const t0 = "/api/v1/tenants/{tenant_id}/inbox/conversations"
	mux := http.NewServeMux()
	mux.Handle("GET "+t0, tenancyadapters.Delegable("conversation.read", who(session(http.HandlerFunc(inbox.ListConversations)))))
	mux.Handle("GET "+t0+"/{conversation_id}", tenancyadapters.Delegable("conversation.read", who(session(http.HandlerFunc(inbox.GetConversation)))))
	mux.Handle("GET "+t0+"/{conversation_id}/messages", tenancyadapters.Delegable("conversation.read", who(session(http.HandlerFunc(inbox.ListMessages)))))
	return func(user uuid.UUID, path, acting string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Test-User", user.String())
		req.Header.Set("X-Omnira-Acting-As", acting)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
}

func TestDelegateSeesOnlyTheGroupsNameAndCompanyThroughTheAPI(t *testing.T) {
	g := newGroupConvWorld(t)
	get := g.groupReadsAPI(t)
	keys := []string{"conversation.read", "group.read"}
	g.queueScope("A", g.queue1["A"])
	g.ceiling("A", keys...)
	agent := g.hubAgent("wa-groups-projection")
	g.grantKeys(g.grant(agent, "A"), keys...)
	admin := g.tenantMember("A", "tenant_admin", "active")
	// internal configuration of the group a delegate has no use for
	g.exec(`UPDATE wa_groups SET ai_observer_enabled = true, ai_observer_set_by = $2, ai_observer_set_at = now(), ai_enabled = true, ai_enabled_by = $2,
	        ai_enabled_at = now(), purpose = 'client_support', purpose_set_by = $2, enabled_by = $2, enabled_at = now() WHERE id = $1`, g.group, admin)
	hub := "hub:" + g.hub.String()
	base := "/api/v1/tenants/" + g.tenant["A"].String() + "/inbox/conversations"

	var provider string
	g.must(g.owner.QueryRow(g.ctx, `SELECT provider_group_id FROM wa_groups WHERE id = $1`, g.group).Scan(&provider))
	for _, path := range []string{base + "?status=all", base + "/" + g.conv.String(), base + "/" + g.conv.String() + "/messages"} {
		code, body := get(agent, path, hub)
		if code != 200 {
			t.Fatalf("%s: %d %s", path, code, body)
		}
		if !strings.Contains(path, "/messages") && !strings.Contains(body, `"group_name":"Grupo do cliente"`) {
			t.Errorf("%s: the delegate needs the group's name: %s", path, body)
		}
		for _, leak := range []string{provider, admin.String(), "ai_observer", "ai_enabled", "reading_state", "purpose", "is_alert_channel", "enabled_by",
			"archive_purge"} { // (channel_connection_id in the body is the conversation's own line, not the group's row)
			if strings.Contains(body, leak) {
				t.Errorf("%s: the response carries %q: %s", path, leak, body)
			}
		}
	}
}
