package adapters_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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

type scriptChat struct {
	replies []aiports.ChatResponse
	calls   int
}

func (c *scriptChat) Chat(_ context.Context, _ aiports.ChatRequest) (aiports.ChatResponse, error) {
	c.calls++
	if len(c.replies) == 0 {
		return aiports.ChatResponse{Text: "ok"}, nil
	}
	r := c.replies[0]
	c.replies = c.replies[1:]
	return r, nil
}

func tcall(name, args string) aiports.ToolCall {
	return aiports.ToolCall{ID: "id-" + name, Name: name, Args: json.RawMessage(args)}
}

// The private Copilot on real PostgreSQL and a FIXTURE CRM and model: the session is the author's alone (RLS), the model's tool calls run as the agent
// scoped to the conversation, a stale client is refused before any model call, and a proposal is only confirmed with the exact content hash.
func TestCopilotPrivateSessionToolsAndProposalsOnRealPostgres(t *testing.T) {
	w := newWorld(t)
	crm := newFakeK3G(t)
	_, resolver := w.crmAPI(t)
	connERP := w.k3gFor(t, "A", crm)
	wa := w.channelConnection("A")
	group := w.waGroup("A", wa, "120363000000000099@g.us", "Acme - suporte", true)
	acme := w.account("A", "Acme Telecom")
	w.exec(`INSERT INTO account_external_links (tenant_id, account_id, provider, connection_id, external_company_id, source) VALUES ($1,$2,'k3g',$3,'co-1','directory_selection')`, w.tenant["A"], acme, connERP)
	w.exec(`UPDATE wa_groups SET account_id = $2 WHERE id = $1`, group, acme)
	conv := uuid.New()
	w.exec(`INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, queue_id) VALUES ($1,$2,$3,$4,'group','Acme - suporte',$5)`,
		conv, w.tenant["A"], group, wa, w.queue1["A"])
	msg := uuid.New()
	w.exec(`INSERT INTO messages (id, tenant_id, conversation_id, direction, body, status) VALUES ($1,$2,$3,'inbound','o link da filial caiu de novo','received')`, msg, w.tenant["A"], conv)
	crm.set(func(f *fakeK3G) { f.status["29001"], f.company["29001"] = 2, "co-1" })

	m1 := w.tenantMember("A", "tenant_agent", "active")
	m2 := w.user("other-agent")
	w.directMember(m2, "A")
	// a member whose role reads conversations but does NOT hold copilot.use
	noRole := uuid.New()
	w.exec(`INSERT INTO roles (id, tenant_id, key, name) VALUES ($1,$2,$3,'Sem copiloto')`, noRole, w.tenant["A"], "no-copilot-"+noRole.String())
	w.exec(`INSERT INTO role_permissions (role_id, permission_key) VALUES ($1,'conversation.read')`, noRole)
	m3 := w.user("no-copilot")
	w.exec(`INSERT INTO memberships (tenant_id, user_id, role_id, status) VALUES ($1,$2,$3,'active')`, w.tenant["A"], m3, noRole)

	perms := channeladapters.NewPostgresPermissionChecker(w.app)
	browse := ticketsapplication.NewCRMBrowseService(perms, ticketsadapters.NewConversationAuthorizer(w.app), ticketsadapters.NewLocalTicketStore(w.app), resolver)
	chat := &scriptChat{}
	build := func(c aiports.ChatGenerator, enabled bool) http.Handler {
		svc := copilotapp.NewService(copilotadapters.NewStore(w.app), copilotadapters.NewBackend(w.app, browse), c, enabled, 600)
		h := copilotadapters.NewHandler(w.app, svc, auditadapters.NewPostgresAuditEventRepository(w.app))
		authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(w.app), tenancyadapters.NewPostgresTenantRepository(w.app))
		session := tenancyadapters.AuthorizationMiddleware(w.app, authz)
		mux := http.NewServeMux()
		h.Routes(mux, func(fn http.HandlerFunc) http.Handler { return session(fn) })
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if u, err := uuid.Parse(r.Header.Get("X-Test-User")); err == nil {
				r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{UserID: u}))
			}
			mux.ServeHTTP(rw, r)
		})
	}
	api := build(chat, true)
	base := "/api/v1/tenants/" + w.tenant["A"].String() + "/conversations/" + conv.String() + "/copilot"
	do := func(h http.Handler, user uuid.UUID, method, path, body string) (int, map[string]any, string) {
		req := httptest.NewRequest(method, base+path, strings.NewReader(body))
		req.Header.Set("X-Test-User", user.String())
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var m map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
		return rec.Code, m, rec.Body.String()
	}
	ask := func(h http.Handler, user uuid.UUID, text, rid, extra string) (int, map[string]any, string) {
		return do(h, user, "POST", "/messages", `{"text":"`+text+`","client_request_id":"`+rid+`"`+extra+`}`)
	}

	t.Run("an answer is built from tools run as the agent and cites only what they returned", func(t *testing.T) {
		chat.replies = []aiports.ChatResponse{
			{Calls: []aiports.ToolCall{tcall("get_recent_messages", `{"limit":5}`), tcall("list_company_tickets", `{"scope":"active"}`)}},
			{Text: "O cliente relatou queda [[ref:message:" + msg.String() + "]]. Há o chamado ativo [[ref:ticket:29001]] e outro inventado [[ref:ticket:77777]]."},
		}
		code, m, b := ask(api, m1, "o que está acontecendo?", "req-0000000001", "")
		if code != 200 || m["state"] != "ok" {
			t.Fatalf("ask: %d %s", code, b)
		}
		if !strings.Contains(b, msg.String()) || !strings.Contains(b, `"ref":"29001"`) || strings.Contains(b, "77777") || strings.Contains(b, "[[") {
			t.Fatalf("sources must be exactly what was consulted: %s", b)
		}
		if !strings.Contains(b, `"uncertainty":"partial"`) {
			t.Fatalf("a dropped invented reference lowers certainty: %s", b)
		}
		// CP.09: the ticket list reaches the screen as a block the SERVER built from the tool result, and it survives a reload of the session (stored, validated on the way out)
		if !strings.Contains(b, `"type":"ticket_list"`) || !strings.Contains(b, `"external_id":"29001"`) || strings.Contains(b, "77777") {
			t.Fatalf("expected a ticket_list block built from the tool result: %s", b)
		}
		if _, _, sb := do(api, m1, "GET", "/session", ""); !strings.Contains(sb, `"type":"ticket_list"`) {
			t.Fatalf("the block must come back with the session: %s", sb)
		}
	})
	t.Run("focus_message_ids: bad ids and a switch that is off are refused before the model", func(t *testing.T) {
		before := chat.calls
		if code, _, b := ask(api, m1, "analise", "req-0000000011", `,"focus_message_ids":["not-a-uuid"]`); code != 400 {
			t.Fatalf("a malformed id: %d %s", code, b)
		}
		if code, _, b := ask(api, m1, "analise", "req-0000000012", `,"focus_message_ids":["`+uuid.NewString()+`","`+uuid.NewString()+`","`+uuid.NewString()+`","`+uuid.NewString()+`"]`); code != 400 {
			t.Fatalf("more than the bound: %d %s", code, b)
		}
		if code, m, b := ask(api, m1, "analise", "req-0000000013", `,"focus_message_ids":["`+uuid.NewString()+`"]`); code != 422 || m["code"] != "media_disabled" {
			t.Fatalf("media switch off: %d %s", code, b)
		}
		if chat.calls != before {
			t.Fatal("the model was called")
		}
	})
	t.Run("the session is private to its author", func(t *testing.T) {
		code, m, _ := do(api, m1, "GET", "/session", "")
		if code != 200 || len(m["messages"].([]any)) != 2 {
			t.Fatalf("author sees its history: %d %v", code, m)
		}
		code, m, b := do(api, m2, "GET", "/session", "")
		if code != 200 || len(m["messages"].([]any)) != 0 {
			t.Fatalf("another agent must see an empty session of its own: %d %s", code, b)
		}
		if n := w.n(m2, `SELECT count(*) FROM copilot_messages`); n != 0 {
			t.Fatalf("RLS: another agent reads %d rows of the author's history", n)
		}
		if n := w.n(m1, `SELECT count(*) FROM copilot_messages`); n != 2 {
			t.Fatalf("the author reads %d rows, want 2", n)
		}
		if n := w.n(m1, `SELECT count(*) FROM copilot_sessions WHERE user_id <> current_user_id()`); n != 0 {
			t.Fatalf("a session of another user is visible: %d", n)
		}
	})
	t.Run("a retry returns the stored answer and does not call the model again", func(t *testing.T) {
		before := chat.calls
		code, m, b := ask(api, m1, "o que está acontecendo?", "req-0000000001", "")
		if code != 200 || m["replayed"] != true || chat.calls != before {
			t.Fatalf("replay: %d %s calls %d->%d", code, b, before, chat.calls)
		}
	})
	t.Run("a stale session id is refused before the model is called", func(t *testing.T) {
		before := chat.calls
		code, _, b := ask(api, m1, "outra", "req-0000000002", `,"session_id":"`+uuid.NewString()+`"`)
		if code != 409 || chat.calls != before {
			t.Fatalf("stale: %d %s calls %d->%d", code, b, before, chat.calls)
		}
	})
	t.Run("a member without copilot.use and a disabled assistant never reach the model", func(t *testing.T) {
		before := chat.calls
		if code, _, b := ask(api, m3, "oi", "req-0000000003", ""); code != 403 {
			t.Fatalf("no copilot.use: %d %s", code, b)
		}
		if code, m, b := ask(build(chat, false), m1, "oi", "req-0000000004", ""); code != 503 || m["code"] != "disabled" {
			t.Fatalf("disabled: %d %s", code, b)
		}
		if chat.calls != before {
			t.Fatal("the model was called")
		}
	})
	var draft, followup map[string]any
	t.Run("proposals are prepared, never executed", func(t *testing.T) {
		chat.replies = []aiports.ChatResponse{
			{Calls: []aiports.ToolCall{
				tcall("propose_reply_draft", `{"text":"Olá, estamos verificando o link."}`),
				tcall("propose_ticket_followup", `{"external_ticket_id":"29001","text":"cliente relata nova queda","private":true}`),
				tcall("propose_ticket_status", `{"external_ticket_id":"29001","status_code":"7"}`),
			}},
			{Text: "Preparei um rascunho e um follow-up privado."},
		}
		code, m, b := ask(api, m1, "prepare", "req-0000000005", "")
		props, _ := m["proposals"].([]any)
		if code != 200 || len(props) != 2 {
			t.Fatalf("proposals: %d %s", code, b)
		}
		for _, p := range props {
			pm := p.(map[string]any)
			if pm["state"] != "proposed" {
				t.Fatalf("state: %v", pm)
			}
			if pm["kind"] == "reply_draft" {
				draft = pm
			} else {
				followup = pm
			}
		}
		if crm.createCount() != 0 {
			t.Fatal("nothing may be written to the CRM by a proposal")
		}
	})
	t.Run("confirmation needs the exact content hash and the author", func(t *testing.T) {
		id := followup["id"].(string)
		if code, _, b := do(api, m1, "POST", "/proposals/"+id+"/confirm", `{"payload_hash":"`+strings.Repeat("0", 64)+`","client_request_id":"conf-00000001"}`); code != 409 {
			t.Fatalf("wrong hash: %d %s", code, b)
		}
		if code, _, b := do(api, m2, "POST", "/proposals/"+id+"/confirm", `{"payload_hash":"`+followup["payload_hash"].(string)+`","client_request_id":"conf-00000002"}`); code != 404 {
			t.Fatalf("another agent must not even see it: %d %s", code, b)
		}
		// no executor wired: a CRM write is not enabled, and stays proposed
		if code, m, b := do(api, m1, "POST", "/proposals/"+id+"/confirm", `{"payload_hash":"`+followup["payload_hash"].(string)+`","client_request_id":"conf-00000003"}`); code != 501 || m["code"] != "not_enabled" {
			t.Fatalf("not enabled: %d %s", code, b)
		}
		did := draft["id"].(string)
		code, m, b := do(api, m1, "POST", "/proposals/"+did+"/confirm", `{"payload_hash":"`+draft["payload_hash"].(string)+`","client_request_id":"conf-00000004"}`)
		if code != 200 || m["proposal"].(map[string]any)["state"] != "done" {
			t.Fatalf("a draft confirms: %d %s", code, b)
		}
		if code, _, b := do(api, m1, "POST", "/proposals/"+id+"/cancel", `{}`); code != 204 {
			t.Fatalf("cancel: %d %s", code, b)
		}
		if code, _, b := do(api, m1, "POST", "/proposals/"+id+"/cancel", `{}`); code != 409 {
			t.Fatalf("a cancelled proposal cannot be cancelled again: %d %s", code, b)
		}
	})
	t.Run("clearing the session removes the history of the author only", func(t *testing.T) {
		if code, _, b := do(api, m1, "DELETE", "/session", ""); code != 204 {
			t.Fatalf("clear: %d %s", code, b)
		}
		if n := w.n(m1, `SELECT count(*) FROM copilot_messages`); n != 0 {
			t.Fatalf("history left: %d", n)
		}
	})
}

// A CONFIRMED proposal is executed by the same services the Workspace buttons use, on a fixture CRM: the write happens once, only on the ticket linked to the
// attendance, the second confirmation cannot write again, and a ticket of the company that is not linked is refused with nothing sent.
func TestCopilotConfirmedProposalsRunThroughTheTicketServices(t *testing.T) {
	w := newWorld(t)
	crm := newFakeK3G(t)
	_, resolver := w.crmAPI(t)
	connERP := w.k3gFor(t, "A", crm)
	wa := w.channelConnection("A")
	group := w.waGroup("A", wa, "120363000000000077@g.us", "Acme - suporte", true)
	acme := w.account("A", "Acme Telecom")
	w.exec(`INSERT INTO account_external_links (tenant_id, account_id, provider, connection_id, external_company_id, source) VALUES ($1,$2,'k3g',$3,'co-1','directory_selection')`, w.tenant["A"], acme, connERP)
	w.exec(`UPDATE wa_groups SET account_id = $2 WHERE id = $1`, group, acme)
	conv := uuid.New()
	w.exec(`INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, queue_id) VALUES ($1,$2,$3,$4,'group','Acme - suporte',$5)`,
		conv, w.tenant["A"], group, wa, w.queue1["A"])
	w.exec(`INSERT INTO messages (tenant_id, conversation_id, direction, body, status) VALUES ($1,$2,'inbound','sem internet desde ontem','received')`, w.tenant["A"], conv)
	crm.set(func(f *fakeK3G) { f.status["29001"], f.company["29001"] = 2, "co-1" }) // a ticket of the company that is NOT linked to this attendance
	agent := w.tenantMember("A", "tenant_agent", "active")
	w.exec(`UPDATE conversations SET assigned_to_user_id = $2, status = 'open' WHERE id = $1`, conv, agent)                   // a ticket is opened by the person attending
	w.exec(`INSERT INTO tickets (tenant_id, conversation_id, status, subject) VALUES ($1,$2,'open','')`, w.tenant["A"], conv) // the placeholder every conversation gets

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
		req := httptest.NewRequest(method, base+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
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
		code, m, b := do("POST", "/messages", fmt.Sprintf(`{"text":"prepare","company_id":"co-1","client_request_id":"exec-req-%08d"}`, n))
		props, _ := m["proposals"].([]any)
		if code != 200 || len(props) != 1 {
			t.Fatalf("propose: %d %s", code, b)
		}
		return props[0].(map[string]any)
	}
	confirm := func(p map[string]any) (int, map[string]any, string) {
		n++
		return do("POST", "/proposals/"+p["id"].(string)+"/confirm", fmt.Sprintf(`{"payload_hash":%q,"company_id":"co-1","client_request_id":"exec-conf-%08d"}`, p["payload_hash"], n))
	}

	nt := propose(tcall("propose_new_ticket", `{"subject":"Sem internet","description":"Cliente sem conexão desde ontem."}`))
	if crm.createCount() != 0 {
		t.Fatal("a proposal must not create anything")
	}
	if code, m, b := confirm(nt); code != 200 || m["proposal"].(map[string]any)["state"] != "done" {
		t.Fatalf("new ticket: %d %s", code, b)
	}
	if crm.createCount() != 1 {
		t.Fatalf("the ticket must be created exactly once, got %d", crm.createCount())
	}
	if code, _, b := confirm(nt); code != 409 {
		t.Fatalf("a second confirmation of a done proposal: %d %s", code, b)
	}
	if crm.createCount() != 1 {
		t.Fatal("a second confirmation must never write again")
	}

	fu := propose(tcall("propose_ticket_followup", `{"external_ticket_id":"30001","text":"Cliente confirma queda geral.","private":true}`))
	if code, m, b := confirm(fu); code != 200 || m["proposal"].(map[string]any)["state"] != "done" {
		t.Fatalf("follow-up: %d %s", code, b)
	}
	if crm.noteCount() != 1 {
		t.Fatalf("the follow-up must reach the CRM once, got %d", crm.noteCount())
	}
	st := propose(tcall("propose_ticket_status", `{"external_ticket_id":"30001","status_code":"2"}`))
	if code, m, b := confirm(st); code != 200 || m["proposal"].(map[string]any)["state"] != "done" || crm.statusOf("30001") != 2 {
		t.Fatalf("status: %d %s (crm status %d)", code, b, crm.statusOf("30001"))
	}
	other := propose(tcall("propose_ticket_followup", `{"external_ticket_id":"29001","text":"nota em outro chamado","private":true}`))
	code, m, b := confirm(other)
	if code != 200 || m["proposal"].(map[string]any)["state"] != "failed" {
		t.Fatalf("a ticket that is not linked must fail: %d %s", code, b)
	}
	if crm.noteCount() != 1 {
		t.Fatal("nothing may be sent to a ticket that is not linked to the attendance")
	}
	// an OLDER ticket of this very conversation (linked, closed) is not the one the services act on: confirming a follow-up "on it" must send nothing,
	// and must not land on the active one either
	w.exec(`INSERT INTO tickets (tenant_id, conversation_id, status, subject, topic_scoped, provider, external_ticket_id, external_status, sync_status)
		VALUES ($1,$2,'closed','antigo',false,'k3g','29002','6','synced')`, w.tenant["A"], conv)
	crm.set(func(f *fakeK3G) { f.status["29002"], f.company["29002"] = 6, "co-1" })
	old := propose(tcall("propose_ticket_followup", `{"external_ticket_id":"29002","text":"deveria ir ao chamado antigo","private":false}`))
	if code, m, b := confirm(old); code != 200 || m["proposal"].(map[string]any)["state"] != "failed" || !strings.Contains(b, "chamado ativo") {
		t.Fatalf("a closed linked ticket is not the active one: %d %s", code, b)
	}
	if crm.noteCount() != 1 {
		t.Fatal("nothing may be sent when the named ticket is not the conversation's active one")
	}
	// a company that is not one of this conversation's is refused before any model call or write
	chat.replies = nil
	if code, _, b := do("POST", "/messages", `{"text":"x","company_id":"co-2","client_request_id":"exec-other-co"}`); code != 409 {
		t.Fatalf("another company of the tenant: %d %s", code, b)
	}
	if n := w.n(agent, `SELECT count(*) FROM audit_events WHERE action = 'copilot.proposal_confirm'`); n < 4 {
		t.Fatalf("every confirmation is audited, got %d", n)
	}
}
