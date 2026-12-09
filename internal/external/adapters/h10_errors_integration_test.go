package adapters_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/omnira/omnira/internal/external/adapters"
	"github.com/omnira/omnira/internal/external/domain"
)

// The error semantics of the external API (docs/product/K3G-CRM-BIDIRECIONAL.md, "Erros da API externa"). Real PostgreSQL as omnira_app, the real HTTP handlers.
//   401 credential, 403 SCOPE absent, 404 absent OR outside the authorized view (one document), 409 title conflict, 412 stale If-Match, 428 If-Match missing,
//   422 idempotency_key_reused, 429 rate limit (Retry-After), 503 unavailable (Retry-After).

var allScopes = append(append([]string{}, writeScopes...), "contact.write", "conversation.open", "template.read", "group.read.external")

// call is one HTTP exchange against a mux; the raw answer is kept for comparison.
type exchange struct {
	Code   int
	Header http.Header
	Raw    []byte
}

func (e *env) exchange(mux http.Handler, method, path, token string, hdr map[string]string, body []byte) exchange {
	e.t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	e.seq++
	req.RemoteAddr = "198.51.100." + strconv.Itoa(e.seq%250+1) + ":" + strconv.Itoa(4000+e.seq/250)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return exchange{Code: rec.Code, Header: rec.Header(), Raw: rec.Body.Bytes()}
}

// shape is what must be identical between two answers that are supposed to be indistinguishable: status, content type, every member of the body but the
// request id, and the headers that could tell one case from the other.
func (x exchange) shape() string {
	var m map[string]any
	if err := json.Unmarshal(x.Raw, &m); err != nil {
		return fmt.Sprintf("%d|%s|%q", x.Code, x.Header.Get("Content-Type"), x.Raw)
	}
	delete(m, "request_id")
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	fmt.Fprintf(&b, "%d|%s|ETag=%q|Retry-After=%q|", x.Code, x.Header.Get("Content-Type"), x.Header.Get("ETag"), x.Header.Get("Retry-After"))
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%v;", k, m[k])
	}
	return b.String()
}

// assertProblem: every refusal is one RFC 9457 document with a stable code, the status in the body, the request id echoed in the header and the body,
// and nothing from inside (no SQL, no driver, no stack, no other company's id).
func assertProblem(t *testing.T, what string, x exchange, status int, code string, forbidden ...string) {
	t.Helper()
	if x.Code != status {
		t.Errorf("%s: status %d, want %d (%s)", what, x.Code, status, x.Raw)
		return
	}
	var p struct {
		Type      string `json:"type"`
		Title     string `json:"title"`
		Detail    string `json:"detail"`
		Code      string `json:"code"`
		RequestID string `json:"request_id"`
		Status    int    `json:"status"`
	}
	if err := json.Unmarshal(x.Raw, &p); err != nil {
		t.Errorf("%s: the body is not JSON: %s", what, x.Raw)
		return
	}
	if p.Code != code || p.Status != status || p.Title == "" || p.Type != "urn:omnira:problem:"+code {
		t.Errorf("%s: problem = %+v, want code %s status %d", what, p, code, status)
	}
	if ct := x.Header.Get("Content-Type"); ct != "application/problem+json" {
		t.Errorf("%s: Content-Type = %q", what, ct)
	}
	if p.RequestID == "" || x.Header.Get("X-Request-ID") != p.RequestID {
		t.Errorf("%s: request id in header %q and body %q", what, x.Header.Get("X-Request-ID"), p.RequestID)
	}
	if x.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("%s: Cache-Control = %q", what, x.Header.Get("Cache-Control"))
	}
	low := strings.ToLower(string(x.Raw))
	for _, bad := range append([]string{"select ", "pgx", "sqlstate", "pq:", "goroutine", "panic", "tenant_id", ".go:", "omnira_app", "violates"}, forbidden...) {
		if strings.Contains(low, strings.ToLower(bad)) {
			t.Errorf("%s: the body mentions %q: %s", what, bad, x.Raw)
		}
	}
	if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
		if n, err := strconv.Atoi(x.Header.Get("Retry-After")); err != nil || n < 1 {
			t.Errorf("%s: Retry-After = %q", what, x.Header.Get("Retry-After"))
		}
	}
}

// 404 is ONE document: an id that does not exist, another company's id, a staff conversation, a contact classified internal or spam, a queue or a line outside
// the installation's list, a disabled group — on every route that takes an id, read or write.
func TestExtErrNotFoundIsOneDocumentWhateverTheReason(t *testing.T) {
	e := newEnv(t)
	e.writeAPI()
	e.groupsAPI()
	tn, other := e.tenant(), e.tenant()
	admin := e.member(tn, "tenant_admin")
	staff := e.member(tn, "tenant_agent")
	conn, conn2, otherConn := e.connection(tn), e.connection(tn), e.connection(other)
	q1, q2 := e.queue(tn), e.queue(tn)

	mk := func(name string, body map[string]any) created {
		code, raw := e.admin(admin, tn, http.MethodPost, "", body)
		if code != http.StatusCreated {
			t.Fatalf("create %s = %d %s", name, code, raw)
		}
		var c created
		_ = json.Unmarshal(raw, &c)
		return c
	}
	full := mk("full", map[string]any{"name": "full", "scopes": allScopes, "rate_limit_per_min": 6000})
	byQueue := mk("by queue", map[string]any{"name": "q1", "scopes": allScopes, "queue_ids": []string{q1.String()}, "rate_limit_per_min": 6000})
	byLine := mk("by line", map[string]any{"name": "line", "scopes": allScopes, "channel_ids": []string{conn.String()}, "rate_limit_per_min": 6000})

	staffConv, _ := e.conv(tn, convOpts{staff: &staff, conn: &conn})
	internalConv, internalContact := e.conv(tn, convOpts{contactKind: "internal", conn: &conn})
	spamConv, spamContact := e.conv(tn, convOpts{contactKind: "spam", conn: &conn})
	foreignConv, foreignContact := e.conv(other, convOpts{conn: &otherConn})
	inQ2, contactQ2 := e.conv(tn, convOpts{queue: &q2, conn: &conn})
	unqueued, contactUnq := e.conv(tn, convOpts{conn: &conn})
	onLine2, contactLine2 := e.conv(tn, convOpts{conn: &conn2})
	_, _, _, _ = unqueued, contactUnq, onLine2, contactLine2

	gOther := e.group(other, otherConn, "alheio", true)
	gDisabled := e.group(tn, conn, "desligado", false)
	gLine2 := e.group(tn, conn2, "outra linha", true)

	type probe struct {
		token string
		who   string
		ids   map[string]uuid.UUID // reason -> id
	}
	convProbes := []probe{
		{full.Credential.Token, "full", map[string]uuid.UUID{"other company": foreignConv, "staff": staffConv, "internal contact": internalConv, "spam contact": spamConv}},
		{byQueue.Credential.Token, "queue-limited", map[string]uuid.UUID{"queue outside the list": inQ2, "no queue": unqueued, "other company": foreignConv, "staff": staffConv}},
		{byLine.Credential.Token, "line-limited", map[string]uuid.UUID{"line outside the list": onLine2, "other company": foreignConv}},
	}
	contactProbes := []probe{
		{full.Credential.Token, "full", map[string]uuid.UUID{"other company": foreignContact, "internal": internalContact, "spam": spamContact}},
		{byQueue.Credential.Token, "queue-limited", map[string]uuid.UUID{"queue outside the list": contactQ2, "no queue": contactUnq}},
		{byLine.Credential.Token, "line-limited", map[string]uuid.UUID{"line outside the list": contactLine2}},
	}
	groupProbes := []probe{
		{full.Credential.Token, "full", map[string]uuid.UUID{"other company": gOther, "disabled": gDisabled}},
		{byLine.Credential.Token, "line-limited", map[string]uuid.UUID{"line outside the list": gLine2, "other company": gOther, "disabled": gDisabled}},
	}

	check := func(route string, ps []probe, do func(token string, id uuid.UUID) exchange) {
		for _, pr := range ps {
			base := do(pr.token, uuid.New()) // an id that never existed
			assertProblem(t, route+" / "+pr.who+" / does not exist", base, http.StatusNotFound, "not_found")
			for reason, id := range pr.ids {
				got := do(pr.token, id)
				assertProblem(t, route+" / "+pr.who+" / "+reason, got, http.StatusNotFound, "not_found", id.String())
				if got.shape() != base.shape() {
					t.Errorf("%s / %s: %q is distinguishable from an id that does not exist:\n  %s\n  %s", route, pr.who, reason, got.shape(), base.shape())
				}
			}
		}
	}
	get := func(path string) func(string, uuid.UUID) exchange {
		return func(token string, id uuid.UUID) exchange {
			return e.exchange(e.ext, http.MethodGet, strings.ReplaceAll(path, "{id}", id.String()), token, nil, nil)
		}
	}
	check("GET conversations/{id}", convProbes, get("/api/v1/external/conversations/{id}"))
	check("GET conversations/{id}/messages", convProbes, get("/api/v1/external/conversations/{id}/messages"))
	check("GET contacts/{id}", contactProbes, get("/api/v1/external/contacts/{id}"))
	check("GET groups/{id}/messages", groupProbes, get("/api/v1/external/groups/{id}/messages"))
	check("GET groups/{id}/participants", groupProbes, get("/api/v1/external/groups/{id}/participants"))
	check("GET media/{id}", convProbes, get("/api/v1/external/media/{id}"))

	post := func(op string) func(string, uuid.UUID) exchange {
		return func(token string, id uuid.UUID) exchange {
			hdr := map[string]string{"Idempotency-Key": "err-" + op + "-" + uuid.NewString(), "If-Match": match(1)}
			var body []byte
			switch op {
			case "transfer":
				body = []byte(fmt.Sprintf(`{"queue_id":%q}`, q1))
			case "messages", "notes":
				body = []byte(`{"text":"oi"}`)
			case "claim":
				delete(hdr, "If-Match")
			}
			return e.exchange(e.ext, http.MethodPost, "/api/v1/external/conversations/"+id.String()+"/"+op, token, hdr, body)
		}
	}
	for _, op := range []string{"claim", "release", "heartbeat", "transfer", "messages", "notes", "finalize"} {
		check("POST conversations/{id}/"+op, convProbes, post(op))
	}
}

// 403 is the ABSENCE OF A SCOPE, and it is the first thing judged after the credential: the answer does not depend on whether the id exists, is visible or
// is well formed, so a scope the installation lacks never turns into a 404 (or a 422) that would say something about the resource.
func TestExtErrMissingScopeIs403BeforeAnythingAboutTheResource(t *testing.T) {
	e := newEnv(t)
	e.writeAPI()
	e.groupsAPI()
	tn := e.tenant()
	admin := e.member(tn, "tenant_admin")
	conn := e.connection(tn)
	conv, _ := e.conv(tn, convOpts{conn: &conn})
	none := e.install(admin, tn, "sem escopo útil", "events.read")
	ids := []uuid.UUID{conv, uuid.New()}

	type route struct{ method, path, scope string }
	var routes []route
	for _, r := range []route{
		{"GET", "/api/v1/external/conversations", "conversation.read"},
		{"GET", "/api/v1/external/queues", "conversation.read"},
		{"GET", "/api/v1/external/templates", "template.read"},
		{"GET", "/api/v1/external/groups", "group.read.external"},
		{"GET", "/api/v1/external/contacts?phone_e164=%2B5592999999999", "contact.read"},
	} {
		routes = append(routes, r)
	}
	for _, id := range ids {
		s := id.String()
		routes = append(routes,
			route{"GET", "/api/v1/external/conversations/" + s, "conversation.read"},
			route{"GET", "/api/v1/external/conversations/" + s + "/messages", "message.read"},
			route{"GET", "/api/v1/external/contacts/" + s, "contact.read"},
			route{"GET", "/api/v1/external/media/" + s, "media.read"},
			route{"GET", "/api/v1/external/groups/" + s + "/messages", "group.read.external"},
			route{"GET", "/api/v1/external/groups/" + s + "/participants", "group.read.external"},
			route{"POST", "/api/v1/external/conversations/" + s + "/claim", "conversation.claim"},
			route{"POST", "/api/v1/external/conversations/" + s + "/release", "conversation.claim"},
			route{"POST", "/api/v1/external/conversations/" + s + "/heartbeat", "conversation.claim"},
			route{"POST", "/api/v1/external/conversations/" + s + "/transfer", "conversation.transfer"},
			route{"POST", "/api/v1/external/conversations/" + s + "/messages", "message.send"},
			route{"POST", "/api/v1/external/conversations/" + s + "/notes", "message.note"},
			route{"POST", "/api/v1/external/conversations/" + s + "/finalize", "conversation.finalize"},
			route{"POST", "/api/v1/external/conversations/" + s + "/attachments", "message.send"},
		)
	}
	routes = append(routes, route{"POST", "/api/v1/external/conversations", "contact.write"})
	noEvents := e.install(admin, tn, "sem events.read", "conversation.read")
	for _, r := range []route{{"GET", "/api/v1/external/sync/checkpoint", "events.read"}, {"GET", "/api/v1/external/events?after=0", "events.read"}} {
		assertProblem(t, r.method+" "+r.path, e.exchange(e.ext, r.method, r.path, noEvents.Credential.Token, nil, nil), http.StatusForbidden, "forbidden_scope")
	}
	for _, r := range routes {
		var body []byte
		hdr := map[string]string{}
		if r.method == "POST" {
			hdr["Idempotency-Key"] = "err-scope-" + uuid.NewString()
			body = []byte(`{"anything":"is not even read"}`)
		}
		x := e.exchange(e.ext, r.method, r.path, none.Credential.Token, hdr, body)
		assertProblem(t, r.method+" "+r.path, x, http.StatusForbidden, "forbidden_scope")
		if !strings.Contains(string(x.Raw), r.scope) {
			t.Errorf("%s %s: the refusal does not name the scope %s: %s", r.method, r.path, r.scope, x.Raw)
		}
	}
	// start needs BOTH scopes
	only := e.install(admin, tn, "só contact.write", "contact.write")
	x := e.exchange(e.ext, "POST", "/api/v1/external/conversations", only.Credential.Token, map[string]string{"Idempotency-Key": "err-scope-start-1"}, []byte(`{"phone_e164":"+5592999990001"}`))
	assertProblem(t, "start with contact.write only", x, http.StatusForbidden, "forbidden_scope")
	if !strings.Contains(string(x.Raw), "conversation.open") {
		t.Errorf("start with contact.write only does not name conversation.open: %s", x.Raw)
	}
	// and the credential is judged first: no token, a malformed token and an unknown key are the same 401
	for name, tok := range map[string]string{"no token": "", "malformed": "nope", "unknown key": "omn_ext_aaaaaaaaaaaa.bbbbbbbbbbbbbbbbbbbbbbbb"} {
		y := e.exchange(e.ext, "GET", "/api/v1/external/conversations/"+conv.String(), tok, nil, nil)
		assertProblem(t, "GET with "+name, y, http.StatusUnauthorized, "unauthenticated")
		if y.Header.Get("WWW-Authenticate") == "" {
			t.Errorf("%s: no WWW-Authenticate", name)
		}
	}
}

// 409 is a conflict of TITLE, 412 is a stale If-Match, 428 a missing one, 422 a key reused for another request, 400 a malformed header: one code for each.
func TestExtErrConflictPreconditionAndIdempotencyMatrix(t *testing.T) {
	e := newEnv(t)
	tn, _, app, conv, _ := e.writeEnv()
	tok := app.Credential.Token
	cl := e.cmd(tok, conv, "claim", "err-matrix-claim-1", "", nil)
	if cl.Code != 200 {
		t.Fatalf("claim = %d %s", cl.Code, cl.Raw)
	}
	v := cl.Doc.Control.Version
	do := func(op, key, ifm string, body []byte) exchange {
		hdr := map[string]string{}
		if key != "" {
			hdr["Idempotency-Key"] = key
		}
		if ifm != "" {
			hdr["If-Match"] = ifm
		}
		return e.exchange(e.ext, "POST", "/api/v1/external/conversations/"+conv.String()+"/"+op, tok, hdr, body)
	}
	// 412: the version is old (and the answer carries the version it has NOW)
	x := do("messages", "err-matrix-stale-1", match(v+7), []byte(`{"text":"oi"}`))
	assertProblem(t, "stale If-Match", x, http.StatusPreconditionFailed, "stale_control_version")
	if x.Header.Get("ETag") != match(v) {
		t.Errorf("stale If-Match ETag = %q, want the current %q", x.Header.Get("ETag"), match(v))
	}
	// 428 missing, 400 malformed; 400 for a missing or malformed key (nothing was read of the conversation yet)
	assertProblem(t, "If-Match missing", do("messages", "err-matrix-miss-01", "", []byte(`{"text":"oi"}`)), http.StatusPreconditionRequired, "if_match_required")
	assertProblem(t, "If-Match malformed", do("messages", "err-matrix-form-01", "7", []byte(`{"text":"oi"}`)), http.StatusBadRequest, "invalid_request")
	assertProblem(t, "Idempotency-Key missing", do("messages", "", match(v), []byte(`{"text":"oi"}`)), http.StatusBadRequest, "invalid_request")
	assertProblem(t, "Idempotency-Key malformed", do("messages", "short", match(v), []byte(`{"text":"oi"}`)), http.StatusBadRequest, "invalid_request")
	// 415 / 422 for the body
	assertProblem(t, "text/plain body", e.exchange(e.ext, "POST", "/api/v1/external/conversations/"+conv.String()+"/messages", tok, map[string]string{"Idempotency-Key": "err-matrix-415-01", "If-Match": match(v), "Content-Type": "text/plain"}, []byte(`oi`)), http.StatusUnsupportedMediaType, "unsupported_media_type")
	assertProblem(t, "unknown field", do("messages", "err-matrix-422-001", match(v), []byte(`{"text":"oi","surprise":1}`)), http.StatusUnprocessableEntity, "invalid_request")
	// 202 and its replay, then the same key with another body: 422 idempotency_key_reused
	ok := do("messages", "err-matrix-send-01", match(v), []byte(`{"text":"oi"}`))
	if ok.Code != http.StatusAccepted {
		t.Fatalf("send = %d %s", ok.Code, ok.Raw)
	}
	replay := do("messages", "err-matrix-send-01", match(v), []byte(`{"text":"oi"}`))
	if replay.Code != http.StatusAccepted || replay.Header.Get("Idempotent-Replay") != "true" || replay.shape() != ok.shape() {
		t.Errorf("replay = %d %q %s", replay.Code, replay.Header.Get("Idempotent-Replay"), replay.Raw)
	}
	assertProblem(t, "key reused with another body", do("messages", "err-matrix-send-01", match(v), []byte(`{"text":"outra coisa"}`)), http.StatusUnprocessableEntity, "idempotency_key_reused")
	// 409: someone else holds it (a person takes it over), 409 not_holder (nobody does)
	e.exec(`UPDATE conversations SET control_kind='tenant_user', control_holder_id=$2, control_version=control_version+1, control_since=now(), control_origin='workspace' WHERE id=$1`, conv, e.member(tn, "tenant_agent"))
	assertProblem(t, "held by a person", do("claim", "err-matrix-claim-2", "", nil), http.StatusConflict, "held_by_other")
	assertProblem(t, "send while a person holds it", do("messages", "err-matrix-send-02", match(v+1), []byte(`{"text":"oi"}`)), http.StatusConflict, "held_by_other")
	e.exec(`UPDATE conversations SET control_kind=NULL, control_holder_id=NULL, control_version=control_version+1, control_since=NULL, control_origin=NULL WHERE id=$1`, conv)
	assertProblem(t, "send without holding", do("messages", "err-matrix-send-03", match(v+2), []byte(`{"text":"oi"}`)), http.StatusConflict, "not_holder")
}

// 429 carries Retry-After on every door that limits; 503 carries it too, and says nothing of the cause. A pool that is gone stands for "the database is out".
func TestExtErrUnavailableIs503WithRetryAfterAndNoCause(t *testing.T) {
	e := newEnv(t)
	_, _, app, conv, _ := e.writeEnv()
	tok := app.Credential.Token

	// handlers over a pool that is closed, behind a credential lookup that still works: the failure is AFTER authentication
	dead := e.deadPool()
	mw := adapters.NewMiddleware(adapters.NewPostgresLookup(e.app))
	bad := http.NewServeMux()
	read := adapters.NewReadHandler(dead, nil)
	events := adapters.NewEventsHandler(dead, 30)
	w := adapters.NewWriteHandler(dead, adapters.WriteDeps{Starter: adapters.PostgresStartStore{}})
	bad.Handle("GET /api/v1/external/me", mw.Authenticated(adapters.NewMeHandler(dead, adapters.Features{})))
	bad.Handle("GET /api/v1/external/conversations", mw.Authenticated(adapters.RequireScope(domain.ScopeConversationRead, http.HandlerFunc(read.ListConversations))))
	bad.Handle("GET /api/v1/external/conversations/{id}", mw.Authenticated(adapters.RequireScope(domain.ScopeConversationRead, http.HandlerFunc(read.GetConversation))))
	bad.Handle("GET /api/v1/external/sync/checkpoint", mw.Authenticated(adapters.RequireScope(domain.ScopeEventsRead, http.HandlerFunc(events.Checkpoint))))
	bad.Handle("POST /api/v1/external/conversations/{id}/claim", mw.Authenticated(adapters.RequireScope(domain.ScopeConversationClaim, w.Claim())))
	bad.Handle("POST /api/v1/external/conversations/{id}/messages", mw.Authenticated(adapters.RequireScope(domain.ScopeMessageSend, w.Message())))
	bad.Handle("POST /api/v1/external/conversations", mw.Authenticated(adapters.RequireScope(domain.ScopeContactWrite, adapters.RequireScope(domain.ScopeConversationOpen, w.StartConversation()))))

	c := conv.String()
	for _, r := range []struct{ method, path string }{
		{"GET", "/api/v1/external/me"}, {"GET", "/api/v1/external/conversations"}, {"GET", "/api/v1/external/conversations/" + c},
		{"GET", "/api/v1/external/sync/checkpoint"},
		{"POST", "/api/v1/external/conversations/" + c + "/claim"}, {"POST", "/api/v1/external/conversations/" + c + "/messages"},
	} {
		hdr := map[string]string{}
		var body []byte
		if r.method == "POST" {
			hdr["Idempotency-Key"] = "err-503-" + uuid.NewString()
			hdr["If-Match"] = match(1)
			if strings.HasSuffix(r.path, "/messages") {
				body = []byte(`{"text":"oi"}`)
			}
		}
		x := e.exchange(bad, r.method, r.path, tok, hdr, body)
		assertProblem(t, r.method+" "+r.path+" with the database out", x, http.StatusServiceUnavailable, "unavailable", "closed pool", "connection")
	}

	// and when the database is out BEFORE authentication (the credential lookup itself): the same 503, not a 401 that would tell a good client to give up
	deadMW := adapters.NewMiddleware(adapters.NewPostgresLookup(dead))
	front := http.NewServeMux()
	front.Handle("GET /api/v1/external/me", deadMW.Authenticated(adapters.NewMeHandler(e.app, adapters.Features{})))
	assertProblem(t, "lookup with the database out", e.exchange(front, "GET", "/api/v1/external/me", tok, nil, nil), http.StatusServiceUnavailable, "unavailable", "closed pool")
	// a bad credential is still 401 when the database is fine, and an unknown key never reveals more
	assertProblem(t, "bad credential", e.exchange(e.ext, "GET", "/api/v1/external/me", "omn_ext_zzzzzzzzzzzz.yyyyyyyyyyyyyyyyyyyyyyyy", nil, nil), http.StatusUnauthorized, "unauthenticated")
}

// deadPool is a pool whose connections are gone: every query fails the way an unreachable database does.
func (e *env) deadPool() *pgxpool.Pool {
	e.t.Helper()
	p, err := pgxpool.New(e.ctx, e.app.Config().ConnString())
	if err != nil {
		e.t.Fatal(err)
	}
	p.Close()
	return p
}

// What stops an upload BEFORE the handler (media off, rate, busy slots, a body that is not multipart, a file that is too big) is a problem document too,
// not the plain text the Workspace's buffer writes; the status codes are the ones the buffer always used.
func TestExtErrUploadRefusalsAreProblemDocuments(t *testing.T) {
	e := newEnv(t)
	_, _, app, conv, _ := e.writeEnv()
	path := "/api/v1/external/conversations/" + conv.String() + "/attachments"
	// the media pipeline is off in this environment: 501 (the route exists, the capability does not)
	assertProblem(t, "upload with outbound media off", e.exchange(e.ext, "POST", path, app.Credential.Token, nil, nil), http.StatusNotImplemented, "media_not_enabled")

	e2 := newEnv(t)
	e2.writeAPI(func(d *adapters.WriteDeps) { d.Media = noMedia{} })
	tn2 := e2.tenant()
	admin2 := e2.member(tn2, "tenant_admin")
	app2 := e2.install(admin2, tn2, "CRM", writeScopes...)
	conn2 := e2.connection(tn2)
	conv2, _ := e2.conv(tn2, convOpts{conn: &conn2})
	path2 := "/api/v1/external/conversations/" + conv2.String() + "/attachments"
	assertProblem(t, "upload that is not multipart", e2.exchange(e2.ext, "POST", path2, app2.Credential.Token, nil, []byte(`{"file":"x"}`)), http.StatusBadRequest, "invalid_request")
	var mp bytes.Buffer
	mp.WriteString("--b\r\nContent-Disposition: form-data; name=\"other\"\r\n\r\nx\r\n--b--\r\n")
	assertProblem(t, "multipart without a file part", e2.exchange(e2.ext, "POST", path2, app2.Credential.Token, map[string]string{"Content-Type": "multipart/form-data; boundary=b"}, mp.Bytes()), http.StatusBadRequest, "invalid_request")
	var last exchange
	for i := 0; i < 25; i++ { // 20 uploads a minute per installation
		last = e2.exchange(e2.ext, "POST", path2, app2.Credential.Token, map[string]string{"Content-Type": "multipart/form-data; boundary=b"}, mp.Bytes())
		if last.Code == http.StatusTooManyRequests {
			break
		}
	}
	assertProblem(t, "upload past the per-installation rate", last, http.StatusTooManyRequests, "upload_rate")
}

// noMedia is a MediaSender that is never reached by these refusals (they all happen before the handler).
type noMedia struct{ adapters.MediaSender }

// 403 queue_not_allowed / channel_not_allowed is about what the ADMINISTRATOR configured on the installation, not about existence: for an installation with a
// list the answer is the same for a queue (or line) that exists, one that does not and one of another company, so it says nothing about any of them. Without a
// list, a queue that is not the company's is 422 invalid_target ("does not exist"), never a 403 and never a hint about another company.
func TestExtErrStartAllowListRefusalsDoNotTellExistenceApart(t *testing.T) {
	e := newEnv(t)
	e.writeAPI()
	tn, other := e.tenant(), e.tenant()
	admin := e.member(tn, "tenant_admin")
	conn := e.connection(tn)
	qIn, qOut, qForeign := e.queue(tn), e.queue(tn), e.queue(other)
	foreignConn := e.connection(other)
	code, raw := e.admin(admin, tn, http.MethodPost, "", map[string]any{"name": "limitada", "scopes": startScopes, "queue_ids": []string{qIn.String()}, "channel_ids": []string{conn.String()}, "rate_limit_per_min": 6000})
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, raw)
	}
	var lim created
	_ = json.Unmarshal(raw, &lim)
	free := e.install(admin, tn, "sem lista", startScopes...)
	start := func(tok, key string, body map[string]any) exchange {
		b, _ := json.Marshal(body)
		return e.exchange(e.ext, "POST", "/api/v1/external/conversations", tok, map[string]string{"Idempotency-Key": key}, b)
	}
	var shapes []string
	for i, q := range []uuid.UUID{qOut, qForeign, uuid.New()} {
		x := start(lim.Credential.Token, fmt.Sprintf("err-start-q-%04d", i), map[string]any{"phone_e164": "+5592999993001", "queue_id": q})
		assertProblem(t, "queue outside the list", x, http.StatusForbidden, "queue_not_allowed", q.String())
		shapes = append(shapes, x.shape())
	}
	if shapes[0] != shapes[1] || shapes[1] != shapes[2] {
		t.Errorf("queue_not_allowed differs by what the queue is: %v", shapes)
	}
	shapes = nil
	for i, c := range []uuid.UUID{conn, foreignConn, uuid.New()} {
		if c == conn {
			continue
		}
		x := start(lim.Credential.Token, fmt.Sprintf("err-start-c-%04d", i), map[string]any{"phone_e164": "+5592999993002", "channel_id": c})
		assertProblem(t, "line outside the list", x, http.StatusForbidden, "channel_not_allowed", c.String())
		shapes = append(shapes, x.shape())
	}
	if shapes[0] != shapes[1] {
		t.Errorf("channel_not_allowed differs by what the line is: %v", shapes)
	}
	// no list: the company's own queue is fine, another company's or an invented one is "does not exist", the same document
	var s2 []string
	for i, q := range []uuid.UUID{qForeign, uuid.New()} {
		x := start(free.Credential.Token, fmt.Sprintf("err-start-f-%04d", i), map[string]any{"phone_e164": "+5592999993003", "queue_id": q})
		assertProblem(t, "queue that is not the company's", x, http.StatusUnprocessableEntity, "invalid_target", q.String())
		s2 = append(s2, x.shape())
	}
	if s2[0] != s2[1] {
		t.Errorf("invalid_target differs: %v", s2)
	}
	// the same key with another body is refused on this route too
	ok := start(free.Credential.Token, "err-start-key-0001", map[string]any{"phone_e164": "+5592999993004", "channel_id": conn})
	if ok.Code != http.StatusCreated {
		t.Fatalf("start = %d %s", ok.Code, ok.Raw)
	}
	assertProblem(t, "start key reused with another phone", start(free.Credential.Token, "err-start-key-0001", map[string]any{"phone_e164": "+5592999993005", "channel_id": conn}), http.StatusUnprocessableEntity, "idempotency_key_reused")
}
