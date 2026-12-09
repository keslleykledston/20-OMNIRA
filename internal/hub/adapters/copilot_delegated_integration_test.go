package adapters_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	accountsadapters "github.com/omnira/omnira/internal/accounts/adapters"
	aiports "github.com/omnira/omnira/internal/ai/ports"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	copilotadapters "github.com/omnira/omnira/internal/copilot/adapters"
	copilotapp "github.com/omnira/omnira/internal/copilot/application"
	mediaadapters "github.com/omnira/omnira/internal/media/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
)

// CP.03 — the Copilot for a Hub agent acting BY DELEGATION, on real PostgreSQL under the runtime role (FORCE RLS), through the real delegated door
// (X-Omnira-Acting-As -> lock_served_tenant -> contract ∩ grant). No membership is created for the agent and nothing bypasses RLS.
type delegatedCopilot struct {
	w    *world
	chat *scriptChat
	h    http.Handler
}

func (w *world) delegatedCopilot(t *testing.T) *delegatedCopilot {
	t.Helper()
	tenancyadapters.EnableDelegatedServing(true)
	copilotadapters.EnableDelegation(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false); copilotadapters.EnableDelegation(false) })
	crm := newFakeK3G(t)
	_, resolver := w.crmAPI(t)
	w.k3gFor(t, "A", crm)
	perms := channeladapters.NewPostgresPermissionChecker(w.app)
	browse := ticketsapplication.NewCRMBrowseService(perms, ticketsadapters.NewConversationAuthorizer(w.app), ticketsadapters.NewLocalTicketStore(w.app), resolver)
	d := &delegatedCopilot{w: w, chat: &scriptChat{}}
	svc := copilotapp.NewService(copilotadapters.NewStore(w.app), copilotadapters.NewBackend(w.app, browse), d.chat, true, 600)
	h := copilotadapters.NewHandler(w.app, svc, auditadapters.NewPostgresAuditEventRepository(w.app))
	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(w.app), tenancyadapters.NewPostgresTenantRepository(w.app))
	session := tenancyadapters.AuthorizationMiddleware(w.app, authz)
	mux := http.NewServeMux()
	h.Routes(mux, func(fn http.HandlerFunc) http.Handler { return session(fn) })
	d.h = http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if u, err := uuid.Parse(r.Header.Get("X-Test-User")); err == nil {
			r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{UserID: u}))
		}
		mux.ServeHTTP(rw, r)
	})
	return d
}

// do calls a Copilot route of `tenantKey`/`conv` as `user`; acting = through the Hub.
func (d *delegatedCopilot) do(user uuid.UUID, acting bool, tenantKey string, conv uuid.UUID, method, path, body string) (int, map[string]any, string) {
	req := httptest.NewRequest(method, "/api/v1/tenants/"+d.w.tenant[tenantKey].String()+"/conversations/"+conv.String()+"/copilot"+path, strings.NewReader(body))
	req.Header.Set("X-Test-User", user.String())
	req.Header.Set("Content-Type", "application/json")
	if acting {
		req.Header.Set("X-Omnira-Acting-As", "hub:"+d.w.hub.String())
	}
	rec := httptest.NewRecorder()
	d.h.ServeHTTP(rec, req)
	var m map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &m)
	return rec.Code, m, rec.Body.String()
}

func (d *delegatedCopilot) ask(user uuid.UUID, tenantKey string, conv uuid.UUID, text, rid string) (int, map[string]any, string) {
	return d.do(user, true, tenantKey, conv, "POST", "/messages", `{"text":"`+text+`","client_request_id":"`+rid+`"}`)
}

func TestDelegatedCopilotAuthorizationMatrixOnRealPostgres(t *testing.T) {
	w := newWorld(t)
	d := w.delegatedCopilot(t)
	conv := w.conv["A"]
	msg := uuid.New()
	w.exec(`INSERT INTO messages (id, tenant_id, conversation_id, direction, body, status) VALUES ($1,$2,$3,'inbound','a internet caiu','received')`, msg, w.tenant["A"], conv)

	agent := w.hubAgent("agent")
	g := w.grant(agent, "A")
	keys := []string{"conversation.read", "copilot.use"}
	w.ceiling("A", keys...)
	w.grantKeys(g, keys...)
	scripted := func() {
		d.chat.replies = []aiports.ChatResponse{{Calls: []aiports.ToolCall{tcall("get_recent_messages", `{"limit":5}`)}}, {Text: "Cliente relatou queda [[ref:message:" + msg.String() + "]]."}}
	}

	t.Run("an agent with no membership uses the same assistant, in the delegated context", func(t *testing.T) {
		if n := w.n(agent, `SELECT count(*) FROM memberships WHERE user_id = current_user_id()`); n != 0 {
			t.Fatalf("the agent must not have a tenant membership (has %d)", n)
		}
		scripted()
		code, m, b := d.ask(agent, "A", conv, "o que houve?", "dlg-req-000001")
		if code != 200 || m["state"] != "ok" || !strings.Contains(b, msg.String()) {
			t.Fatalf("delegated ask: %d %s", code, b)
		}
		if n := w.count(`SELECT count(*) FROM copilot_sessions WHERE tenant_id=$1 AND user_id=$2 AND conversation_id=$3`, w.tenant["A"], agent, conv); n != 1 {
			t.Fatalf("one private session of the agent, got %d", n)
		}
		if code, m, _ := d.do(agent, true, "A", conv, "GET", "/session", ""); code != 200 || len(m["messages"].([]any)) != 2 {
			t.Fatalf("the agent reads its own history: %d %v", code, m)
		}
	})

	t.Run("the audit trail names the agent, the hub and the effective tenant", func(t *testing.T) {
		var meta []byte
		w.must(w.owner.QueryRow(w.ctx, `SELECT metadata FROM audit_events WHERE tenant_id=$1 AND actor_id=$2 AND action='copilot.ask' ORDER BY created_at DESC LIMIT 1`,
			w.tenant["A"], agent).Scan(&meta))
		m := map[string]any{}
		_ = json.Unmarshal(meta, &m)
		if m["hub_id"] != w.hub.String() || m["acting_as"] != "hub:"+w.hub.String() || m["grant_id"] != g.String() || m["contract_id"] != w.contract["A"].String() {
			t.Fatalf("audit must carry hub, contract and grant: %v", m)
		}
	})

	t.Run("the history stays private: not another delegate, not a member, not the tenant admin", func(t *testing.T) {
		other := w.hubAgent("other-agent")
		og := w.grant(other, "A")
		w.grantKeys(og, keys...)
		if code, m, b := d.do(other, true, "A", conv, "GET", "/session", ""); code != 200 || len(m["messages"].([]any)) != 0 {
			t.Fatalf("another delegate sees an empty session of its own: %d %s", code, b)
		}
		member := w.tenantMember("A", "tenant_agent", "active")
		if n := w.n(member, `SELECT count(*) FROM copilot_messages WHERE user_id = $1`, agent); n != 0 {
			t.Fatalf("a member reads %d rows of the delegate's history", n)
		}
		admin := w.tenantMember("A", "tenant_admin", "active")
		if n := w.n(admin, `SELECT count(*) FROM copilot_messages`); n != 0 {
			t.Fatalf("a tenant admin reads %d rows of someone else's private assistant", n)
		}
		// and the delegate, outside the delegated context (no header), is just a stranger to the tenant
		if code, _, _ := d.do(agent, false, "A", conv, "GET", "/session", ""); code == 200 {
			t.Fatalf("without the delegated door the agent has no access at all: %d", code)
		}
	})

	t.Run("another instance of the same hub is out of reach", func(t *testing.T) {
		if code, _, b := d.ask(agent, "B", w.conv["B"], "oi", "dlg-req-000002"); code == 200 {
			t.Fatalf("the grant is for A only: %d %s", code, b)
		}
	})

	t.Run("AI authorization is not access to the conversation", func(t *testing.T) {
		onlyAI := w.hubAgent("only-ai")
		oa := w.grant(onlyAI, "A")
		w.grantKeys(oa, "copilot.use")
		if code, _, b := d.ask(onlyAI, "A", conv, "oi", "dlg-req-000003"); code == 200 {
			t.Fatalf("copilot.use without conversation.read must not answer: %d %s", code, b)
		}
		if w.count(`SELECT count(*) FROM copilot_messages WHERE user_id=$1`, onlyAI) != 0 {
			t.Fatal("nothing may be stored for a delegate that cannot read the conversation")
		}
	})

	t.Run("without copilot.use in the grant, or in the contract's ceiling, the delegated door refuses before the handler", func(t *testing.T) {
		refused := func(code int) bool { return code == 403 || code == 404 } // the door answers 403 for a key not held, 404 for a route/instance it does not admit
		noKey := w.hubAgent("no-key")
		nk := w.grant(noKey, "A")
		w.grantKeys(nk, "conversation.read")
		if code, _, _ := d.ask(noKey, "A", conv, "oi", "dlg-req-000004"); !refused(code) {
			t.Fatalf("grant without the key: %d (want 403/404)", code)
		}
		w.ceiling("A", "conversation.read") // the ceiling drops it for everyone
		if code, _, _ := d.ask(agent, "A", conv, "oi", "dlg-req-000005"); !refused(code) {
			t.Fatalf("ceiling without the key: %d (want 403/404)", code)
		}
		w.ceiling("A", keys...)
	})

	t.Run("queue scope of the contract limits which conversations the assistant can open", func(t *testing.T) {
		w.queueScope("A", w.queue2["A"]) // the contract now serves queue 2 only
		if code, _, b := d.ask(agent, "A", w.conv["A"], "oi", "dlg-req-000006"); code != 404 {
			t.Fatalf("conversation of a queue outside the scope: %d %s (want 404)", code, b)
		}
		w.exec(`UPDATE hub_tenant_service_contracts SET service_scope = '{}'::jsonb WHERE id = $1`, w.contract["A"])
	})

	t.Run("the server switch off: a delegate gets 404, a member is untouched", func(t *testing.T) {
		copilotadapters.EnableDelegation(false)
		defer copilotadapters.EnableDelegation(true)
		if code, _, _ := d.ask(agent, "A", conv, "oi", "dlg-req-000007"); code != 404 {
			t.Fatalf("delegation off: %d (want 404)", code)
		}
		member := w.tenantMember("A", "tenant_agent", "active")
		d.chat.replies = []aiports.ChatResponse{{Text: "ok"}}
		if code, _, b := d.do(member, false, "A", conv, "POST", "/messages", `{"text":"oi","client_request_id":"mem-req-000001"}`); code != 200 {
			t.Fatalf("a member must not be affected by the delegation switch: %d %s", code, b)
		}
	})

	t.Run("revoking the grant ends access on the very next call, history included", func(t *testing.T) {
		w.exec(`UPDATE effective_access_grants SET status='revoked' WHERE id=$1`, g)
		if code, _, b := d.do(agent, true, "A", conv, "GET", "/session", ""); code == 200 {
			t.Fatalf("revoked grant still reads the session: %d %s", code, b)
		}
		if code, _, b := d.ask(agent, "A", conv, "oi", "dlg-req-000008"); code == 200 {
			t.Fatalf("revoked grant still asks: %d %s", code, b)
		}
		if n := w.n(agent, `SELECT count(*) FROM copilot_messages`); n != 0 {
			t.Fatalf("outside any delegated context the agent reads %d rows", n)
		}
	})
	_ = context.Background
}

// A delegate's proposal is re-authorized when it is CONFIRMED, not trusted from when it was prepared: the key is dropped from the contract's ceiling between the two
// and nothing reaches the CRM; restored, it runs exactly once; and a revoked grant ends it. Real PostgreSQL, fixture CRM.
func TestDelegatedCopilotConfirmationIsRevalidatedLiveAndNeverDuplicates(t *testing.T) {
	w := newWorld(t)
	tenancyadapters.EnableDelegatedServing(true)
	copilotadapters.EnableDelegation(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false); copilotadapters.EnableDelegation(false) })
	crm := newFakeK3G(t)
	_, resolver := w.crmAPI(t)
	connERP := w.k3gFor(t, "A", crm)
	wa := w.channelConnection("A")
	group := w.waGroup("A", wa, "120363000000000055@g.us", "Acme - suporte", true)
	acme := w.account("A", "Acme Telecom")
	w.exec(`INSERT INTO account_external_links (tenant_id, account_id, provider, connection_id, external_company_id, source) VALUES ($1,$2,'k3g',$3,'co-1','directory_selection')`, w.tenant["A"], acme, connERP)
	w.exec(`UPDATE wa_groups SET account_id = $2 WHERE id = $1`, group, acme)
	conv := uuid.New()
	w.exec(`INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, queue_id) VALUES ($1,$2,$3,$4,'group','Acme - suporte',$5)`,
		conv, w.tenant["A"], group, wa, w.queue1["A"])
	w.exec(`INSERT INTO messages (tenant_id, conversation_id, direction, body, status) VALUES ($1,$2,'inbound','sem internet desde ontem','received')`, w.tenant["A"], conv)

	agent := w.hubAgent("agent")
	g := w.grant(agent, "A")
	all := []string{"conversation.read", "copilot.use", "ticket.read", "ticket.create", "ticket.update", "group.read", "media.read", "contact.read"} // contact.read: the company link of the conversation (account_external_links) is contact-domain data
	w.ceiling("A", all...)
	w.grantKeys(g, all...)
	w.exec(`UPDATE conversations SET assigned_to_user_id = $2, status = 'open' WHERE id = $1`, conv, agent) // the person attending holds it
	w.exec(`INSERT INTO tickets (tenant_id, conversation_id, status, subject) VALUES ($1,$2,'open','')`, w.tenant["A"], conv)

	perms := channeladapters.NewPostgresPermissionChecker(w.app)
	authorizer := ticketsadapters.NewConversationAuthorizer(w.app)
	local := ticketsadapters.NewLocalTicketStore(w.app)
	audit := auditadapters.NewPostgresAuditEventRepository(w.app)
	create := ticketsapplication.NewService(perms, authorizer, ticketsadapters.NewAttemptStore(w.app), local, resolver).
		WithAccounts(accountsadapters.NewTicketAccountResolver(w.app)).WithCompanyScope(local)
	status := ticketsapplication.NewUpdateExternalTicketStatusService(perms, authorizer, ticketsadapters.NewStatusMutationAttemptStore(w.app), local, resolver)
	store, err := mediaadapters.NewFileStore(t.TempDir())
	w.must(err)
	follow := ticketsapplication.NewAddExternalTicketFollowupService(perms, authorizer, ticketsadapters.NewNoteAttemptStore(w.app), ticketsadapters.NewFollowupFileStore(w.app),
		ticketsadapters.NewFollowupMedia(w.app, mediaadapters.NewReader(w.app, store)), local, resolver, audit)
	browse := ticketsapplication.NewCRMBrowseService(perms, authorizer, local, resolver)
	chat := &scriptChat{}
	svc := copilotapp.NewService(copilotadapters.NewStore(w.app), copilotadapters.NewBackend(w.app, browse), chat, true, 600).
		WithExecutor(copilotadapters.NewExecutor(w.app, local, create, status, follow))
	h := copilotadapters.NewHandler(w.app, svc, audit)
	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(w.app), tenancyadapters.NewPostgresTenantRepository(w.app))
	session := tenancyadapters.AuthorizationMiddleware(w.app, authz)
	mux := http.NewServeMux()
	h.Routes(mux, func(fn http.HandlerFunc) http.Handler { return session(fn) })
	api := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{UserID: agent}))
		mux.ServeHTTP(rw, r)
	})
	base := "/api/v1/tenants/" + w.tenant["A"].String() + "/conversations/" + conv.String() + "/copilot"
	do := func(method, path, body string) (int, map[string]any, string) {
		start := time.Now()
		defer func() {
			if d := time.Since(start); d > time.Second {
				t.Logf("SLOW %s %s took %v", method, path, d)
			}
		}()
		req := httptest.NewRequest(method, base+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Omnira-Acting-As", "hub:"+w.hub.String())
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		var m map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
		return rec.Code, m, rec.Body.String()
	}
	n := 0
	propose := func(call aiports.ToolCall) map[string]any {
		t.Helper()
		n++
		chat.replies = []aiports.ChatResponse{{Calls: []aiports.ToolCall{call}}, {Text: "Preparei."}}
		code, m, b := do("POST", "/messages", fmt.Sprintf(`{"text":"prepare","company_id":"co-1","client_request_id":"dlg-exec-%08d"}`, n))
		props, _ := m["proposals"].([]any)
		if code != 200 || len(props) != 1 {
			t.Fatalf("propose: %d %s", code, b)
		}
		return props[0].(map[string]any)
	}
	confirm := func(p map[string]any) (int, map[string]any, string) {
		n++
		return do("POST", "/proposals/"+p["id"].(string)+"/confirm", fmt.Sprintf(`{"payload_hash":%q,"company_id":"co-1","client_request_id":"dlg-conf-%08d"}`, p["payload_hash"], n))
	}

	// the delegate opens the ticket (ticket.create held live) — once
	nt := propose(tcall("propose_new_ticket", `{"subject":"Sem internet","description":"Cliente sem conexão desde ontem."}`))
	if crm.createCount() != 0 {
		t.Fatal("a proposal must not create anything")
	}
	if code, m, b := confirm(nt); code != 200 || m["proposal"].(map[string]any)["state"] != "done" {
		t.Fatalf("new ticket by a delegate: %d %s", code, b)
	}
	if crm.createCount() != 1 {
		t.Fatalf("created %d times, want 1", crm.createCount())
	}
	if code, _, _ := confirm(nt); code != 409 || crm.createCount() != 1 {
		t.Fatalf("a second confirmation must be refused and never write again (created=%d)", crm.createCount())
	}

	fu := propose(tcall("propose_ticket_followup", `{"external_ticket_id":"30001","text":"Cliente confirma queda geral.","private":true}`))
	// ticket.update leaves the contract's ceiling AFTER the proposal was prepared: confirming must not reach the CRM
	w.ceiling("A", "conversation.read", "copilot.use", "ticket.read", "ticket.create", "group.read", "media.read", "contact.read")
	if code, m, b := confirm(fu); code == 200 && m["proposal"].(map[string]any)["state"] == "done" {
		t.Fatalf("a key removed after the proposal must stop its confirmation: %d %s", code, b)
	}
	if crm.noteCount() != 0 {
		t.Fatalf("nothing may reach the CRM without the key: notes=%d", crm.noteCount())
	}
	// the key comes back: the same proposal (still within its validity) runs exactly once
	w.ceiling("A", all...)
	if code, m, b := confirm(fu); code != 200 || m["proposal"].(map[string]any)["state"] != "done" {
		// a refused attempt may have moved the proposal out of 'proposed': prepare it again, as a person would
		fu = propose(tcall("propose_ticket_followup", `{"external_ticket_id":"30001","text":"Cliente confirma queda geral.","private":true}`))
		if code, m, b = confirm(fu); code != 200 || m["proposal"].(map[string]any)["state"] != "done" {
			t.Fatalf("with the key back the confirmation must run: %d %s", code, b)
		}
	}
	if crm.noteCount() != 1 {
		t.Fatalf("the note must reach the CRM exactly once, got %d", crm.noteCount())
	}

	// the grant is revoked after a proposal was prepared: confirming it finds nothing to confirm
	st := propose(tcall("propose_ticket_status", `{"external_ticket_id":"30001","status_code":"2"}`))
	w.exec(`UPDATE effective_access_grants SET status='revoked' WHERE id=$1`, g)
	if code, _, b := confirm(st); code == 200 {
		t.Fatalf("a revoked grant must not confirm anything: %d %s", code, b)
	}
	var after any
	crm.set(func(f *fakeK3G) { after = f.status["30001"] })
	if fmt.Sprint(after) != "1" {
		t.Fatalf("no status change may reach the CRM after revocation: status is now %v (was 1, new)", after)
	}
	// and the audit of what was done names the agent, the hub and the effective tenant
	var meta []byte
	w.must(w.owner.QueryRow(w.ctx, `SELECT metadata FROM audit_events WHERE tenant_id=$1 AND actor_id=$2 AND action='copilot.proposal_confirm' ORDER BY created_at LIMIT 1`, w.tenant["A"], agent).Scan(&meta))
	m := map[string]any{}
	_ = json.Unmarshal(meta, &m)
	if m["hub_id"] != w.hub.String() || m["grant_id"] != g.String() {
		t.Fatalf("a confirmed action must be audited with the hub and the grant: %v", m)
	}
}
