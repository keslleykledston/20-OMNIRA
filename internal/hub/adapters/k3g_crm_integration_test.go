package adapters_test

// K3G CRM (P0, docs/architecture/K3G-CRM-INTEGRATION.md) on a real PostgreSQL with the application's own role, the REAL handlers and resolver
// (the credential stored and decrypted as the product does) and a FAKE K3G.
//
// FIXTURE, not the real CRM: the fake answers the paths of the official contract (OpenAPI "K3G CRM API" v1.61.1: GET /api/companies, POST/GET
// /api/support/tickets, GET /api/support/tickets/{id}) with the shapes PRODUCT.6-C1/6-H1 captured from the live CRM; the list key "tickets" and the
// item "name" are NOT VERIFIED (the spec types bodies as JsonValue). A pass here is a contract test, never "integration validated".
//
// What must hold:
//   - one mechanism registers in the CRM: a demand (service case) of the conversation gets its own ticket through the same idempotent create flow;
//     a case of ANOTHER conversation is refused before the CRM is called; member (Tenant A/B, revoked membership) and Hub delegate alike;
//   - a transport failure after the POST left is outcome_unknown: no retry, no second POST, the next intent waits for reconciliation;
//   - a group tied to a company only opens tickets for that company (never decided by a participant's phone);
//   - with the CRM down the context still answers with OMNIRA's own part; the attendance does not depend on it;
//   - the status poller reads the change with the tenant's own credential and records it for the conversation timeline.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	accountsadapters "github.com/omnira/omnira/internal/accounts/adapters"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	channelcrypto "github.com/omnira/omnira/internal/channels/adapters/crypto"
	"github.com/omnira/omnira/internal/hub/provisioning"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
	"github.com/omnira/omnira/internal/tool/connectors"
)

// fakeK3G is a FIXTURE of the K3G paths OMNIRA uses.
type fakeK3G struct {
	srv *httptest.Server
	mu  sync.Mutex

	down    bool // every path answers 503
	hangUp  bool // POST /api/support/tickets: the connection drops after the request arrived (a timeout seen from OMNIRA)
	nextID  int
	status  map[string]int // external id -> status code
	company map[string]string
	creates []map[string]any
	notes   []map[string]any // POST /timeline bodies (id of the ticket in "ticket")
	lists   []string
	auths   []string
	paths   []string // method + path of every request, in arrival order (a read of one ticket is "GET /api/support/tickets/<id>")

	// gate runs before a request is handled, outside the lock (set it before any request is made): lets a test widen a race or slow the CRM.
	gate func()
	// echoAuth: an unavailable CRM answers with the Authorization header it received in the body (a provider that echoes what it was sent).
	echoAuth bool
}

func newFakeK3G(t *testing.T) *fakeK3G {
	t.Helper()
	f := &fakeK3G{nextID: 30000, status: map[string]int{}, company: map[string]string{}}
	label := map[int]string{1: "Novo", 2: "Em atendimento", 3: "Planejado", 4: "Pendente", 5: "Resolvido", 6: "Encerrado"}
	f.srv = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if f.gate != nil {
			f.gate()
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		f.paths = append(f.paths, r.Method+" "+r.URL.Path)
		if f.down {
			rw.WriteHeader(http.StatusServiceUnavailable)
			if f.echoAuth {
				_, _ = rw.Write([]byte(`{"error":"unavailable for ` + r.Header.Get("Authorization") + `"}`))
			}
			return
		}
		ticket := func(id string) map[string]any {
			s := f.status[id]
			return map[string]any{"id": id, "statusId": s, "status": strconv.Itoa(s), "statusLabel": label[s], "companyId": f.company[id], "name": "chamado " + id,
				"crmCompany": map[string]any{"id": f.company[id], "name": "Empresa " + f.company[id]}, "technicianName": "Técnico Teste", "date_mod": "2026-12-01T10:00:00Z", "date": "2026-11-30T09:00:00Z", "content": "descrição de " + id}
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/companies":
			_ = json.NewEncoder(rw).Encode(map[string]any{"companies": []map[string]any{
				{"id": "co-1", "name": "Acme Telecom", "isActive": true},
				{"id": "co-2", "name": "Beta Redes", "isActive": true},
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/support/tickets":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.creates = append(f.creates, body)
			if f.hangUp {
				hj, _ := rw.(http.Hijacker)
				c, _, _ := hj.Hijack()
				_ = c.Close()
				return
			}
			f.nextID++
			id := strconv.Itoa(f.nextID)
			f.status[id] = 1
			f.company[id], _ = body["companyId"].(string)
			rw.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(rw).Encode(map[string]any{"ok": true, "source": "crm", "ticket": ticket(id)})
		case r.Method == http.MethodGet && r.URL.Path == "/api/support/tickets":
			q := r.URL.Query()
			f.lists = append(f.lists, r.URL.RawQuery)
			want, _ := strconv.Atoi(q.Get("status"))
			items := []map[string]any{}
			for id, s := range f.status {
				if f.company[id] == q.Get("companyId") && (s == want || q.Get("status") == "") {
					items = append(items, ticket(id))
				}
			}
			_ = json.NewEncoder(rw).Encode(map[string]any{"tickets": items, "page": 1, "pageSize": 50, "total": len(items), "totalPages": 1})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/support/tickets/") && strings.HasSuffix(r.URL.Path, "/timeline"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			body["ticket"] = strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/support/tickets/"), "/timeline")
			f.notes = append(f.notes, body)
			_ = json.NewEncoder(rw).Encode(map[string]any{"ok": true, "source": "crm", "followup": map[string]any{"id": "fu-" + strconv.Itoa(len(f.notes)), "eventId": "fu-" + strconv.Itoa(len(f.notes))}})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/support/tickets/") && strings.HasSuffix(r.URL.Path, "/status"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/support/tickets/"), "/status")
			var body map[string]int
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.status[id] = body["status"]
			_ = json.NewEncoder(rw).Encode(map[string]any{"ok": true, "source": "crm", "ticket": ticket(id)})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/support/tickets/") && strings.HasSuffix(r.URL.Path, "/timeline"):
			_ = json.NewEncoder(rw).Encode(map[string]any{"source": "crm", "timeline": []map[string]any{
				{"id": "ev-1", "eventId": "ev-1", "type": "ticket.created", "author": "Sistema", "date": "2026-11-30T09:00:00Z", "content": "aberto", "isPrivate": false, "attachments": []any{}},
				{"id": "ev-2", "eventId": "ev-2", "type": "ITILFollowup", "author": "Técnico Teste", "date": "2026-12-01T10:00:00Z", "content": "em análise", "isPrivate": true,
					"attachments": []map[string]any{{"id": "a1", "name": "print.png", "mime": "image/png", "size": 1234}}},
			}})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/support/tickets/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/support/tickets/")
			if _, ok := f.status[id]; !ok {
				rw.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(rw).Encode(map[string]any{"error": "not found"})
				return
			}
			_ = json.NewEncoder(rw).Encode(map[string]any{"ticket": ticket(id)})
		default:
			rw.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// reads counts the GETs of one ticket.
func (f *fakeK3G) reads(external string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, p := range f.paths {
		if p == "GET /api/support/tickets/"+external {
			n++
		}
	}
	return n
}

func (f *fakeK3G) createCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.creates)
}

func (f *fakeK3G) set(fn func(f *fakeK3G)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

// k3gFor stores the tenant's ERP connection exactly as the product does (the same helper shape as erpFor, with this fixture's address).
func (w *world) k3gFor(t *testing.T, tenantKey string, f *fakeK3G) uuid.UUID {
	t.Helper()
	return w.erpFor(t, tenantKey, &fakeERP{srv: f.srv})
}

type crmAPI struct {
	w *world
	h http.Handler
}

// crmAPI wires the real handlers as apps/api does for the K3G P0 routes: create (with the group company scope), read, the CRM context.
func (w *world) crmAPI(t *testing.T) (*crmAPI, *ticketsadapters.K3GTicketingRuntimeResolver) {
	t.Helper()
	return w.crmAPIWith(t, w.testCRMNet())
}

// testCRMNet is the network policy of these tests: the fake CRMs listen on plain http, loopback, an ephemeral port, so the operator release is
// "127.0.0.1/32 for each tenant of this world". Production uses connectors.NewCRMNet from the config (https, public, 443/8443).
func (w *world) testCRMNet() connectors.CRMNet {
	private := map[string][]string{}
	for _, id := range w.tenant {
		private[id.String()] = []string{"127.0.0.1/32"}
	}
	return connectors.CRMNet{AllowHTTP: true, AnyPort: true, Private: private}
}

func (w *world) crmAPIWith(t *testing.T, net connectors.CRMNet) (*crmAPI, *ticketsadapters.K3GTicketingRuntimeResolver) {
	t.Helper()
	tenancyadapters.EnableDelegatedServing(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false) })
	cipher, err := channelcrypto.NewAESGCM([]byte(erpCipherKey))
	w.must(err)
	resolver := ticketsadapters.NewK3GTicketingRuntimeResolver(w.app, channeladapters.NewPostgresChannelConnectionRepository(w.app), channeladapters.NewPostgresCredentialStore(w.app, cipher)).WithNet(net)
	perms := channeladapters.NewPostgresPermissionChecker(w.app)
	authorizer := ticketsadapters.NewConversationAuthorizer(w.app)
	local := ticketsadapters.NewLocalTicketStore(w.app)

	crm := inboxadapters.NewCRMHandlers(w.app)
	crm.SetCompanyDirectoryResolver(resolver)
	crm.SetExternalTicketService(ticketsapplication.NewService(perms, authorizer, ticketsadapters.NewAttemptStore(w.app), local, resolver).
		WithAccounts(accountsadapters.NewTicketAccountResolver(w.app)).WithCompanyScope(local))
	crm.SetReadTicketService(ticketsapplication.NewReadConversationTicketService(perms, authorizer, local))
	crm.SetCRMContextService(ticketsapplication.NewCRMContextService(perms, authorizer, local, resolver))

	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(w.app), tenancyadapters.NewPostgresTenantRepository(w.app))
	session := tenancyadapters.AuthorizationMiddleware(w.app, authz)
	who := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if u, err := uuid.Parse(r.Header.Get("X-Test-User")); err == nil {
				r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{UserID: u}))
			}
			next.ServeHTTP(rw, r)
		})
	}
	const t0 = "/api/v1/tenants/{tenant_id}"
	mux := http.NewServeMux()
	mux.Handle("POST "+t0+"/conversations/{conversation_id}/ticket", tenancyadapters.Delegable("ticket.create", who(session(http.HandlerFunc(crm.CreateTicket)))))
	mux.Handle("GET "+t0+"/conversations/{conversation_id}/crm/context", tenancyadapters.DelegableAny(who(session(http.HandlerFunc(crm.GetCRMContext))), "ticket.read", "ticket.create"))
	crm.SetCRMBrowseService(ticketsapplication.NewCRMBrowseService(perms, authorizer, local, resolver))
	mux.Handle("GET "+t0+"/conversations/{conversation_id}/crm/tickets", tenancyadapters.DelegableAny(who(session(http.HandlerFunc(crm.ListCRMTickets))), "ticket.read", "ticket.create"))
	mux.Handle("GET "+t0+"/conversations/{conversation_id}/crm/tickets/{external_id}", tenancyadapters.DelegableAny(who(session(http.HandlerFunc(crm.GetCRMTicket))), "ticket.read", "ticket.create"))
	mux.Handle("GET "+t0+"/conversations/{conversation_id}/timeline", who(session(http.HandlerFunc(inboxadapters.NewInboxAPIHandler(w.app).ListTimeline))))
	return &crmAPI{w: w, h: mux}, resolver
}

func (a *crmAPI) do(method, path, body string, user uuid.UUID, acting string, headers ...string) (int, map[string]any, string) {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Test-User", user.String())
	req.Header.Set("Content-Type", "application/json")
	if acting != "" {
		req.Header.Set("X-Omnira-Acting-As", acting)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	a.h.ServeHTTP(rec, req)
	var m map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &m)
	return rec.Code, m, rec.Body.String()
}

var caseSeq int64 = 7000

// demand adds a case (demand) to the conversation's open service session (one per conversation, opened here when there is none), as the platform
// would (system session: the session triggers only let the platform open a protocol outside an attended conversation).
func (w *world) demand(tenantKey string, conv uuid.UUID, title string) uuid.UUID {
	w.t.Helper()
	caseSeq++
	kase := uuid.New()
	w.sys(func(ctx context.Context, q platformdb.Querier) {
		var sess uuid.UUID
		if err := q.QueryRow(ctx, `SELECT id FROM service_sessions WHERE tenant_id = $1 AND conversation_id = $2 AND closed_at IS NULL`, w.tenant[tenantKey], conv).Scan(&sess); err != nil {
			sess = uuid.New()
			_, err := q.Exec(ctx, `INSERT INTO service_sessions (id, tenant_id, protocol, protocol_sequence, conversation_id, opened_source) VALUES ($1,$2,$3,$4,$5,'system')`,
				sess, w.tenant[tenantKey], "KCR-"+strconv.FormatInt(caseSeq, 10), caseSeq, conv)
			w.must(err)
		}
		_, err := q.Exec(ctx, `INSERT INTO service_cases (id, tenant_id, case_number, case_sequence, title, origin_session_id) VALUES ($1,$2,$3,$4,$5,$6)`,
			kase, w.tenant[tenantKey], "OC-"+strconv.FormatInt(caseSeq, 10), caseSeq, title, sess)
		w.must(err)
		_, err = q.Exec(ctx, `INSERT INTO service_case_sessions (tenant_id, case_id, session_id, relation) VALUES ($1,$2,$3,'origin')`, w.tenant[tenantKey], kase, sess)
		w.must(err)
	})
	return kase
}

func caseBody(company, subject string, kase uuid.UUID) string {
	return `{"selected_customer_external_id":"` + company + `","subject":"` + subject + `","service_case_id":"` + kase.String() + `"}`
}

func TestK3GDemandTicketsMemberTenantsAndDelegate(t *testing.T) {
	w := newWorld(t)
	w.connect("A")
	w.connect("B")
	crm := newFakeK3G(t)
	api, _ := w.crmAPI(t)
	w.k3gFor(t, "A", crm)
	w.k3gFor(t, "B", crm)
	convA, convA2, convB := w.conv["A"], w.conv["A2"], w.conv["B"]
	member := w.tenantMember("A", "tenant_agent", "active")
	memberB := w.tenantMember("B", "tenant_agent", "active")
	w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, convA, member)
	w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, convB, memberB)
	urlA := "/api/v1/tenants/" + w.tenant["A"].String() + "/conversations/" + convA.String() + "/ticket"
	urlB := "/api/v1/tenants/" + w.tenant["B"].String() + "/conversations/" + convB.String() + "/ticket"

	case1 := w.demand("A", convA, "Sem sinal")
	elsewhere := w.demand("A", convA2, "Outra conversa")

	t.Run("a member opens the demand's own CRM ticket: one POST, a topic-scoped ticket tied to the demand", func(t *testing.T) {
		code, _, b := api.do("POST", urlA, caseBody("co-1", "Sem sinal", case1), member, "", "Idempotency-Key", "case-1-key-0001")
		if code != 201 {
			t.Fatalf("create: %d %s", code, b)
		}
		if n := crm.createCount(); n != 1 {
			t.Fatalf("CRM POSTs: %d, want 1", n)
		}
		got := w.ownerOne(`SELECT provider || ':' || topic_scoped || ':' || sync_status FROM tickets WHERE tenant_id = $1 AND service_case_id = $2 AND external_ticket_id IS NOT NULL`, w.tenant["A"], case1)
		if got != "k3g:true:synced" {
			t.Fatalf("demand ticket = %q", got)
		}
	})

	t.Run("the same demand again (another key) finds its ticket linked: 409, no second POST", func(t *testing.T) {
		code, m, b := api.do("POST", urlA, caseBody("co-1", "Sem sinal", case1), member, "", "Idempotency-Key", "case-1-key-0002")
		if code != 409 || m["code"] != "TICKET_ALREADY_LINKED" {
			t.Errorf("again: %d %s", code, b)
		}
		if n := crm.createCount(); n != 1 {
			t.Errorf("CRM POSTs: %d, want still 1", n)
		}
		// the same key with another payload is a mismatch even though the ticket is linked (Codex review MEDIUM)
		if code, _, b := api.do("POST", urlA, caseBody("co-1", "Outro assunto", case1), member, "", "Idempotency-Key", "case-1-key-0001"); code != 422 {
			t.Errorf("same key, other payload: %d %s, want 422", code, b)
		}
	})

	t.Run("a demand of another conversation is refused before the CRM is called", func(t *testing.T) {
		code, m, b := api.do("POST", urlA, caseBody("co-1", "x", elsewhere), member, "", "Idempotency-Key", "case-else-key-01")
		if code != 404 || m["code"] != "CASE_NOT_IN_CONVERSATION" {
			t.Errorf("other conversation's case: %d %s", code, b)
		}
		if n := crm.createCount(); n != 1 {
			t.Errorf("CRM POSTs: %d, want still 1", n)
		}
	})

	t.Run("Tenant A/B: A's member cannot use B's path, and A's demand id means nothing in B", func(t *testing.T) {
		if code, _, b := api.do("POST", urlB, caseBody("co-1", "x", case1), member, "", "Idempotency-Key", "cross-key-00001"); code != 403 && code != 404 {
			t.Errorf("A's member on B: %d %s", code, b)
		}
		code, m, b := api.do("POST", urlB, caseBody("co-1", "x", case1), memberB, "", "Idempotency-Key", "cross-key-00002")
		if code != 404 || m["code"] != "CASE_NOT_IN_CONVERSATION" {
			t.Errorf("A's case on B's conversation: %d %s", code, b)
		}
		if n := crm.createCount(); n != 1 {
			t.Errorf("CRM POSTs: %d, want still 1", n)
		}
		if n := w.n(memberB, `SELECT count(*) FROM tickets WHERE tenant_id = $1`, w.tenant["A"]); n != 0 {
			t.Errorf("B's member reads %d of A's tickets", n)
		}
	})

	// the authorization middleware answers a revoked membership like an unknown tenant (404, it does not reveal the tenant): fail closed either way
	t.Run("a revoked membership opens nothing and reads no context", func(t *testing.T) {
		case2 := w.demand("A", convA, "Lentidão")
		w.exec(`UPDATE memberships SET status = 'revoked' WHERE tenant_id = $1 AND user_id = $2`, w.tenant["A"], member)
		if code, _, b := api.do("POST", urlA, caseBody("co-1", "x", case2), member, "", "Idempotency-Key", "revoked-key-0001"); code != 403 && code != 404 {
			t.Errorf("revoked create: %d %s", code, b)
		}
		if code, _, b := api.do("GET", strings.TrimSuffix(urlA, "/ticket")+"/crm/context", "", member, ""); code != 403 && code != 404 {
			t.Errorf("revoked context: %d %s", code, b)
		}
		if n := crm.createCount(); n != 1 {
			t.Errorf("CRM POSTs: %d, want still 1", n)
		}
		w.exec(`UPDATE memberships SET status = 'active' WHERE tenant_id = $1 AND user_id = $2`, w.tenant["A"], member)
	})

	hub := "hub:" + w.hub.String()
	t.Run("a Hub delegate with ticket.create AND service.read opens a demand ticket of the conversation it holds", func(t *testing.T) {
		keys := append(append([]string{}, provisioning.ServingPresets["chamados"]...), "service.read")
		agent := w.ticketAgent(t, "case-agent", "A", keys...)
		w.ceiling("A", keys...)
		w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, convA, agent)
		case3 := w.demand("A", convA, "Troca de equipamento")
		code, _, b := api.do("POST", urlA, caseBody("co-1", "Troca", case3), agent, hub, "Idempotency-Key", "deleg-case-key-1")
		if code != 201 {
			t.Fatalf("delegate create: %d %s", code, b)
		}
		if n := crm.createCount(); n != 2 {
			t.Errorf("CRM POSTs: %d, want 2", n)
		}
		// the narrow insert policy: a delegate may insert ONLY a case ticket of a visible conversation, never a plain one
		w.attend(agent, "A", func(ctx context.Context, q platformdb.Querier) {
			if err := w.try(ctx, q, `INSERT INTO tickets (tenant_id, conversation_id, status, subject, topic_scoped) VALUES ($1,$2,'open','x',true)`, w.tenant["A"], convA); err == nil {
				t.Error("a delegate inserted a ticket that belongs to no demand")
			}
			if err := w.try(ctx, q, `INSERT INTO tickets (tenant_id, conversation_id, status, subject, topic_scoped, service_case_id) VALUES ($1,$2,'open','x',true,$3)`, w.tenant["A"], convA, elsewhere); err == nil {
				t.Error("a delegate inserted a ticket for a demand of another conversation")
			}
			if err := w.try(ctx, q, `UPDATE tickets SET service_case_id = $2 WHERE service_case_id = $3`, w.tenant["A"], elsewhere, case3); err == nil {
				t.Error("a demand ticket was re-pointed to another demand")
			}
		})
		if code, _, _ := api.do("POST", urlB, caseBody("co-1", "x", case3), agent, hub, "Idempotency-Key", "deleg-case-key-2"); code != 404 && code != 403 {
			t.Errorf("delegate on an instance without grant: %d", code)
		}
	})

	t.Run("a delegate without service.read cannot see the demand, so it cannot open its ticket", func(t *testing.T) {
		agent := w.ticketAgent(t, "case-agent-noservice", "A")
		w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, convA, agent)
		case4 := w.demand("A", convA, "Mudança de endereço")
		code, m, b := api.do("POST", urlA, caseBody("co-1", "x", case4), agent, hub, "Idempotency-Key", "deleg-nosvc-key1")
		if code != 404 || m["code"] != "CASE_NOT_IN_CONVERSATION" {
			t.Errorf("no service.read: %d %s", code, b)
		}
		if n := crm.createCount(); n != 2 {
			t.Errorf("CRM POSTs: %d, want still 2", n)
		}
	})
}

func TestK3GTimeoutIsOutcomeUnknownWithNoSecondPost(t *testing.T) {
	w := newWorld(t)
	w.connect("A")
	crm := newFakeK3G(t)
	api, _ := w.crmAPI(t)
	w.k3gFor(t, "A", crm)
	conv := w.conv["A"]
	member := w.tenantMember("A", "tenant_agent", "active")
	w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, conv, member)
	url := "/api/v1/tenants/" + w.tenant["A"].String() + "/conversations/" + conv.String() + "/ticket"
	kase := w.demand("A", conv, "Sem sinal")
	crm.set(func(f *fakeK3G) { f.hangUp = true })

	code, m, b := api.do("POST", url, caseBody("co-1", "Sem sinal", kase), member, "", "Idempotency-Key", "timeout-key-0001")
	if code != 409 || m["code"] != "TICKET_RECONCILIATION_REQUIRED" {
		t.Fatalf("dropped connection: %d %s, want 409 TICKET_RECONCILIATION_REQUIRED", code, b)
	}
	if got := w.ownerOne(`SELECT state FROM ticket_external_create_attempts WHERE tenant_id = $1 AND idempotency_key = 'timeout-key-0001'`, w.tenant["A"]); got != "outcome_unknown" {
		t.Fatalf("attempt state = %q", got)
	}
	crm.set(func(f *fakeK3G) { f.hangUp = false })
	for _, key := range []string{"timeout-key-0001", "timeout-key-0002"} {
		if code, m, b := api.do("POST", url, caseBody("co-1", "Sem sinal", kase), member, "", "Idempotency-Key", key); code != 409 || m["code"] != "TICKET_RECONCILIATION_REQUIRED" {
			t.Errorf("after the unknown outcome (%s): %d %s", key, code, b)
		}
	}
	if n := crm.createCount(); n != 1 {
		t.Fatalf("CRM POSTs: %d, want exactly 1 (never a blind retry)", n)
	}
	if n := w.count(`SELECT count(*) FROM tickets WHERE tenant_id = $1 AND service_case_id = $2 AND external_ticket_id IS NOT NULL`, w.tenant["A"], kase); n != 0 {
		t.Errorf("a ticket was linked without proof: %d", n)
	}
}

// The group journey with the FIXTURE CRM: the group is the company's; the context identifies it by the group's link (never a phone); a ticket for
// another company is refused; the demand ticket is opened; the CRM moves it; the poller sees it with the tenant's credential and the conversation
// timeline gets the event; with the CRM down the context still answers with OMNIRA's part.
func TestK3GGroupJourneyWithAFakeCRM(t *testing.T) {
	w := newWorld(t)
	crm := newFakeK3G(t)
	api, resolver := w.crmAPI(t)
	connERP := w.k3gFor(t, "A", crm)
	wa := w.channelConnection("A")
	group := w.waGroup("A", wa, "120363000000000001@g.us", "Acme - suporte", true)
	acme := w.account("A", "Acme Telecom")
	w.exec(`INSERT INTO account_external_links (tenant_id, account_id, provider, connection_id, external_company_id, source) VALUES ($1,$2,'k3g',$3,'co-1','directory_selection')`, w.tenant["A"], acme, connERP)
	w.exec(`UPDATE wa_groups SET account_id = $2 WHERE id = $1`, group, acme)
	conv := uuid.New()
	w.exec(`INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, queue_id) VALUES ($1,$2,$3,$4,'group','Acme - suporte',$5)`,
		conv, w.tenant["A"], group, wa, w.queue1["A"])
	member := w.tenantMember("A", "tenant_agent", "active")
	w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, conv, member)
	base := "/api/v1/tenants/" + w.tenant["A"].String() + "/conversations/" + conv.String()
	// an older ticket of the company, already open in the CRM
	crm.set(func(f *fakeK3G) { f.status["29999"] = 4; f.company["29999"] = "co-1" })

	t.Run("the context identifies the group's company and lists its open CRM tickets", func(t *testing.T) {
		code, m, b := api.do("GET", base+"/crm/context", "", member, "")
		if code != 200 || m["identification"] != "identified" || m["crm_available"] != true || !strings.Contains(b, "co-1") || !strings.Contains(b, "29999") {
			t.Fatalf("context: %d %s", code, b)
		}
		crm.mu.Lock()
		lists := append([]string{}, crm.lists...)
		crm.mu.Unlock()
		for _, q := range lists {
			if !strings.Contains(q, "companyId=co-1") {
				t.Errorf("a list without the group's company: %s", q)
			}
		}
	})

	kase := w.demand("A", conv, "Link caiu na filial")
	t.Run("a ticket for a company that is not the group's is refused before the CRM is called", func(t *testing.T) {
		code, m, b := api.do("POST", base+"/ticket", caseBody("co-2", "Link caiu", kase), member, "", "Idempotency-Key", "group-wrong-co-01")
		if code != 422 || m["code"] != "COMPANY_NOT_LINKED_TO_GROUP" {
			t.Fatalf("other company: %d %s", code, b)
		}
		if n := crm.createCount(); n != 0 {
			t.Fatalf("CRM POSTs: %d, want 0", n)
		}
	})

	var external string
	t.Run("the demand ticket is opened for the group's company", func(t *testing.T) {
		code, _, b := api.do("POST", base+"/ticket", caseBody("co-1", "Link caiu", kase), member, "", "Idempotency-Key", "group-right-co-1")
		if code != 201 {
			t.Fatalf("create: %d %s", code, b)
		}
		crm.mu.Lock()
		last := crm.creates[len(crm.creates)-1]
		crm.mu.Unlock()
		if last["companyId"] != "co-1" {
			t.Fatalf("the CRM received %v", last)
		}
		external = w.ownerOne(`SELECT external_ticket_id FROM tickets WHERE tenant_id = $1 AND service_case_id = $2`, w.tenant["A"], kase)
	})

	t.Run("the CRM resolves it; the poller reads it with the tenant's credential and the timeline gets the event", func(t *testing.T) {
		crm.set(func(f *fakeK3G) { f.status[external] = 5 })
		poller := ticketsapplication.NewStatusPoller(ticketsadapters.NewLocalTicketStore(w.app), resolver,
			func(ctx context.Context, fn func(context.Context) error) error {
				return platformdb.WithTenantSession(ctx, w.app, uuid.Nil, true, fn)
			},
			func(ctx context.Context, tenant uuid.UUID, fn func(context.Context) error) error {
				return platformdb.WithSystemTenantSession(ctx, w.app, tenant, fn)
			})
		poller.MinAge = 0
		poller.Batch = 10000
		poller.Tick(context.Background())
		if got := w.ownerOne(`SELECT external_status FROM tickets WHERE tenant_id = $1 AND service_case_id = $2`, w.tenant["A"], kase); got != "5" {
			t.Fatalf("projection after poll: %q, want 5", got)
		}
		if got := w.ownerOne(`SELECT COALESCE(from_status,'') || '>' || to_status || ':' || source FROM ticket_external_status_events WHERE tenant_id = $1 AND external_ticket_id = $2`, w.tenant["A"], external); got != "1>5:poll" {
			t.Fatalf("status event = %q", got)
		}
		if n := w.n(member, `SELECT count(*) FROM ticket_external_status_events WHERE conversation_id = $1`, conv); n != 1 {
			t.Errorf("the member reads %d status events of the conversation, want 1", n)
		}
		// the conversation timeline the agent reads (the real handler and query) shows the change
		if code, _, b := api.do("GET", base+"/timeline", "", member, ""); code != 200 || !strings.Contains(b, "ticket_status_changed") || !strings.Contains(b, external) {
			t.Errorf("timeline: %d %s", code, b)
		}
		// a second tick with nothing new writes nothing
		poller.Tick(context.Background())
		if n := w.count(`SELECT count(*) FROM ticket_external_status_events WHERE tenant_id = $1 AND external_ticket_id = $2`, w.tenant["A"], external); n != 1 {
			t.Errorf("events after an idle tick: %d, want 1", n)
		}
	})

	t.Run("with the CRM down the context still answers with OMNIRA's own tickets", func(t *testing.T) {
		crm.set(func(f *fakeK3G) { f.down = true })
		code, m, b := api.do("GET", base+"/crm/context", "", member, "")
		if code != 200 || m["crm_available"] != false || !strings.Contains(b, external) {
			t.Fatalf("context with the CRM down: %d %s", code, b)
		}
	})

	t.Run("a group whose company has no CRM link opens no ticket at all (fail closed)", func(t *testing.T) {
		crm.set(func(f *fakeK3G) { f.down = false })
		w.exec(`UPDATE account_external_links SET status = 'inactive' WHERE tenant_id = $1 AND account_id = $2`, w.tenant["A"], acme)
		k2 := w.demand("A", conv, "Outra demanda")
		before := crm.createCount()
		code, m, b := api.do("POST", base+"/ticket", caseBody("co-1", "x", k2), member, "", "Idempotency-Key", "group-nolink-key1")
		if code != 422 || m["code"] != "COMPANY_NOT_LINKED_TO_GROUP" {
			t.Errorf("no active link: %d %s", code, b)
		}
		if crm.createCount() != before {
			t.Error("the CRM was called")
		}
	})
}

// Codex review HIGH on a real database: with the production policy (no release), a tenant whose stored base_url is a loopback http address gets no
// runtime at all: the ticket and the context answer "not available", and the fake CRM never receives the token.
func TestK3GStrictPolicyNeverSendsTheTokenToALoopbackCRM(t *testing.T) {
	w := newWorld(t)
	crm := newFakeK3G(t)
	api, _ := w.crmAPIWith(t, connectors.CRMNet{})
	w.k3gFor(t, "A", crm)
	conv := w.conv["A"]
	member := w.tenantMember("A", "tenant_agent", "active")
	w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, conv, member)
	base := "/api/v1/tenants/" + w.tenant["A"].String() + "/conversations/" + conv.String()
	kase := w.demand("A", conv, "Sem sinal")
	if code, _, b := api.do("POST", base+"/ticket", caseBody("co-1", "x", kase), member, "", "Idempotency-Key", "strict-key-00001"); code != 503 {
		t.Errorf("create with an unsafe base_url: %d %s, want 503", code, b)
	}
	if code, m, b := api.do("GET", base+"/crm/context", "", member, ""); code != 200 || m["crm_available"] == true {
		t.Errorf("context with an unsafe base_url: %d %s", code, b)
	}
	crm.mu.Lock()
	defer crm.mu.Unlock()
	if len(crm.auths) != 0 {
		t.Fatalf("the fake CRM received %d requests carrying the token", len(crm.auths))
	}
}

// Codex review MEDIUM: tickets that always fail (the CRM answers 404, or anything else) must not take every batch: each failure pushes that
// ticket's next attempt back, so a good ticket behind 50 bad ones is still read within a few ticks.
func TestK3GPollerFailuresBackOffAndDoNotStarveTheOthers(t *testing.T) {
	w := newWorld(t)
	crm := newFakeK3G(t)
	_, resolver := w.crmAPI(t)
	w.k3gFor(t, "A", crm)
	conv := w.conv["A"]
	for i := 0; i < 50; i++ { // never synced, so they come first; the CRM does not know them
		w.exec(`INSERT INTO tickets (tenant_id, conversation_id, status, subject, topic_scoped, provider, external_ticket_id, external_status, sync_status)
		        VALUES ($1,$2,'open','x',true,'k3g',$3,'1','synced')`, w.tenant["A"], conv, "gone-"+strconv.Itoa(i))
	}
	crm.set(func(f *fakeK3G) { f.status["40001"] = 5; f.company["40001"] = "co-1" })
	good := uuid.New()
	w.exec(`INSERT INTO tickets (id, tenant_id, conversation_id, status, subject, topic_scoped, provider, external_ticket_id, external_status, sync_status, last_synced_at)
	        VALUES ($1,$2,$3,'open','bom',true,'k3g','40001','1','synced', now() - interval '1 hour')`, good, w.tenant["A"], conv)

	poller := ticketsapplication.NewStatusPoller(ticketsadapters.NewLocalTicketStore(w.app), resolver,
		func(ctx context.Context, fn func(context.Context) error) error {
			return platformdb.WithTenantSession(ctx, w.app, uuid.Nil, true, fn)
		},
		func(ctx context.Context, tenant uuid.UUID, fn func(context.Context) error) error {
			return platformdb.WithSystemTenantSession(ctx, w.app, tenant, fn)
		})
	poller.MinAge = 0
	poller.Batch = 50
	for i := 0; i < 4; i++ {
		poller.Tick(context.Background())
	}
	if got := w.ownerOne(`SELECT external_status FROM tickets WHERE id = $1`, good); got != "5" {
		t.Fatalf("the good ticket behind 50 failing ones was never read: external_status = %q", got)
	}
	if n := w.count(`SELECT count(*) FROM tickets WHERE tenant_id = $1 AND external_ticket_id LIKE 'gone-%' AND external_poll_next_at > now()`, w.tenant["A"]); n != 50 {
		t.Errorf("failing tickets with a future next attempt: %d, want 50", n)
	}
}

// Codex review round 2 (MEDIUM), on a real database: when one tenant's session cannot be opened, its tickets back off through the platform session
// (RLS lets the platform write that, nobody else) and the other tenant is read.
func TestK3GPollerATenantWhoseSessionFailsBacksOffAndTheOtherIsRead(t *testing.T) {
	w := newWorld(t)
	crm := newFakeK3G(t)
	_, resolver := w.crmAPI(t)
	w.k3gFor(t, "A", crm)
	w.k3gFor(t, "B", crm)
	crm.set(func(f *fakeK3G) { f.status["50001"] = 5; f.company["50001"] = "co-1" })
	for i := 0; i < 5; i++ {
		w.exec(`INSERT INTO tickets (tenant_id, conversation_id, status, subject, topic_scoped, provider, external_ticket_id, external_status, sync_status)
		        VALUES ($1,$2,'open','x',true,'k3g',$3,'1','synced')`, w.tenant["B"], w.conv["B"], "b-"+strconv.Itoa(i))
	}
	good := uuid.New()
	w.exec(`INSERT INTO tickets (id, tenant_id, conversation_id, status, subject, topic_scoped, provider, external_ticket_id, external_status, sync_status, last_synced_at)
	        VALUES ($1,$2,$3,'open','bom',true,'k3g','50001','1','synced', now() - interval '1 hour')`, good, w.tenant["A"], w.conv["A"])
	poller := ticketsapplication.NewStatusPoller(ticketsadapters.NewLocalTicketStore(w.app), resolver,
		func(ctx context.Context, fn func(context.Context) error) error {
			return platformdb.WithTenantSession(ctx, w.app, uuid.Nil, true, fn)
		},
		func(ctx context.Context, tenant uuid.UUID, fn func(context.Context) error) error {
			if tenant == w.tenant["B"] {
				return errors.New("tenant session could not be opened")
			}
			return platformdb.WithSystemTenantSession(ctx, w.app, tenant, fn)
		})
	poller.MinAge, poller.Batch = 0, 5
	for i := 0; i < 4; i++ {
		poller.Tick(context.Background())
	}
	if got := w.ownerOne(`SELECT external_status FROM tickets WHERE id = $1`, good); got != "5" {
		t.Fatalf("tenant A's ticket was never read behind tenant B: %q", got)
	}
	if n := w.count(`SELECT count(*) FROM tickets WHERE tenant_id = $1 AND external_ticket_id LIKE 'b-%' AND external_poll_next_at > now()`, w.tenant["B"]); n != 5 {
		t.Errorf("tenant B's tickets backing off: %d, want 5", n)
	}
}

func (f *fakeK3G) noteCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.notes)
}

func (f *fakeK3G) statusOf(id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status[id]
}
