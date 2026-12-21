package adapters_test

// E1.3 (docs/product/PILOT-K3G-E1-CABECALHO-DE-ATENDIMENTO.md) on a real PostgreSQL, runtime role under RLS, through the ordinary pipeline:
// POST .../messages -> outbox job -> delivery worker -> the real WAHA adapter in front of an httptest WAHA. The six tests the document
// requires, in its order.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	"github.com/omnira/omnira/internal/channels/adapters/waha"
	channeldomain "github.com/omnira/omnira/internal/channels/domain"
	messagesadapters "github.com/omnira/omnira/internal/messages/adapters"
	messagesapplication "github.com/omnira/omnira/internal/messages/application"
	"github.com/omnira/omnira/internal/messages/ports"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	"github.com/omnira/omnira/internal/worker/delivery"
)

type headerFixture struct {
	*groupFixture
	adminA, adminB, memberB uuid.UUID
	settings                *http.ServeMux
}

func newHeaderFixture(t *testing.T) *headerFixture {
	g := newGroupFixture(t)
	f := &headerFixture{groupFixture: g, adminA: uuid.New(), adminB: uuid.New(), memberB: uuid.New()}
	for u, m := range map[uuid.UUID]struct {
		tenant uuid.UUID
		role   string
	}{f.adminA: {g.tenantA, "tenant_admin"}, f.adminB: {g.tenantB, "tenant_admin"}, f.memberB: {g.tenantB, "tenant_agent"}} {
		g.exec(`INSERT INTO users(id,external_subject,email,display_name,status) VALUES($1,$2,$3,'Pessoa','active')`, u, u, u.String()+"@invalid")
		g.exec(`INSERT INTO memberships(tenant_id,user_id,role_id,status) SELECT $1,$2,id,'active' FROM roles WHERE key=$3 AND tenant_id IS NULL`, m.tenant, u, m.role)
		u := u
		t.Cleanup(func() { _, _ = g.seed.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, u) })
	}
	g.exec(`UPDATE users SET display_name='Keslley Kledston Santos' WHERE id=$1`, g.supervisor)
	g.exec(`UPDATE users SET display_name=$2 WHERE id=$1`, g.agent1, "Ana _Paula_\n*Souza*")
	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(g.app), tenancyadapters.NewPostgresTenantRepository(g.app))
	mw := tenancyadapters.AuthorizationMiddleware(g.app, authz)
	h := messagesadapters.NewAttendanceHeaderHandler(g.app, auditadapters.NewPostgresAuditEventRepository(g.app))
	f.settings = http.NewServeMux()
	f.settings.Handle("GET /api/v1/tenants/{tenant_id}/attendance-header", mw(http.HandlerFunc(h.Get)))
	f.settings.Handle("PUT /api/v1/tenants/{tenant_id}/attendance-header", mw(http.HandlerFunc(h.Put)))
	f.settings.Handle("PUT /api/v1/tenants/{tenant_id}/attendance-header/my-name", mw(http.HandlerFunc(h.PutMyName)))
	return f
}

func (f *headerFixture) api(method string, user, tenant uuid.UUID, path, body string) res {
	req := httptest.NewRequest(method, "/api/v1/tenants/"+tenant.String()+"/attendance-header"+path, strings.NewReader(body))
	req = req.WithContext(authn.WithPrincipal(req.Context(), &authn.Principal{UserID: user, Subject: user.String()}))
	rec := httptest.NewRecorder()
	f.settings.ServeHTTP(rec, req)
	r := res{code: rec.Code, body: rec.Body.String()}
	_ = jsonUnmarshal(rec.Body.Bytes(), &r.m)
	return r
}

// company turns the header of tenant A on (or off) with the given line, as its administrator.
func (f *headerFixture) company(t *testing.T, enabled bool, header string) {
	t.Helper()
	on := "false"
	if enabled {
		on = "true"
	}
	code(t, f.api(http.MethodPut, f.adminA, f.tenantA, "", `{"enabled":`+on+`,"header":"`+header+`"}`), 200, "the administrator sets the company's header")
}

// delivered sends the message through the worker (the real WAHA adapter in front of a fake WAHA that names every message uniquely) and
// returns what WAHA received: the text of a text message, the caption of a file.
func (f *headerFixture) delivered(t *testing.T, msgID string) (text string, calls int) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		switch {
		case strings.HasSuffix(r.URL.Path, "/new-message-id"):
			_, _ = rw.Write([]byte(`{"id":"E13` + strings.ToUpper(strings.ReplaceAll(uuid.NewString(), "-", "")) + `"}`))
		case r.URL.Path == "/api/sendText":
			text, calls = body["text"].(string), calls+1
			_, _ = rw.Write([]byte(`{"id":"true_` + g2bJID + `_` + body["id"].(string) + `_5511900000000@c.us"}`))
		default:
			text, _ = body["caption"].(string)
			calls++
			_, _ = rw.Write([]byte(`{"id":"true_` + g2bJID + `_E13M` + strings.ToUpper(strings.ReplaceAll(uuid.NewString(), "-", "")) + `_5511900000000@c.us"}`))
		}
	}))
	defer srv.Close()
	client, err := waha.NewClient(srv.URL, "secret", http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	provider, err := waha.NewProvider(client)
	if err != nil {
		t.Fatal(err)
	}
	conn := channeldomain.ChannelConnection{ID: f.wahaConn, TenantID: f.tenantA, Channel: channeldomain.ChannelWhatsApp, Provider: channeldomain.ProviderWAHA,
		ProviderKind: channeldomain.ProviderKindUnofficial, Status: channeldomain.ConnectionStatusActive}
	h, err := delivery.NewHandler(delivery.NewPostgresOutboundStore(f.app), wahaSender{p: provider, conn: conn}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.WithMediaFiles(f.files).Handle(context.Background(), []byte(`{"aggregate_id":"`+msgID+`"}`), 1); err != nil {
		t.Fatalf("delivery: %v", err)
	}
	return text, calls
}

// stored is the message row: the text that was typed and the copy of the name and line it left with ("" = none).
func (f *headerFixture) stored(t *testing.T, msgID string) (body, name, header string) {
	t.Helper()
	if err := f.seed.QueryRow(context.Background(), `SELECT COALESCE(body,''), COALESCE(attendance_name,''), COALESCE(attendance_header,'') FROM messages WHERE id=$1`, msgID).
		Scan(&body, &name, &header); err != nil {
		t.Fatal(err)
	}
	return
}

// 1. A person's message, in a group and in a private conversation, reaches WAHA under the header; the row keeps the typed text and the name.
func TestAPersonsMessageLeavesUnderTheAttendanceHeader(t *testing.T) {
	f := newHeaderFixture(t)
	f.company(t, true, "NOC K3G Solutions")
	code(t, f.api(http.MethodPut, f.supervisor, f.tenantA, "/my-name", `{"name":"Keslley Santos"}`), 200, "a person sets their own attendance name")

	// group
	r := f.sendReq(f.supervisor, f.tenantA, f.conv, "e13-group-0001", `{"text":"já estamos verificando"}`)
	code(t, r, 202, "to the group")
	if r.m["body"] != "já estamos verificando" {
		t.Fatalf("the answer shows the typed text, got %q", r.m["body"])
	}
	msg := r.m["id"].(string)
	if got, n := f.delivered(t, msg); n != 1 || got != "NOC K3G Solutions\n_Keslley Santos_\njá estamos verificando" {
		t.Fatalf("WAHA got %d call(s): %q", n, got)
	}
	if body, name, header := f.stored(t, msg); body != "já estamos verificando" || name != "Keslley Santos" || header != "NOC K3G Solutions" {
		t.Fatalf("stored body=%q name=%q header=%q", body, name, header)
	}

	// private conversation (agent1 never set a name: the full name of the registration, cleaned)
	p := f.sendReq(f.agent1, f.tenantA, f.convA, "e13-private-0001", `{"text":"bom dia\ncomo posso ajudar?"}`)
	code(t, p, 202, "to a contact")
	if got, _ := f.delivered(t, p.m["id"].(string)); got != "NOC K3G Solutions\n_Ana Paula Souza_\nbom dia\ncomo posso ajudar?" {
		t.Fatalf("WAHA got %q", got)
	}
	if body, name, _ := f.stored(t, p.m["id"].(string)); body != "bom dia\ncomo posso ajudar?" || name != "Ana Paula Souza" {
		t.Fatalf("stored body=%q name=%q", body, name)
	}

	// a file: the header goes in the caption; without a caption there is no header
	up := f.upload(f.supervisor, f.tenantA, f.conv, "foto.png", "image/png", pngFile(t))
	code(t, up, 201, "upload")
	withCaption := f.sendReq(f.supervisor, f.tenantA, f.conv, "e13-media-0001", `{"attachment_id":"`+up.m["id"].(string)+`","text":"print do erro"}`)
	code(t, withCaption, 202, "a file with a caption")
	if got, n := f.delivered(t, withCaption.m["id"].(string)); n != 1 || got != "NOC K3G Solutions\n_Keslley Santos_\nprint do erro" {
		t.Fatalf("caption: %d %q", n, got)
	}
	if body, name, _ := f.stored(t, withCaption.m["id"].(string)); body != "print do erro" || name != "Keslley Santos" {
		t.Fatalf("stored caption=%q name=%q", body, name)
	}
	up2 := f.upload(f.supervisor, f.tenantA, f.conv, "foto2.png", "image/png", pngFile(t))
	code(t, up2, 201, "upload")
	bare := f.sendReq(f.supervisor, f.tenantA, f.conv, "e13-media-0002", `{"attachment_id":"`+up2.m["id"].(string)+`"}`)
	code(t, bare, 202, "a file without a caption")
	if got, n := f.delivered(t, bare.m["id"].(string)); n != 1 || got != "" {
		t.Fatalf("a file without a caption left with %q", got)
	}
	if _, name, header := f.stored(t, bare.m["id"].(string)); name != "" || header != "" {
		t.Fatalf("a file without a caption stored name=%q header=%q", name, header)
	}
}

// 2. What a person did not type leaves without a header: the bot/notices (system sender), an external application, and the notice a
// person's own action triggers (Sender.Send, e.g. "ticket opened").
func TestSystemAndExternalApplicationMessagesLeaveWithoutAHeader(t *testing.T) {
	f := newHeaderFixture(t)
	f.company(t, true, "NOC K3G Solutions")
	ctx := context.Background()
	store := messagesadapters.NewPostgresOutboundStore(f.app)
	plain := func(what, conv, text string) {
		t.Helper()
		var id string
		if err := f.seed.QueryRow(ctx, `SELECT id::text FROM messages WHERE conversation_id=$1 AND body=$2`, conv, text).Scan(&id); err != nil {
			t.Fatalf("%s: the message was not queued: %v", what, err)
		}
		if got, n := f.delivered(t, id); n != 1 || got != text {
			t.Fatalf("%s reached WAHA as %q (%d call)", what, got, n)
		}
		if _, name, header := f.stored(t, id); name != "" || header != "" {
			t.Fatalf("%s stored name=%q header=%q", what, name, header)
		}
	}

	// the system sender (bot, menu, routing notices)
	if err := platformdb.WithSystemTenantSession(ctx, f.app, f.tenantA, func(ctx context.Context) error {
		// a conversation nobody holds: the system sender stays silent once a person has it
		st, err := messagesapplication.NewSystemSender(store).Send(ctx, f.convUnassigned, "Olá! Escolha uma opção", "e13-system:1")
		if err == nil && st != messagesapplication.SystemQueued {
			t.Fatalf("system sender: %s", st)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	plain("the system sender", f.convUnassigned.String(), "Olá! Escolha uma opção")

	// the notice a person's action triggers: sent in their name by the system, not typed by them
	sender := messagesapplication.NewSender(store, permissive{})
	if err := platformdb.WithTenantSession(ctx, f.app, f.agent1, false, func(c context.Context) error {
		tc, err := tenancydomain.NewTenantContext(f.tenantA, f.agent1, tenancydomain.AccessSourceDirect)
		if err != nil {
			return err
		}
		_, err = sender.Send(tenancydomain.WithTenantContext(c, tc), f.convA, "Chamado T-1 aberto", "e13-notice-0001")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	plain("a notice", f.convA.String(), "Chamado T-1 aberto")

	// an external application holding its own conversation
	inst, contact, conv := uuid.New(), uuid.New(), uuid.New()
	f.exec(`INSERT INTO external_app_installations(id,tenant_id,name,scopes) VALUES($1,$2,'CRM',ARRAY['message.send'])`, inst, f.tenantA)
	f.exec(`INSERT INTO contacts(id,tenant_id,display_name,phone_e164) VALUES($1,$2,'C','+5592966660177')`, contact, f.tenantA)
	f.exec(`INSERT INTO conversations(id,tenant_id,contact_id,channel_connection_id,status) VALUES($1,$2,$3,$4,'open')`, conv, f.tenantA, contact, f.wahaConn)
	f.exec(`UPDATE conversations SET control_kind='crm_application', control_holder_id=$2, control_version=1, control_since=now(), control_origin='crm' WHERE id=$1`, conv, inst)
	sum := sha256.Sum256([]byte("e13-external"))
	if err := platformdb.WithSystemTenantSession(ctx, f.app, f.tenantA, func(ctx context.Context) error {
		_, err := store.InsertQueuedExternal(ctx, inst, 1, ports.SendContext{ConversationID: conv, ConnectionID: &f.wahaConn}, "Seu chamado foi atualizado", hex.EncodeToString(sum[:]))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	plain("an external application", conv.String(), "Seu chamado foi atualizado")
}

type permissive struct{}

func (permissive) HasPermission(context.Context, uuid.UUID, string) (bool, error) { return true, nil }

// 3. The company's option is off (never set, or switched off with a line still stored): no header.
func TestWithTheCompanyOptionOffNothingChanges(t *testing.T) {
	f := newHeaderFixture(t)
	code(t, f.api(http.MethodPut, f.supervisor, f.tenantA, "/my-name", `{"name":"Keslley Santos"}`), 200, "name")
	send := func(key, text string) {
		t.Helper()
		r := f.sendReq(f.supervisor, f.tenantA, f.conv, key, `{"text":"`+text+`"}`)
		code(t, r, 202, text)
		if got, n := f.delivered(t, r.m["id"].(string)); n != 1 || got != text {
			t.Fatalf("WAHA got %q (%d call)", got, n)
		}
		if _, name, header := f.stored(t, r.m["id"].(string)); name != "" || header != "" {
			t.Fatalf("stored name=%q header=%q", name, header)
		}
	}
	send("e13-off-0001", "nunca foi ligado")
	f.company(t, false, "NOC K3G Solutions")
	send("e13-off-0002", "desligado com texto gravado")
	// another company's option is its own: B on does not turn A on
	code(t, f.api(http.MethodPut, f.adminB, f.tenantB, "", `{"enabled":true,"header":"Empresa B"}`), 200, "B turns its own on")
	send("e13-off-0003", "a opção da outra empresa não vale aqui")
}

// 4. Formatting characters are cleaned; an empty name falls back to the full name of the registration; an empty company line leaves only the name.
func TestNamesAreCleanedAndEmptyValuesFallBack(t *testing.T) {
	f := newHeaderFixture(t)
	f.company(t, true, "")
	sent := func(key string) string {
		t.Helper()
		r := f.sendReq(f.supervisor, f.tenantA, f.conv, key, `{"text":"ok"}`)
		code(t, r, 202, key)
		got, _ := f.delivered(t, r.m["id"].(string))
		return got
	}
	set := f.api(http.MethodPut, f.supervisor, f.tenantA, "/my-name", `{"name":" *Kes_lley*\n ~Santos~ `+"`"+`NOC`+"`"+` "}`)
	code(t, set, 200, "a name with formatting characters is accepted, cleaned")
	if set.m["my_name"] != "Keslley Santos NOC" {
		t.Fatalf("stored name %q", set.m["my_name"])
	}
	// the company's line is empty: only the line of the name
	if got := sent("e13-clean-0001"); got != "_Keslley Santos NOC_\nok" {
		t.Fatalf("WAHA got %q", got)
	}
	// an empty name removes it: the full name of the registration
	cleared := f.api(http.MethodPut, f.supervisor, f.tenantA, "/my-name", `{"name":"  "}`)
	code(t, cleared, 200, "clearing the name")
	if cleared.m["my_name"] != "" || cleared.m["my_default_name"] != "Keslley Kledston Santos" {
		t.Fatalf("after clearing: %v", cleared.m)
	}
	if got := sent("e13-clean-0002"); got != "_Keslley Kledston Santos_\nok" {
		t.Fatalf("WAHA got %q", got)
	}
	// the company's line is cleaned too
	set = f.api(http.MethodPut, f.adminA, f.tenantA, "", `{"enabled":true,"header":"*NOC*\n_K3G_ Solutions"}`)
	code(t, set, 200, "a company line with formatting characters")
	if set.m["header"] != "NOC K3G Solutions" {
		t.Fatalf("stored header %q", set.m["header"])
	}
	if got := sent("e13-clean-0003"); got != "NOC K3G Solutions\n_Keslley Kledston Santos_\nok" {
		t.Fatalf("WAHA got %q", got)
	}
	// limits: 40 for the name, 60 for the company's line (refused, never cut silently)
	code(t, f.api(http.MethodPut, f.supervisor, f.tenantA, "/my-name", `{"name":"`+strings.Repeat("a", 41)+`"}`), 422, "a name over 40 characters")
	code(t, f.api(http.MethodPut, f.adminA, f.tenantA, "", `{"enabled":true,"header":"`+strings.Repeat("a", 61)+`"}`), 422, "a company line over 60 characters")
	// the database refuses what the application would never write
	for _, bad := range []string{"Kes*lley", "Kes\nlley", strings.Repeat("a", 41), ""} {
		if _, err := f.seed.Exec(context.Background(), `INSERT INTO attendance_names (tenant_id,user_id,name) VALUES ($1,$2,$3)
			ON CONFLICT (tenant_id,user_id) DO UPDATE SET name=EXCLUDED.name`, f.tenantA, f.agent2, bad); err == nil {
			t.Fatalf("the database accepted the name %q", bad)
		}
	}
}

// 5. A replay of the same Idempotency-Key neither sends twice nor changes the name, even after the registration changed.
func TestAnIdempotentReplayKeepsTheNameOfTheFirstSend(t *testing.T) {
	f := newHeaderFixture(t)
	f.company(t, true, "NOC K3G Solutions")
	code(t, f.api(http.MethodPut, f.supervisor, f.tenantA, "/my-name", `{"name":"Keslley Santos"}`), 200, "name")
	first := f.sendReq(f.supervisor, f.tenantA, f.conv, "e13-replay-0001", `{"text":"em análise"}`)
	code(t, first, 202, "first send")
	msg := first.m["id"].(string)

	// the registration changes before the retry (and before the delivery)
	code(t, f.api(http.MethodPut, f.supervisor, f.tenantA, "/my-name", `{"name":"Outro Nome"}`), 200, "the name changes")
	f.company(t, true, "Outra Linha")
	again := f.sendReq(f.supervisor, f.tenantA, f.conv, "e13-replay-0001", `{"text":"em análise"}`)
	if again.code != 200 || !again.replayed || again.m["id"] != msg {
		t.Fatalf("replay: %d replayed=%v %s", again.code, again.replayed, again.body)
	}
	if n := f.count(`SELECT count(*) FROM messages WHERE conversation_id=$1 AND body='em análise'`, f.conv); n != 1 {
		t.Fatalf("%d messages for one request", n)
	}
	if n := f.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id=$1`, msg); n != 1 {
		t.Fatalf("%d delivery jobs for one request", n)
	}
	if _, name, header := f.stored(t, msg); name != "Keslley Santos" || header != "NOC K3G Solutions" {
		t.Fatalf("the replay changed the copy: name=%q header=%q", name, header)
	}
	if got, n := f.delivered(t, msg); n != 1 || got != "NOC K3G Solutions\n_Keslley Santos_\nem análise" {
		t.Fatalf("WAHA got %d call(s): %q", n, got)
	}
	// the job delivered again (a redelivery of the queue): nothing is sent a second time
	if _, n := f.delivered(t, msg); n != 0 {
		t.Fatalf("a redelivery sent the message again (%d call)", n)
	}
	// a NEW request uses the registration as it is now
	next := f.sendReq(f.supervisor, f.tenantA, f.conv, "e13-replay-0002", `{"text":"resolvido"}`)
	code(t, next, 202, "a new request")
	if got, _ := f.delivered(t, next.m["id"].(string)); got != "Outra Linha\n_Outro Nome_\nresolvido" {
		t.Fatalf("WAHA got %q", got)
	}
}

// 6. RLS: a company neither reads nor changes the attendance name or the header of another; inside a company only an administrator changes
// its header and nobody but an administrator changes someone else's name; a revoked membership sees nothing.
func TestAttendanceHeaderIsIsolatedBetweenCompanies(t *testing.T) {
	f := newHeaderFixture(t)
	ctx := context.Background()
	f.company(t, true, "NOC K3G Solutions")
	code(t, f.api(http.MethodPut, f.supervisor, f.tenantA, "/my-name", `{"name":"Keslley Santos"}`), 200, "A's name")
	code(t, f.api(http.MethodPut, f.adminB, f.tenantB, "", `{"enabled":true,"header":"Empresa B"}`), 200, "B's own header")

	// through the API: a user of B has no session in A (and A's member none in B)
	for _, u := range []uuid.UUID{f.adminB, f.memberB, f.revoked} {
		if r := f.api(http.MethodGet, u, f.tenantA, "", ""); r.code != 403 && r.code != 404 {
			t.Fatalf("an outsider read A's header: %d %s", r.code, r.body)
		}
		if r := f.api(http.MethodPut, u, f.tenantA, "", `{"enabled":false,"header":"invadido"}`); r.code != 403 && r.code != 404 {
			t.Fatalf("an outsider changed A's header: %d %s", r.code, r.body)
		}
		if r := f.api(http.MethodPut, u, f.tenantA, "/my-name", `{"name":"Intruso"}`); r.code != 403 && r.code != 404 {
			t.Fatalf("an outsider wrote a name in A: %d %s", r.code, r.body)
		}
	}
	// inside A: an agent reads, but does not change the company's header
	if r := f.api(http.MethodGet, f.agent1, f.tenantA, "", ""); r.code != 200 || r.m["header"] != "NOC K3G Solutions" || r.m["can_manage"] != false {
		t.Fatalf("A's agent reads its company's header: %d %s", r.code, r.body)
	}
	code(t, f.api(http.MethodPut, f.agent1, f.tenantA, "", `{"enabled":false,"header":"x"}`), 403, "an agent changes the company's header")

	// under RLS itself (the runtime role, a session of the user, SQL that names the other company explicitly)
	as := func(user uuid.UUID, fn func(q platformdb.Querier) error) error {
		return platformdb.WithTenantSession(ctx, f.app, user, false, func(c context.Context) error {
			return fn(platformdb.QuerierFromContext(c, f.app))
		})
	}
	rows := func(user uuid.UUID, sql string, args ...any) int64 {
		t.Helper()
		var n int64
		if err := as(user, func(q platformdb.Querier) error {
			tag, err := q.Exec(ctx, sql, args...)
			n = tag.RowsAffected()
			return err
		}); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return n
	}
	refused := func(what string, user uuid.UUID, sql string, args ...any) {
		t.Helper()
		if err := as(user, func(q platformdb.Querier) error { _, err := q.Exec(ctx, sql, args...); return err }); err == nil {
			t.Fatalf("%s was accepted", what)
		}
	}
	for _, outsider := range []uuid.UUID{f.adminB, f.memberB, f.revoked} {
		var settings, names int
		if err := as(outsider, func(q platformdb.Querier) error {
			if err := q.QueryRow(ctx, `SELECT count(*) FROM attendance_header_settings WHERE tenant_id=$1`, f.tenantA).Scan(&settings); err != nil {
				return err
			}
			return q.QueryRow(ctx, `SELECT count(*) FROM attendance_names WHERE tenant_id=$1`, f.tenantA).Scan(&names)
		}); err != nil || settings != 0 || names != 0 {
			t.Fatalf("an outsider sees A's rows: settings=%d names=%d err=%v", settings, names, err)
		}
		if n := rows(outsider, `UPDATE attendance_header_settings SET enabled=false, header='invadido' WHERE tenant_id=$1`, f.tenantA); n != 0 {
			t.Fatal("an outsider updated A's header")
		}
		if n := rows(outsider, `UPDATE attendance_names SET name='Intruso' WHERE tenant_id=$1`, f.tenantA); n != 0 {
			t.Fatal("an outsider updated a name of A")
		}
		if n := rows(outsider, `DELETE FROM attendance_names WHERE tenant_id=$1`, f.tenantA); n != 0 {
			t.Fatal("an outsider deleted a name of A")
		}
		refused("an outsider's name in A", outsider, `INSERT INTO attendance_names (tenant_id,user_id,name) VALUES ($1,$2,'Intruso')`, f.tenantA, outsider)
		refused("an outsider's name for a member of A", outsider, `INSERT INTO attendance_names (tenant_id,user_id,name) VALUES ($1,$2,'Intruso')`, f.tenantA, f.agent1)
	}
	// inside A: an agent changes neither the company's row nor a colleague's name
	if n := rows(f.agent1, `UPDATE attendance_header_settings SET header='x' WHERE tenant_id=$1`, f.tenantA); n != 0 {
		t.Fatal("an agent updated the company's header under RLS")
	}
	if n := rows(f.agent1, `UPDATE attendance_names SET name='Trocado' WHERE tenant_id=$1 AND user_id=$2`, f.tenantA, f.supervisor); n != 0 {
		t.Fatal("an agent updated a colleague's name")
	}
	refused("an agent's row for a colleague", f.agent1, `INSERT INTO attendance_names (tenant_id,user_id,name) VALUES ($1,$2,'Trocado')`, f.tenantA, f.agent2)

	// nothing of A changed, and A's message still leaves as A configured it
	if n := f.count(`SELECT count(*) FROM attendance_header_settings WHERE tenant_id=$1 AND enabled AND header='NOC K3G Solutions'`, f.tenantA); n != 1 {
		t.Fatal("A's header changed")
	}
	if n := f.count(`SELECT count(*) FROM attendance_names WHERE tenant_id=$1 AND user_id=$2 AND name='Keslley Santos'`, f.tenantA, f.supervisor); n != 1 {
		t.Fatal("A's name changed")
	}
	r := f.sendReq(f.supervisor, f.tenantA, f.conv, "e13-rls-0001", `{"text":"segue"}`)
	code(t, r, 202, "A sends")
	if got, _ := f.delivered(t, r.m["id"].(string)); got != "NOC K3G Solutions\n_Keslley Santos_\nsegue" {
		t.Fatalf("WAHA got %q", got)
	}
}
