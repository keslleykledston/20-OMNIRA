package adapters_test

// HML.04: a delegated agent's question is cancelled by the screen (access revoked) while the model is still working. On real PostgreSQL under the runtime role, through the
// real delegated door: the handler stops, the pooled connection comes back, and NOTHING is stored (no message, no proposal, no audit of an answer). The model call is cancelled
// on OUR side only; nothing here claims the provider stopped. Confirmation/execution of a proposal is a different request and is not touched (application tests).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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

// gateChat holds the model call until the test lets it go; honour=true ends it with the context's error (a provider call cancelled on our side), honour=false ignores the
// context and answers late.
type gateChat struct {
	started chan struct{}
	release chan struct{}
	honour  bool
}

func (g *gateChat) Chat(ctx context.Context, _ aiports.ChatRequest) (aiports.ChatResponse, error) {
	g.started <- struct{}{}
	if g.honour {
		<-ctx.Done()
		return aiports.ChatResponse{}, ctx.Err()
	}
	<-g.release
	return aiports.ChatResponse{Text: "RESPOSTA TARDIA"}, nil
}

func (w *world) askHandler(t *testing.T, chat aiports.ChatGenerator) http.Handler {
	t.Helper()
	tenancyadapters.EnableDelegatedServing(true)
	copilotadapters.EnableDelegation(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false); copilotadapters.EnableDelegation(false) })
	crm := newFakeK3G(t)
	_, resolver := w.crmAPI(t)
	w.k3gFor(t, "A", crm)
	perms := channeladapters.NewPostgresPermissionChecker(w.app)
	browse := ticketsapplication.NewCRMBrowseService(perms, ticketsadapters.NewConversationAuthorizer(w.app), ticketsadapters.NewLocalTicketStore(w.app), resolver)
	svc := copilotapp.NewService(copilotadapters.NewStore(w.app), copilotadapters.NewBackend(w.app, browse), chat, true, 600)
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

func TestCopilotAskCancelledByTheScreenStoresNothingAndFreesTheConnection(t *testing.T) {
	for _, tc := range []struct {
		name   string
		honour bool
	}{{"the model call honours the cancellation", true}, {"the model ignores it and answers late", false}} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			gate := &gateChat{started: make(chan struct{}, 1), release: make(chan struct{}), honour: tc.honour}
			h := w.askHandler(t, gate)
			conv := w.conv["A"]
			agent := w.hubAgent("agent-cancel")
			g := w.grant(agent, "A")
			keys := []string{"conversation.read", "copilot.use"}
			w.ceiling("A", keys...)
			w.grantKeys(g, keys...)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req := httptest.NewRequestWithContext(ctx, "POST", "/api/v1/tenants/"+w.tenant["A"].String()+"/conversations/"+conv.String()+"/copilot/messages",
				strings.NewReader(`{"text":"o que houve?","client_request_id":"cancel-req-0001"}`))
			req.Header.Set("X-Test-User", agent.String())
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Omnira-Acting-As", "hub:"+w.hub.String())
			rec := httptest.NewRecorder()
			done := make(chan struct{})
			go func() { h.ServeHTTP(rec, req); close(done) }()
			select {
			case <-gate.started:
			case <-time.After(10 * time.Second):
				t.Fatalf("the question never reached the model (status %d %s)", rec.Code, rec.Body.String())
			}
			if n := w.app.Stat().AcquiredConns(); n != 0 {
				t.Fatalf("a connection is held while the model works: %d", n) // the request's session is released before the provider is called
			}
			// the access is revoked and the screen drops the question
			w.exec(`UPDATE effective_access_grants SET status='revoked' WHERE id=$1`, g)
			start := time.Now()
			cancel()
			if !tc.honour {
				close(gate.release)
			}
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("the handler did not stop after the cancellation")
			}
			t.Logf("MEASURED cancel -> handler returned: %s", time.Since(start).Round(time.Millisecond))
			if strings.Contains(rec.Body.String(), "RESPOSTA TARDIA") {
				t.Fatalf("a cancelled question's answer was returned: %s", rec.Body.String())
			}
			deadline := time.Now().Add(2 * time.Second)
			for w.app.Stat().AcquiredConns() != 0 && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
			if n := w.app.Stat().AcquiredConns(); n != 0 {
				t.Fatalf("connections still held after the cancellation: %d", n)
			}
			if n := w.count(`SELECT count(*) FROM copilot_messages WHERE tenant_id = $1`, w.tenant["A"]); n != 0 {
				t.Fatalf("%d message(s) stored for a cancelled question", n)
			}
			if n := w.count(`SELECT count(*) FROM copilot_proposals WHERE tenant_id = $1`, w.tenant["A"]); n != 0 {
				t.Fatalf("%d proposal(s) stored for a cancelled question", n)
			}
			if n := w.count(`SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND action = 'copilot.ask'`, w.tenant["A"]); n != 0 {
				t.Fatalf("%d audit record(s) of an answer that was never given", n)
			}
			// the pool is whole: every connection can be taken again
			conns := make([]interface{ Release() }, 0, 4)
			for i := 0; i < 4; i++ {
				c, err := w.app.Acquire(w.ctx)
				w.must(err)
				conns = append(conns, c)
			}
			for _, c := range conns {
				c.Release()
			}
		})
	}
}
