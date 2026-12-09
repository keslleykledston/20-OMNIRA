package adapters_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	aiports "github.com/omnira/omnira/internal/ai/ports"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	copilotadapters "github.com/omnira/omnira/internal/copilot/adapters"
	copilotapp "github.com/omnira/omnira/internal/copilot/application"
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
