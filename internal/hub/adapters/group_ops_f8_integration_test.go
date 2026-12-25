package adapters_test

// Group-operations F8/B2 on the Hub's list: per row, capabilities, the CALLER's unread and the open reply obligations, with the company's own switches (views_enabled by tenant id),
// for a delegated agent (the real user's cursor, the delegated triage right), in two queries per page. A company with the switches off is listed exactly as before.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	grouptriageadapters "github.com/omnira/omnira/internal/grouptriage/adapters"
	grouptriageapplication "github.com/omnira/omnira/internal/grouptriage/application"
	"github.com/omnira/omnira/internal/hub/adapters"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	servicectxadapters "github.com/omnira/omnira/internal/servicectx/adapters"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
)

type f8HubRow struct {
	ConversationID uuid.UUID `json:"conversation_id"`
	TenantID       uuid.UUID `json:"tenant_id"`
	UnreadCount    int       `json:"unread_count"`
	UnreadCapped   bool      `json:"unread_capped"`
	Obligations    *int      `json:"open_reply_obligations"`
	Capabilities   *struct {
		CanClaim         bool `json:"can_claim"`
		CanFinalize      bool `json:"can_finalize"`
		SessionLifecycle bool `json:"session_lifecycle"`
		CanTriage        bool `json:"can_triage"`
		ERPEnabled       bool `json:"erp_enabled"`
	} `json:"capabilities"`
}

func TestF8HubListRowFacts(t *testing.T) {
	g := newGroupConvWorld(t)
	w := g.world
	g.queueScope("A", g.queue1["A"])
	g.ceiling("A", groupKeys...)
	agent := g.hubAgent("f8-agent")
	grant := g.grant(agent, "A")
	g.grantKeys(grant, groupKeys...)
	g.exec(`INSERT INTO hub_inbox_items (hub_id, tenant_id, conversation_id, queue_id, last_activity_at) VALUES ($1,$2,$3,$4, now() - interval '1 hour')`, g.hub, w.tenant["A"], g.conv, w.queue1["A"])
	tenantA := w.tenant["A"]
	tenancyadapters.EnableDelegatedServing(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false) })
	flags := func(m map[string]bool) {
		for k, on := range m {
			g.exec(`INSERT INTO tenant_entitlements(tenant_id, capability, enabled, updated_at) VALUES ($1,$2,$3, now() - interval '24 hours') ON CONFLICT (tenant_id, capability) DO UPDATE SET enabled = EXCLUDED.enabled, updated_at = EXCLUDED.updated_at`, tenantA, k, on)
		}
	}
	var first, last uuid.UUID
	for i, ago := range []string{"3 hours", "2 hours", "30 minutes"} {
		id := uuid.New()
		g.exec(`INSERT INTO messages(id,tenant_id,conversation_id,direction,message_type,body,status,created_at) VALUES ($1,$2,$3,'inbound','text','x','received', now() - $4::interval)`, id, tenantA, g.conv, ago)
		if i == 0 {
			first = id
		}
		last = id
	}
	api := newHubAPI(t, w)
	page := func(user uuid.UUID) (map[string]bool, f8HubRow) {
		t.Helper()
		code, raw, _ := api.do("GET", "/api/v1/hubs/"+g.hub.String()+"/inbox?view=group", user, nil)
		if code != 200 {
			t.Fatalf("hub list = %d %s", code, raw)
		}
		var body struct {
			Items        []f8HubRow      `json:"items"`
			ViewsEnabled map[string]bool `json:"views_enabled"`
		}
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			t.Fatal(err)
		}
		for _, it := range body.Items {
			if it.ConversationID == g.conv {
				return body.ViewsEnabled, it
			}
		}
		t.Fatalf("the group is not in the page: %s", raw)
		return nil, f8HubRow{}
	}

	t.Run("switches off: as before, nothing invented", func(t *testing.T) {
		flags(map[string]bool{"inbox_group_views": false, "group_reply_obligations": false, "group_lifecycle_policy": false})
		views, it := page(agent)
		if views[tenantA.String()] {
			t.Fatalf("views_enabled = %v", views)
		}
		if it.Obligations != nil || it.UnreadCapped {
			t.Fatalf("a company with the switches off carries new facts: %+v", it)
		}
		c := it.Capabilities
		if c == nil || !c.CanClaim || !c.CanFinalize || !c.SessionLifecycle || c.CanTriage || c.ERPEnabled {
			t.Fatalf("capabilities with the switches off (a group with no linked company has no ERP): %+v", c)
		}
	})

	t.Run("views and obligations on: the caller's own unread, the team's obligations, the delegated right to triage", func(t *testing.T) {
		flags(map[string]bool{"inbox_group_views": true, "group_reply_obligations": true})
		views, it := page(agent)
		if !views[tenantA.String()] {
			t.Fatalf("views_enabled = %v", views)
		}
		if it.UnreadCount != 3 || it.UnreadCapped {
			t.Fatalf("the agent's unread = %d, want 3 (no cursor yet: everything inside the window)", it.UnreadCount)
		}
		if it.Obligations == nil || *it.Obligations != 0 {
			t.Fatalf("open_reply_obligations = %v, want 0", it.Obligations)
		}
		if it.Capabilities == nil || !it.Capabilities.CanTriage {
			t.Fatalf("the agent holds service.create through the grant: can_triage must be true: %+v", it.Capabilities)
		}
		// the agent's own cursor (the real user), and one open obligation of the team
		g.exec(`INSERT INTO conversation_read_cursors(tenant_id, conversation_id, user_id, last_read_message_id, last_read_at) VALUES ($1,$2,$3,$4, now())`, tenantA, g.conv, agent, first)
		g.exec(`INSERT INTO group_reply_obligations(tenant_id, conversation_id, origin_message_id) VALUES ($1,$2,$3)`, tenantA, g.conv, last)
		_, it = page(agent)
		if it.UnreadCount != 2 || it.Obligations == nil || *it.Obligations != 1 {
			t.Fatalf("after the cursor and one obligation: unread %d (want 2), obligations %v (want 1)", it.UnreadCount, it.Obligations)
		}
		// a colleague with no cursor of their own still has all three
		other := g.hubAgent("f8-colleague")
		g.grantKeys(g.grant(other, "A"), groupKeys...)
		if _, ot := page(other); ot.UnreadCount != 3 {
			t.Fatalf("the colleague's unread = %d, want 3 (the cursor is per person)", ot.UnreadCount)
		}
		// without service.create in the grant the capability goes away; reading stays
		g.grantKeys(grant, "conversation.read", "group.read", "service.read")
		if _, it = page(agent); it.Capabilities == nil || it.Capabilities.CanTriage {
			t.Fatalf("without service.create can_triage must be false: %+v", it.Capabilities)
		}
		g.grantKeys(grant, groupKeys...)
	})

	t.Run("lifecycle policy on: the group has no session operations", func(t *testing.T) {
		flags(map[string]bool{"group_lifecycle_policy": true})
		_, it := page(agent)
		if c := it.Capabilities; c == nil || c.CanClaim || c.CanFinalize || c.SessionLifecycle {
			t.Fatalf("lifecycle on: %+v", c)
		}
		flags(map[string]bool{"group_lifecycle_policy": false})
	})

	t.Run("a revoked grant lists nothing", func(t *testing.T) {
		g.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, grant)
		code, raw, _ := api.do("GET", "/api/v1/hubs/"+g.hub.String()+"/inbox?view=group", agent, nil)
		if code == 200 {
			var body struct {
				Items []f8HubRow `json:"items"`
			}
			_ = json.Unmarshal([]byte(raw), &body)
			for _, it := range body.Items {
				if it.ConversationID == g.conv {
					t.Fatal("a revoked agent still lists the group with its facts")
				}
			}
		}
	})
}

// F8 / ADR-0061: the Hub does not expose communities. A community is a layer of ONE company and community.read is not delegable: an agent acting for the company inside the
// contract's scope keeps the flat groups view (the parameters are ignored, nothing is filtered or revealed) and the summary is closed to them.
func TestF8HubDelegateKeepsTheFlatGroupsView(t *testing.T) {
	g := newGroupConvWorld(t)
	w := g.world
	g.queueScope("A", g.queue1["A"])
	g.ceiling("A", groupKeys...)
	agent := g.hubAgent("f8-delegate")
	g.grantKeys(g.grant(agent, "A"), groupKeys...)
	tenantA := w.tenant["A"]
	tenancyadapters.EnableDelegatedServing(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false) })
	for _, k := range []string{"inbox_group_views", "group_communities_inbox"} {
		g.exec(`INSERT INTO tenant_entitlements(tenant_id, capability, enabled, updated_at) VALUES ($1,$2,true, now() - interval '24 hours') ON CONFLICT (tenant_id, capability) DO UPDATE SET enabled = true, updated_at = now() - interval '24 hours'`, tenantA, k)
	}
	comm := uuid.New()
	g.exec(`INSERT INTO operational_communities(id, tenant_id, name) VALUES ($1,$2,'ISP')`, comm, tenantA)
	g.exec(`INSERT INTO community_item_links(tenant_id, community_id, group_id, classification, origin) VALUES ($1,$2,$3,'primary','manual')`, tenantA, comm, g.group)
	g.exec(`INSERT INTO messages(tenant_id,conversation_id,direction,message_type,body,status,created_at) VALUES ($1,$2,'inbound','text','x','received', now() - interval '1 hour')`, tenantA, g.conv)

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
	inbox := inboxadapters.NewInboxAPIHandler(g.app).WithGroupConversations(true).WithCommunities(true)
	mux := http.NewServeMux()
	mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/conversations", tenancyadapters.Delegable("conversation.read", who(session(http.HandlerFunc(inbox.ListConversations)))))
	mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/communities/summary", who(session(http.HandlerFunc(inbox.CommunitiesSummary))))
	call := func(path string) (int, string) {
		req := httptest.NewRequest("GET", "/api/v1/tenants/"+tenantA.String()+"/inbox"+path, nil)
		req.Header.Set("X-Test-User", agent.String())
		req.Header.Set("X-Omnira-Acting-As", "hub:"+g.hub.String())
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	// the group IS linked to a community: with community_id=none a member who had the feature would NOT get it; the delegate does (the parameter is ignored)
	for _, q := range []string{"/conversations?view=group", "/conversations?view=group&community_id=none", "/conversations?view=group&group_by=community&community_id=" + comm.String()} {
		code, body := call(q)
		if code != 200 || !strings.Contains(body, g.conv.String()) {
			t.Fatalf("%s for a delegate = %d %s: the group must be listed, flat", q, code, body)
		}
		if strings.Contains(body, `"communities"`) || strings.Contains(body, "ISP") {
			t.Fatalf("%s leaked the community to a delegate: %s", q, body)
		}
	}
	if code, body := call("/communities/summary"); code == 200 {
		t.Fatalf("the community summary answered a delegate: %s", body)
	}
}

// The per-row query of the Hub list (B2) is ONE statement for the whole page: EXPLAIN ANALYZE on a small dataset, as the agent, to record what it costs and that it runs under RLS.
func TestF8HubListRowsQueryExplain(t *testing.T) {
	g := newGroupConvWorld(t)
	w := g.world
	g.queueScope("A", g.queue1["A"])
	g.ceiling("A", groupKeys...)
	agent := g.hubAgent("f8-explain")
	g.grantKeys(g.grant(agent, "A"), groupKeys...)
	tenantA := w.tenant["A"]
	for _, k := range []string{"inbox_group_views", "group_reply_obligations"} {
		g.exec(`INSERT INTO tenant_entitlements(tenant_id, capability, enabled, updated_at) VALUES ($1,$2,true, now() - interval '24 hours') ON CONFLICT (tenant_id, capability) DO UPDATE SET enabled = true, updated_at = now() - interval '24 hours'`, tenantA, k)
	}
	g.exec(`INSERT INTO hub_inbox_items (hub_id, tenant_id, conversation_id, queue_id, last_activity_at) VALUES ($1,$2,$3,$4, now())`, g.hub, tenantA, g.conv, w.queue1["A"])
	g.exec(`INSERT INTO messages(tenant_id,conversation_id,direction,message_type,body,status,created_at) SELECT $1,$2,'inbound','text','x','received', now() - (n || ' minutes')::interval FROM generate_series(1,300) n`, tenantA, g.conv)
	var item, conv uuid.UUID
	if err := g.owner.QueryRow(g.ctx, `SELECT id, conversation_id FROM hub_inbox_items WHERE conversation_id = $1`, g.conv).Scan(&item, &conv); err != nil {
		t.Fatal(err)
	}
	var plan []string
	err := platformdb.WithTenantSession(g.ctx, g.app, agent, false, func(ctx context.Context) error {
		q := platformdb.QuerierFromContext(ctx, g.app)
		_, _ = q.Exec(ctx, `SELECT set_config('jit', 'off', true)`) // as the Hub's handler does for its page
		for run := 0; run < 2; run++ {                              // the second run is the warm one; it is the one recorded
			plan = nil
			rows, err := q.Query(ctx, "EXPLAIN (ANALYZE, COSTS OFF) "+adapters.InboxGroupOpsRowsSQLForTest,
				[]uuid.UUID{item}, []uuid.UUID{tenantA}, []uuid.UUID{conv}, agent, time.Now().Add(-24*time.Hour), []bool{true}, []bool{true})
			if err != nil {
				return err
			}
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					rows.Close()
					return err
				}
				plan = append(plan, line)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan) == 0 {
		t.Fatal("no plan")
	}
	// only the head and the timing are logged: the nodes under the RLS policies are long and say the same thing
	var head []string
	for _, l := range plan {
		if strings.Contains(l, "Index Scan using idx_messages") || strings.Contains(l, "Planning Time") || strings.Contains(l, "Execution Time") || strings.Contains(l, "Nested Loop") && len(head) < 3 {
			head = append(head, strings.TrimSpace(l))
		}
	}
	t.Logf("EXPLAIN (warm, JIT off) of the Hub list's per-row query, 1 item with 300 messages:\n%s", strings.Join(head, "\n"))
}

// F8/B1 on the Hub's doors: an agent acting for the company, inside the contract's scope, opens a subject of the group WITHOUT a service session; the real person is the creator
// (case and audit); without service.create in the grant, with a revoked grant, with the switch OFF or in another company nothing is created.
func TestF8HubDelegateOpensASubjectWithoutASession(t *testing.T) {
	g := newGroupConvWorld(t)
	w := g.world
	g.queueScope("A", g.queue1["A"])
	g.ceiling("A", groupKeys...)
	agent := g.hubAgent("f8-subject")
	grant := g.grant(agent, "A")
	g.grantKeys(grant, groupKeys...)
	tenantA := w.tenant["A"]
	tenancyadapters.EnableDelegatedServing(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false) })
	setFlag := func(on bool) {
		g.exec(`INSERT INTO tenant_entitlements(tenant_id, capability, enabled) VALUES ($1,'group_case_subjects',$2) ON CONFLICT (tenant_id, capability) DO UPDATE SET enabled = EXCLUDED.enabled`, tenantA, on)
	}
	setFlag(true)
	m1, m2 := uuid.New(), uuid.New()
	for _, m := range []uuid.UUID{m1, m2} {
		g.exec(`INSERT INTO messages(id,tenant_id,conversation_id,direction,message_type,body,status,created_at) VALUES ($1,$2,$3,'inbound','text','x','received', now() - interval '1 hour')`, m, tenantA, g.conv)
	}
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
	caseSvc, _, _ := servicectxadapters.Build(g.app, servicectxadapters.Options{})
	subjects := grouptriageadapters.NewSubjectsHandler(grouptriageapplication.NewSubjectService(grouptriageadapters.NewStore(g.app), auditadapters.NewPostgresAuditEventRepository(g.app)).
		WithCaseOpener(grouptriageadapters.NewCaseOpener(caseSvc)))
	const c = "/api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}"
	mux := http.NewServeMux()
	mux.Handle("POST "+c+"/subjects", tenancyadapters.Delegable("service.create", who(session(http.HandlerFunc(subjects.Create)))))
	mux.Handle("GET "+c+"/subjects", tenancyadapters.Delegable("conversation.read", who(session(http.HandlerFunc(subjects.List)))))
	hub := "hub:" + g.hub.String()
	post := func(tenant uuid.UUID, body, key string) (int, string) {
		req := httptest.NewRequest("POST", "/api/v1/tenants/"+tenant.String()+"/inbox/conversations/"+g.conv.String()+"/subjects", strings.NewReader(body))
		req.Header.Set("X-Test-User", agent.String())
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Omnira-Acting-As", hub)
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	body := `{"title":"Link do cliente caiu","origin_message_id":"` + m1.String() + `","evidence_message_ids":["` + m2.String() + `"]}`
	before := w.count(`SELECT count(*) FROM service_cases WHERE conversation_id = $1`, g.conv)

	code, out := post(tenantA, body, "f8-hub-subject-1")
	var sub struct {
		ID            uuid.UUID `json:"id"`
		EvidenceCount int       `json:"evidence_count"`
	}
	if code != 201 || json.Unmarshal([]byte(out), &sub) != nil || sub.EvidenceCount != 2 {
		t.Fatalf("delegated create = %d %s", code, out)
	}
	if n := w.count(`SELECT count(*) FROM service_cases WHERE id = $1 AND conversation_id = $2 AND origin_session_id IS NULL AND created_by_user_id = $3`, sub.ID, g.conv, agent); n != 1 {
		t.Fatalf("the case must be tied to the conversation, with no session, created by the real person: %d", n)
	}
	if n := w.auditActor("group.subject_created", agent); n != 1 {
		t.Fatalf("audit events of the agent: %d", n)
	}
	if code, out := post(tenantA, body, "f8-hub-subject-1"); code != 200 || !strings.Contains(out, sub.ID.String()) {
		t.Fatalf("replay = %d %s", code, out)
	}
	if code, out := post(tenantA, `{"title":"x"}`, ""); code != 201 {
		t.Fatalf("without evidence (service.create alone is enough for the occurrence) = %d %s", code, out)
	}
	if n := w.count(`SELECT count(*) FROM service_cases WHERE conversation_id = $1`, g.conv); n != before+2 {
		t.Fatalf("cases of the conversation: %d, want %d", n, before+2)
	}
	// the list of subjects (F5) shows the new ones to the delegate
	req := httptest.NewRequest("GET", "/api/v1/tenants/"+tenantA.String()+"/inbox/conversations/"+g.conv.String()+"/subjects?status=all", nil)
	req.Header.Set("X-Test-User", agent.String())
	req.Header.Set("X-Omnira-Acting-As", hub)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), sub.ID.String()) {
		t.Fatalf("the F5 list does not show the subject: %d %s", rec.Code, rec.Body.String())
	}

	t.Run("nothing is created without the right", func(t *testing.T) {
		n0 := w.count(`SELECT count(*) FROM service_cases WHERE tenant_id = $1`, tenantA)
		g.grantKeys(grant, "conversation.read", "group.read", "service.read", "service.update") // no service.create
		if code, _ := post(tenantA, `{"title":"sem chave"}`, ""); code < 400 {
			t.Fatalf("without service.create = %d", code)
		}
		g.grantKeys(grant, groupKeys...)
		setFlag(false)
		if code, _ := post(tenantA, `{"title":"flag desligada"}`, ""); code != 403 {
			t.Fatalf("switch off = %d, want 403", code)
		}
		setFlag(true)
		if code, _ := post(w.tenant["B"], `{"title":"outra empresa"}`, ""); code < 400 {
			t.Fatalf("another company = %d", code)
		}
		if code, _ := post(tenantA, `{"title":"mensagem de fora","origin_message_id":"`+uuid.NewString()+`"}`, ""); code < 400 {
			t.Fatalf("an unknown message = %d", code)
		}
		g.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, grant)
		if code, _ := post(tenantA, `{"title":"grant revogado"}`, ""); code < 400 {
			t.Fatalf("revoked grant = %d", code)
		}
		if n := w.count(`SELECT count(*) FROM service_cases WHERE tenant_id = $1`, tenantA); n != n0 {
			t.Fatalf("cases changed from %d to %d while the agent had no right", n0, n)
		}
	})
}
