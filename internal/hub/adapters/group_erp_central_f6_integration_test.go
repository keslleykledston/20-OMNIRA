package adapters_test

// Group-operations F6 (ADR-0062 "Central ERP do grupo", P07, scenarios 4 and 5 of the package) on a real PostgreSQL with the application's own role, the REAL handlers, services,
// stores, media reader and resolver (the credential stored and decrypted as the product does), and a FIXTURE ERP: the K3G fixture of the other CRM tests (tickets, companies,
// create/list/read) behind the follow-up fixture (timeline and attachments, with its failure modes). No real ERP, no real WhatsApp. A pass here is a contract test against fixtures,
// never "integration validated".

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
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	channelcrypto "github.com/omnira/omnira/internal/channels/adapters/crypto"
	channelports "github.com/omnira/omnira/internal/channels/ports"
	"github.com/omnira/omnira/internal/hub/provisioning"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	mediaadapters "github.com/omnira/omnira/internal/media/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
)

type f6 struct {
	*groupConvWorld
	crm      *fakeK3G
	fu       *followupCRM
	root     string
	connERP  uuid.UUID
	acme     uuid.UUID // the OMNIRA account of company A (co-1 in the ERP)
	beta     uuid.UUID // the OMNIRA account of company B (co-2)
	svc      *ticketsapplication.ERPCentralService
	h        http.Handler
	skew     time.Duration
	base     string // .../inbox/conversations/{G1}
	oldTick  string // .../conversations/{G1}/ticket
	seq      int
	hubActor string
}

func (f *f6) path(conv uuid.UUID) string {
	return "/api/v1/tenants/" + f.tenant["A"].String() + "/inbox/conversations/" + conv.String()
}

func newF6(t *testing.T, webURL string) *f6 {
	t.Helper()
	g := newGroupConvWorld(t)
	f := &f6{groupConvWorld: g, crm: newFakeK3G(t), fu: newFollowupCRM(t), root: t.TempDir(), hubActor: "hub:" + g.hub.String()}
	// ONE address for the ERP: the timeline and the attachments are the follow-up fixture's, everything else the K3G fixture's
	combined := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/timeline") || strings.HasSuffix(r.URL.Path, "/attachments") {
			f.fu.serve(rw, r)
			return
		}
		f.crm.srv.Config.Handler.ServeHTTP(rw, r)
	}))
	t.Cleanup(combined.Close)
	cipher, err := channelcrypto.NewAESGCM([]byte(erpCipherKey))
	g.must(err)
	f.connERP = uuid.New()
	g.exec(`INSERT INTO channel_connections(id, tenant_id, channel, provider, provider_kind, external_number_id, status, capabilities)
	        VALUES($1,$2,'erp','k3g_crm','official',$3,'active','[]')`, f.connERP, g.tenant["A"], "erp-"+f.connERP.String())
	fields := map[string]string{"base_url": combined.URL, "token": erpToken}
	if webURL != "" {
		fields["web_url"] = webURL
	}
	ref, err := channeladapters.NewPostgresCredentialStore(g.owner, cipher).Store(g.ctx, f.connERP, channelports.Credential{Fields: fields})
	g.must(err)
	g.exec(`UPDATE channel_connections SET secret_ref = $2 WHERE id = $1`, f.connERP, ref)
	f.acme, f.beta = g.account("A", "Acme"), g.account("A", "Beta")
	for acc, ext := range map[uuid.UUID]string{f.acme: "co-1", f.beta: "co-2"} {
		g.exec(`INSERT INTO account_external_links (tenant_id, account_id, provider, connection_id, external_company_id, source) VALUES ($1, $2, 'k3g', $3, $4, 'directory_selection')`,
			g.tenant["A"], acc, f.connERP, ext)
	}
	g.exec(`UPDATE wa_groups SET account_id = $2 WHERE id = $1`, g.group, f.acme)
	f.base, f.oldTick = f.path(g.conv), "/api/v1/tenants/"+g.tenant["A"].String()+"/conversations/"+g.conv.String()+"/ticket"
	f.build(t)
	return f
}

func (f *f6) build(t *testing.T) {
	t.Helper()
	w := f.world
	tenancyadapters.EnableDelegatedServing(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false) })
	cipher, err := channelcrypto.NewAESGCM([]byte(erpCipherKey))
	w.must(err)
	store, err := mediaadapters.NewFileStore(f.root)
	w.must(err)
	resolver := ticketsadapters.NewK3GTicketingRuntimeResolver(w.app, channeladapters.NewPostgresChannelConnectionRepository(w.app), channeladapters.NewPostgresCredentialStore(w.app, cipher)).WithNet(w.testCRMNet())
	perms := channeladapters.NewPostgresPermissionChecker(w.app)
	authorizer := ticketsadapters.NewConversationAuthorizer(w.app)
	local := ticketsadapters.NewLocalTicketStore(w.app)
	audit := auditadapters.NewPostgresAuditEventRepository(w.app)
	browse := ticketsapplication.NewCRMBrowseService(perms, authorizer, local, resolver)
	followup := ticketsapplication.NewAddExternalTicketFollowupService(perms, authorizer, ticketsadapters.NewNoteAttemptStore(w.app), ticketsadapters.NewFollowupFileStore(w.app),
		ticketsadapters.NewFollowupMedia(w.app, mediaadapters.NewReader(w.app, store)), local, resolver, audit)
	crm := inboxadapters.NewCRMHandlers(w.app)
	crm.SetCRMBrowseService(browse)
	crm.SetAddTicketFollowupService(followup)
	erp := inboxadapters.NewERPCentralHandlers(w.app, crm)
	f.svc = ticketsapplication.NewERPCentralService(browse, followup, ticketsadapters.NewERPCentralStore(w.app), audit).WithClock(func() time.Time { return time.Now().Add(f.skew) })
	erp.SetService(f.svc)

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
	const c = "/api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}"
	const old = "/api/v1/tenants/{tenant_id}/conversations/{conversation_id}"
	mux := http.NewServeMux()
	mux.Handle("GET "+c+"/erp/capabilities", tenancyadapters.DelegableAny(who(session(http.HandlerFunc(erp.Capabilities))), "ticket.read", "ticket.create", "ticket.update"))
	mux.Handle("GET "+c+"/erp/tickets", tenancyadapters.DelegableAny(who(session(http.HandlerFunc(erp.Tickets))), "ticket.read", "ticket.create"))
	mux.Handle("POST "+c+"/subjects/{case_id}/erp-ticket/link", tenancyadapters.Delegable("ticket.create", who(session(http.HandlerFunc(erp.LinkTicket)))))
	mux.Handle("POST "+c+"/erp/preview", tenancyadapters.Delegable("ticket.update", who(session(http.HandlerFunc(erp.Preview)))))
	mux.Handle("POST "+c+"/erp/followup", tenancyadapters.Delegable("ticket.update", who(session(http.HandlerFunc(erp.Followup)))))
	// the routes that already exist: the plain follow-up, the file retry and the reconciliation by reading, and the single-ticket read
	mux.Handle("POST "+old+"/ticket/followup", tenancyadapters.Delegable("ticket.update", who(session(http.HandlerFunc(crm.AddTicketFollowup)))))
	mux.Handle("POST "+old+"/ticket/followup/{attempt_id}/retry-files", tenancyadapters.Delegable("ticket.update", who(session(http.HandlerFunc(crm.RetryTicketFollowupFiles)))))
	mux.Handle("POST "+old+"/ticket/followup/{attempt_id}/reconcile", tenancyadapters.Delegable("ticket.update", who(session(http.HandlerFunc(crm.ReconcileTicketFollowup)))))
	mux.Handle("GET "+old+"/crm/tickets/{external_id}", tenancyadapters.DelegableAny(who(session(http.HandlerFunc(crm.GetCRMTicket))), "ticket.read", "ticket.create"))
	f.h = mux
}

func (f *f6) flag(on bool) {
	f.exec(`INSERT INTO tenant_entitlements(tenant_id, capability, enabled) VALUES ($1,'group_erp_central',$2) ON CONFLICT (tenant_id, capability) DO UPDATE SET enabled = EXCLUDED.enabled`, f.tenant["A"], on)
}

func (f *f6) call(user uuid.UUID, method, path, body string, headers ...string) (int, map[string]any, string) {
	code, raw := f.followupDo(f.h, method, path, body, user, "", headers...)
	var m map[string]any
	_ = json.Unmarshal([]byte(raw), &m)
	return code, m, raw
}

func (f *f6) hubCall(user uuid.UUID, method, path, body string, headers ...string) (int, map[string]any, string) {
	code, raw := f.followupDo(f.h, method, path, body, user, f.hubActor, headers...)
	var m map[string]any
	_ = json.Unmarshal([]byte(raw), &m)
	return code, m, raw
}

func (f *f6) erpTicket(id, company string, status int) {
	f.crm.set(func(k *fakeK3G) { k.status[id], k.company[id] = status, company })
}

// group makes another group of company A's tenant (a conversation, a session and a demand), tied to the account (nil: no company).
func (f *f6) group(name string, account *uuid.UUID) (conv, kase uuid.UUID) {
	f.seq++
	wg := f.waGroup("A", f.conn, fmt.Sprintf("1203630000%08d@g.us", 500+f.seq), name, true)
	if account != nil {
		f.exec(`UPDATE wa_groups SET account_id = $2 WHERE id = $1`, wg, *account)
	}
	conv, kase = uuid.New(), uuid.New()
	sess := uuid.New()
	a := f.tenant["A"]
	f.sys(func(ctx context.Context, q platformdb.Querier) {
		for _, st := range []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, queue_id) VALUES ($1,$2,$3,$4,'group',$5,$6)`, []any{conv, a, wg, f.conn, name, f.queue1["A"]}},
			{`INSERT INTO service_sessions (id, tenant_id, protocol, protocol_sequence, conversation_id, queue_id, opened_source) VALUES ($1,$2,$3,$4,$5,$6,'system')`, []any{sess, a, fmt.Sprintf("GF-%d", 9100+f.seq), 9100 + f.seq, conv, f.queue1["A"]}},
			{`INSERT INTO service_cases (id, tenant_id, case_number, case_sequence, title, origin_session_id) VALUES ($1,$2,$3,$4,'Assunto',$5)`, []any{kase, a, fmt.Sprintf("GF-%d", 9100+f.seq), 9100 + f.seq, sess}},
			{`INSERT INTO service_case_sessions (tenant_id, case_id, session_id, relation) VALUES ($1,$2,$3,'origin')`, []any{a, kase, sess}},
		} {
			if _, err := q.Exec(ctx, st.sql, st.args...); err != nil {
				f.t.Fatalf("fixture %q: %v", st.sql, err)
			}
		}
	})
	return conv, kase
}

func (f *f6) textMessage(conv uuid.UUID, body string) uuid.UUID {
	id := uuid.New()
	f.exec(`INSERT INTO messages(id,tenant_id,conversation_id,direction,message_type,body,status) VALUES ($1,$2,$3,'inbound','text',$4,'received')`, id, f.tenant["A"], conv, body)
	return id
}

func (f *f6) memberWithoutTicketKeys() uuid.UUID {
	role := uuid.New()
	f.exec(`INSERT INTO roles (id, tenant_id, key, name) VALUES ($1, $2, $3, 'Agente sem chamados')`, role, f.tenant["A"], "agent-no-tickets-"+role.String())
	f.exec(`INSERT INTO role_permissions (role_id, permission_key) SELECT $1, rp.permission_key FROM role_permissions rp JOIN roles r ON r.id = rp.role_id
		WHERE r.tenant_id IS NULL AND r.key = 'tenant_agent' AND rp.permission_key NOT LIKE 'ticket.%'`, role)
	u := f.user("member-no-tickets")
	f.exec(`INSERT INTO memberships (tenant_id, user_id, role_id, status) VALUES ($1, $2, $3, 'active')`, f.tenant["A"], u, role)
	return u
}

// f6Ops is the sum of the ERP central counters (what moved is what the screens and the dashboards will see).
func f6Ops() uint64 {
	var n uint64
	for _, k := range []string{"capabilities_ok", "list_ok", "list_cached", "list_unresolved", "link_ok", "link_replay", "link_refused", "link_conflict", "link_unavailable", "preview_ok", "confirm_ok", "confirm_replay", "confirm_refused"} {
		n += ticketsapplication.ERPOps(k)
	}
	return n
}

func (f *f6) crmLists() []string {
	var out []string
	f.crm.set(func(k *fakeK3G) { out = append([]string{}, k.lists...) })
	return out
}

func jstr(m map[string]any, keys ...string) string {
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = mm[k]
	}
	s, _ := cur.(string)
	return s
}

func jbool(m map[string]any, keys ...string) bool {
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok {
			return false
		}
		cur = mm[k]
	}
	b, _ := cur.(bool)
	return b
}

func jitems(m map[string]any) []map[string]any {
	var out []map[string]any
	raw, _ := m["items"].([]any)
	for _, r := range raw {
		if mm, ok := r.(map[string]any); ok {
			out = append(out, mm)
		}
	}
	return out
}

func idsOf(items []map[string]any) string {
	var ids []string
	for _, it := range items {
		ids = append(ids, jstr(it, "external_id"))
	}
	return strings.Join(ids, ",")
}

func TestF6ERPCentralScenarios4And5(t *testing.T) {
	f := newF6(t, "")
	f.queueScope("A", f.queue1["A"])
	ana := f.tenantMember("A", "tenant_agent", "active")
	bruno := f.tenantMember("A", "tenant_agent", "active")
	noTickets := f.memberWithoutTicketKeys()
	memberB := f.tenantMember("B", "tenant_agent", "active")
	// the ERP holds, for company A, a ticket opened OUTSIDE OMNIRA (by phone, by another channel), another already resolved, and company B's own
	f.erpTicket("50001", "co-1", 1)
	f.erpTicket("50002", "co-1", 5)
	f.erpTicket("50003", "co-1", 2)
	f.erpTicket("60001", "co-2", 1)
	caseB := f.demand("A", f.conv, "Assunto B")
	caseC := f.demand("A", f.conv, "Assunto C")
	tA := f.tenant["A"]
	countersBefore := f6Ops()

	t.Run("switch OFF: capabilities say so, every other route is 403 and the old routes are unchanged", func(t *testing.T) {
		code, m, b := f.call(ana, "GET", f.base+"/erp/capabilities", "")
		if code != 200 || jbool(m, "enabled") || jbool(m, "capabilities", "list", "enabled") || jstr(m, "capabilities", "comment", "reason") != "entitlement_off" {
			t.Fatalf("capabilities with the switch off = %d %s", code, b)
		}
		for _, r := range []struct{ method, path, body string }{
			{"GET", f.base + "/erp/tickets?scope=company", ""},
			{"GET", f.base + "/erp/tickets?scope=group", ""},
			{"POST", f.base + "/subjects/" + caseB.String() + "/erp-ticket/link", `{"external_ticket_id":"50001"}`},
			{"POST", f.base + "/erp/preview", `{"service_case_id":"` + caseB.String() + `","content":"x","private":true}`},
			{"POST", f.base + "/erp/followup", `{"service_case_id":"` + caseB.String() + `","content":"x","private":true,"confirmation_token":"x","idempotency_key":"abcdefgh01"}`},
		} {
			if code, _, b := f.call(ana, r.method, r.path, r.body); code != 403 || !strings.Contains(b, "erp_central_disabled") {
				t.Errorf("%s %s with the switch off = %d %s", r.method, r.path, code, b)
			}
		}
		if n := f.count(`SELECT count(*) FROM tickets WHERE tenant_id = $1`, tA); n != 0 {
			t.Errorf("a refused call created %d tickets", n)
		}
	})
	f.flag(true)

	t.Run("effective capabilities: what the adapter implements, the keys of the caller and the company of the group", func(t *testing.T) {
		code, m, b := f.call(ana, "GET", f.base+"/erp/capabilities", "")
		if code != 200 || !jbool(m, "enabled") || jstr(m, "company", "state") != "resolved" {
			t.Fatalf("capabilities = %d %s", code, b)
		}
		for _, op := range []string{"list", "detail", "create", "link_existing", "comment", "attach", "edit_status"} {
			if !jbool(m, "capabilities", op, "enabled") {
				t.Errorf("%s should be enabled: %s", op, b)
			}
		}
		if jbool(m, "capabilities", "edit_fields", "enabled") || jstr(m, "capabilities", "edit_fields", "reason") != "not_supported_by_adapter" {
			t.Errorf("edit_fields must be explicitly unsupported: %s", b)
		}
		if jbool(m, "capabilities", "open_in_erp", "enabled") || jstr(m, "capabilities", "open_in_erp", "reason") != "not_configured" {
			t.Errorf("open_in_erp without a configured web address must be off (not_configured): %s", b)
		}
		code, m, b = f.call(noTickets, "GET", f.base+"/erp/capabilities", "")
		if code != 200 || jbool(m, "capabilities", "comment", "enabled") || jstr(m, "capabilities", "comment", "reason") != "no_permission" || jstr(m, "capabilities", "list", "reason") != "no_permission" {
			t.Errorf("a member without ticket keys = %d %s", code, b)
		}
		// G3: a group without company: the conversation is fine, every ERP operation is closed with the reason
		g3, _ := f.group("G3", nil)
		code, m, b = f.call(ana, "GET", f.path(g3)+"/erp/capabilities", "")
		if code != 200 || jstr(m, "company", "state") != "unresolved" || jstr(m, "company", "reason") != "no_company" || jstr(m, "capabilities", "link_existing", "reason") != "no_company" ||
			jstr(m, "capabilities", "create", "reason") != "no_company" || jbool(m, "capabilities", "detail", "enabled") || jbool(m, "capabilities", "comment", "enabled") || jstr(m, "capabilities", "comment", "reason") != "no_company" {
			t.Errorf("G3 capabilities = %d %s", code, b)
		}
		if code, _, b := f.call(ana, "GET", "/api/v1/tenants/"+tA.String()+"/inbox/conversations/"+f.conv0().String()+"/erp/capabilities", ""); code != 409 || !strings.Contains(b, "not_a_group") {
			t.Errorf("an individual conversation = %d %s", code, b)
		}
	})

	t.Run("scope=company lists the company's tickets, also those opened outside OMNIRA, never another company's", func(t *testing.T) {
		code, m, b := f.call(ana, "GET", f.base+"/erp/tickets?scope=company", "")
		if code != 200 || jstr(m, "state") != "ok" || jstr(m, "company", "id") != "co-1" {
			t.Fatalf("company list = %d %s", code, b)
		}
		got := idsOf(jitems(m))
		if !strings.Contains(got, "50001") || !strings.Contains(got, "50003") || strings.Contains(got, "50002") || strings.Contains(got, "60001") {
			t.Errorf("open tickets of company A = %q, want 50001 and 50003 only", got)
		}
		if jstr(m, "last_synced_at") == "" || jbool(m, "cached") {
			t.Errorf("first read must say when it synced and not be cached: %s", b)
		}
		for _, it := range jitems(m) {
			if jbool(it, "linked") {
				t.Errorf("nothing is linked yet: %v", it)
			}
		}
		// the same page again comes from the short cache (the ERP is not asked again) and keeps the time of the real read
		lists := len(f.crmLists())
		_, m2, _ := f.call(ana, "GET", f.base+"/erp/tickets?scope=company", "")
		if !jbool(m2, "cached") || len(f.crmLists()) != lists || jstr(m2, "last_synced_at") != jstr(m, "last_synced_at") {
			t.Errorf("second read: cached=%v, ERP list calls %d -> %d", jbool(m2, "cached"), lists, len(f.crmLists()))
		}
		f.svc.WithListCacheTTL(0) // from here on every read is fresh
		_, m3, _ := f.call(ana, "GET", f.base+"/erp/tickets?scope=company&status=history", "")
		if idsOf(jitems(m3)) != "50002" {
			t.Errorf("history = %q, want 50002", idsOf(jitems(m3)))
		}
		if code, _, _ := f.call(ana, "GET", f.base+"/erp/tickets?scope=company&cursor=%21%21", ""); code != 400 {
			t.Errorf("a cursor the server did not issue = %d, want 400", code)
		}
		if code, _, _ := f.call(ana, "GET", f.base+"/erp/tickets?scope=nope", ""); code != 400 {
			t.Errorf("an unknown scope = %d, want 400", code)
		}
		if code, _, b := f.call(noTickets, "GET", f.base+"/erp/tickets?scope=company", ""); code != 403 {
			t.Errorf("without ticket keys = %d %s", code, b)
		}
	})

	t.Run("G3 (no company): the ERP is closed with erp_company_unresolved, the comunicação goes on", func(t *testing.T) {
		g3, case3 := f.group("G3b", nil)
		code, m, b := f.call(ana, "GET", f.path(g3)+"/erp/tickets?scope=company", "")
		if code != 409 || jstr(m, "code") != "erp_company_unresolved" || jstr(m, "reason") != "no_company" {
			t.Errorf("company list of G3 = %d %s", code, b)
		}
		if code, m, b := f.call(ana, "POST", f.path(g3)+"/subjects/"+case3.String()+"/erp-ticket/link", `{"external_ticket_id":"50001"}`); code != 409 || jstr(m, "code") != "erp_company_unresolved" {
			t.Errorf("link in G3 = %d %s", code, b)
		}
		// the local scopes are OMNIRA's own data: empty here, not an error
		if code, m, b := f.call(ana, "GET", f.path(g3)+"/erp/tickets?scope=group", ""); code != 200 || len(jitems(m)) != 0 {
			t.Errorf("group scope of G3 = %d %s", code, b)
		}
		if n := f.count(`SELECT count(*) FROM tickets WHERE conversation_id = $1`, g3); n != 0 {
			t.Errorf("%d tickets in G3", n)
		}
		// an ambiguous link (two companies) is closed the same way
		amb, ambCase := f.group("G-amb", &f.acme)
		f.exec(`INSERT INTO wa_group_additional_accounts (tenant_id, group_id, account_id) SELECT $1, wa_group_id, $3 FROM conversations WHERE id = $2`, tA, amb, f.beta)
		if code, m, b := f.call(ana, "GET", f.path(amb)+"/erp/tickets?scope=company", ""); code != 409 || jstr(m, "reason") != "company_ambiguous" {
			t.Errorf("ambiguous company list = %d %s", code, b)
		}
		if code, m, b := f.call(ana, "POST", f.path(amb)+"/subjects/"+ambCase.String()+"/erp-ticket/link", `{"external_ticket_id":"50001"}`); code != 409 || jstr(m, "reason") != "company_ambiguous" {
			t.Errorf("ambiguous link = %d %s", code, b)
		}
	})

	var ext1 string
	t.Run("link an EXISTING ticket of the company to subject B (the id came from the screen: the server proves it)", func(t *testing.T) {
		link := func(user uuid.UUID, kase uuid.UUID, ext string) (int, map[string]any, string) {
			return f.call(user, "POST", f.base+"/subjects/"+kase.String()+"/erp-ticket/link", `{"external_ticket_id":"`+ext+`"}`)
		}
		creates := f.crm.createCount()
		code, m, b := link(ana, caseB, "50001")
		if code != 201 || !jbool(m, "linked") || jbool(m, "replayed") || jstr(m, "external_ticket_id") != "50001" {
			t.Fatalf("link = %d %s", code, b)
		}
		ext1 = "50001"
		if f.crm.createCount() != creates {
			t.Errorf("linking created %d tickets in the ERP", f.crm.createCount()-creates)
		}
		if got := f.ownerOne(`SELECT provider || ':' || external_ticket_id || ':' || (service_case_id = $2)::text || ':' || topic_scoped::text FROM tickets WHERE tenant_id = $1 AND service_case_id = $2`, tA, caseB); got != "k3g:50001:true:true" {
			t.Errorf("local ticket of the subject = %q", got)
		}
		if n := f.auditActor("group.erp_ticket_linked", ana); n != 1 {
			t.Errorf("audit events of the link = %d", n)
		}
		// idempotent
		if code, m, b := link(ana, caseB, "50001"); code != 200 || !jbool(m, "replayed") {
			t.Errorf("link again = %d %s", code, b)
		}
		if n := f.count(`SELECT count(*) FROM tickets WHERE tenant_id = $1 AND service_case_id = $2`, tA, caseB); n != 1 {
			t.Errorf("tickets of the subject after a replay = %d", n)
		}
		// company B's ticket: refused like a ticket that does not exist, nothing about it in the answer, nothing created
		for _, id := range []string{"60001", "99999"} {
			code, _, b := link(ana, caseC, id)
			if code != 404 || strings.Contains(b, "co-2") || strings.Contains(b, "chamado 60001") || strings.Contains(b, "Beta") {
				t.Errorf("link of %s = %d %s, want a bare 404", id, code, b)
			}
		}
		if n := f.count(`SELECT count(*) FROM tickets WHERE tenant_id = $1 AND service_case_id = $2`, tA, caseC); n != 0 {
			t.Errorf("a refused link left %d tickets on subject C", n)
		}
		// one ticket per demand, one demand per ticket
		if code, m, _ := link(ana, caseB, "50003"); code != 409 || jstr(m, "code") != "case_already_has_ticket" {
			t.Errorf("a second ticket on subject B = %d %v", code, m)
		}
		if code, m, _ := link(ana, caseC, "50001"); code != 409 || jstr(m, "code") != "ticket_already_linked" {
			t.Errorf("the same ticket on subject C = %d %v", code, m)
		}
		if n := f.count(`SELECT count(*) FROM tickets WHERE tenant_id = $1 AND service_case_id = $2`, tA, caseC); n != 0 {
			t.Errorf("a conflicting link left %d tickets on subject C", n)
		}
		// the company is never an authorization from the payload
		if code, _, b := f.call(ana, "POST", f.base+"/subjects/"+caseC.String()+"/erp-ticket/link", `{"external_ticket_id":"60001","company_id":"co-2"}`); code != 400 {
			t.Errorf("a company_id in the payload = %d %s, want 400", code, b)
		}
		// a demand of ANOTHER conversation, a stranger, no key
		otherConv, otherCase := f.group("G-other", &f.acme)
		_ = otherConv
		if code, _, _ := link(ana, otherCase, "50003"); code != 404 {
			t.Errorf("a demand of another conversation = %d, want 404", code)
		}
		if code, _, _ := link(noTickets, caseC, "50003"); code != 403 {
			t.Errorf("without ticket.create = %d, want 403", code)
		}
		// the ERP is down: nothing changes
		f.crm.set(func(k *fakeK3G) { k.down = true })
		if code, m, _ := link(ana, caseC, "50003"); code != 503 || jstr(m, "code") != "erp_unavailable" {
			t.Errorf("link with the ERP down = %d %v", code, m)
		}
		f.crm.set(func(k *fakeK3G) { k.down = false })
		if n := f.count(`SELECT count(*) FROM tickets WHERE tenant_id = $1 AND service_case_id = $2`, tA, caseC); n != 0 {
			t.Errorf("link with the ERP down left %d tickets", n)
		}
	})

	t.Run("the scopes: company shows what is linked here, group the tickets of the demands, subject the one of that demand", func(t *testing.T) {
		_, m, b := f.call(ana, "GET", f.base+"/erp/tickets?scope=company", "")
		linked := 0
		for _, it := range jitems(m) {
			if jstr(it, "external_id") == "50001" && jbool(it, "linked") && jstr(it, "service_case_id") == caseB.String() {
				linked++
			}
		}
		if linked != 1 {
			t.Errorf("company list does not show 50001 linked to subject B: %s", b)
		}
		_, m, b = f.call(ana, "GET", f.base+"/erp/tickets?scope=group", "")
		if idsOf(jitems(m)) != "50001" || jstr(m, "last_synced_at") == "" {
			t.Errorf("group scope = %s", b)
		}
		_, m, b = f.call(ana, "GET", f.base+"/erp/tickets?scope=subject&subject_id="+caseB.String(), "")
		if idsOf(jitems(m)) != "50001" {
			t.Errorf("subject B scope = %s", b)
		}
		_, m, b = f.call(ana, "GET", f.base+"/erp/tickets?scope=subject&subject_id="+caseC.String(), "")
		if len(jitems(m)) != 0 {
			t.Errorf("subject C scope = %s", b)
		}
		if code, _, _ := f.call(ana, "GET", f.base+"/erp/tickets?scope=subject&subject_id="+uuid.NewString(), ""); code != 404 {
			t.Errorf("a subject of nowhere = %d, want 404", code)
		}
		if code, _, _ := f.call(ana, "GET", f.base+"/erp/tickets?scope=subject", ""); code != 400 {
			t.Errorf("subject scope without a subject = %d, want 400", code)
		}
		// 50001 is tied to subject B here: the other tickets say whether the link would be refused
		f.erpTicket("50004", "co-1", 1)
		_, m, _ = f.call(ana, "GET", f.base+"/erp/tickets?scope=company", "")
		for _, it := range jitems(m) {
			if jstr(it, "external_id") == "50004" && (jbool(it, "linked") || jbool(it, "linked_elsewhere")) {
				t.Errorf("50004 is free: %v", it)
			}
		}
	})

	// the messages of the group the comment is built from: two selected texts and one media
	m1, m2 := f.textMessage(f.conv, "a internet caiu às 10h"), f.textMessage(f.conv, "voltou, mas lenta")
	pngA, _ := f.mediaMessage(t, f.root, "A", f.conv, "clean", "image/png", fileBytes("a", 100), false)
	f.exec(`INSERT INTO service_case_message_links (tenant_id, service_case_id, message_id, relation) VALUES ($1,$2,$3,'evidence')`, tA, caseB, m1)
	write := func(content string, private bool, atts ...uuid.UUID) string {
		b, _ := json.Marshal(map[string]any{"service_case_id": caseB, "content": content, "private": private, "message_ids": []uuid.UUID{m1, m2}, "attachment_ids": atts})
		return string(b)
	}
	withToken := func(payload, token, key string) string {
		var m map[string]any
		_ = json.Unmarshal([]byte(payload), &m)
		m["confirmation_token"], m["idempotency_key"] = token, key
		b, _ := json.Marshal(m)
		return string(b)
	}
	preview := func(user uuid.UUID, payload string) (int, map[string]any, string) {
		return f.call(user, "POST", f.base+"/erp/preview", payload)
	}
	const comment = "Cliente relata queda às 10h; voltou lenta."

	var firstAttempt string
	t.Run("comment with two selected messages and one media: preview, then confirm", func(t *testing.T) {
		notes, ups := f.fu.nTimeline(), f.fu.nUploads()
		code, m, b := preview(ana, write(comment, true, pngA))
		if code != 200 || jstr(m, "confirmation_token") == "" {
			t.Fatalf("preview = %d %s", code, b)
		}
		if jstr(m, "destination", "external_ticket_id") != "50001" || jstr(m, "destination", "company_id") != "co-1" || jstr(m, "destination", "service_case_id") != caseB.String() ||
			jstr(m, "comment", "content") != comment || jstr(m, "comment", "visibility") != "internal" || jstr(m, "comment", "author", "user_id") != ana.String() {
			t.Errorf("preview destination/comment = %s", b)
		}
		files, _ := m["files"].([]any)
		msgs, _ := m["messages"].([]any)
		if len(files) != 1 || len(msgs) != 3 || m["total_file_bytes"].(float64) <= 0 || strings.Contains(b, "a internet caiu") {
			t.Errorf("preview must list 3 messages, 1 file with its size and never the message text: %s", b)
		}
		evidence := 0
		for _, x := range msgs {
			if jbool(x.(map[string]any), "is_evidence") {
				evidence++
			}
		}
		if evidence != 1 {
			t.Errorf("evidence flags = %d, want 1", evidence)
		}
		if f.fu.nTimeline() != notes || f.fu.nUploads() != ups {
			t.Fatalf("the preview wrote to the ERP")
		}
		token := jstr(m, "confirmation_token")
		if n := f.count(`SELECT count(*) FROM erp_write_intents WHERE tenant_id = $1 AND token_hash = $2`, tA, token); n != 0 {
			t.Errorf("the token itself is stored")
		}
		if n := f.count(`SELECT count(*) FROM erp_write_intents WHERE tenant_id = $1 AND user_id = $2 AND consumed_at IS NULL`, tA, ana); n != 1 {
			t.Errorf("intents of the person = %d", n)
		}
		// confirm
		key := "f6-write-0001"
		code, _, b = f.call(ana, "POST", f.base+"/erp/followup", withToken(write(comment, true, pngA), token, key))
		if code != 200 {
			t.Fatalf("confirmed write = %d %s", code, b)
		}
		v := parseFU(t, b)
		if v.Outcome == "" || v.AttemptID == "" || states(v) != "confirmed" {
			t.Errorf("answer = %s", b)
		}
		firstAttempt = v.AttemptID
		if f.fu.nTimeline() != notes+1 || f.fu.nUploads() != ups+1 {
			t.Errorf("ERP got %d comments and %d uploads, want 1 and 1", f.fu.nTimeline()-notes, f.fu.nUploads()-ups)
		}
		if got := f.ownerOne(`SELECT actor_user_id::text || ':' || message_count || ':' || attachment_count FROM ticket_external_note_attempts WHERE id = $1`, firstAttempt); got != ana.String()+":2:1" {
			t.Errorf("the attempt keeps the actor and the counts: %q", got)
		}
		if n := f.auditActor("group.erp_write_confirmed", ana); n != 1 {
			t.Errorf("audit events of the confirmation = %d", n)
		}
		// the same key and payload again: the idempotent flow answers what happened, no second write
		code, _, b = f.call(ana, "POST", f.base+"/erp/followup", withToken(write(comment, true, pngA), token, key))
		if code != 200 || f.fu.nTimeline() != notes+1 || f.fu.nUploads() != ups+1 {
			t.Errorf("replay = %d, ERP comments %d uploads %d: %s", code, f.fu.nTimeline()-notes, f.fu.nUploads()-ups, b)
		}
		// another key with the used token: refused
		if code, m, _ := f.call(ana, "POST", f.base+"/erp/followup", withToken(write(comment, true, pngA), token, "f6-write-0002")); code != 409 || jstr(m, "code") != "confirmation_already_used" {
			t.Errorf("a used token with another key = %d %v", code, m)
		}
		if f.fu.nTimeline() != notes+1 {
			t.Errorf("a refused write reached the ERP")
		}
	})

	t.Run("the token: absent, other person, altered payload, expired", func(t *testing.T) {
		notes := f.fu.nTimeline()
		_, m, _ := preview(ana, write("texto A", false))
		token := jstr(m, "confirmation_token")
		check := func(name string, user uuid.UUID, payload, tok, key string, want int, code string) {
			t.Helper()
			c, mm, b := f.call(user, "POST", f.base+"/erp/followup", withToken(payload, tok, key))
			if c != want || jstr(mm, "code") != code {
				t.Errorf("%s = %d %s, want %d %s", name, c, b, want, code)
			}
		}
		check("no token", ana, write("texto A", false), "", "f6-tok-0001", 422, "confirmation_required")
		check("an invented token", ana, write("texto A", false), "erpc_invented", "f6-tok-0002", 409, "confirmation_invalid")
		check("another person's token", bruno, write("texto A", false), token, "f6-tok-0003", 409, "confirmation_invalid")
		check("the text changed", ana, write("texto A alterado", false), token, "f6-tok-0004", 409, "confirmation_mismatch")
		check("the visibility changed", ana, write("texto A", true), token, "f6-tok-0005", 409, "confirmation_mismatch")
		check("a message dropped from the selection", ana, strings.Replace(write("texto A", false), `"message_ids":["`+m1.String()+`","`+m2.String()+`"]`, `"message_ids":["`+m1.String()+`"]`, 1), token, "f6-tok-0006", 409, "confirmation_mismatch")
		check("a file added", ana, write("texto A", false, pngA), token, "f6-tok-0007", 409, "confirmation_mismatch")
		if f.fu.nTimeline() != notes {
			t.Fatalf("a refused write reached the ERP")
		}
		f.skew = 11 * time.Minute
		check("expired", ana, write("texto A", false), token, "f6-tok-0008", 409, "confirmation_expired")
		f.skew = 0
		if f.fu.nTimeline() != notes {
			t.Fatalf("an expired write reached the ERP")
		}
		// the token that was refused for a mismatch was never consumed: the exact payload still works once
		check("the exact payload after the refusals", ana, write("texto A", false), token, "f6-tok-0009", 200, "")
		if f.fu.nTimeline() != notes+1 {
			t.Errorf("ERP comments = %d, want 1", f.fu.nTimeline()-notes)
		}
		// the preview refuses what the write would refuse (a file of another conversation), and a demand without ticket
		other, _ := f.group("G-sel", &f.acme)
		foreign, _ := f.mediaMessage(t, f.root, "A", other, "clean", "image/png", fileBytes("z", 50), false)
		if c, _, b := preview(ana, write("x", true, foreign)); c != 404 {
			t.Errorf("a file of another conversation = %d %s, want 404", c, b)
		}
		if c, _, b := f.call(ana, "POST", f.base+"/erp/preview", `{"service_case_id":"`+caseC.String()+`","content":"x","private":true}`); c != 404 {
			t.Errorf("a demand without a ticket = %d %s, want 404", c, b)
		}
	})

	t.Run("a timeout AFTER the ERP accepted: uncertain, reconcile by reading, never a second write", func(t *testing.T) {
		f.fu.set("lost", "ok") // the ERP stores the comment and the answer never arrives
		notes := f.fu.nTimeline()
		stored := f.fu.nStored()
		const text = "comentario do timeout F6"
		_, m, _ := preview(ana, write(text, true))
		code, _, b := f.call(ana, "POST", f.base+"/erp/followup", withToken(write(text, true), jstr(m, "confirmation_token"), "f6-lost-0001"))
		v := parseFU(t, b)
		if code != 409 || v.Code != "NOTE_OUTCOME_UNCERTAIN" || v.AttemptID == "" {
			t.Fatalf("timeout after acceptance = %d %s", code, b)
		}
		if f.fu.nTimeline() != notes+1 || f.fu.nStored() != stored+1 {
			t.Fatalf("the ERP must hold exactly one: comments %d stored %d", f.fu.nTimeline()-notes, f.fu.nStored()-stored)
		}
		f.fu.set("ok", "ok")
		// a new try of the SAME text (new preview, new token, new key) is blocked until reconciled: no blind retry
		_, m, _ = preview(ana, write(text, true))
		code, _, b = f.call(ana, "POST", f.base+"/erp/followup", withToken(write(text, true), jstr(m, "confirmation_token"), "f6-lost-0002"))
		if code != 409 || !strings.Contains(b, "write_outcome_uncertain") || !strings.Contains(b, v.AttemptID) || f.fu.nTimeline() != notes+1 {
			t.Fatalf("a retry while uncertain = %d %s (ERP comments %d)", code, b, f.fu.nTimeline()-notes)
		}
		// reconcile by READING the ERP: it shows the comment as a probable match (never proven by resemblance), a person confirms it
		rec := f.oldTick + "/followup/" + v.AttemptID + "/reconcile"
		code, rm, b := f.call(ana, "POST", rec, `{"decision":"auto","service_case_id":"`+caseB.String()+`"}`)
		if code != 200 || jstr(rm, "read", "result") != "probable_match" || jstr(rm, "read", "candidate", "id") == "" {
			t.Fatalf("reconcile by reading = %d %s", code, b)
		}
		if f.fu.nTimeline() != notes+1 {
			t.Fatalf("reading wrote to the ERP")
		}
		cand := jstr(rm, "read", "candidate", "id")
		code, _, b = f.call(ana, "POST", rec, `{"scope":"followup","decision":"candidate","candidate_id":"`+cand+`"}`)
		if code != 200 || parseFU(t, b).FollowupID != cand {
			t.Fatalf("confirming the candidate = %d %s", code, b)
		}
		if f.fu.nTimeline() != notes+1 || f.fu.nStored() != stored+1 {
			t.Errorf("after reconciling the ERP holds %d comments (stored %d), want exactly 1", f.fu.nTimeline()-notes, f.fu.nStored()-stored)
		}
	})

	t.Run("a file refused AFTER the comment was confirmed: only the failed file is sent again", func(t *testing.T) {
		pngB, _ := f.mediaMessage(t, f.root, "A", f.conv, "clean", "image/png", fileBytes("b", 120), false)
		f.fu.set("ok", "partial") // the second file is refused by the ERP
		notes, ups := f.fu.nTimeline(), f.fu.nUploads()
		const text = "comentario com dois arquivos F6"
		_, m, _ := preview(ana, write(text, false, pngA, pngB))
		code, _, b := f.call(ana, "POST", f.base+"/erp/followup", withToken(write(text, false, pngA, pngB), jstr(m, "confirmation_token"), "f6-part-0001"))
		v := parseFU(t, b)
		if code != 200 || states(v) != "confirmed,rejected" || f.fu.nTimeline() != notes+1 || f.fu.nUploads() != ups+1 {
			t.Fatalf("partial write = %d %s (comments %d uploads %d)", code, b, f.fu.nTimeline()-notes, f.fu.nUploads()-ups)
		}
		failed := v.Files[1].ID
		f.fu.set("ok", "ok")
		code, _, b = f.call(ana, "POST", f.oldTick+"/followup/"+v.AttemptID+"/retry-files", `{"file_ids":["`+failed+`"],"service_case_id":"`+caseB.String()+`"}`)
		rv := parseFU(t, b)
		if code != 200 || states(rv) != "confirmed,confirmed" {
			t.Fatalf("retry of the failed file = %d %s", code, b)
		}
		if f.fu.nTimeline() != notes+1 || f.fu.nUploads() != ups+2 {
			t.Errorf("after the retry: ERP comments %d (want 1), upload requests %d (want 2)", f.fu.nTimeline()-notes, f.fu.nUploads()-ups)
		}
		if last := f.fu.lastUpload(); len(last.files) != 1 {
			t.Errorf("the retry sent %d files, want only the failed one", len(last.files))
		}
		// a confirmed file is never sent again
		if code, _, _ := f.call(ana, "POST", f.oldTick+"/followup/"+v.AttemptID+"/retry-files", `{"file_ids":["`+v.Files[0].ID+`"],"service_case_id":"`+caseB.String()+`"}`); code != 409 {
			t.Errorf("retrying a confirmed file = %d, want 409", code)
		}
		// a file the pipeline refuses in the preview never reaches the write, and the token of a refused write is given back
		pending, _ := f.mediaMessage(t, f.root, "A", f.conv, "pending", "image/png", fileBytes("p", 60), false)
		if c, _, b := preview(ana, write("x", true, pending)); c != 422 || !strings.Contains(b, "ATTACHMENT_REFUSED") {
			t.Errorf("a file still being checked = %d %s, want 422 ATTACHMENT_REFUSED", c, b)
		}
	})

	t.Run("tenant A/B, revoked membership, no key: reading and writing", func(t *testing.T) {
		notes := f.fu.nTimeline()
		_, m, _ := preview(ana, write("texto isolamento", true))
		token := jstr(m, "confirmation_token")
		for _, r := range []struct{ name, method, path, body string }{
			{"list", "GET", f.base + "/erp/tickets?scope=company", ""},
			{"capabilities", "GET", f.base + "/erp/capabilities", ""},
			{"link", "POST", f.base + "/subjects/" + caseC.String() + "/erp-ticket/link", `{"external_ticket_id":"50003"}`},
			{"preview", "POST", f.base + "/erp/preview", write("x", true)},
			{"write", "POST", f.base + "/erp/followup", withToken(write("texto isolamento", true), token, "f6-iso-0001")},
		} {
			if code, _, b := f.call(memberB, r.method, r.path, r.body); code != 403 && code != 404 {
				t.Errorf("%s by a member of tenant B = %d %s", r.name, code, b)
			}
			if code, _, b := f.call(noTickets, r.method, r.path, r.body); r.name != "capabilities" && code != 403 {
				t.Errorf("%s without ticket keys = %d %s, want 403", r.name, code, b)
			}
		}
		if f.fu.nTimeline() != notes {
			t.Fatalf("a refused call reached the ERP")
		}
		// a conversation of tenant B on tenant A's path with tenant B's person, and the other way: nothing crosses
		if code, _, _ := f.call(memberB, "GET", "/api/v1/tenants/"+f.tenant["B"].String()+"/inbox/conversations/"+f.conv.String()+"/erp/tickets?scope=company", ""); code != 403 && code != 404 {
			t.Errorf("A's conversation on B's path = %d", code)
		}
		// revoked membership: the next call gets nothing, and the unused token is worthless to anyone
		revoked := f.tenantMember("A", "tenant_agent", "active")
		_, mr, _ := preview(revoked, write("texto revogado", true))
		f.exec(`UPDATE memberships SET status = 'revoked' WHERE tenant_id = $1 AND user_id = $2`, tA, revoked)
		for _, r := range []struct{ method, path, body string }{
			{"GET", f.base + "/erp/tickets?scope=company", ""},
			{"GET", f.base + "/erp/capabilities", ""},
			{"POST", f.base + "/erp/followup", withToken(write("texto revogado", true), jstr(mr, "confirmation_token"), "f6-rev-0001")},
		} {
			if code, _, b := f.call(revoked, r.method, r.path, r.body); code != 403 && code != 404 {
				t.Errorf("revoked membership %s %s = %d %s", r.method, r.path, code, b)
			}
		}
		if f.fu.nTimeline() != notes {
			t.Fatalf("a revoked person reached the ERP")
		}
	})

	t.Run("the old routes work with the switch off, and what was linked stays", func(t *testing.T) {
		f.flag(false)
		defer f.flag(true)
		notes := f.fu.nTimeline()
		code, _, b := f.call(ana, "POST", f.oldTick+"/followup", `{"content":"comentario pela rota de sempre","private":true,"service_case_id":"`+caseB.String()+`"}`, "Idempotency-Key", "f6-old-route-1")
		if code != 200 || f.fu.nTimeline() != notes+1 {
			t.Errorf("the plain follow-up with the switch off = %d %s", code, b)
		}
		if code, _, b := f.call(ana, "GET", f.base+"/erp/tickets?scope=group", ""); code != 403 {
			t.Errorf("the scoped list with the switch off = %d %s", code, b)
		}
		if got := f.ownerOne(`SELECT external_ticket_id FROM tickets WHERE tenant_id = $1 AND service_case_id = $2`, tA, caseB); got != ext1 {
			t.Errorf("the link did not survive the switch: %q", got)
		}
	})

	if f6Ops() <= countersBefore {
		t.Errorf("the ERP central counters did not move")
	}
}

// A Hub agent acting for the company reaches the ERP central with the ticket keys of its grant, inside the contract's scope; the real person is recorded; a missing key, the
// company's switches and a revoked grant stop it at the very next request.
func TestF6ERPCentralOnTheHubDoors(t *testing.T) {
	f := newF6(t, "")
	f.queueScope("A", f.queue1["A"])
	// the preset "chamados" (it carries contact.read: the company link of the group is read through it) + the group keys + ticket.update
	keys := append(append(append([]string{}, groupKeys...), provisioning.ServingPresets["chamados"]...), "ticket.update")
	f.ceiling("A", keys...)
	agent := f.hubAgent("f6-delegate")
	grant := f.grant(agent, "A")
	f.grantKeys(grant, keys...)
	f.flag(true)
	f.erpTicket("50001", "co-1", 1)
	f.erpTicket("60001", "co-2", 1)
	caseB := f.demand("A", f.conv, "Assunto B")
	tA := f.tenant["A"]
	msg := f.textMessage(f.conv, "mensagem do cliente")

	t.Run("capabilities, list and link inside the scope", func(t *testing.T) {
		code, m, b := f.hubCall(agent, "GET", f.base+"/erp/capabilities", "")
		if code != 200 || jstr(m, "company", "state") != "resolved" || !jbool(m, "capabilities", "link_existing", "enabled") || !jbool(m, "capabilities", "edit_status", "enabled") {
			t.Fatalf("delegated capabilities = %d %s", code, b)
		}
		// the company's own switch for the Hub's right to change the status is still the rule
		f.exec(`INSERT INTO tenant_entitlements(tenant_id, capability, enabled) VALUES ($1,'hub_ticket_status',false) ON CONFLICT (tenant_id, capability) DO UPDATE SET enabled = false`, tA)
		_, m, b = f.hubCall(agent, "GET", f.base+"/erp/capabilities", "")
		if jbool(m, "capabilities", "edit_status", "enabled") || jstr(m, "capabilities", "edit_status", "reason") != "hub_status_disabled" {
			t.Errorf("hub_ticket_status off must close edit_status for the Hub: %s", b)
		}
		f.exec(`UPDATE tenant_entitlements SET enabled = true WHERE tenant_id = $1 AND capability = 'hub_ticket_status'`, tA)
		code, m, b = f.hubCall(agent, "GET", f.base+"/erp/tickets?scope=company", "")
		if code != 200 || idsOf(jitems(m)) != "50001" {
			t.Fatalf("delegated company list = %d %s", code, b)
		}
		if code, _, b := f.hubCall(agent, "POST", f.base+"/subjects/"+caseB.String()+"/erp-ticket/link", `{"external_ticket_id":"60001"}`); code != 404 || strings.Contains(b, "co-2") {
			t.Errorf("delegated link of another company's ticket = %d %s", code, b)
		}
		if code, m, b := f.hubCall(agent, "POST", f.base+"/subjects/"+caseB.String()+"/erp-ticket/link", `{"external_ticket_id":"50001"}`); code != 201 || !jbool(m, "linked") {
			t.Fatalf("delegated link = %d %s", code, b)
		}
		if n := f.auditActor("group.erp_ticket_linked", agent); n != 1 {
			t.Errorf("audit of the real person = %d", n)
		}
		if code, m, b := f.hubCall(agent, "GET", f.base+"/erp/tickets?scope=subject&subject_id="+caseB.String(), ""); code != 200 || idsOf(jitems(m)) != "50001" {
			t.Errorf("delegated subject scope = %d %s", code, b)
		}
	})

	t.Run("preview and confirmed write", func(t *testing.T) {
		notes := f.fu.nTimeline()
		payload := `{"service_case_id":"` + caseB.String() + `","content":"comentario do atendente do Hub","private":true,"message_ids":["` + msg.String() + `"]}`
		code, m, b := f.hubCall(agent, "POST", f.base+"/erp/preview", payload)
		if code != 200 || jstr(m, "comment", "author", "user_id") != agent.String() {
			t.Fatalf("delegated preview = %d %s", code, b)
		}
		body := strings.TrimSuffix(payload, "}") + `,"confirmation_token":"` + jstr(m, "confirmation_token") + `","idempotency_key":"f6-hub-write-1"}`
		if code, _, b := f.hubCall(agent, "POST", f.base+"/erp/followup", body); code != 200 {
			t.Fatalf("delegated write = %d %s", code, b)
		}
		if f.fu.nTimeline() != notes+1 {
			t.Errorf("ERP comments = %d, want 1", f.fu.nTimeline()-notes)
		}
		if got := f.ownerOne(`SELECT actor_user_id::text FROM ticket_external_note_attempts WHERE tenant_id = $1 AND idempotency_key = 'f6-hub-write-1'`, tA); got != agent.String() {
			t.Errorf("the attempt's actor = %s, want the Hub agent", got)
		}
		// the same token for another payload is a mismatch, nothing leaves
		if code, _, b := f.hubCall(agent, "POST", f.base+"/erp/followup", strings.Replace(body, "comentario do atendente", "outro texto", 1)); code != 409 {
			t.Errorf("a used token with another payload = %d %s", code, b)
		}
		if f.fu.nTimeline() != notes+1 {
			t.Errorf("a refused write reached the ERP")
		}
	})

	t.Run("without ticket.update, with the switch OFF, with a revoked grant: nothing is written", func(t *testing.T) {
		notes := f.fu.nTimeline()
		payload := `{"service_case_id":"` + caseB.String() + `","content":"nao deve sair","private":true}`
		f.ceiling("A", groupKeys...)
		f.grantKeys(grant, groupKeys...)
		for _, p := range []struct{ method, path, body string }{
			{"GET", f.base + "/erp/tickets?scope=company", ""},
			{"POST", f.base + "/erp/preview", payload},
		} {
			if code, _, b := f.hubCall(agent, p.method, p.path, p.body); code < 400 {
				t.Errorf("without ticket keys %s %s = %d %s", p.method, p.path, code, b)
			}
		}
		f.ceiling("A", keys...)
		f.grantKeys(grant, keys...)
		f.flag(false)
		if code, _, b := f.hubCall(agent, "GET", f.base+"/erp/tickets?scope=company", ""); code != 403 {
			t.Errorf("delegated list with the switch OFF = %d %s", code, b)
		}
		if code, m, _ := f.hubCall(agent, "GET", f.base+"/erp/capabilities", ""); code != 200 || jbool(m, "enabled") {
			t.Errorf("delegated capabilities with the switch OFF = %d %v", code, m)
		}
		f.flag(true)
		f.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, grant)
		for _, p := range []struct{ method, path, body string }{
			{"GET", f.base + "/erp/capabilities", ""},
			{"GET", f.base + "/erp/tickets?scope=group", ""},
			{"POST", f.base + "/erp/preview", payload},
			{"POST", f.base + "/subjects/" + caseB.String() + "/erp-ticket/link", `{"external_ticket_id":"50001"}`},
		} {
			if code, _, b := f.hubCall(agent, p.method, p.path, p.body); code != 404 {
				t.Errorf("revoked grant %s %s = %d %s, want 404", p.method, p.path, code, b)
			}
		}
		if f.fu.nTimeline() != notes {
			t.Errorf("a refused call reached the ERP")
		}
	})
}

// open_in_erp: only with the public address of the CRM's interface in the tenant's own configuration; the same link is `crm_url` of the ticket detail.
func TestF6OpenInTheERPFollowsTheTenantsConfiguration(t *testing.T) {
	f := newF6(t, "https://crm.cliente.example/")
	ana := f.tenantMember("A", "tenant_agent", "active")
	f.flag(true)
	f.erpTicket("50001", "co-1", 1)
	code, m, b := f.call(ana, "GET", f.base+"/erp/capabilities", "")
	if code != 200 || !jbool(m, "capabilities", "open_in_erp", "enabled") {
		t.Fatalf("open_in_erp with a configured address = %d %s", code, b)
	}
	code, m, b = f.call(ana, "GET", "/api/v1/tenants/"+f.tenant["A"].String()+"/conversations/"+f.conv.String()+"/crm/tickets/50001", "")
	if code != 200 || jstr(m, "ticket", "crm_url") != "https://crm.cliente.example/support/tickets/50001" {
		t.Errorf("crm_url = %d %s", code, b)
	}
	// a ticket of another company is not shown by the detail either
	f.erpTicket("60001", "co-2", 1)
	if code, _, _ := f.call(ana, "GET", "/api/v1/tenants/"+f.tenant["A"].String()+"/conversations/"+f.conv.String()+"/crm/tickets/60001", ""); code != 404 {
		t.Errorf("detail of another company's ticket = %d, want 404", code)
	}
}
