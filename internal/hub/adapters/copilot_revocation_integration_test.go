package adapters_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	aiports "github.com/omnira/omnira/internal/ai/ports"
	"github.com/omnira/omnira/internal/aiusage"
	aiusageadapters "github.com/omnira/omnira/internal/aiusage/adapters"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	copilotadapters "github.com/omnira/omnira/internal/copilot/adapters"
	copilotapp "github.com/omnira/omnira/internal/copilot/application"
	"github.com/omnira/omnira/internal/copilot/domain"
	"github.com/omnira/omnira/internal/platform/authn"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
)

// hookChat is a scripted model whose Nth call first runs a hook (the access is revoked WHILE the call is in flight) and then answers with tokens, so the budget Guard around it
// has something real to settle.
type hookChat struct {
	replies []aiports.ChatResponse
	onCall  func(n int)
	calls   int
}

func (c *hookChat) Chat(_ context.Context, _ aiports.ChatRequest) (aiports.ChatResponse, error) {
	c.calls++
	if c.onCall != nil {
		c.onCall(c.calls)
	}
	if len(c.replies) == 0 {
		return aiports.ChatResponse{Text: "ok", InputTokens: 10, OutputTokens: 5}, nil
	}
	r := c.replies[0]
	c.replies = c.replies[1:]
	return r, nil
}

// The real-Gemini G19 finding: a question in flight lost its authorization and the server answered an unmapped HTTP 500. Real PostgreSQL, the production budget Guard around a scripted
// model: whatever the way access is lost (a delegate's grant, a member's membership), before or during the question, the answer is the stranger's 404; no model round is paid for after
// the loss; nothing is stored, no proposal exists, no message reaches the customer; and what the model already consumed is on the budget.
func TestCopilotAccessLostDuringTheQuestionOnRealPostgres(t *testing.T) {
	w := newWorld(t)
	tenancyadapters.EnableDelegatedServing(true)
	copilotadapters.EnableDelegation(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false); copilotadapters.EnableDelegation(false) })
	crm := newFakeK3G(t)
	_, resolver := w.crmAPI(t)
	w.k3gFor(t, "A", crm)

	op := uuid.New()
	w.exec(`INSERT INTO users(id,external_subject,email,status) VALUES($1,$2,$3,'active')`, op, op, op.String()+"@invalid")
	w.exec(`INSERT INTO platform_operators(user_id, granted_by) VALUES($1,'test')`, op)
	budget := aiusageadapters.NewPostgresBudget(w.app).WithRequireBudget(true)
	cap := 50.0
	w.must(budget.SetPrice(w.ctx, op, "gemini", "m-test", 1.00, 2.50))
	w.must(budget.SetOperatorLimit(w.ctx, op, nil, aiusage.PeriodMonth, nil, &cap))
	guard := aiusage.NewGuard(budget, aiusage.NewCounters())

	chat := &hookChat{}
	wrapped := guard.WrapChat(chat, "gemini", "m-test", 30*time.Second)
	perms := channeladapters.NewPostgresPermissionChecker(w.app)
	browse := ticketsapplication.NewCRMBrowseService(perms, ticketsadapters.NewConversationAuthorizer(w.app), ticketsadapters.NewLocalTicketStore(w.app), resolver)
	svc := copilotapp.NewService(copilotadapters.NewStore(w.app), copilotadapters.NewBackend(w.app, browse), wrapped, true, 600)
	h := copilotadapters.NewHandler(w.app, svc, auditadapters.NewPostgresAuditEventRepository(w.app))
	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(w.app), tenancyadapters.NewPostgresTenantRepository(w.app))
	session := tenancyadapters.AuthorizationMiddleware(w.app, authz)
	mux := http.NewServeMux()
	h.Routes(mux, func(fn http.HandlerFunc) http.Handler { return session(fn) })
	api := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if u, err := uuid.Parse(r.Header.Get("X-Test-User")); err == nil {
			r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{UserID: u}))
		}
		mux.ServeHTTP(rw, r)
	})
	conv := w.conv["A"]
	do := func(user uuid.UUID, acting bool, method, path, body string) (int, string) {
		req := httptest.NewRequest(method, "/api/v1/tenants/"+w.tenant["A"].String()+"/conversations/"+conv.String()+"/copilot"+path, strings.NewReader(body))
		req.Header.Set("X-Test-User", user.String())
		req.Header.Set("Content-Type", "application/json")
		if acting {
			req.Header.Set("X-Omnira-Acting-As", "hub:"+w.hub.String())
		}
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	body := func(rid, sid string) string {
		s := `{"text":"resuma o atendimento","client_request_id":"` + rid + `"`
		if sid != "" {
			s += `,"session_id":"` + sid + `"`
		}
		return s + `}`
	}
	nothingStored := func(t *testing.T, user uuid.UUID, rid string) {
		t.Helper()
		if n := w.count(`SELECT count(*) FROM copilot_messages WHERE tenant_id=$1 AND created_at > now() - interval '1 hour' AND role='assistant'`, w.tenant["A"]); n != 0 {
			t.Fatalf("%d assistant message(s) were stored after the access was lost", n)
		}
		if n := w.count(`SELECT count(*) FROM copilot_proposals WHERE tenant_id=$1`, w.tenant["A"]); n != 0 {
			t.Fatalf("%d proposal(s) exist after the access was lost", n)
		}
		if n := w.count(`SELECT count(*) FROM outbox_events WHERE tenant_id=$1 AND event_type LIKE 'message.%' AND created_at > now() - interval '1 hour'`, w.tenant["A"]); n != 0 {
			t.Fatalf("%d outbound event(s) after the access was lost", n)
		}
	}
	settledTokens := func(in int) int {
		return w.count(`SELECT count(*) FROM ai_budget_calls WHERE tenant_id=$1 AND status='settled' AND input_tokens=$2`, w.tenant["A"], in)
	}

	t.Run("a delegate's grant is revoked while the model call is in flight", func(t *testing.T) {
		agent := w.hubAgent("revoked-agent")
		g := w.grant(agent, "A")
		keys := []string{"conversation.read", "copilot.use"}
		w.ceiling("A", keys...)
		w.grantKeys(g, keys...)
		code, b := do(agent, true, "GET", "/session", "")
		if code != 200 {
			t.Fatalf("session: %d %s", code, b)
		}
		chat.calls = 0
		chat.onCall = func(n int) {
			if n == 1 {
				w.exec(`UPDATE effective_access_grants SET status='revoked' WHERE id=$1`, g)
			}
		}
		chat.replies = []aiports.ChatResponse{
			{Calls: []aiports.ToolCall{tcall("propose_reply_draft", `{"text":"RASCUNHO QUE NÃO DEVE EXISTIR"}`)}, InputTokens: 120, OutputTokens: 30},
			{Text: "RESPOSTA QUE NÃO DEVE SER ENTREGUE", InputTokens: 140, OutputTokens: 20},
		}
		code, b = do(agent, true, "POST", "/messages", body("rev-req-000001", ""))
		if code != 404 || strings.Contains(b, "NÃO DEVE") {
			t.Fatalf("want the stranger's 404 and no text, got %d %s", code, b)
		}
		if chat.calls != 1 {
			t.Fatalf("a model round was made after the grant was revoked: %d call(s)", chat.calls)
		}
		nothingStored(t, agent, "rev-req-000001")
		if settledTokens(120) != 1 {
			t.Fatalf("the call already made (120 input tokens) must be on the budget, settled")
		}
	})

	t.Run("asking with the session id of a revoked delegate is the same 404, never a 500", func(t *testing.T) {
		agent := w.hubAgent("revoked-agent-2")
		g := w.grant(agent, "A")
		keys := []string{"conversation.read", "copilot.use"}
		w.grantKeys(g, keys...)
		code, b := do(agent, true, "GET", "/session", "")
		if code != 200 {
			t.Fatalf("session: %d %s", code, b)
		}
		var sid string
		w.must(w.owner.QueryRow(w.ctx, `SELECT id::text FROM copilot_sessions WHERE tenant_id=$1 AND user_id=$2 AND conversation_id=$3`, w.tenant["A"], agent, conv).Scan(&sid))
		w.exec(`UPDATE effective_access_grants SET status='revoked' WHERE id=$1`, g)
		for name, call := range map[string]func() (int, string){
			"ask with session_id": func() (int, string) { return do(agent, true, "POST", "/messages", body("rev-req-000002", sid)) },
			"read the session":    func() (int, string) { return do(agent, true, "GET", "/session", "") },
			"clear the session":   func() (int, string) { return do(agent, true, "DELETE", "/session", "") },
		} {
			if code, b := call(); code != 404 && code != 403 {
				t.Fatalf("%s after the revocation: %d %s (want 403/404, never 500)", name, code, b)
			}
		}
	})

	t.Run("a member's membership is revoked while the model call is in flight", func(t *testing.T) {
		member := w.tenantMember("A", "tenant_agent", "active")
		chat.calls = 0
		chat.onCall = func(n int) {
			if n == 1 {
				w.exec(`UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, w.tenant["A"], member)
			}
		}
		chat.replies = []aiports.ChatResponse{{Text: "RESPOSTA QUE NÃO DEVE SER ENTREGUE AO MEMBRO", InputTokens: 77, OutputTokens: 9}}
		code, b := do(member, false, "POST", "/messages", body("rev-req-000003", ""))
		if (code != 404 && code != 403) || strings.Contains(b, "NÃO DEVE") {
			t.Fatalf("a revoked member in flight: %d %s (want 403/404 and no text)", code, b)
		}
		nothingStored(t, member, "rev-req-000003")
		if settledTokens(77) != 1 {
			t.Fatalf("the member's call (77 input tokens) must be on the budget, settled")
		}
	})
	// Codex (revocation fix): the last check IS the storing transaction. A person whose key to the assistant is gone cannot have an exchange written, even by a caller that skipped the early gate.
	t.Run("the transaction that stores the exchange refuses a person who lost the key to the assistant", func(t *testing.T) {
		role := uuid.New()
		w.exec(`INSERT INTO roles (id, tenant_id, key, name) VALUES ($1, $2, $3, 'Agente sem copilot')`, role, w.tenant["A"], "no-copilot-"+role.String())
		w.exec(`INSERT INTO role_permissions (role_id, permission_key) SELECT $1, rp.permission_key FROM role_permissions rp JOIN roles r ON r.id = rp.role_id
			WHERE r.tenant_id IS NULL AND r.key = 'tenant_agent' AND rp.permission_key <> 'copilot.use'`, role)
		u := w.user("member-no-copilot")
		w.exec(`INSERT INTO memberships (tenant_id, user_id, role_id, status) VALUES ($1, $2, $3, 'active')`, w.tenant["A"], u, role)
		store := copilotadapters.NewStore(w.app)
		sess, err := store.EnsureSession(w.ctx, w.tenant["A"], u, conv)
		w.must(err)
		_, _, err = store.SaveExchange(w.ctx, sess, "rev-req-000009", "", "pergunta", domain.Message{Role: domain.RoleAssistant, Text: "NÃO DEVE SER GRAVADA", Sources: []domain.Source{}}, nil)
		if !errors.Is(err, copilotapp.ErrAccessLost) {
			t.Fatalf("want ErrAccessLost from the storing transaction, got %v", err)
		}
		if n := w.count(`SELECT count(*) FROM copilot_messages WHERE tenant_id=$1 AND user_id=$2`, w.tenant["A"], u); n != 0 {
			t.Fatalf("%d message(s) written for a person without the key", n)
		}
	})
}
