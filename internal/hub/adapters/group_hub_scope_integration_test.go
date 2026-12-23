package adapters_test

// ADR-0062 G4 (migration 000217) on a real PostgreSQL with the application's role: a Hub agent attends a company's WhatsApp GROUP conversations only
// inside an explicit group scope = the key group.read in the contract's ceiling AND in the person's live grant, and the contract's existing queue scope.
// What must hold:
//   - in scope: the delegate (acting, and on the Hub's own tab) reads the group conversation and what hangs from it, claims, answers and finalizes it
//     through the reviewed write paths (finalize only with conversation.finalize in both), and opens/handles its demands;
//   - out of scope (another queue), a grant without group.read, a ceiling without group.read (the grant claiming it changes nothing), a revoked or an
//     expired grant, and tenant B: nothing;
//   - group.manage never becomes delegable (not through hubctl, not by writing it into a ceiling and a grant), and every direct write stays refused;
//   - a member of the company is judged by their membership only: a hub grant never adds groups to the member's own inbox;
//   - the Hub projection carries a group conversation only for a hub whose contract delegates group.read, and shows it only to who holds it through
//     that hub, inside the contract's queues.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	attendanceadapters "github.com/omnira/omnira/internal/attendance/adapters"
	attendanceapplication "github.com/omnira/omnira/internal/attendance/application"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	groupsadapters "github.com/omnira/omnira/internal/groups/adapters"
	hubadapters "github.com/omnira/omnira/internal/hub/adapters"
	"github.com/omnira/omnira/internal/hub/provisioning"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	servicectxadapters "github.com/omnira/omnira/internal/servicectx/adapters"
	servicectxapplication "github.com/omnira/omnira/internal/servicectx/application"
	servicectxdomain "github.com/omnira/omnira/internal/servicectx/domain"
	servicectxports "github.com/omnira/omnira/internal/servicectx/ports"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// groupKeys is the smallest serving set that opens groups: reading conversations, the group key, and the service keys the demands need.
var groupKeys = []string{"conversation.read", "group.read", "service.read", "service.create", "service.update"}

// readyGroupLine makes the group conversation's line a live WAHA text line (the composer's group rules need it) and records it as conv["G"].
func (g *groupConvWorld) readyGroupLine() {
	g.exec(`UPDATE channel_connections SET capabilities = '["text"]' WHERE id = $1`, g.conn)
	g.world.conv["G"] = g.conv
}

// groupConvVisible: does the user see the group conversation, optionally acting for the hub on A?
func (g *groupConvWorld) groupConvVisible(user uuid.UUID, acting bool) (conv, waGroup bool) {
	g.t.Helper()
	g.inSession(user, func(ctx context.Context, q platformdb.Querier) {
		if acting && !g.enter(ctx, q, user, "A") {
			return
		}
		g.must(q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM conversations WHERE id = $1)`, g.conv).Scan(&conv))
		g.must(q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wa_groups WHERE id = $1)`, g.group).Scan(&waGroup))
	})
	return
}

func TestG4GroupScopeInTheDatabase(t *testing.T) {
	g := newGroupConvWorld(t)
	g.queueScope("A", g.queue1["A"]) // the contract covers the group conversation's queue
	g.ceiling("A", groupKeys...)
	agent := g.hubAgent("g4-delegate")
	grant := g.grant(agent, "A")
	g.grantKeys(grant, groupKeys...)
	reset := func() {
		g.queueScope("A", g.queue1["A"])
		g.ceiling("A", groupKeys...)
		g.grantKeys(grant, groupKeys...)
		g.exec(`UPDATE effective_access_grants SET status = 'active', valid_until = NULL WHERE id = $1`, grant)
	}

	t.Run("in scope: acting, the whole group world of A; on the Hub tab, the conversation", func(t *testing.T) {
		reset()
		if s := g.seen(agent, true); s != (groupSeen{1, 1, 1, 1, 1, 1, 1, 1}) {
			t.Fatalf("acting with group.read in scope: %+v", s)
		}
		if conv, wg := g.groupConvVisible(agent, true); !conv || !wg {
			t.Fatalf("acting: conversation %v, wa_groups row %v (want both)", conv, wg)
		}
		if conv, wg := g.groupConvVisible(agent, false); !conv || wg {
			t.Fatalf("Hub tab: conversation %v (want true), wa_groups row %v (want false: the row is read only in the delegated context)", conv, wg)
		}
	})

	t.Run("out of scope, without the key in the grant or in the ceiling, revoked, expired: nothing", func(t *testing.T) {
		for _, c := range []struct {
			name   string
			change func()
		}{
			{"the contract covers another queue", func() { g.queueScope("A", g.queue2["A"]) }},
			{"the grant does not hold group.read", func() { g.grantKeys(grant, "conversation.read", "service.read") }},
			{"the ceiling does not hold group.read (the grant claims it)", func() { g.ceiling("A", "conversation.read", "service.read", "service.create", "service.update") }},
			{"the grant is revoked", func() { g.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, grant) }},
			{"the grant expired", func() {
				g.exec(`UPDATE effective_access_grants SET valid_until = now() - interval '1 minute' WHERE id = $1`, grant)
			}},
		} {
			reset()
			c.change()
			for _, acting := range []bool{true, false} {
				if conv, wg := g.groupConvVisible(agent, acting); conv || wg {
					t.Errorf("%s (acting=%v): conversation %v, wa_groups row %v", c.name, acting, conv, wg)
				}
			}
			if s := g.seen(agent, false); s.conv != 0 || s.sessions != 0 || s.cases != 0 || s.tasks != 0 || s.events != 0 {
				t.Errorf("%s, Hub tab: %+v", c.name, s)
			}
		}
		reset()
	})

	t.Run("tenant B never: not its group conversation, not by acting for A", func(t *testing.T) {
		reset()
		convB := uuid.New()
		g.sys(func(ctx context.Context, q platformdb.Querier) {
			_, err := q.Exec(ctx, `INSERT INTO conversations (id, tenant_id, wa_group_id, conversation_kind, title, queue_id) VALUES ($1,$2,$3,'group','B',$4)`,
				convB, g.tenant["B"], g.groupB, g.queue1["B"])
			g.must(err)
		})
		for _, acting := range []bool{true, false} {
			var n int
			g.inSession(agent, func(ctx context.Context, q platformdb.Querier) {
				if acting && !g.enter(ctx, q, agent, "A") {
					t.Fatal("could not enter")
				}
				g.must(q.QueryRow(ctx, `SELECT count(*) FROM conversations WHERE tenant_id = $1 AND wa_group_id IS NOT NULL`, g.tenant["B"]).Scan(&n))
			})
			if n != 0 {
				t.Errorf("acting=%v: %d group conversations of B", acting, n)
			}
		}
	})

	t.Run("group.manage is never delegable: not through hubctl, not written straight into the ceiling and the grant", func(t *testing.T) {
		reset()
		svc := g.provisioner(t)
		if err := svc.SetCeiling(g.ctx, g.hub, g.tenant["A"], []string{"conversation.read", "group.read", "group.manage"}); err == nil {
			t.Error("SetCeiling accepted group.manage")
		}
		if err := svc.SetCeiling(g.ctx, g.hub, g.tenant["A"], []string{"conversation.read", "group.ai.configure"}); err == nil {
			t.Error("SetCeiling accepted a group.ai key")
		}
		if err := svc.SetServing(g.ctx, g.hub, g.tenant["A"], agent, []string{"group.read"}); err == nil {
			t.Error("SetServing accepted group.read without conversation.read")
		}
		all := append(append([]string{}, groupKeys...), "group.manage", "group.ai.configure")
		g.ceiling("A", all...)
		g.grantKeys(grant, all...)
		for _, k := range g.delegated(agent, "A") {
			if strings.HasPrefix(k, "group.") && k != "group.read" {
				t.Errorf("delegated_permissions carries %s", k)
			}
		}
		g.inSession(agent, func(ctx context.Context, q platformdb.Querier) {
			if !g.enter(ctx, q, agent, "A") {
				t.Fatal("could not enter")
			}
			if g.hasPerm(ctx, q, agent, "A", "group.manage") {
				t.Error("actor_has_permission(group.manage) is true while acting")
			}
		})
		reset()
	})

	t.Run("every direct write by the delegate stays refused", func(t *testing.T) {
		reset()
		g.inSession(agent, func(ctx context.Context, q platformdb.Querier) {
			if !g.enter(ctx, q, agent, "A") {
				t.Fatal("could not enter")
			}
			for _, sql := range []string{
				`UPDATE conversations SET title = 'x' WHERE id = $1`,
				`UPDATE wa_groups SET name = 'x' WHERE id = (SELECT wa_group_id FROM conversations WHERE id = $1)`,
				`DELETE FROM conversations WHERE id = $1`,
			} {
				if err := g.try(ctx, q, sql, g.conv); err == nil {
					var n int
					g.must(q.QueryRow(ctx, `SELECT count(*) FROM conversations WHERE id = $1 AND title = 'Grupo do cliente'`, g.conv).Scan(&n))
					if n != 1 {
						t.Errorf("%s changed the group conversation", sql)
					}
				}
			}
			if err := g.try(ctx, q, `INSERT INTO messages (tenant_id, conversation_id, direction, body) VALUES ($1,$2,'outbound','x')`, g.tenant["A"], g.conv); pgErrCode(err) != "42501" {
				t.Errorf("direct message insert: want 42501, got %v", err)
			}
		})
		if n := g.count(`SELECT count(*) FROM wa_groups WHERE id = $1 AND name = 'Grupo do cliente'`, g.group); n != 1 {
			t.Error("the delegate renamed the group")
		}
	})

	t.Run("a member is judged by the membership only; acting, by the grant only", func(t *testing.T) {
		reset()
		member := g.hubAgent("g4-member-no-groups")
		noGroups := g.memberWithoutGroups("A") // a custom role without group.read: the same role for this hub agent
		g.exec(`INSERT INTO memberships (tenant_id, user_id, role_id) SELECT tenant_id, $2, role_id FROM memberships WHERE user_id = $1`, noGroups, member)
		mg := g.grant(member, "A")
		g.grantKeys(mg, groupKeys...)
		if conv, _ := g.groupConvVisible(member, false); conv {
			t.Error("a member without group.read sees the group in their own inbox because of a hub grant")
		}
		if conv, _ := g.groupConvVisible(member, true); !conv {
			t.Error("the same person acting for the hub (group.read in scope) does not see it")
		}
		g.grantKeys(mg, "conversation.read", "service.read")
		agentMember := g.hubAgent("g4-agent-member")
		g.directMember(agentMember, "A") // tenant_agent: group.read on the membership
		g.grantKeys(g.grant(agentMember, "A"), "conversation.read", "service.read")
		if conv, _ := g.groupConvVisible(agentMember, false); !conv {
			t.Error("a tenant_agent member lost the group in their own inbox")
		}
		if conv, _ := g.groupConvVisible(agentMember, true); conv {
			t.Error("acting for a hub whose grant lacks group.read, the membership's group.read leaked into the delegated context")
		}
	})

	t.Run("the Hub projection: only for a hub that delegates group.read, shown only through it and inside its queues", func(t *testing.T) {
		reset()
		insert := func() error {
			_, err := g.owner.Exec(g.ctx, `INSERT INTO hub_inbox_items (hub_id, tenant_id, conversation_id, queue_id, in_group_conversation) VALUES ($1,$2,$3,$4,false)
				ON CONFLICT DO NOTHING`, g.hub, g.tenant["A"], g.conv, g.queue1["A"])
			return err
		}
		g.ceiling("A", "conversation.read", "service.read")
		if err := insert(); pgErrCode(err) != "42501" {
			t.Fatalf("a group item for a hub whose contract does not delegate group.read: want 42501, got %v", err)
		}
		g.ceiling("A", groupKeys...)
		g.must(insert())
		if n := g.count(`SELECT count(*) FROM hub_inbox_items WHERE conversation_id = $1 AND in_group_conversation`, g.conv); n != 1 {
			t.Fatalf("the item's group flag is not derived from the conversation (the writer said false): %d", n)
		}
		item := func() int {
			return g.n(agent, `SELECT count(*) FROM hub_inbox_items WHERE conversation_id = $1`, g.conv)
		}
		if item() != 1 {
			t.Fatal("the delegate with group.read does not see the group item")
		}
		g.grantKeys(grant, "conversation.read", "service.read")
		if item() != 0 {
			t.Error("the item is visible without group.read in the grant")
		}
		reset()
		g.queueScope("A", g.queue2["A"])
		if item() != 0 {
			t.Error("the item is visible outside the contract's queues")
		}
		reset()
		other := g.hubAgent("g4-plain")
		g.grantKeys(g.grant(other, "A"), "conversation.read")
		if n := g.n(other, `SELECT count(*) FROM hub_inbox_items WHERE conversation_id = $1`, g.conv); n != 0 {
			t.Error("a colleague of the same hub without group.read sees the group item")
		}
		if n := g.n(other, `SELECT count(*) FROM hub_inbox_items WHERE conversation_id = $1`, g.conv0()); n != 1 {
			t.Error("the colleague lost the ordinary item")
		}
	})
}

// The write paths, through the instance's own routes (acting) and through the Hub's own tab: claim, answer (a WAHA group line, nothing leaves: the
// outbound row is the proof) and finalize (only with conversation.finalize in both the ceiling and the grant).
func TestG4DelegateClaimsAnswersAndFinalizesAGroup(t *testing.T) {
	g := newGroupConvWorld(t)
	g.readyGroupLine()
	api := g.writesAPI(t)
	g.queueScope("A", g.queue1["A"])
	keys := append(append([]string{}, provisioning.ServingPresets["completo"]...), "group.read")
	g.ceiling("A", keys...)
	agent := g.hubAgent("g4-writer")
	grant := g.grantReply(agent, "A")
	g.grantKeys(grant, keys...)
	hub := "hub:" + g.hub.String()
	// the projection the worker writes for a hub whose contract delegates group.read (the delegated write path finds the conversation through it)
	_, err := g.owner.Exec(g.ctx, `INSERT INTO hub_inbox_items (hub_id, tenant_id, conversation_id, queue_id) VALUES ($1,$2,$3,$4)`, g.hub, g.tenant["A"], g.conv, g.queue1["A"])
	g.must(err)

	t.Run("without group.read in the grant: no claim, no answer", func(t *testing.T) {
		g.grantKeys(grant, provisioning.ServingPresets["completo"]...)
		defer g.grantKeys(grant, keys...)
		if code, _, _ := api.post(agent, "A", "G", "assign", `{}`, hub, nil); code < 400 {
			t.Errorf("claim: %d", code)
		}
		if code, _, _ := api.post(agent, "A", "G", "messages", `{"text":"oi"}`, hub, map[string]string{"Idempotency-Key": "g4-nokey-0001"}); code < 400 {
			t.Errorf("reply: %d", code)
		}
		if g.assignee("G") != nil || g.outbound("G") != 0 {
			t.Fatal("something was written")
		}
	})

	t.Run("outside the contract's queues: no claim", func(t *testing.T) {
		g.queueScope("A", g.queue2["A"])
		defer g.queueScope("A", g.queue1["A"])
		if code, _, _ := api.post(agent, "A", "G", "assign", `{}`, hub, nil); code < 400 {
			t.Errorf("claim: %d", code)
		}
		if g.assignee("G") != nil {
			t.Fatal("claimed outside the scope")
		}
	})

	t.Run("in scope, nobody holds the group: the answer goes out and claims nothing", func(t *testing.T) {
		tab := newHubAPI(t, g.world)
		if code, body, _ := tab.reply(agent, "G", "A", "Sem assumir", "g4-shared-0001"); code != 202 && code != 200 {
			t.Fatalf("tab reply: %d %s", code, body)
		}
		if code, body, _ := api.post(agent, "A", "G", "messages", `{"text":"Também sem assumir"}`, hub, map[string]string{"Idempotency-Key": "g4-shared-0002"}); code != 202 {
			t.Fatalf("reply: %d %s", code, body)
		}
		if g.assignee("G") != nil || g.outbound("G") != 2 {
			t.Fatalf("assignee %v, outbound %d", g.assignee("G"), g.outbound("G"))
		}
		if code, body := tab.open(agent, g.hub, g.itemID("G")); code != 200 || !strings.Contains(body, `"group":true`) {
			t.Fatalf("the item does not say it is a group: %d %s", code, body)
		}
	})

	t.Run("in scope: claim and answer, the answer goes to the group's line", func(t *testing.T) {
		if code, body, _ := api.post(agent, "A", "G", "assign", `{}`, hub, nil); code != 200 {
			t.Fatalf("claim: %d %s", code, body)
		}
		if got := g.assignee("G"); got == nil || *got != agent {
			t.Fatalf("assignee = %v", got)
		}
		code, body, _ := api.post(agent, "A", "G", "messages", `{"text":"Bom dia, grupo"}`, hub, map[string]string{"Idempotency-Key": "g4-reply-0001"})
		if code != 202 || !strings.Contains(body, `"direction":"outbound"`) {
			t.Fatalf("reply: %d %s", code, body)
		}
		if n := g.count(`SELECT count(*) FROM messages WHERE conversation_id = $1 AND direction = 'outbound' AND in_group_conversation`, g.conv); n != 3 {
			t.Fatalf("outbound group messages = %d", n)
		}
		if api.original.Load() != 0 {
			t.Error("the member's handler ran for a delegated request")
		}
	})

	t.Run("the Hub's own tab: the item is listed, opened, and answered only with group.read", func(t *testing.T) {
		tab := newHubAPI(t, g.world)
		item := g.itemID("G")
		if code, body := tab.open(agent, g.hub, item); code != 200 {
			t.Fatalf("open: %d %s", code, body)
		}
		code, body, _ := tab.reply(agent, "G", "A", "Pelo Hub", "g4-tab-reply-01")
		if code != 202 && code != 200 {
			t.Fatalf("tab reply: %d %s", code, body)
		}
		g.grantKeys(grant, provisioning.ServingPresets["completo"]...)
		if code, _ := tab.open(agent, g.hub, item); code != 404 {
			t.Errorf("open without group.read: %d, want 404", code)
		}
		before := g.outbound("G")
		if code, _, _ := tab.reply(agent, "G", "A", "de novo", "g4-tab-reply-02"); code < 400 {
			t.Errorf("tab reply without group.read: %d", code)
		}
		if g.outbound("G") != before {
			t.Error("a refused tab reply wrote a message")
		}
		g.grantKeys(grant, keys...)
	})

	t.Run("finalize needs conversation.finalize in both; then it closes the group conversation", func(t *testing.T) {
		svc := attendanceapplication.NewService(attendanceadapters.NewPostgresRepository(g.app), attendanceadapters.NewAuthorizer(g.app),
			attendanceadapters.NewAuditor(auditadapters.NewPostgresAuditEventRepository(g.app)))
		handler := attendanceadapters.NewHandler(svc).WithDelegatedFinalize(hubadapters.NewDelegatedWrites(g.app).WithAttendance(svc).Finalize)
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
		mux := http.NewServeMux()
		handler.Routes(mux, func(fn http.HandlerFunc) http.Handler { return who(session(fn)) })
		finalize := func() (int, string) {
			req := httptest.NewRequest("POST", "/api/v1/tenants/"+g.tenant["A"].String()+"/inbox/conversations/"+g.conv.String()+"/finalize",
				strings.NewReader(`{"reason":"resolved","summary":"Demanda do grupo atendida."}`))
			req.Header.Set("X-Test-User", agent.String())
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Omnira-Acting-As", hub)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			return rec.Code, rec.Body.String()
		}
		status := func() string { return g.ownerOne(`SELECT status FROM conversations WHERE id = $1`, g.conv) }
		withFin := append(append([]string{}, keys...), "conversation.finalize")
		g.grantKeys(grant, withFin...) // the grant holds it, the ceiling does not
		if code, _ := finalize(); code != 403 && code != 404 {
			t.Errorf("finalize without the key in the ceiling: %d", code)
		}
		g.ceiling("A", withFin...)
		g.grantKeys(grant, keys...) // the ceiling holds it, the grant does not
		if code, _ := finalize(); code != 403 && code != 404 {
			t.Errorf("finalize without the key in the grant: %d", code)
		}
		if status() == "closed" {
			t.Fatal("closed without the preset")
		}
		g.grantKeys(grant, withFin...)
		code, body := finalize()
		if code != 200 || status() != "closed" {
			t.Fatalf("finalize with the key in both: %d %s, status %s", code, body, status())
		}
		if got := g.ownerOne(`SELECT closed_by_user_id::text || '|' || source FROM conversation_closures WHERE conversation_id = $1`, g.conv); got != agent.String()+"|agent" {
			t.Errorf("closure = %q", got)
		}
	})
}

// ADR-0062 "Demandas no grupo" through the service module's own use cases, acting for the hub: with group.read in scope the delegate reads the group's
// attendance and adds and handles its demands; without it, nothing (the use cases answer not found, the rows stay as they were).
func TestG4DemandsOfAGroupThroughTheServiceModule(t *testing.T) {
	g := newGroupConvWorld(t)
	g.queueScope("A", g.queue1["A"])
	keys := []string{"conversation.read", "service.read", "service.create", "service.update", "service.close", "group.read"}
	g.ceiling("A", keys...)
	person := g.hubAgent("g4-demands")
	grant := g.grant(person, "A")
	g.grantKeys(grant, keys...)
	svc, _, _ := servicectxadapters.Build(g.app, servicectxadapters.Options{})
	a := g.tenant["A"]
	delegated := func(fn func(ctx context.Context) error) error {
		var out error
		g.inSession(person, func(ctx context.Context, q platformdb.Querier) {
			if !g.enter(ctx, q, person, "A") {
				t.Fatal("could not enter the delegated context")
			}
			tc := &tenancydomain.TenantContext{TenantID: a, ActorID: person, Source: tenancydomain.AccessSourceHubServe, HubID: &g.hub}
			out = fn(tenancydomain.WithTenantContext(ctx, tc))
			if out != nil {
				t.Logf("delegated call: %v", out)
			}
		})
		return out
	}

	if err := delegated(func(ctx context.Context) error {
		sess, _, err := svc.ForConversation(ctx, g.conv)
		if err == nil && (sess == nil || sess.ID != g.session) {
			return errors.New("not the group's session")
		}
		return err
	}); err != nil {
		t.Fatalf("reading the group's attendance: %v", err)
	}
	if err := delegated(func(ctx context.Context) error {
		_, err := svc.CreateTask(ctx, servicectxdomain.TaskOpenInput{Title: "Demanda pelo Hub", SessionID: &g.session})
		return err
	}); err != nil {
		t.Fatalf("adding a demand: %v", err)
	}
	// concluding a demand of the group (ADR-0062 "Tarefas pelo Hub", migration 000220): service.close in the grant AND the ceiling, inside the
	// contract's queues; never outside them
	complete := func() error {
		return delegated(func(ctx context.Context) error {
			q := platformdb.QuerierFromContext(ctx, g.app)
			_, err := q.Exec(ctx, "SAVEPOINT act")
			g.must(err)
			_, err = svc.ActTask(ctx, g.task, servicectxapplication.TaskComplete, "", 1)
			if err != nil {
				_, rerr := q.Exec(ctx, "ROLLBACK TO SAVEPOINT act")
				g.must(rerr)
			}
			return err
		})
	}
	g.queueScope("A", g.queue2["A"])
	if err := complete(); !errors.Is(err, servicectxdomain.ErrNotFound) {
		t.Fatalf("outside the contract's queues: want ErrNotFound, got %v", err)
	}
	g.queueScope("A", g.queue1["A"])
	g.ceiling("A", "conversation.read", "service.read", "service.create", "service.update", "group.read") // the grant still claims service.close
	if err := complete(); !errors.Is(err, servicectxdomain.ErrForbidden) {
		t.Fatalf("without service.close in the ceiling: want ErrForbidden, got %v", err)
	}
	g.ceiling("A", keys...)
	if err := complete(); err != nil {
		t.Fatalf("a delegate concludes a demand of the group: %v", err)
	}
	if got := g.ownerOne(`SELECT status || '|' || completed_by_user_id::text FROM service_tasks WHERE id = $1`, g.task); got != "done|"+person.String() {
		t.Fatalf("the demand = %s", got)
	}
	if n := g.count(`SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND actor_id = $2 AND action = 'service_task.status_changed' AND resource_id = $3
		AND metadata->>'via' = 'hub' AND metadata->>'hub_id' = $4`, a, person, g.task.String(), g.hub.String()); n != 1 {
		t.Fatalf("the completion is audited under the company, by the agent, through the hub: %d", n)
	}
	if n := g.count(`SELECT count(*) FROM service_tasks WHERE session_id = $1`, g.session); n != 2 {
		t.Fatalf("demands of the group = %d, want 2", n)
	}

	g.grantKeys(grant, "conversation.read", "service.read", "service.create", "service.update", "service.close")
	if err := delegated(func(ctx context.Context) error {
		_, _, err := svc.ForConversation(ctx, g.conv)
		return err
	}); !errors.Is(err, servicectxdomain.ErrNotFound) {
		t.Fatalf("without group.read, reading the attendance: want ErrNotFound, got %v", err)
	}
	if err := delegated(func(ctx context.Context) error {
		_, err := svc.CreateTask(ctx, servicectxdomain.TaskOpenInput{Title: "x", SessionID: &g.session})
		return err
	}); !errors.Is(err, servicectxdomain.ErrNotFound) {
		t.Fatalf("without group.read, adding a demand: want ErrNotFound, got %v", err)
	}
	if err := delegated(func(ctx context.Context) error {
		tasks, _, err := svc.ListTasks(ctx, servicectxports.TaskFilter{SessionID: &g.session})
		if err == nil && len(tasks) != 0 {
			return errors.New("listed the group's demands")
		}
		return err
	}); err != nil {
		t.Fatalf("without group.read, listing: %v", err)
	}
	if n := g.count(`SELECT count(*) FROM service_tasks WHERE session_id = $1`, g.session); n != 2 {
		t.Fatalf("demands changed without group.read: %d", n)
	}
}

// The company's group administration (the Groups tab: enable/exclude, delete history, observer AI, alert channel, purpose, company link, open
// attendance) stays the company's own: the real routes, mounted exactly as the server mounts them (not Delegable), refuse a delegate who holds
// group.read in scope, acting or not, and nothing changes.
func TestG4DelegateNeverReachesTheGroupAdministration(t *testing.T) {
	g := newGroupConvWorld(t)
	tenancyadapters.EnableDelegatedServing(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false) })
	g.queueScope("A", g.queue1["A"])
	all := append(append([]string{}, groupKeys...), "group.manage")
	g.ceiling("A", all...)
	agent := g.hubAgent("g4-admin-try")
	g.grantKeys(g.grantReply(agent, "A"), all...)
	h := groupsadapters.NewHandler(g.app, auditadapters.NewPostgresAuditEventRepository(g.app), nil).WithConversations(true)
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
	wrap := func(fn http.HandlerFunc) http.Handler { return who(session(fn)) }
	const base = "/api/v1/tenants/{tenant_id}/groups"
	mux := http.NewServeMux()
	mux.Handle("GET "+base, wrap(h.List))
	mux.Handle("PATCH "+base+"/{group_id}", wrap(h.SetEnabled))
	mux.Handle("GET "+base+"/{group_id}/messages", wrap(h.ListMessages))
	mux.Handle("DELETE "+base+"/{group_id}/messages", wrap(h.DeleteHistory))
	mux.Handle("PUT "+base+"/{group_id}/account", wrap(h.LinkAccount))
	mux.Handle("POST "+base+"/{group_id}/attendance", wrap(h.OpenAttendance))
	prefix := "/api/v1/tenants/" + g.tenant["A"].String() + "/groups"
	gid := g.group.String()
	for _, acting := range []string{"hub:" + g.hub.String(), ""} {
		for _, c := range []struct{ method, path, body string }{
			{"GET", prefix, ""},
			{"PATCH", prefix + "/" + gid, `{"enabled":false}`},
			{"GET", prefix + "/" + gid + "/messages", ""},
			{"DELETE", prefix + "/" + gid + "/messages", ""},
			{"PUT", prefix + "/" + gid + "/account", `{"account_id":"` + uuid.NewString() + `"}`},
			{"POST", prefix + "/" + gid + "/attendance", `{}`},
		} {
			req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
			req.Header.Set("X-Test-User", agent.String())
			req.Header.Set("Content-Type", "application/json")
			if acting != "" {
				req.Header.Set("X-Omnira-Acting-As", acting)
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code < 400 {
				t.Errorf("%s %s (acting %q): %d, want a refusal", c.method, c.path, acting, rec.Code)
			}
		}
	}
	if n := g.count(`SELECT count(*) FROM wa_groups WHERE id = $1 AND enabled AND account_id IS NULL`, g.group); n != 1 {
		t.Error("the group's administration changed")
	}
}
