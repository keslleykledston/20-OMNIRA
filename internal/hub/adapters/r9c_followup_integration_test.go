package adapters_test

// CP.09 R9 (class 3/4), the follow-up with files. "Adicionar ao chamado" used to keep the request's transaction open while the CRM took the text and then
// each upload, and recorded its intent INSIDE that transaction. It now commits the attempt (in_flight) BEFORE the text leaves, waits with no connection, records
// the follow-up id in a system session of the attempt's tenant, marks each file as being sent (committed) before its upload, records each result in a system
// session, and revalidates the agent last. The reading of the CRM ("Conferir no CRM") and the retry of refused files wait for the CRM with nothing held too.
//
// Real PostgreSQL, the application's role, a pool of 2 connections, the REAL handlers/services/stores/media reader; the CRM is the follow-up fixture
// (serving_erp_followup_integration_test.go) behind a gate that can hold a request (entered/release channels, no sleeps).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	channelcrypto "github.com/omnira/omnira/internal/channels/adapters/crypto"
	"github.com/omnira/omnira/internal/hub/provisioning"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	mediaadapters "github.com/omnira/omnira/internal/media/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
	"github.com/omnira/omnira/internal/testhelpers"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
	ticketsports "github.com/omnira/omnira/internal/tickets/ports"
)

type r9cFU struct {
	*r9Env
	fu   *followupCRM
	root string
	base string
}

func newR9cFU(t *testing.T) *r9cFU {
	t.Helper()
	w := newWorld(t)
	_, appURL := testhelpers.RequireIntegrationDatabase(t)
	cfg, err := pgxpool.ParseConfig(appURL)
	w.must(err)
	cfg.MaxConns = 2
	cfg.ConnConfig.RuntimeParams["application_name"] = "r9c-" + uuid.NewString()[:8]
	small, err := pgxpool.NewWithConfig(w.ctx, cfg)
	w.must(err)
	t.Cleanup(small.Close)

	fu := newFollowupCRM(t)
	crm := &r9CRM{gates: map[string]*r9Gate{}, modes: map[string]string{}, hits: map[string]int{}}
	crm.srv = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var name string
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/timeline"):
			name = "read"
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/timeline"):
			name = "note"
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/attachments"):
			name = "upload"
		}
		crm.mu.Lock()
		crm.hits[name]++
		g := crm.gates[name]
		crm.mu.Unlock()
		if g != nil {
			g.entered <- struct{}{}
			select {
			case <-g.release:
			case <-r.Context().Done():
			}
		}
		fu.serve(rw, r)
	}))
	t.Cleanup(crm.srv.Close)
	t.Cleanup(func() { // BEFORE srv.Close: a failed assertion must not leave a held request
		crm.mu.Lock()
		defer crm.mu.Unlock()
		for _, g := range crm.gates {
			g.open()
		}
	})

	e := &r9Env{t: t, w: w, crm: crm, small: small, appName: cfg.ConnConfig.RuntimeParams["application_name"]}
	w.connect("A")
	w.erpFor(t, "A", &fakeERP{srv: crm.srv})
	w.connect("B")
	w.erpFor(t, "B", &fakeERP{srv: crm.srv})
	e.keys = append(append([]string{}, provisioning.ServingPresets["chamados"]...), "ticket.update")
	w.ceiling("A", e.keys...)
	c := &r9cFU{r9Env: e, fu: fu, root: t.TempDir()}
	e.h = c.api()
	return c
}

func (c *r9cFU) api() http.Handler { return c.apiWith(ticketsadapters.NewFollowupFileStore(c.small)) }

func (c *r9cFU) apiWith(files ticketsports.FollowupFileStore) http.Handler {
	w, p := c.w, c.small
	tenancyadapters.EnableDelegatedServing(true)
	c.t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false) })
	cipher, err := channelcrypto.NewAESGCM([]byte(erpCipherKey))
	w.must(err)
	store, err := mediaadapters.NewFileStore(c.root)
	w.must(err)
	resolver := ticketsadapters.NewK3GTicketingRuntimeResolver(p, channeladapters.NewPostgresChannelConnectionRepository(p), channeladapters.NewPostgresCredentialStore(p, cipher)).WithNet(w.testCRMNet())
	crm := inboxadapters.NewCRMHandlers(p)
	crm.SetAddTicketFollowupService(ticketsapplication.NewAddExternalTicketFollowupService(
		channeladapters.NewPostgresPermissionChecker(p), ticketsadapters.NewConversationAuthorizer(p), ticketsadapters.NewNoteAttemptStore(p),
		files, ticketsadapters.NewFollowupMedia(p, mediaadapters.NewReader(p, store)),
		ticketsadapters.NewLocalTicketStore(p), resolver, auditadapters.NewPostgresAuditEventRepository(p)))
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
	const t0 = "/api/v1/tenants/{tenant_id}/conversations/{conversation_id}/ticket/followup"
	mux := http.NewServeMux()
	route := func(pattern string, fn http.HandlerFunc) {
		mux.Handle(pattern, tenancyadapters.Delegable("ticket.update", who(session(fn))))
	}
	route("POST "+t0, crm.AddTicketFollowup)
	route("GET "+t0+"/{attempt_id}", crm.GetTicketFollowup)
	route("POST "+t0+"/{attempt_id}/retry-files", crm.RetryTicketFollowupFiles)
	route("POST "+t0+"/{attempt_id}/reconcile", crm.ReconcileTicketFollowup)
	return mux
}

func (c *r9cFU) url(conv uuid.UUID) string {
	return "/api/v1/tenants/" + c.w.tenant["A"].String() + "/conversations/" + conv.String() + "/ticket/followup"
}

// scenario: a conversation held by `a` with a linked ticket and one clean file.
type r9cScn struct {
	conv uuid.UUID
	msg  uuid.UUID
	body string
	key  string
	url  string
}

func (c *r9cFU) scenario(a r9Actor, nFiles int) r9cScn {
	conv := c.conv(a.user, c.ext())
	var atts []uuid.UUID
	for i := 0; i < nFiles; i++ {
		m, _ := c.w.mediaMessage(c.t, c.root, "A", conv, "clean", "image/png", fileBytes(string(rune('a'+i)), 100+i), false)
		atts = append(atts, m)
	}
	b, _ := json.Marshal(map[string]any{"content": "registro do R9", "private": true, "attachment_ids": atts})
	s := r9cScn{conv: conv, body: string(b), key: c.key(), url: c.url(conv)}
	if len(atts) > 0 {
		s.msg = atts[0]
	}
	return s
}

func (c *r9cFU) attemptRow(key string) (state string, followup *string) {
	c.w.must(c.w.owner.QueryRow(c.w.ctx, `SELECT state, external_followup_id FROM ticket_external_note_attempts WHERE tenant_id = $1 AND idempotency_key = $2`, c.w.tenant["A"], key).Scan(&state, &followup))
	return
}

func (c *r9cFU) fileStates(key string) string {
	rows, err := c.w.owner.Query(c.w.ctx, `SELECT f.state || ':' || f.send_count::text FROM ticket_external_followup_files f JOIN ticket_external_note_attempts a ON a.id = f.attempt_id
		WHERE a.tenant_id = $1 AND a.idempotency_key = $2 ORDER BY f.position`, c.w.tenant["A"], key)
	c.w.must(err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		c.w.must(rows.Scan(&s))
		out = append(out, s)
	}
	return strings.Join(out, ",")
}

func (c *r9cFU) attemptID(key string) string {
	return c.w.ownerOne(`SELECT id::text FROM ticket_external_note_attempts WHERE tenant_id = $1 AND idempotency_key = $2`, c.w.tenant["A"], key)
}

// noData: nothing of the attempt, the follow-up or the files in an answer that must carry none.
func (c *r9cFU) noData(body string) bool {
	return !c.leaks(body) && !strings.Contains(body, `"attempt_id"`) && !strings.Contains(body, `"files"`) && !strings.Contains(body, `"state"`)
}

func (c *r9cFU) post(ctx context.Context, a r9Actor, s r9cScn) *r9Call {
	return c.start(ctx, a, s.url, s.body, s.key)
}

// No transaction and no connection while the CRM takes the text and while it takes the file; the intent is committed BEFORE the text leaves and the file is marked
// as being sent BEFORE its upload; the answer arrives after, with everything recorded.
func TestR9CFollowupHoldsNothingWhileTheCRMTakesTheTextAndTheFile(t *testing.T) {
	c := newR9cFU(t)
	for _, mk := range c.actors() {
		a := mk()
		t.Run(a.name, func(t *testing.T) {
			s := c.scenario(a, 1)
			noteBefore, upBefore := c.crm.n("note"), c.crm.n("upload")
			noteGate := c.crm.hold("note")
			upGate := c.crm.hold("upload")
			call := c.post(context.Background(), a, s)
			noteGate.waitEntered(t)
			c.nothingHeld("while the CRM holds the follow-up text")
			if st, _ := c.attemptRow(s.key); st != "in_flight" {
				t.Errorf("attempt while the text is held = %q, want in_flight (committed before the call)", st)
			}
			if got := c.fileStates(s.key); got != "pending:0" {
				t.Errorf("files while the text is held = %q, want pending:0", got)
			}
			noteGate.open()
			upGate.waitEntered(t)
			c.nothingHeld("while the CRM holds the upload")
			if st, fid := c.attemptRow(s.key); st != "confirmed_success" || fid == nil {
				t.Errorf("attempt while the upload is held = %q (follow-up id kept: %v), want confirmed_success with the id", st, fid != nil)
			}
			if got := c.fileStates(s.key); got != "pending:1" {
				t.Errorf("file while its upload is held = %q, want pending:1 (marked as being sent, committed before the upload)", got)
			}
			upGate.open()
			code, b := call.wait(t)
			if code != 200 {
				t.Fatalf("after the release: %d %s", code, b)
			}
			if got := c.fileStates(s.key); got != "confirmed:1" {
				t.Errorf("file after the answer = %q", got)
			}
			if c.crm.n("note") != noteBefore+1 || c.crm.n("upload") != upBefore+1 {
				t.Errorf("CRM got %d texts and %d uploads, want 1 and 1", c.crm.n("note")-noteBefore, c.crm.n("upload")-upBefore)
			}
			c.nothingHeld("after the answer")
			c.crm.release("note")
			c.crm.release("upload")
		})
	}
}

// The agent loses access WHILE the CRM takes the file (or the text): what the CRM received is recorded and reconcilable, the answer carries no data.
func TestR9CFollowupAgentWhoLosesAccessGetsNoDataAndWhatWasSentIsRecorded(t *testing.T) {
	c := newR9cFU(t)
	for _, mk := range c.actors() {
		a := mk()
		wantCode := 403
		if a.name == "hub" {
			wantCode = 404 // the refusal a stranger gets
		}
		t.Run(a.name+"/while the file is uploaded", func(t *testing.T) {
			s := c.scenario(a, 1)
			upBefore := c.crm.n("upload")
			g := c.crm.hold("upload")
			call := c.post(context.Background(), a, s)
			g.waitEntered(t)
			a.revoke()
			g.open()
			code, b := call.wait(t)
			if code != wantCode || !c.noData(b) {
				t.Errorf("after losing access: %d %s, want %d and no data", code, b, wantCode)
			}
			if st, fid := c.attemptRow(s.key); st != "confirmed_success" || fid == nil {
				t.Errorf("the follow-up that was made is not recorded: %q", st)
			}
			if got := c.fileStates(s.key); got != "confirmed:1" {
				t.Errorf("the file that was uploaded is not recorded: %q", got)
			}
			if c.crm.n("upload") != upBefore+1 {
				t.Errorf("uploads = %d, want 1", c.crm.n("upload")-upBefore)
			}
			c.crm.release("upload")
		})
		a2 := mk()
		t.Run(a.name+"/while the text is held", func(t *testing.T) {
			s := c.scenario(a2, 2)
			upBefore := c.crm.n("upload")
			g := c.crm.hold("note")
			call := c.post(context.Background(), a2, s)
			g.waitEntered(t)
			a2.revoke()
			g.open()
			code, b := call.wait(t)
			if code != wantCode || !c.noData(b) {
				t.Errorf("after losing access: %d %s, want %d and no data", code, b, wantCode)
			}
			if st, fid := c.attemptRow(s.key); st != "confirmed_success" || fid == nil {
				t.Errorf("the follow-up that was made is not recorded: %q", st)
			}
			// nobody authorized sends the files: they are recorded as not sent (safe to send again by a person who still has access), never left pending
			if got := c.fileStates(s.key); got != "rejected:0,rejected:0" {
				t.Errorf("files after the access was lost = %q, want rejected:0,rejected:0", got)
			}
			if c.crm.n("upload") != upBefore {
				t.Errorf("a revoked agent's files reached the CRM (%d uploads)", c.crm.n("upload")-upBefore)
			}
			c.crm.release("note")
		})
	}
}

// The same key twice: the second request, made while the first waits for the CRM, never sends; after the first finished the key is a replay.
func TestR9CFollowupTheSameKeyTwiceReachesTheCRMOnce(t *testing.T) {
	c := newR9cFU(t)
	a := c.member()
	s := c.scenario(a, 1)
	noteBefore, upBefore := c.crm.n("note"), c.crm.n("upload")
	g := c.crm.hold("note")
	first := c.post(context.Background(), a, s)
	g.waitEntered(t)
	code, b := c.do(a, s.url, s.body, s.key)
	if code != 409 || !strings.Contains(b, "NOTE_IN_PROGRESS") {
		t.Errorf("second request while the first is in flight: %d %s, want 409 NOTE_IN_PROGRESS", code, b)
	}
	c.nothingHeld("while the first request waits for the CRM")
	g.open()
	if code, b := first.wait(t); code != 200 {
		t.Fatalf("first request: %d %s", code, b)
	}
	code, b = c.do(a, s.url, s.body, s.key)
	if code != 200 || !strings.Contains(b, `"replayed":true`) {
		t.Errorf("replay: %d %s", code, b)
	}
	if c.crm.n("note") != noteBefore+1 || c.crm.n("upload") != upBefore+1 {
		t.Errorf("CRM got %d texts and %d uploads, want exactly 1 and 1", c.crm.n("note")-noteBefore, c.crm.n("upload")-upBefore)
	}
	c.crm.release("note")
}

// The client goes away while the CRM takes the file: no connection stays held and the upload that was made is recorded.
func TestR9CFollowupACancelledRequestLeavesNoConnectionAndTheUploadIsRecorded(t *testing.T) {
	c := newR9cFU(t)
	a := c.member()
	s := c.scenario(a, 1)
	g := c.crm.hold("upload")
	ctx, cancel := context.WithCancel(context.Background())
	call := c.post(ctx, a, s)
	g.waitEntered(t)
	cancel()
	c.nothingHeld("after the client went away")
	g.open()
	call.wait(t)
	if st, _ := c.attemptRow(s.key); st != "confirmed_success" {
		t.Errorf("attempt = %q", st)
	}
	if got := c.fileStates(s.key); got != "confirmed:1" {
		t.Errorf("the upload that was made is not recorded: %q", got)
	}
	c.crm.release("upload")
	c.nothingHeld("after the handler returned")
}

// The process dies (here: the result cannot be written) between the CRM's answer and its record: the intent was committed before the call, so the attempt is
// in flight; the same key is answered "in progress", then (once old) as uncertain, and NEVER sends the text again.
func TestR9CFollowupATextWhoseResultWasNotRecordedIsNeverSentAgain(t *testing.T) {
	c := newR9cFU(t)
	c.w.exec(`CREATE OR REPLACE FUNCTION r9c_fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'r9c: the process died before recording'; END $$`)
	a := c.member()
	s := c.scenario(a, 1)
	before := c.crm.n("note")
	c.w.exec(`CREATE TRIGGER r9c_fail BEFORE UPDATE ON ticket_external_note_attempts FOR EACH ROW EXECUTE FUNCTION r9c_fail()`)
	code, b := c.do(a, s.url, s.body, s.key)
	c.w.exec(`DROP TRIGGER r9c_fail ON ticket_external_note_attempts`)
	if code/100 == 2 {
		t.Errorf("a result that could not be recorded was answered %d %s", code, b)
	}
	if st, _ := c.attemptRow(s.key); st != "in_flight" {
		t.Fatalf("attempt after the failed record = %q, want in_flight (the intent survives)", st)
	}
	if c.crm.n("upload") != 0 {
		t.Errorf("files were uploaded to a follow-up that could not be recorded")
	}
	code, b = c.do(a, s.url, s.body, s.key)
	if code != 409 || !strings.Contains(b, "NOTE_IN_PROGRESS") {
		t.Errorf("same key after the loss: %d %s, want 409 NOTE_IN_PROGRESS", code, b)
	}
	c.w.exec(`UPDATE ticket_external_note_attempts SET created_at = now() - interval '5 minutes', updated_at = now() - interval '5 minutes' WHERE tenant_id = $1 AND idempotency_key = $2`, c.w.tenant["A"], s.key)
	code, b = c.do(a, s.url, s.body, s.key)
	if code/100 == 2 || strings.Contains(b, "NOTE_IN_PROGRESS") {
		t.Errorf("same key once the row is old: %d %s, want the uncertain answer", code, b)
	}
	if c.crm.n("note") != before+1 {
		t.Errorf("CRM texts = %d, want exactly 1 (never a blind retry)", c.crm.n("note")-before)
	}
}

// A file whose result could not be recorded stays marked as being sent (not "pending, safe to send"): it is never uploaded again by the application, the
// reading of the CRM turns it into "uncertain" once it is old and finds what the CRM holds.
func TestR9CFollowupAFileWhoseResultWasNotRecordedIsNeverUploadedAgain(t *testing.T) {
	c := newR9cFU(t)
	c.w.exec(`CREATE OR REPLACE FUNCTION r9c_filefail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.state <> 'pending' THEN RAISE EXCEPTION 'r9c: the process died before recording'; END IF; RETURN NEW; END $$`)
	a := c.member()
	s := c.scenario(a, 1)
	c.w.exec(`CREATE TRIGGER r9c_filefail BEFORE UPDATE ON ticket_external_followup_files FOR EACH ROW EXECUTE FUNCTION r9c_filefail()`)
	code, b := c.do(a, s.url, s.body, s.key)
	c.w.exec(`DROP TRIGGER r9c_filefail ON ticket_external_followup_files`)
	if code/100 == 2 {
		t.Errorf("an upload that could not be recorded was answered %d %s", code, b)
	}
	if got := c.fileStates(s.key); got != "pending:1" {
		t.Fatalf("file after the failed record = %q, want pending:1", got)
	}
	aid := c.attemptID(s.key)
	rt := c.url(s.conv) + "/" + aid
	fid := c.w.ownerOne(`SELECT id::text FROM ticket_external_followup_files WHERE attempt_id = $1`, aid)
	// not retryable while "pending"; and a young one is not touched by the reading either
	if code, b := c.do(a, rt+"/retry-files", `{"file_ids":["`+fid+`"]}`, c.key()); code != 409 || !strings.Contains(b, "FILE_NOT_RETRYABLE") {
		t.Errorf("retry of a file marked as being sent: %d %s, want 409 FILE_NOT_RETRYABLE", code, b)
	}
	if code, b := c.do(a, rt+"/reconcile", `{"decision":"auto"}`, c.key()); code != 409 || !strings.Contains(b, "NOTHING_TO_RESOLVE") {
		t.Errorf("reading while the send may still be running: %d %s, want 409 NOTHING_TO_RESOLVE", code, b)
	}
	c.w.exec(`UPDATE ticket_external_followup_files SET updated_at = now() - interval '11 minutes' WHERE attempt_id = $1`, aid)
	code, b = c.do(a, rt+"/reconcile", `{"decision":"auto"}`, c.key())
	if code != 200 || !strings.Contains(b, `"uncertain"`) || !strings.Contains(b, "probable_match") {
		t.Errorf("reading after the send is old: %d %s, want the file uncertain with a probable match", code, b)
	}
	if got := c.w.ownerOne(`SELECT state || ':' || COALESCE(failure_code, '') FROM ticket_external_followup_files WHERE attempt_id = $1`, aid); got != "uncertain:SEND_INTERRUPTED" {
		t.Errorf("file = %q, want uncertain:SEND_INTERRUPTED", got)
	}
	if c.crm.n("upload") != 1 {
		t.Errorf("uploads = %d, want exactly 1", c.crm.n("upload"))
	}
}

// An uncertain upload (the CRM drops the connection) is recorded as such; the reading of the CRM is the way out and never uploads.
func TestR9CFollowupAnUncertainUploadIsReconcilableAndNeverSentAgain(t *testing.T) {
	c := newR9cFU(t)
	a := c.member()
	s := c.scenario(a, 1)
	c.fu.set("ok", "drop")
	code, b := c.do(a, s.url, s.body, s.key)
	c.fu.set("ok", "ok")
	if code != 200 || !strings.Contains(b, `"state":"uncertain"`) {
		t.Fatalf("follow-up with an uncertain file: %d %s", code, b)
	}
	if got := c.fileStates(s.key); got != "uncertain:1" {
		t.Errorf("file = %q, want uncertain:1", got)
	}
	aid := c.attemptID(s.key)
	rt := c.url(s.conv) + "/" + aid
	g := c.crm.hold("read")
	call := c.start(context.Background(), a, rt+"/reconcile", `{"decision":"auto"}`, c.key())
	g.waitEntered(t)
	c.nothingHeld("while the CRM's timeline is read")
	g.open()
	code, b = call.wait(t)
	if code != 200 || !strings.Contains(b, "probable_match") {
		t.Errorf("reading: %d %s, want a probable match", code, b)
	}
	c.crm.release("read")
	if c.crm.n("upload") != 1 || c.crm.n("note") != 1 {
		t.Errorf("CRM got %d texts and %d uploads, want 1 and 1 (a reading never sends)", c.crm.n("note"), c.crm.n("upload"))
	}
	c.nothingHeld("after the reading")
}

// The reading of the CRM by an agent who lost access while the CRM answered: no data, and nothing is recorded (it is the agent's own action; it only reads).
func TestR9CFollowupReadingByAnAgentWhoLostAccessRecordsNothing(t *testing.T) {
	c := newR9cFU(t)
	for _, mk := range c.actors() {
		a := mk()
		t.Run(a.name, func(t *testing.T) {
			s := c.scenario(a, 0)
			c.fu.set("lost", "ok") // the CRM stores the follow-up and the answer never arrives: uncertain
			code, b := c.do(a, s.url, s.body, s.key)
			c.fu.set("ok", "ok")
			if code != 409 || !strings.Contains(b, "NOTE_OUTCOME_UNCERTAIN") {
				t.Fatalf("lost answer: %d %s", code, b)
			}
			rt := c.url(s.conv) + "/" + c.attemptID(s.key)
			g := c.crm.hold("read")
			call := c.start(context.Background(), a, rt+"/reconcile", `{"decision":"auto"}`, c.key())
			g.waitEntered(t)
			c.nothingHeld("while the CRM's timeline is read")
			a.revoke()
			g.open()
			code, b = call.wait(t)
			want := 403
			if a.name == "hub" {
				want = 404
			}
			if code != want || !c.noData(b) {
				t.Errorf("reading after losing access: %d %s, want %d and no data", code, b, want)
			}
			if n := c.w.count(`SELECT count(*) FROM ticket_external_followup_reads r JOIN ticket_external_note_attempts a ON a.id = r.attempt_id WHERE a.idempotency_key = $1`, s.key); n != 0 {
				t.Errorf("a verdict was recorded for an agent without access (%d rows)", n)
			}
			c.crm.release("read")
		})
	}
}

// The retry of a refused file waits for the CRM with nothing held, and an agent who loses access meanwhile still gets the upload recorded and no data.
func TestR9CFollowupRetryOfAFileHoldsNothingAndRecordsTheUpload(t *testing.T) {
	c := newR9cFU(t)
	for _, mk := range c.actors() {
		a := mk()
		t.Run(a.name, func(t *testing.T) {
			s := c.scenario(a, 1)
			c.fu.set("ok", "400")
			code, b := c.do(a, s.url, s.body, s.key)
			c.fu.set("ok", "ok")
			if code != 200 || !strings.Contains(b, `"state":"rejected"`) {
				t.Fatalf("first send: %d %s", code, b)
			}
			aid := c.attemptID(s.key)
			fid := c.w.ownerOne(`SELECT id::text FROM ticket_external_followup_files WHERE attempt_id = $1`, aid)
			rt := c.url(s.conv) + "/" + aid + "/retry-files"
			body := `{"file_ids":["` + fid + `"]}`
			upBefore := c.crm.n("upload")

			g := c.crm.hold("upload")
			call := c.start(context.Background(), a, rt, body, c.key())
			g.waitEntered(t)
			c.nothingHeld("while the CRM holds the retried upload")
			if got := c.fileStates(s.key); got != "pending:2" {
				t.Errorf("file while its retry is held = %q, want pending:2", got)
			}
			g.open()
			if code, b := call.wait(t); code != 200 || !strings.Contains(b, `"state":"confirmed"`) {
				t.Fatalf("retry: %d %s", code, b)
			}
			c.crm.release("upload")
			if c.crm.n("upload") != upBefore+1 {
				t.Errorf("uploads = %d, want 1 more", c.crm.n("upload")-upBefore)
			}
		})
	}
}

// A retry whose agent loses access while the CRM answers: the upload was made, so it is recorded; the answer carries no data.
func TestR9CFollowupRetryByAnAgentWhoLosesAccessIsRecorded(t *testing.T) {
	c := newR9cFU(t)
	for _, mk := range c.actors() {
		a := mk()
		t.Run(a.name, func(t *testing.T) {
			s := c.scenario(a, 1)
			c.fu.set("ok", "400")
			c.do(a, s.url, s.body, s.key)
			c.fu.set("ok", "ok")
			aid := c.attemptID(s.key)
			fid := c.w.ownerOne(`SELECT id::text FROM ticket_external_followup_files WHERE attempt_id = $1`, aid)
			g := c.crm.hold("upload")
			call := c.start(context.Background(), a, c.url(s.conv)+"/"+aid+"/retry-files", `{"file_ids":["`+fid+`"]}`, c.key())
			g.waitEntered(t)
			a.revoke()
			g.open()
			code, b := call.wait(t)
			want := 403
			if a.name == "hub" {
				want = 404
			}
			if code != want || !c.noData(b) {
				t.Errorf("retry after losing access: %d %s, want %d and no data", code, b, want)
			}
			if got := c.fileStates(s.key); got != "confirmed:2" {
				t.Errorf("the upload that was made is not recorded: %q", got)
			}
			c.crm.release("upload")
		})
	}
}

// Another tenant's attempt does not exist for the agent: the id of an attempt of tenant A, used on a conversation of tenant B, matches no row.
func TestR9CFollowupAnAttemptOfAnotherTenantIsNotFound(t *testing.T) {
	c := newR9cFU(t)
	a := c.member()
	s := c.scenario(a, 1)
	if code, b := c.do(a, s.url, s.body, s.key); code != 200 {
		t.Fatalf("send: %d %s", code, b)
	}
	aid := c.attemptID(s.key)
	fid := c.w.ownerOne(`SELECT id::text FROM ticket_external_followup_files WHERE attempt_id = $1`, aid)

	// an agent of tenant B holding a conversation of B with a linked ticket
	bUser := c.w.tenantMember("B", "tenant_agent", "active")
	tidB := c.w.tenant["B"]
	contact := uuid.New()
	c.w.exec(`INSERT INTO contacts (id, tenant_id, display_name, phone_e164) VALUES ($1, $2, 'Cliente B', '+5511999990001')`, contact, tidB)
	qb := c.w.queue1["B"]
	convB := c.w.conversation(tidB, contact, &qb)
	c.w.exec(`INSERT INTO tickets (tenant_id, conversation_id, status, subject, provider, external_ticket_id, external_status, external_status_label, sync_status, last_synced_at)
		VALUES ($1, $2, 'open', '', 'k3g', $3, '1', 'Novo', 'synced', now())`, tidB, convB, c.ext())
	c.w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, convB, bUser)
	urlB := "/api/v1/tenants/" + tidB.String() + "/conversations/" + convB.String() + "/ticket/followup/" + aid
	upBefore := c.crm.n("upload")
	actor := r9Actor{user: bUser}
	for name, call := range map[string]func() (int, string){
		"retry":     func() (int, string) { return c.do(actor, urlB+"/retry-files", `{"file_ids":["`+fid+`"]}`, c.key()) },
		"reconcile": func() (int, string) { return c.do(actor, urlB+"/reconcile", `{"decision":"auto"}`, c.key()) },
	} {
		code, b := call()
		if code != 404 || !strings.Contains(b, "ATTEMPT_NOT_FOUND") {
			t.Errorf("%s with another tenant's attempt: %d %s, want 404 ATTEMPT_NOT_FOUND", name, code, b)
		}
	}
	if c.crm.n("upload") != upBefore {
		t.Errorf("another tenant's attempt reached the CRM")
	}
}
