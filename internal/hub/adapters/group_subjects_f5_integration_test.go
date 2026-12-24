package adapters_test

// Group-operations F5 on the Hub's doors: a Hub agent acting for the company reads the SUBJECTS of the group and ties messages to them inside the contract's scope
// (group.read + service.update), the real person is recorded, a missing key or a revoked grant stops it at the very next request, and the company's switch is its own.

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
	"github.com/omnira/omnira/internal/platform/authn"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
)

func TestF5GroupSubjectsOnTheHubDoors(t *testing.T) {
	g := newGroupConvWorld(t)
	w := g.world
	g.queueScope("A", g.queue1["A"])
	g.ceiling("A", groupKeys...)
	agent := g.hubAgent("f5-agent")
	grant := g.grant(agent, "A")
	g.grantKeys(grant, groupKeys...)
	tenantA := w.tenant["A"]
	tenancyadapters.EnableDelegatedServing(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false) })
	setFlag := func(on bool) {
		g.exec(`INSERT INTO tenant_entitlements(tenant_id, capability, enabled) VALUES ($1,'group_case_subjects',$2) ON CONFLICT (tenant_id, capability) DO UPDATE SET enabled = EXCLUDED.enabled`, tenantA, on)
	}
	setFlag(true)
	g.exec(`INSERT INTO tenant_entitlements(tenant_id, capability, enabled) VALUES ($1,'group_reply_obligations',true) ON CONFLICT (tenant_id, capability) DO UPDATE SET enabled = true`, tenantA)
	msg := func(ago string) uuid.UUID {
		id := uuid.New()
		g.exec(`INSERT INTO messages(id,tenant_id,conversation_id,direction,message_type,body,status,created_at) VALUES ($1,$2,$3,'inbound','text','x','received', now() - $4::interval)`, id, tenantA, g.conv, ago)
		return id
	}
	origin, evidence := msg("3 hours"), msg("2 hours")
	foreign := uuid.New()
	g.exec(`INSERT INTO messages(id,tenant_id,conversation_id,direction,message_type,body,status) VALUES ($1,$2,$3,'inbound','text','x','received')`, foreign, tenantA, w.conv["A"])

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
	subjects := grouptriageadapters.NewSubjectsHandler(grouptriageapplication.NewSubjectService(grouptriageadapters.NewStore(g.app), auditadapters.NewPostgresAuditEventRepository(g.app)))
	triage := grouptriageadapters.NewHandler(grouptriageapplication.NewService(grouptriageadapters.NewStore(g.app), auditadapters.NewPostgresAuditEventRepository(g.app)))
	const c = "/api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}"
	mux := http.NewServeMux()
	mux.Handle("GET "+c+"/subjects", tenancyadapters.Delegable("conversation.read", who(session(http.HandlerFunc(subjects.List)))))
	mux.Handle("GET "+c+"/subjects/{case_id}", tenancyadapters.Delegable("conversation.read", who(session(http.HandlerFunc(subjects.Get)))))
	mux.Handle("POST "+c+"/subjects/{case_id}/evidence", tenancyadapters.Delegable("service.update", who(session(http.HandlerFunc(subjects.AddEvidence)))))
	mux.Handle("DELETE "+c+"/subjects/{case_id}/evidence/{message_id}", tenancyadapters.Delegable("service.update", who(session(http.HandlerFunc(subjects.RemoveEvidence)))))
	mux.Handle("GET "+c+"/messages/{message_id}/subjects", tenancyadapters.Delegable("conversation.read", who(session(http.HandlerFunc(subjects.OfMessage)))))
	mux.Handle("POST "+c+"/reply-obligations", tenancyadapters.Delegable("service.create", who(session(http.HandlerFunc(triage.Create)))))
	hub := "hub:" + g.hub.String()
	call := func(user, tenant uuid.UUID, method, path, body string) (int, string) {
		req := httptest.NewRequest(method, "/api/v1/tenants/"+tenant.String()+"/inbox/conversations/"+g.conv.String()+path, strings.NewReader(body))
		req.Header.Set("X-Test-User", user.String())
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Omnira-Acting-As", hub)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	cs := g.caseID.String()
	add := func(user uuid.UUID, msgID uuid.UUID, rel string) (int, string) {
		return call(user, tenantA, "POST", "/subjects/"+cs+"/evidence", `{"message_id":"`+msgID.String()+`","relation":"`+rel+`"}`)
	}

	t.Run("a delegated agent reads and ties evidence: the real person is recorded", func(t *testing.T) {
		code, body := call(agent, tenantA, "GET", "/subjects?status=all", "")
		if code != 200 || !strings.Contains(body, cs) {
			t.Fatalf("delegated list = %d %s", code, body)
		}
		if code, body := add(agent, origin, "origin"); code != 201 || !strings.Contains(body, agent.String()) {
			t.Fatalf("delegated origin = %d %s", code, body)
		}
		if code, body := add(agent, evidence, "evidence"); code != 201 {
			t.Fatalf("delegated evidence = %d %s", code, body)
		}
		if n := w.auditActor("group.case_evidence_added", agent); n != 2 {
			t.Fatalf("audit events of the agent: %d", n)
		}
		if n := w.count(`SELECT count(*) FROM service_case_message_links WHERE created_by = $1`, agent); n != 2 {
			t.Fatalf("created_by is the real person: %d", n)
		}
		if code, body := call(agent, tenantA, "GET", "/messages/"+evidence.String()+"/subjects", ""); code != 200 || !strings.Contains(body, cs) {
			t.Fatalf("subjects of the message = %d %s", code, body)
		}
		// a message of another conversation of the same company is not evidence
		if code, _ := add(agent, foreign, "evidence"); code != 422 {
			t.Fatalf("a foreign message = %d, want 422", code)
		}
		// the obligation of F3 may link this conversation's occurrence
		if code, body := call(agent, tenantA, "POST", "/reply-obligations", `{"origin_message_id":"`+origin.String()+`","service_case_id":"`+cs+`"}`); code != 201 {
			t.Fatalf("delegated obligation tied to the occurrence = %d %s", code, body)
		}
	})

	t.Run("the SLA of a demand works for a delegate (policy read by the owner function)", func(t *testing.T) {
		g.exec(`INSERT INTO sla_policies (tenant_id, scope_kind, demand_seconds, risk_percent, counting) VALUES ($1,'tenant',3600,80,'wall')`, tenantA)
		code, body := call(agent, tenantA, "GET", "/subjects/"+cs, "")
		var out struct {
			Subject struct {
				SLA struct {
					State  string `json:"state"`
					Source string `json:"sla_origin_source"`
				} `json:"sla"`
			} `json:"subject"`
		}
		if code != 200 || json.Unmarshal([]byte(body), &out) != nil || out.Subject.SLA.State != "breached" || out.Subject.SLA.Source != "message" {
			t.Fatalf("delegated SLA (origin 3h ago, target 1h) = %d %s", code, body)
		}
	})

	t.Run("business counting for a delegate: the calendar is read or the SLA says it cannot be", func(t *testing.T) {
		cal := uuid.New()
		g.exec(`INSERT INTO calendars(id,tenant_id,name,timezone,kind,weekly) VALUES($1,$2,'Comercial','UTC','business','[{"day":"mon","intervals":[{"start":"09:00","end":"18:00"}]}]'::jsonb)`, cal, tenantA)
		g.exec(`UPDATE queues SET calendar_id=$2 WHERE id=$1`, w.queue1["A"], cal)
		g.exec(`UPDATE sla_policies SET counting='business' WHERE tenant_id=$1`, tenantA)
		code, body := call(agent, tenantA, "GET", "/subjects/"+cs, "")
		var out struct {
			Subject struct {
				SLA struct {
					State  string `json:"state"`
					Reason string `json:"reason"`
				} `json:"sla"`
			} `json:"subject"`
		}
		if code != 200 || json.Unmarshal([]byte(body), &out) != nil {
			t.Fatalf("delegated SLA with a calendar = %d %s", code, body)
		}
		// never a wrong number: either the calendar was readable (a real state) or the demand honestly says "none / calendar_unavailable"
		if out.Subject.SLA.State == "none" && out.Subject.SLA.Reason != "calendar_unavailable" {
			t.Fatalf("a delegate with a business policy: %s", body)
		}
		t.Logf("delegate + business calendar: state=%s reason=%q", out.Subject.SLA.State, out.Subject.SLA.Reason)
	})

	t.Run("without service.update, a revoked grant, another company or the switch OFF: nothing is written", func(t *testing.T) {
		before := w.count(`SELECT count(*) FROM service_case_message_links`)
		extra := msg("1 hour")
		g.ceiling("A", "conversation.read", "group.read", "service.read")
		if code, _ := add(agent, extra, "evidence"); code != 403 {
			t.Fatalf("add without service.update in the ceiling = %d, want 403", code)
		}
		if code, _ := call(agent, tenantA, "GET", "/subjects", ""); code != 200 {
			t.Fatalf("reading still works = %d", code)
		}
		g.ceiling("A", groupKeys...)
		g.grantKeys(grant, "conversation.read", "service.read", "service.create")
		if code, _ := call(agent, tenantA, "GET", "/subjects", ""); code < 400 {
			t.Fatalf("list without group.read = %d", code)
		}
		if code, _ := add(agent, extra, "evidence"); code < 400 {
			t.Fatalf("add without group.read = %d", code)
		}
		g.grantKeys(grant, groupKeys...)
		if code, _ := call(agent, w.tenant["B"], "GET", "/subjects", ""); code < 400 {
			t.Fatalf("list through B = %d", code)
		}
		if code, _ := call(agent, w.tenant["B"], "POST", "/subjects/"+cs+"/evidence", `{"message_id":"`+extra.String()+`"}`); code < 400 {
			t.Fatalf("add through B = %d", code)
		}
		setFlag(false)
		if code, _ := add(agent, extra, "evidence"); code != 403 {
			t.Fatalf("add with the switch OFF = %d, want 403", code)
		}
		setFlag(true)
		g.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, grant)
		if code, _ := add(agent, extra, "evidence"); code < 400 {
			t.Fatalf("add with a revoked grant = %d", code)
		}
		if code, _ := call(agent, tenantA, "GET", "/subjects", ""); code < 400 {
			t.Fatalf("list with a revoked grant = %d", code)
		}
		if n := w.count(`SELECT count(*) FROM service_case_message_links`); n != before {
			t.Fatalf("rows changed from %d to %d while the agent had no right", before, n)
		}
	})
}
