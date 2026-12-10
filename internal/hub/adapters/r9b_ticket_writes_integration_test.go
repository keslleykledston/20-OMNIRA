package adapters_test

// CP.09 R9 (class 3/4: writes to the CRM). Status change, note and ticket creation used to keep the request's transaction open while they waited for the CRM
// (and recorded their intent INSIDE it, so a failed commit or a dead process after the request left erased the in_flight row and the same Idempotency-Key sent
// the request again). They now record the intent in a short committed session, wait with no connection, record the result in a system session of the attempt's
// own tenant and revalidate the agent in a last short session.
//
// Everything runs on a real PostgreSQL, with the application's role, a pool of 2 connections and the REAL handlers/services/stores; the CRM is a fixture HTTP
// server whose endpoints can be held (entered/release channels, no sleeps). Nothing here proves the real CRM answers like the fixture.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	accountsadapters "github.com/omnira/omnira/internal/accounts/adapters"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	channelcrypto "github.com/omnira/omnira/internal/channels/adapters/crypto"
	crmevidenceadapters "github.com/omnira/omnira/internal/crmevidence/adapters"
	"github.com/omnira/omnira/internal/entitlements"
	hubadapters "github.com/omnira/omnira/internal/hub/adapters"
	"github.com/omnira/omnira/internal/hub/provisioning"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	messagesadapters "github.com/omnira/omnira/internal/messages/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	"github.com/omnira/omnira/internal/testhelpers"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
)

// ---------------------------------------------------------------------------------------------------------------------------------------------------------
// the fixture CRM

type r9Gate struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func newR9Gate() *r9Gate {
	return &r9Gate{entered: make(chan struct{}, 16), release: make(chan struct{})}
}
func (g *r9Gate) open() { g.once.Do(func() { close(g.release) }) }

// r9CRM answers the endpoints the three writes use. A held endpoint signals `entered` and waits for `release` (or for the caller to go away).
type r9CRM struct {
	srv   *httptest.Server
	mu    sync.Mutex
	gates map[string]*r9Gate
	modes map[string]string
	hits  map[string]int
}

func newR9CRM(t *testing.T) *r9CRM {
	t.Helper()
	c := &r9CRM{gates: map[string]*r9Gate{}, modes: map[string]string{}, hits: map[string]int{}}
	c.srv = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var name string
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/companies":
			name = "list"
		case r.Method == http.MethodPost && r.URL.Path == "/api/support/tickets":
			name = "create"
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/timeline"):
			name = "note"
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/status"):
			name = "status"
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/support/tickets/"):
			name = "get"
		default:
			rw.WriteHeader(http.StatusNotFound)
			return
		}
		c.mu.Lock()
		c.hits[name]++
		n := c.hits[name]
		g, mode := c.gates[name], c.modes[name]
		c.mu.Unlock()
		if g != nil {
			g.entered <- struct{}{}
			select {
			case <-g.release:
			case <-r.Context().Done():
			}
		}
		switch mode {
		case "hangup":
			hj, _ := rw.(http.Hijacker)
			conn, _, err := hj.Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		case "badbody":
			_, _ = rw.Write([]byte(`<html>ok</html>`))
			return
		}
		switch name {
		case "list":
			_ = json.NewEncoder(rw).Encode(map[string]any{"companies": []map[string]any{{"id": "co-1", "name": "Acme Telecom", "isActive": true}}})
		case "create":
			rw.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(rw).Encode(map[string]any{"ok": true, "source": "crm", "ticket": map[string]any{"id": 28180 + n, "statusId": 1, "status": "1", "statusLabel": "Novo"}})
		case "note":
			_ = json.NewEncoder(rw).Encode(map[string]any{"ok": true, "source": "crm", "followup": map[string]any{"id": fmt.Sprintf("fu-%d", n), "content": "x", "attachments": []any{}, "source": "crm"}})
		case "status":
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/support/tickets/"), "/status")
			var body struct {
				Status int `json:"status"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(rw).Encode(map[string]any{"ok": true, "ticket": map[string]any{"id": id, "statusId": body.Status, "status": fmt.Sprint(body.Status), "statusLabel": "Resolvido"}})
		case "get":
			id := strings.TrimPrefix(r.URL.Path, "/api/support/tickets/")
			_ = json.NewEncoder(rw).Encode(map[string]any{"ticket": map[string]any{"id": id, "statusId": 2, "status": "2", "statusLabel": "Em andamento"}})
		}
	}))
	t.Cleanup(c.srv.Close)
	t.Cleanup(func() { // runs BEFORE srv.Close: a failed assertion must not leave a held request, Close would wait for it
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, g := range c.gates {
			g.open()
		}
	})
	return c
}

func (c *r9CRM) hold(name string) *r9Gate {
	c.mu.Lock()
	defer c.mu.Unlock()
	g := newR9Gate()
	c.gates[name] = g
	return g
}

func (c *r9CRM) release(name string) {
	c.mu.Lock()
	g := c.gates[name]
	delete(c.gates, name)
	c.mu.Unlock()
	if g != nil {
		g.open()
	}
}

func (c *r9CRM) mode(name, m string) { c.mu.Lock(); c.modes[name] = m; c.mu.Unlock() }
func (c *r9CRM) n(name string) int   { c.mu.Lock(); defer c.mu.Unlock(); return c.hits[name] }

func (g *r9Gate) waitEntered(t *testing.T) {
	t.Helper()
	select {
	case <-g.entered:
	case <-time.After(15 * time.Second):
		t.Fatal("the request never reached the CRM")
	}
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------------
// the environment: real handlers on a pool of 2 connections

type r9Env struct {
	t       *testing.T
	w       *world
	crm     *r9CRM
	small   *pgxpool.Pool
	appName string
	h       http.Handler
	notes   *ticketsapplication.AddExternalTicketNoteService
	status  *ticketsapplication.UpdateExternalTicketStatusService
	create  *ticketsapplication.Service
	keys    []string
	seq     int
}

type r9Actor struct {
	user   uuid.UUID
	acting string
	revoke func()
	name   string
}

func newR9Env(t *testing.T) *r9Env {
	t.Helper()
	w := newWorld(t)
	_, appURL := testhelpers.RequireIntegrationDatabase(t)
	cfg, err := pgxpool.ParseConfig(appURL)
	w.must(err)
	cfg.MaxConns = 2
	cfg.ConnConfig.RuntimeParams["application_name"] = "r9b-" + uuid.NewString()[:8]
	small, err := pgxpool.NewWithConfig(w.ctx, cfg)
	w.must(err)
	t.Cleanup(small.Close)
	e := &r9Env{t: t, w: w, crm: newR9CRM(t), small: small, appName: cfg.ConnConfig.RuntimeParams["application_name"]}
	w.connect("A")
	w.erpFor(t, "A", &fakeERP{srv: e.crm.srv})
	e.keys = append(append([]string{}, provisioning.ServingPresets["chamados"]...), "ticket.update")
	w.ceiling("A", e.keys...)
	e.h = e.api()
	return e
}

func (e *r9Env) api() http.Handler {
	w, p := e.w, e.small
	tenancyadapters.EnableDelegatedServing(true)
	e.t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false) })
	cipher, err := channelcrypto.NewAESGCM([]byte(erpCipherKey))
	w.must(err)
	resolver := ticketsadapters.NewK3GTicketingRuntimeResolver(p, channeladapters.NewPostgresChannelConnectionRepository(p), channeladapters.NewPostgresCredentialStore(p, cipher)).WithNet(w.testCRMNet())
	perms := channeladapters.NewPostgresPermissionChecker(p)
	authorizer := ticketsadapters.NewConversationAuthorizer(p)
	localTickets := ticketsadapters.NewLocalTicketStore(p)
	e.create = ticketsapplication.NewService(perms, authorizer, ticketsadapters.NewAttemptStore(p), localTickets, resolver).WithAccounts(accountsadapters.NewTicketAccountResolver(p))
	e.status = ticketsapplication.NewUpdateExternalTicketStatusService(perms, authorizer, ticketsadapters.NewStatusMutationAttemptStore(p), localTickets, resolver).
		WithHubGate(func(ctx context.Context, tenant uuid.UUID) error {
			err := entitlements.NewChecker(p).Gate(ctx, tenant, entitlements.HubTicketStatus)
			if errors.Is(err, entitlements.ErrDisabled) {
				return ticketsapplication.ErrHubStatusDisabled
			}
			return err
		})
	e.notes = ticketsapplication.NewAddExternalTicketNoteService(perms, authorizer, ticketsadapters.NewNoteAttemptStore(p), localTickets, resolver, auditadapters.NewPostgresAuditEventRepository(p))
	crm := inboxadapters.NewCRMHandlers(p)
	crm.SetCompanyDirectoryResolver(resolver)
	crm.SetExternalTicketService(e.create)
	crm.SetUpdateExternalTicketStatusService(e.status)
	crm.SetAddTicketNoteService(e.notes)
	crm.SetConversationContactReader(inboxadapters.NewPostgresConversationContacts(p))
	crm.SetEvidenceStore(crmevidenceadapters.NewPostgresEvidenceStore(p))
	crm.SetDelegatedTicketOpenNotifier(hubadapters.NewDelegatedWrites(p).TicketOpenedNotice(messagesadapters.NewPostgresOutboundStore(p)))

	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(p), tenancyadapters.NewPostgresTenantRepository(p))
	session := tenancyadapters.AuthorizationMiddleware(p, authz)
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
	mux.Handle("POST "+t0+"/conversations/{conversation_id}/ticket/status", tenancyadapters.Delegable("ticket.update", who(session(http.HandlerFunc(crm.UpdateTicketStatus)))))
	mux.Handle("POST "+t0+"/conversations/{conversation_id}/ticket/note", tenancyadapters.Delegable("ticket.update", who(session(http.HandlerFunc(crm.AddTicketNote)))))
	return mux
}

// member is a tenant agent of A; its access is cut by deactivating the membership.
func (e *r9Env) member() r9Actor {
	u := e.w.tenantMember("A", "tenant_agent", "active")
	return r9Actor{user: u, name: "member", revoke: func() { e.w.exec(`UPDATE memberships SET status = 'inactive' WHERE user_id = $1`, u) }}
}

// hub is a Hub agent granted on A (the keys of a ticket attendant); its access is cut by revoking the grant.
func (e *r9Env) hub() r9Actor {
	u := e.w.hubAgent("r9-agent")
	g := e.w.grantReply(u, "A")
	e.w.grantKeys(g, e.keys...)
	return r9Actor{user: u, acting: "hub:" + e.w.hub.String(), name: "hub", revoke: func() { e.w.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, g) }}
}

// conv makes a conversation of A held by `holder`, with its local ticket (linked to the CRM ticket `linked` when it is not empty).
func (e *r9Env) conv(holder uuid.UUID, linked string) uuid.UUID {
	w := e.w
	tid := w.tenant["A"]
	contact := uuid.New()
	w.exec(`INSERT INTO contacts (id, tenant_id, display_name, phone_e164) VALUES ($1, $2, 'Cliente R9', $3)`, contact, tid, fmt.Sprintf("+5511%09d", rand.Intn(1_000_000_000)))
	q := w.queue1["A"]
	conv := w.conversation(tid, contact, &q)
	w.exec(`INSERT INTO tickets (tenant_id, conversation_id, status, subject) VALUES ($1, $2, 'open', '')`, tid, conv)
	if linked != "" {
		w.exec(`UPDATE tickets SET provider = 'k3g', external_ticket_id = $2, external_status = '1', external_status_label = 'Novo', sync_status = 'synced', last_synced_at = now() WHERE conversation_id = $1`, conv, linked)
	}
	w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, conv, holder)
	return conv
}

// ext: a CRM ticket number no other local ticket of the test carries (the pair provider/external id is unique).
func (e *r9Env) ext() string { e.seq++; return fmt.Sprintf("29%05d", e.seq) }

func (e *r9Env) key() string { e.seq++; return fmt.Sprintf("r9b-%s-%d", uuid.NewString()[:8], e.seq) }

func (e *r9Env) idleInTx() int {
	e.t.Helper()
	return e.w.count(`SELECT count(*) FROM pg_stat_activity WHERE application_name = $1 AND state LIKE 'idle in transaction%'`, e.appName)
}

// nothingHeld: no session idle in transaction and no pool connection checked out - what must hold while the CRM is silent.
func (e *r9Env) nothingHeld(when string) {
	e.t.Helper()
	if n := e.idleInTx(); n != 0 {
		e.t.Errorf("%s: %d sessions idle in transaction", when, n)
	}
	if n := e.small.Stat().AcquiredConns(); n != 0 {
		e.t.Errorf("%s: %d pool connections checked out", when, n)
	}
}

type r9Call struct {
	done chan struct{}
	code int
	body string
}

func (c *r9Call) wait(t *testing.T) (int, string) {
	t.Helper()
	select {
	case <-c.done:
	case <-time.After(20 * time.Second):
		t.Fatal("the request never finished")
	}
	return c.code, c.body
}

func (e *r9Env) start(ctx context.Context, a r9Actor, path, body, key string) *r9Call {
	c := &r9Call{done: make(chan struct{})}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("X-Test-User", a.user.String())
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	if a.acting != "" {
		req.Header.Set("X-Omnira-Acting-As", a.acting)
	}
	rec := httptest.NewRecorder()
	go func() {
		defer close(c.done)
		e.h.ServeHTTP(rec, req)
		c.code, c.body = rec.Code, rec.Body.String()
	}()
	return c
}

func (e *r9Env) do(a r9Actor, path, body, key string) (int, string) {
	e.t.Helper()
	return e.start(context.Background(), a, path, body, key).wait(e.t)
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------------
// the three paths, described once

type r9Path struct {
	name    string
	crmCall string // the CRM endpoint of the WRITE
	okCode  int
	table   string // the attempt table
	linked  bool   // the local ticket must already be linked to a CRM ticket
	build   func(e *r9Env, conv uuid.UUID) (path, body string)
	// inProgress: how a second request with the same key, made while the first is in flight, is answered
	inProgress func(code int, body string) bool
}

func r9Paths() []r9Path {
	url := func(e *r9Env, conv uuid.UUID) string {
		return "/api/v1/tenants/" + e.w.tenant["A"].String() + "/conversations/" + conv.String() + "/ticket"
	}
	return []r9Path{
		{name: "status", crmCall: "status", okCode: 200, table: "ticket_external_status_attempts", linked: true,
			build: func(e *r9Env, conv uuid.UUID) (string, string) {
				return url(e, conv) + "/status", `{"target_status":"5"}`
			},
			inProgress: func(code int, body string) bool { return code == 409 && strings.Contains(body, "still in progress") }},
		{name: "note", crmCall: "note", okCode: 200, table: "ticket_external_note_attempts", linked: true,
			build: func(e *r9Env, conv uuid.UUID) (string, string) {
				return url(e, conv) + "/note", `{"content":"nota do R9","private":true}`
			},
			inProgress: func(code int, body string) bool { return code == 409 && strings.Contains(body, "NOTE_IN_PROGRESS") }},
		{name: "create", crmCall: "create", okCode: 201, table: "ticket_external_create_attempts",
			build: func(e *r9Env, conv uuid.UUID) (string, string) {
				return url(e, conv), `{"selected_customer_external_id":"co-1","subject":"Sem internet","description":"Cliente sem conexao"}`
			},
			inProgress: func(code int, body string) bool { return code == 409 && strings.Contains(body, "TICKET_IN_PROGRESS") }},
	}
}

func (e *r9Env) attemptState(p r9Path, key string) string {
	var s string
	err := e.w.owner.QueryRow(e.w.ctx, `SELECT state FROM `+p.table+` WHERE tenant_id = $1 AND idempotency_key = $2`, e.w.tenant["A"], key).Scan(&s)
	if err != nil {
		return "(none)"
	}
	return s
}

// leaks: nothing of the CRM's answer, credential or address in a body that must carry no data.
func (e *r9Env) leaks(body string) bool {
	for _, bad := range []string{e.crm.srv.URL, erpToken, `"external_ticket_id"`, `"external_status"`, `"followup_id"`, `"local_ticket_id"`, `"provider"`} {
		if strings.Contains(body, bad) {
			return true
		}
	}
	return false
}

func (e *r9Env) actors() []func() r9Actor {
	return []func() r9Actor{e.member, e.hub}
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------------
// the regressions

// No transaction and no connection while the CRM answers; the answer arrives after, and the result is recorded.
func TestR9WritesToTheCRMHoldNoTransactionWhileItAnswers(t *testing.T) {
	e := newR9Env(t)
	for _, p := range r9Paths() {
		for _, mk := range e.actors() {
			a := mk()
			t.Run(p.name+"/"+a.name, func(t *testing.T) {
				ext := ""
				if p.linked {
					ext = e.ext()
				}
				conv := e.conv(a.user, ext)
				path, body := p.build(e, conv)
				key := e.key()
				before := e.crm.n(p.crmCall)
				gate := e.crm.hold(p.crmCall)
				call := e.start(context.Background(), a, path, body, key)
				gate.waitEntered(t)
				e.nothingHeld("while the CRM is silent (" + p.crmCall + ")")
				// the intent is already committed: other sessions see the attempt in flight BEFORE the request is answered
				if got := e.attemptState(p, key); got != "in_flight" {
					t.Errorf("attempt while the CRM is silent = %q, want in_flight (committed before the call)", got)
				}
				gate.open()
				code, b := call.wait(t)
				if code != p.okCode {
					t.Fatalf("after the release: %d %s", code, b)
				}
				if got := e.attemptState(p, key); got != "confirmed_success" {
					t.Errorf("attempt after the answer = %q", got)
				}
				if e.crm.n(p.crmCall) != before+1 {
					t.Errorf("CRM %s calls = %d, want 1", p.crmCall, e.crm.n(p.crmCall)-before)
				}
				e.nothingHeld("after the answer")
				e.crm.release(p.crmCall)
			})
		}
	}
}

// The ticket's creation waits twice for the CRM (the company list, then the POST): neither wait holds anything.
func TestR9CreatingATicketHoldsNothingWhileTheCompanyListAnswers(t *testing.T) {
	e := newR9Env(t)
	for _, mk := range e.actors() {
		a := mk()
		t.Run(a.name, func(t *testing.T) {
			conv := e.conv(a.user, "")
			p := r9Paths()[2]
			path, body := p.build(e, conv)
			key := e.key()
			gate := e.crm.hold("list")
			call := e.start(context.Background(), a, path, body, key)
			gate.waitEntered(t)
			e.nothingHeld("while the company list is silent")
			if got := e.attemptState(p, key); got != "(none)" {
				t.Errorf("an attempt exists before the company was validated: %q", got)
			}
			gate.open()
			if code, b := call.wait(t); code != 201 {
				t.Fatalf("after the release: %d %s", code, b)
			}
			e.crm.release("list")
		})
	}
}

// The agent loses access WHILE the CRM answers: the write already happened, so it is recorded (and reconcilable), but the answer carries no data.
func TestR9AnAgentWhoLosesAccessWhileTheCRMAnswersGetsNoDataAndTheResultIsRecorded(t *testing.T) {
	e := newR9Env(t)
	for _, p := range r9Paths() {
		for _, mk := range e.actors() {
			a := mk()
			t.Run(p.name+"/"+a.name, func(t *testing.T) {
				ext := ""
				if p.linked {
					ext = e.ext()
				}
				conv := e.conv(a.user, ext)
				path, body := p.build(e, conv)
				key := e.key()
				before := e.crm.n(p.crmCall)
				gate := e.crm.hold(p.crmCall)
				call := e.start(context.Background(), a, path, body, key)
				gate.waitEntered(t)
				a.revoke()
				gate.open()
				code, b := call.wait(t)
				wantCode := 403
				if a.name == "hub" {
					wantCode = 404 // the refusal a stranger gets
				}
				if code != wantCode {
					t.Errorf("after losing access: %d %s, want %d", code, b, wantCode)
				}
				if e.leaks(b) {
					t.Errorf("the answer carries data after the access was lost: %s", b)
				}
				if got := e.attemptState(p, key); got != "confirmed_success" {
					t.Errorf("the executed write was not recorded: attempt = %q", got)
				}
				if e.crm.n(p.crmCall) != before+1 {
					t.Errorf("CRM %s calls = %d, want %d", p.crmCall, e.crm.n(p.crmCall)-before, 1)
				}
				switch p.name {
				case "status":
					if got := e.w.ownerOne(`SELECT external_status FROM tickets WHERE conversation_id = $1`, conv); got != "5" {
						t.Errorf("the projection of the executed change = %q, want 5", got)
					}
				case "create":
					if e.w.count(`SELECT count(*) FROM tickets WHERE conversation_id = $1 AND external_ticket_id IS NOT NULL AND sync_status = 'synced'`, conv) != 1 {
						t.Error("the ticket that was created was not linked to its local ticket")
					}
					if e.w.count(`SELECT count(*) FROM ticket_external_create_attempts WHERE tenant_id = $1 AND idempotency_key = $2 AND projection_synced_at IS NOT NULL`, e.w.tenant["A"], key) != 1 {
						t.Error("the create attempt is not marked as projected")
					}
				}
				e.nothingHeld("after the refusal")
			})
		}
	}
}

// Losing access while the CRM validates the company means nothing was created yet: nothing is, and nothing leaks.
func TestR9AnAgentWhoLosesAccessWhileTheCompanyListAnswersCreatesNothing(t *testing.T) {
	e := newR9Env(t)
	for _, mk := range e.actors() {
		a := mk()
		t.Run(a.name, func(t *testing.T) {
			conv := e.conv(a.user, "")
			p := r9Paths()[2]
			path, body := p.build(e, conv)
			key := e.key()
			gate := e.crm.hold("list")
			call := e.start(context.Background(), a, path, body, key)
			gate.waitEntered(t)
			a.revoke()
			gate.open()
			code, _ := call.wait(t)
			if code != 403 && code != 404 {
				t.Errorf("after losing access: %d, want 403/404", code)
			}
			if got := e.attemptState(p, key); got != "(none)" {
				t.Errorf("an attempt was recorded for an agent who lost access before it: %q", got)
			}
			if e.crm.n("create") != 0 {
				t.Errorf("the CRM got %d tickets for an agent who lost access", e.crm.n("create"))
			}
		})
	}
}

// The same key twice: while the first is in flight the second is "in progress" (409) and nothing is sent; once finished it is a replay. The CRM sees ONE write.
func TestR9TheSameKeyTwiceWritesToTheCRMOnce(t *testing.T) {
	e := newR9Env(t)
	for _, p := range r9Paths() {
		t.Run(p.name, func(t *testing.T) {
			a := e.member()
			ext := ""
			if p.linked {
				ext = e.ext()
			}
			conv := e.conv(a.user, ext)
			path, body := p.build(e, conv)
			key := e.key()
			before := e.crm.n(p.crmCall)
			gate := e.crm.hold(p.crmCall)
			first := e.start(context.Background(), a, path, body, key)
			gate.waitEntered(t)
			code, b := e.do(a, path, body, key) // same key while the first is in flight
			if !p.inProgress(code, b) {
				t.Errorf("second request while the first is in flight: %d %s, want 409 in progress", code, b)
			}
			e.nothingHeld("while the first request waits for the CRM")
			gate.open()
			if code, b := first.wait(t); code != p.okCode {
				t.Fatalf("first request: %d %s", code, b)
			}
			// finished: the same key is a replay and sends nothing
			code, b = e.do(a, path, body, key)
			if code != 200 && code != 409 { // a ticket creation whose local ticket is already linked answers 409 already linked
				t.Errorf("replay: %d %s", code, b)
			}
			if e.crm.n(p.crmCall) != before+1 {
				t.Errorf("CRM %s calls = %d, want exactly 1", p.crmCall, e.crm.n(p.crmCall)-before)
			}
			e.crm.release(p.crmCall)
		})
	}
}

// The client goes away while the CRM answers: no connection stays held, and the write that was made is recorded all the same.
func TestR9ACancelledRequestLeavesNoConnectionAndTheWriteIsRecorded(t *testing.T) {
	e := newR9Env(t)
	for _, p := range r9Paths() {
		t.Run(p.name, func(t *testing.T) {
			a := e.member()
			ext := ""
			if p.linked {
				ext = e.ext()
			}
			conv := e.conv(a.user, ext)
			path, body := p.build(e, conv)
			key := e.key()
			before := e.crm.n(p.crmCall)
			gate := e.crm.hold(p.crmCall)
			ctx, cancel := context.WithCancel(context.Background())
			call := e.start(ctx, a, path, body, key)
			gate.waitEntered(t)
			cancel()
			e.nothingHeld("after the client went away")
			gate.open()
			call.wait(t) // the handler returns (the answer goes nowhere)
			if got := e.attemptState(p, key); got != "confirmed_success" {
				t.Errorf("the write that was made is not recorded: attempt = %q", got)
			}
			if e.crm.n(p.crmCall) != before+1 {
				t.Errorf("CRM %s calls = %d, want 1", p.crmCall, e.crm.n(p.crmCall)-before)
			}
			e.crm.release(p.crmCall)
			e.nothingHeld("after the handler returned")
		})
	}
}

// The process dies (here: the result cannot be written) between the CRM's answer and its record: the intent was committed BEFORE the call, so the attempt is
// still in flight; the same key is answered "in progress" (then "reconciliation" once old) and NEVER sends a second request.
func TestR9AWriteWhoseResultWasNotRecordedIsNeverSentAgain(t *testing.T) {
	e := newR9Env(t)
	e.w.exec(`CREATE OR REPLACE FUNCTION r9b_fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'r9b: the process died before recording'; END $$`)
	for _, p := range r9Paths() {
		t.Run(p.name, func(t *testing.T) {
			a := e.member()
			ext := ""
			if p.linked {
				ext = e.ext()
			}
			conv := e.conv(a.user, ext)
			path, body := p.build(e, conv)
			key := e.key()
			before := e.crm.n(p.crmCall)
			e.w.exec(`CREATE TRIGGER r9b_fail BEFORE UPDATE ON ` + p.table + ` FOR EACH ROW EXECUTE FUNCTION r9b_fail()`)
			code, b := e.do(a, path, body, key)
			e.w.exec(`DROP TRIGGER r9b_fail ON ` + p.table)
			if code/100 == 2 {
				t.Errorf("a result that could not be recorded was answered %d %s", code, b)
			}
			if got := e.attemptState(p, key); got != "in_flight" {
				t.Fatalf("attempt after the failed record = %q, want in_flight (the intent survives)", got)
			}
			if e.crm.n(p.crmCall) != before+1 {
				t.Fatalf("CRM %s calls = %d, want 1", p.crmCall, e.crm.n(p.crmCall)-before)
			}
			// the same key again: not sent again
			code, b = e.do(a, path, body, key)
			if !p.inProgress(code, b) {
				t.Errorf("same key after the loss: %d %s, want 409 in progress (young in_flight)", code, b)
			}
			// another key for the same intent: not sent either (the attempt on the ticket / the same note still blocks)
			if code, b := e.do(a, path, body, e.key()); code != 409 {
				t.Errorf("another key for the same intent: %d %s, want 409", code, b)
			}
			if e.crm.n(p.crmCall) != before+1 {
				t.Errorf("CRM %s calls = %d after the retries, want still 1", p.crmCall, e.crm.n(p.crmCall)-before)
			}
			// once old the row is the reconciliation's: the answer stops saying "in progress"
			e.w.exec(`UPDATE `+p.table+` SET created_at = now() - interval '11 minutes', updated_at = now() - interval '11 minutes' WHERE tenant_id = $1 AND idempotency_key = $2`, e.w.tenant["A"], key)
			code, b = e.do(a, path, body, key)
			if p.inProgress(code, b) || code/100 == 2 {
				t.Errorf("same key once the row is old: %d %s, want the reconciliation answer (not in progress, not 2xx)", code, b)
			}
			if e.crm.n(p.crmCall) != before+1 {
				t.Errorf("CRM %s calls = %d after the old retry, want still 1", p.crmCall, e.crm.n(p.crmCall)-before)
			}
			if p.name == "create" {
				var stale int
				e.w.must(e.w.owner.QueryRow(e.w.ctx, `SELECT in_flight_stale FROM ticket_create_attempts_stuck(make_interval(secs => 600))`).Scan(&stale))
				if stale < 1 {
					t.Errorf("the stuck-attempt reconciliation does not see the in_flight create (stale = %d)", stale)
				}
			}
		})
	}
}

// An uncertain outcome (the CRM drops the connection after receiving the request) is recorded as such and never sent again.
func TestR9AnUncertainWriteIsReconcilableAndNeverSentAgain(t *testing.T) {
	e := newR9Env(t)
	for _, p := range r9Paths() {
		t.Run(p.name, func(t *testing.T) {
			a := e.member()
			ext := ""
			if p.linked {
				ext = e.ext()
			}
			conv := e.conv(a.user, ext)
			path, body := p.build(e, conv)
			key := e.key()
			before := e.crm.n(p.crmCall)
			e.crm.mode(p.crmCall, "hangup")
			defer e.crm.mode(p.crmCall, "")
			code, b := e.do(a, path, body, key)
			if code != 409 {
				t.Errorf("uncertain write: %d %s, want 409", code, b)
			}
			if got := e.attemptState(p, key); got != "outcome_unknown" {
				t.Errorf("attempt = %q, want outcome_unknown", got)
			}
			e.crm.mode(p.crmCall, "")
			if code, b := e.do(a, path, body, key); code != 409 {
				t.Errorf("same key after the uncertain write: %d %s, want 409", code, b)
			}
			if e.crm.n(p.crmCall) != before+1 {
				t.Errorf("CRM %s calls = %d, want exactly 1 (never a blind retry)", p.crmCall, e.crm.n(p.crmCall)-before)
			}
			e.nothingHeld("after the uncertain write")
		})
	}
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------------
// the short-session services themselves

// shortRuns builds the act/settle pair of a member, the way the handlers do.
func (e *r9Env) shortRuns(user uuid.UUID) (ticketsapplication.SessionRunner, ticketsapplication.SettleRunner, context.Context) {
	tc, err := tenancydomain.NewTenantContext(e.w.tenant["A"], user, tenancydomain.AccessSourceDirect)
	e.w.must(err)
	return ticketsadapters.NewActRunner(e.small, user), ticketsadapters.NewSettleRunner(e.small), tenancydomain.WithTenantContext(context.Background(), tc)
}

// The last phase (the revalidation, which is also where the answer is committed) fails: the answer is never a 2xx/result, the executed write stays recorded,
// and the same key then replays it without a second write.
func TestR9AFailedLastPhaseNeverAnswersSuccessAndTheWriteIsNotRepeated(t *testing.T) {
	e := newR9Env(t)
	a := e.member()
	act, settle, ctx := e.shortRuns(a.user)
	failing := func(failOn int) ticketsapplication.SessionRunner {
		n := 0
		return func(c context.Context, fn func(context.Context) error) error {
			n++
			if n == failOn {
				_ = act(c, fn) // the work happens, then its commit "fails"
				return errors.New("r9b: commit of the last phase failed")
			}
			return act(c, fn)
		}
	}
	t.Run("note", func(t *testing.T) {
		conv := e.conv(a.user, e.ext())
		cmd := ticketsapplication.AddExternalTicketNoteCommand{TenantID: e.w.tenant["A"], ConversationID: conv, ActorUserID: a.user, Content: "nota", Private: true, IdempotencyKey: e.key()}
		res, err := e.notes.AddExternalTicketNoteShort(ctx, failing(2), settle, cmd)
		if err == nil || res != nil {
			t.Fatalf("a failed last phase answered %v / %v", res, err)
		}
		res, err = e.notes.AddExternalTicketNoteShort(ctx, act, settle, cmd)
		if err != nil || res.Outcome != ticketsapplication.NoteReplaySent {
			t.Fatalf("replay = %v / %v, want replay_sent", res, err)
		}
		if e.crm.n("note") != 1 {
			t.Errorf("CRM note calls = %d, want 1", e.crm.n("note"))
		}
	})
	t.Run("status", func(t *testing.T) {
		conv := e.conv(a.user, e.ext())
		cmd := ticketsapplication.UpdateExternalTicketStatusCommand{TenantID: e.w.tenant["A"], ConversationID: conv, ActorUserID: a.user, TargetStatus: "5", IdempotencyKey: e.key()}
		res, err := e.status.UpdateExternalTicketStatusShort(ctx, failing(2), settle, cmd)
		if err == nil || res != nil {
			t.Fatalf("a failed last phase answered %v / %v", res, err)
		}
		res, err = e.status.UpdateExternalTicketStatusShort(ctx, act, settle, cmd)
		if err != nil || res.Outcome != ticketsapplication.OutcomeStatusReplaySuccess {
			t.Fatalf("replay = %v / %v, want replay_success", res, err)
		}
		if e.crm.n("status") != 1 {
			t.Errorf("CRM status calls = %d, want 1", e.crm.n("status"))
		}
	})
	t.Run("create", func(t *testing.T) {
		conv := e.conv(a.user, "")
		cmd := ticketsapplication.CreateExternalTicketCommand{TenantID: e.w.tenant["A"], ConversationID: conv, ActorUserID: a.user, SelectedCustomerExternalID: "co-1", Subject: "Sem internet", Description: "d", IdempotencyKey: e.key()}
		res, err := e.create.CreateExternalTicketShort(ctx, failing(3), settle, cmd, nil)
		if err == nil || res != nil {
			t.Fatalf("a failed last phase answered %v / %v", res, err)
		}
		if e.crm.n("create") != 1 {
			t.Fatalf("CRM create calls = %d, want 1", e.crm.n("create"))
		}
		res, err = e.create.CreateExternalTicketShort(ctx, act, settle, cmd, nil)
		if err != nil || res == nil || (res.Outcome != ticketsapplication.OutcomeReplaySuccess && res.Outcome != ticketsapplication.OutcomeAlreadyLinked) {
			t.Fatalf("replay = %+v / %v, want replay_success (or already_linked)", res, err)
		}
		if e.crm.n("create") != 1 {
			t.Errorf("CRM create calls after the replay = %d, want 1", e.crm.n("create"))
		}
	})
}

// A settle session of tenant B can never write the attempt of tenant A (the id of an attempt of another tenant matches no row), and the attempt stays as it was.
func TestR9TheSettleSessionNeverCrossesTenants(t *testing.T) {
	e := newR9Env(t)
	a := e.member()
	conv := e.conv(a.user, e.ext())
	cmd := ticketsapplication.AddExternalTicketNoteCommand{TenantID: e.w.tenant["A"], ConversationID: conv, ActorUserID: a.user, Content: "nota", Private: true, IdempotencyKey: e.key()}
	// leave an in_flight attempt of A: the call is held, then the settle (the connection dropped) cannot be recorded while we look
	e.w.exec(`CREATE OR REPLACE FUNCTION r9b_fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'r9b'; END $$`)
	e.w.exec(`CREATE TRIGGER r9b_fail BEFORE UPDATE ON ticket_external_note_attempts FOR EACH ROW EXECUTE FUNCTION r9b_fail()`)
	act, settle, ctx := e.shortRuns(a.user)
	_, _ = e.notes.AddExternalTicketNoteShort(ctx, act, settle, cmd)
	e.w.exec(`DROP TRIGGER r9b_fail ON ticket_external_note_attempts`)
	var attemptID uuid.UUID
	e.w.must(e.w.owner.QueryRow(e.w.ctx, `SELECT id FROM ticket_external_note_attempts WHERE idempotency_key = $1`, cmd.IdempotencyKey).Scan(&attemptID))

	store := ticketsadapters.NewNoteAttemptStore(e.small)
	err := settle(ctx, e.w.tenant["B"], func(c context.Context) error {
		_, e2 := store.MarkConfirmedSuccess(c, attemptID, "fu-evil")
		return e2
	})
	if err == nil {
		t.Fatal("a settle session of tenant B recorded a result on the attempt of tenant A")
	}
	if got := e.w.ownerOne(`SELECT state FROM ticket_external_note_attempts WHERE id = $1`, attemptID); got != "in_flight" {
		t.Errorf("the attempt of A is %q after B's settle, want in_flight", got)
	}
	// and it reads nothing of A either
	var seen int
	_ = settle(ctx, e.w.tenant["B"], func(c context.Context) error {
		got, e2 := store.Find(c, attemptID)
		if e2 == nil && got != nil {
			seen = 1
		}
		return e2
	})
	if seen != 0 {
		t.Error("a settle session of tenant B read the attempt of tenant A")
	}
	// tenant A's own settle does write it
	if err := settle(ctx, e.w.tenant["A"], func(c context.Context) error {
		_, e2 := store.MarkConfirmedSuccess(c, attemptID, "fu-ok")
		return e2
	}); err != nil {
		t.Errorf("tenant A's settle could not record its own attempt: %v", err)
	}
}

// the application-side window must be the reconciliation's.
func TestR9InFlightFreshWindowIsTheReconciliationsStaleWindow(t *testing.T) {
	if ticketsapplication.InFlightFreshFor != ticketsadapters.StaleInFlightAfter {
		t.Fatalf("InFlightFreshFor %v != StaleInFlightAfter %v", ticketsapplication.InFlightFreshFor, ticketsadapters.StaleInFlightAfter)
	}
}
