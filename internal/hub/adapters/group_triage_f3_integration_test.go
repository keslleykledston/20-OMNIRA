package adapters_test

// Group-operations F3 on the Hub's doors: a Hub agent acting for the company reads and triages the GROUP inside the contract's scope (group.read + queue scope), the real
// person is recorded (cursor, obligation, audit), a revoked grant or a missing key stops it at the very next request, and the Hub tab's Todos / aggregates follow the same
// pendencies (caller's unread, open reply obligation) per company switch.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	grouptriageadapters "github.com/omnira/omnira/internal/grouptriage/adapters"
	grouptriageapplication "github.com/omnira/omnira/internal/grouptriage/application"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
)

func TestF3GroupTriageOnTheHubDoors(t *testing.T) {
	g := newGroupConvWorld(t)
	w := g.world
	g.queueScope("A", g.queue1["A"])
	g.ceiling("A", groupKeys...)
	agent := g.hubAgent("f3-agent")
	grant := g.grant(agent, "A")
	g.grantKeys(grant, groupKeys...)
	g.exec(`INSERT INTO hub_inbox_items (hub_id, tenant_id, conversation_id, queue_id, last_activity_at) VALUES ($1,$2,$3,$4, now() - interval '48 hours')`, g.hub, w.tenant["A"], g.conv, w.queue1["A"])
	tenantA := w.tenant["A"]
	tenancyadapters.EnableDelegatedServing(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false) })
	flags := func(views, obligations bool) {
		for k, on := range map[string]bool{"inbox_group_views": views, "group_reply_obligations": obligations} {
			// C1: the unread baseline of a person without a cursor is the instant the switch was turned ON: one window ago here (what now - window used to be)
			g.exec(`INSERT INTO tenant_entitlements(tenant_id, capability, enabled, updated_at) VALUES ($1,$2,$3, now() - interval '24 hours') ON CONFLICT (tenant_id, capability) DO UPDATE SET enabled = EXCLUDED.enabled, updated_at = EXCLUDED.updated_at`, tenantA, k, on)
		}
	}
	flags(true, true)
	msg := func(direction string, ago string) uuid.UUID {
		id := uuid.New()
		provider := ""
		if direction == "outbound" {
			provider = "echo-" + id.String()
		}
		g.exec(`INSERT INTO messages(id,tenant_id,conversation_id,direction,message_type,body,status,provider_message_id,created_at)
		        VALUES ($1,$2,$3,$4,'text','x',$5,$6, now() - $7::interval)`, id, tenantA, g.conv, direction, map[string]string{"inbound": "received", "outbound": "sent"}[direction], provider, ago)
		return id
	}
	m1, m2 := msg("inbound", "3 hours"), msg("inbound", "2 hours")

	// the instance's routes, acting for the hub, with the real person
	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(g.app), tenancyadapters.NewPostgresTenantRepository(g.app))
	session := tenancyadapters.AuthorizationMiddleware(g.app, authz)
	who := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if u, err := uuid.Parse(r.Header.Get("X-Test-User")); err == nil {
				r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{UserID: u}))
			}
			next.ServeHTTP(rw, r)
		})
	}
	inbox := inboxadapters.NewInboxAPIHandler(g.app).WithGroupConversations(true)
	triage := grouptriageadapters.NewHandler(grouptriageapplication.NewService(grouptriageadapters.NewStore(g.app), auditadapters.NewPostgresAuditEventRepository(g.app)))
	const c = "/api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}"
	mux := http.NewServeMux()
	mux.Handle("POST "+c+"/read", tenancyadapters.Delegable("conversation.read", who(session(http.HandlerFunc(inbox.MarkRead)))))
	mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/counts", tenancyadapters.Delegable("conversation.read", who(session(http.HandlerFunc(inbox.Counts)))))
	mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/conversations", tenancyadapters.Delegable("conversation.read", who(session(http.HandlerFunc(inbox.ListConversations)))))
	mux.Handle("GET "+c+"/reply-obligations", tenancyadapters.Delegable("conversation.read", who(session(http.HandlerFunc(triage.List)))))
	mux.Handle("POST "+c+"/reply-obligations", tenancyadapters.Delegable("service.create", who(session(http.HandlerFunc(triage.Create)))))
	mux.Handle("POST "+c+"/reply-obligations/{obligation_id}/resolve", tenancyadapters.Delegable("service.create", who(session(http.HandlerFunc(triage.Resolve)))))
	hub := "hub:" + g.hub.String()
	call := func(user uuid.UUID, tenant uuid.UUID, method, path, body string) (int, string) {
		req := httptest.NewRequest(method, "/api/v1/tenants/"+tenant.String()+"/inbox"+path, strings.NewReader(body))
		req.Header.Set("X-Test-User", user.String())
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Omnira-Acting-As", hub)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	conv := "/conversations/" + g.conv.String()
	read := func(user uuid.UUID, id uuid.UUID) int {
		code, _ := call(user, tenantA, "POST", conv+"/read", `{"up_to_message_id":"`+id.String()+`"}`)
		return code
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

	t.Run("a delegated agent reads: the cursor is the real person's and moves only forward", func(t *testing.T) {
		if code := read(agent, m1); code != 200 {
			t.Fatalf("delegated read = %d", code)
		}
		if n := w.count(`SELECT count(*) FROM conversation_read_cursors WHERE tenant_id = $1 AND conversation_id = $2 AND user_id = $3 AND last_read_message_id = $4`, tenantA, g.conv, agent, m1); n != 1 {
			t.Fatalf("the cursor of the agent: %d rows", n)
		}
		if code := read(agent, m2); code != 200 {
			t.Fatalf("second read = %d", code)
		}
		if code, body := call(agent, tenantA, "POST", conv+"/read", `{"up_to_message_id":"`+m1.String()+`"}`); code != 200 || !strings.Contains(body, `"advanced":false`) {
			t.Fatalf("an older message moved the cursor: %d %s", code, body)
		}
		if n := w.count(`SELECT count(*) FROM conversation_read_cursors WHERE user_id = $1 AND last_read_message_id = $2`, agent, m2); n != 1 {
			t.Fatal("the cursor regressed")
		}
	})

	t.Run("the Hub tab: Todos follows the agent's unread and the open obligation, per company", func(t *testing.T) {
		// m2 read, the projection says nothing pending, 48h old: Grupos only
		if inTodos() {
			t.Fatal("an old read group with nothing pending must not be in Todos")
		}
		code, _, _ := api.do("GET", "/api/v1/hubs/"+g.hub.String()+"/inbox?view=group", agent, nil)
		if code != 200 {
			t.Fatal("Grupos")
		}
		// a new customer message after the cursor, 1h old: unread for the agent only
		g2 := g.hubAgent("f3-colleague")
		g.grantKeys(g.grant(g2, "A"), groupKeys...)
		msg("inbound", "1 hour")
		if !inTodos() {
			t.Fatal("unread by the caller must keep the group in Todos")
		}
		// the colleague has no cursor: the message is within the window too: unread as well; once the colleague reads, the agent is unaffected
		last := uuid.MustParse(g.ownerOne(`SELECT id FROM messages WHERE conversation_id = $1 ORDER BY created_at DESC, id DESC LIMIT 1`, g.conv))
		if code := read(g2, last); code != 200 {
			t.Fatalf("colleague read = %d", code)
		}
		if !inTodos() {
			t.Fatal("the colleague's reading changed the agent's pendency")
		}
		if code := read(agent, last); code != 200 {
			t.Fatal("agent read")
		}
		if inTodos() {
			t.Fatal("read: the group must leave Todos")
		}
	})

	var obligation struct {
		ID      string `json:"id"`
		Version int    `json:"version"`
		Status  string `json:"status"`
		Created string `json:"created_by_user_id"`
	}
	t.Run("a delegated agent triages: obligation, real person, audit; Todos and the aggregates follow", func(t *testing.T) {
		code, body := call(agent, tenantA, "POST", conv+"/reply-obligations", `{"origin_message_id":"`+m1.String()+`","note":"cliente aguarda retorno"}`)
		if code != 201 || json.Unmarshal([]byte(body), &obligation) != nil || obligation.Status != "open" || obligation.Created != agent.String() {
			t.Fatalf("delegated create = %d %s", code, body)
		}
		if n := w.auditActor("group.reply_obligation_created", agent); n != 1 {
			t.Fatalf("audit events of the agent: %d", n)
		}
		if !inTodos() {
			t.Fatal("an open obligation keeps the old group in Todos")
		}
		_, raw, _ := api.do("GET", "/api/v1/hubs/"+g.hub.String()+"/inbox?include=counts", agent, nil)
		var c struct {
			Counts struct {
				GroupsUnread int `json:"groups_unread"`
				GroupsWith   int `json:"groups_with_open_reply_obligation"`
			} `json:"counts"`
		}
		if json.Unmarshal([]byte(raw), &c) != nil || c.Counts.GroupsWith != 1 || c.Counts.GroupsUnread != 0 {
			t.Fatalf("hub aggregates: %s", raw)
		}
		code, body = call(agent, tenantA, "POST", conv+"/reply-obligations/"+obligation.ID+"/resolve", `{"version":`+verStr(obligation.Version)+`}`)
		if code != 200 || !strings.Contains(body, `"resolved"`) {
			t.Fatalf("resolve = %d %s", code, body)
		}
		if inTodos() {
			t.Fatal("resolved and read: the group leaves Todos")
		}
		if code, _ := call(agent, tenantA, "POST", conv+"/reply-obligations/"+obligation.ID+"/resolve", `{"version":`+verStr(obligation.Version)+`}`); code != 409 {
			t.Fatalf("stale version = %d, want 409", code)
		}
	})

	t.Run("another company, a revoked grant and missing keys: nothing is written", func(t *testing.T) {
		before := w.count(`SELECT (SELECT count(*) FROM conversation_read_cursors) + (SELECT count(*) FROM group_reply_obligations)`)
		// tenant B is not the agent's
		if code, _ := call(agent, w.tenant["B"], "POST", conv+"/reply-obligations", `{"origin_message_id":"`+m1.String()+`"}`); code < 400 {
			t.Fatalf("an obligation through B = %d", code)
		}
		// the ceiling loses service.create: reading still works, triage does not
		g.ceiling("A", "conversation.read", "group.read", "service.read")
		if code, _ := call(agent, tenantA, "POST", conv+"/reply-obligations", `{"origin_message_id":"`+m2.String()+`"}`); code < 400 {
			t.Fatalf("create without service.create in the ceiling = %d", code)
		}
		if code := read(agent, m2); code != 200 {
			t.Fatalf("read with conversation.read only = %d", code)
		}
		g.ceiling("A", groupKeys...)
		// the grant loses group.read: the group is invisible (no cursor, no obligation)
		g.grantKeys(grant, "conversation.read", "service.read", "service.create")
		if code := read(agent, m2); code < 400 {
			t.Fatalf("read without group.read = %d", code)
		}
		if code, _ := call(agent, tenantA, "POST", conv+"/reply-obligations", `{"origin_message_id":"`+m2.String()+`"}`); code < 400 {
			t.Fatalf("create without group.read = %d", code)
		}
		g.grantKeys(grant, groupKeys...)
		// the grant is revoked: the very next request is refused
		g.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, grant)
		if code := read(agent, m2); code < 400 {
			t.Fatalf("read with a revoked grant = %d", code)
		}
		if code, _ := call(agent, tenantA, "POST", conv+"/reply-obligations", `{"origin_message_id":"`+m2.String()+`"}`); code < 400 {
			t.Fatalf("create with a revoked grant = %d", code)
		}
		if n := w.count(`SELECT (SELECT count(*) FROM conversation_read_cursors) + (SELECT count(*) FROM group_reply_obligations)`); n != before {
			t.Fatalf("rows changed from %d to %d while the agent had no right", before, n)
		}
		// the Hub tab shows nothing of it either
		if code, p := api.segment(agent, "?view=group"); code == 200 {
			for _, it := range p.Items {
				if it.ConversationID == g.conv {
					t.Fatal("the revoked agent still lists the group")
				}
			}
		}
	})

	t.Run("a company with the switches off is listed as before", func(t *testing.T) {
		g.exec(`UPDATE effective_access_grants SET status = 'active' WHERE id = $1`, grant)
		flags(false, false)
		if code, _ := call(agent, tenantA, "POST", conv+"/read", `{"up_to_message_id":"`+m1.String()+`"}`); code != 403 {
			t.Fatalf("read with the switch off = %d, want 403", code)
		}
	})
}

func verStr(n int) string { b, _ := json.Marshal(n); return string(b) }
