package adapters_test

// Group-operations F1 on the Hub's doors: with the company's group_lifecycle_policy ON, a Hub agent (acting on the instance's routes, and on the Hub's own tab)
// cannot assume, release, transfer or finalize a GROUP conversation (409 group_session_operation_not_allowed), still answers it, and what already exists is
// untouched. The switch of the company is read in a system session (the delegate cannot read it). Another company's switch never counts.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	attendanceadapters "github.com/omnira/omnira/internal/attendance/adapters"
	attendanceapplication "github.com/omnira/omnira/internal/attendance/application"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	cc "github.com/omnira/omnira/internal/conversationcontrol"
	"github.com/omnira/omnira/internal/entitlements"
	hubadapters "github.com/omnira/omnira/internal/hub/adapters"
	"github.com/omnira/omnira/internal/hub/provisioning"
	"github.com/omnira/omnira/internal/platform/authn"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
)

func TestGroupLifecyclePolicyOnTheHubDoors(t *testing.T) {
	g := newGroupConvWorld(t)
	g.readyGroupLine()
	api := g.writesAPI(t)
	tab := newHubAPI(t, g.world)
	g.queueScope("A", g.queue1["A"])
	withFin := append(append([]string{}, provisioning.ServingPresets["completo"]...), "group.read", "conversation.finalize", "conversation.transfer")
	g.ceiling("A", withFin...)
	agent := g.hubAgent("f1-writer")
	colleague := g.hubAgent("f1-colleague")
	grant := g.grantReply(agent, "A")
	g.grantKeys(grant, withFin...)
	g.grantReply(colleague, "A")
	hub := "hub:" + g.hub.String()
	_, err := g.owner.Exec(g.ctx, `INSERT INTO hub_inbox_items (hub_id, tenant_id, conversation_id, queue_id) VALUES ($1,$2,$3,$4)`, g.hub, g.tenant["A"], g.conv, g.queue1["A"])
	g.must(err)
	flag := func(tenantKey string, on bool) {
		g.must(func() error {
			_, err := g.owner.Exec(g.ctx, `INSERT INTO tenant_entitlements(tenant_id, capability, enabled) VALUES ($1,$2,$3)
			   ON CONFLICT (tenant_id, capability) DO UPDATE SET enabled = EXCLUDED.enabled`, g.tenant[tenantKey], entitlements.GroupLifecyclePolicy, on)
			return err
		}())
	}
	status := func() string { return g.ownerOne(`SELECT status FROM conversations WHERE id = $1`, g.conv) }
	problem := func(name string, code int, body string, op string) {
		t.Helper()
		if code != http.StatusConflict || !strings.Contains(body, cc.ProblemCode) || !strings.Contains(body, `"operation":"`+op+`"`) {
			t.Errorf("%s = %d %s, want 409 %s (%s)", name, code, body, cc.ProblemCode, op)
		}
	}

	// the delegated finalize route, as in the G4 test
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
	dw := hubadapters.NewDelegatedWrites(g.app)
	orig := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { rw.WriteHeader(http.StatusNoContent) })
	const t0 = "/api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}"
	mux.Handle("POST "+t0+"/unassign", tenancyadapters.Delegable("conversation.claim", who(session(dw.Release(orig)))))
	mux.Handle("POST "+t0+"/transfer", tenancyadapters.Delegable("conversation.transfer", who(session(dw.Transfer(orig)))))
	acting := func(action, body string) (int, string) {
		req := httptest.NewRequest("POST", "/api/v1/tenants/"+g.tenant["A"].String()+"/inbox/conversations/"+g.conv.String()+"/"+action, strings.NewReader(body))
		req.Header.Set("X-Test-User", agent.String())
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Omnira-Acting-As", hub)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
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

	// switch OFF (the default): the agent assumes the group as before; this is the "legacy" hold the policy must not touch
	if code, body, _ := api.post(agent, "A", "G", "assign", `{}`, hub, nil); code != 200 {
		t.Fatalf("flag off: claim %d %s", code, body)
	}
	held := g.assignee("G")
	if held == nil || *held != agent {
		t.Fatalf("fixture: assignee %v", held)
	}

	// switch ON for tenant B only: A is untouched
	flag("B", true)
	if code, body, _ := api.post(agent, "A", "G", "assign", `{}`, hub, nil); code != 200 {
		t.Fatalf("B's switch affected A: %d %s", code, body)
	}

	// switch ON for A
	flag("A", true)
	t.Run("instance routes, acting for the hub", func(t *testing.T) {
		code, body, _ := api.post(agent, "A", "G", "assign", `{}`, hub, nil)
		problem("assign", code, body, "claim")
		code, body = acting("unassign", `{}`)
		problem("unassign", code, body, "release")
		code, body = acting("transfer", `{"target_user_id":"`+colleague.String()+`"}`)
		problem("transfer", code, body, "transfer")
		code, body = finalize()
		problem("finalize", code, body, "finalize")
	})
	t.Run("the Hub's own tab", func(t *testing.T) {
		code, body, _ := tab.post(agent, g.hub, g.itemID("G"), "claim", map[string]any{"expected_tenant_id": g.tenant["A"]}, nil)
		problem("claim", code, body, "claim")
		code, body = tab.transfer(agent, "G", "A", &colleague)
		problem("transfer", code, body, "transfer")
		code, body = tab.transfer(agent, "G", "A", nil)
		problem("give back to the queue", code, body, "release")
	})
	t.Run("nothing changed and the group is still answered", func(t *testing.T) {
		if h := g.assignee("G"); h == nil || *h != agent || status() != "open" {
			t.Fatalf("the legacy hold changed: %v %s", h, status())
		}
		before := g.outbound("G")
		if code, body, _ := tab.reply(agent, "G", "A", "Pelo Hub", "f1-tab-reply-01"); code != 202 && code != 200 {
			t.Fatalf("tab reply: %d %s", code, body)
		}
		if code, body, _ := api.post(agent, "A", "G", "messages", `{"text":"Pela instância"}`, hub, map[string]string{"Idempotency-Key": "f1-reply-0001"}); code != 202 {
			t.Fatalf("acting reply: %d %s", code, body)
		}
		if g.outbound("G") != before+2 {
			t.Fatalf("outbound %d -> %d", before, g.outbound("G"))
		}
	})
	t.Run("a private conversation of the same company is not affected", func(t *testing.T) {
		if code, body, _ := api.post(agent, "A", "A", "assign", `{}`, hub, nil); code >= 500 || strings.Contains(body, cc.ProblemCode) {
			t.Fatalf("private conversation: %d %s", code, body)
		}
	})

	// switch OFF again: the same doors work as before
	flag("A", false)
	if code, body := finalize(); code != 200 || status() != "closed" {
		t.Fatalf("flag off again: finalize %d %s (%s)", code, body, status())
	}
}
