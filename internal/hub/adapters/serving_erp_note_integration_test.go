package adapters_test

// A note on the CRM ticket of a conversation (POST .../ticket/note) on a real PostgreSQL, with the application's own role, the REAL handler/service/store
// and a FIXTURE CRM (an HTTP server that imitates the contract the CRM team sent: POST /api/support/tickets/{id}/timeline). Nothing here proves the real CRM,
// production or homologation, answers like the fixture.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	channelcrypto "github.com/omnira/omnira/internal/channels/adapters/crypto"
	"github.com/omnira/omnira/internal/hub/provisioning"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
	"strconv"
)

// noteCRM is the FIXTURE CRM. mode: "ok" | "500" | "401" | "badbody" | "slow" (answers ok after 300 ms).
type noteCRM struct {
	srv   *httptest.Server
	mu    sync.Mutex
	mode  string
	calls int32
	posts []map[string]any
	auths []string
	paths []string
}

func newNoteCRM(t *testing.T) *noteCRM {
	t.Helper()
	c := &noteCRM{mode: "ok"}
	c.srv = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&c.calls, 1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		c.mu.Lock()
		c.posts = append(c.posts, body)
		c.auths = append(c.auths, r.Header.Get("Authorization"))
		c.paths = append(c.paths, r.Method+" "+r.URL.Path)
		mode := c.mode
		c.mu.Unlock()
		switch mode {
		case "500":
			rw.WriteHeader(http.StatusInternalServerError)
			_, _ = rw.Write([]byte(`{"error":"boom"}`))
		case "401":
			rw.WriteHeader(http.StatusUnauthorized)
			_, _ = rw.Write([]byte(`{"error":"unauthorized"}`))
		case "badbody":
			_, _ = rw.Write([]byte(`<html>ok</html>`))
		default:
			if mode == "slow" {
				time.Sleep(300 * time.Millisecond)
			}
			_ = json.NewEncoder(rw).Encode(map[string]any{"ok": true, "source": "crm",
				"followup": map[string]any{"id": "fu-" + uuid.NewString(), "content": "x", "attachments": []any{}, "source": "crm"}})
		}
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *noteCRM) setMode(m string) { c.mu.Lock(); c.mode = m; c.mu.Unlock() }
func (c *noteCRM) n() int           { return int(atomic.LoadInt32(&c.calls)) }

func (w *world) noteAPI(t *testing.T) http.Handler {
	t.Helper()
	tenancyadapters.EnableDelegatedServing(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false) })
	cipher, err := channelcrypto.NewAESGCM([]byte(erpCipherKey))
	w.must(err)
	resolver := ticketsadapters.NewK3GTicketingRuntimeResolver(w.app, channeladapters.NewPostgresChannelConnectionRepository(w.app), channeladapters.NewPostgresCredentialStore(w.app, cipher)).WithNet(w.testCRMNet())
	crm := inboxadapters.NewCRMHandlers(w.app)
	crm.SetAddTicketNoteService(ticketsapplication.NewAddExternalTicketNoteService(
		channeladapters.NewPostgresPermissionChecker(w.app), ticketsadapters.NewConversationAuthorizer(w.app), ticketsadapters.NewNoteAttemptStore(w.app),
		ticketsadapters.NewLocalTicketStore(w.app), resolver, auditadapters.NewPostgresAuditEventRepository(w.app)))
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
	mux.Handle("POST "+t0+"/conversations/{conversation_id}/ticket/note", tenancyadapters.Delegable("ticket.update", who(session(http.HandlerFunc(crm.AddTicketNote)))))
	mux.Handle("GET "+t0+"/conversations/{conversation_id}/timeline", who(session(http.HandlerFunc(inboxadapters.NewInboxAPIHandler(w.app).ListTimeline))))
	return mux
}

func (w *world) doNote(h http.Handler, method, path, body string, user uuid.UUID, acting string, headers ...string) (int, string) {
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
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func TestNoteOnTheCRMTicketThroughTheRealHandler(t *testing.T) {
	w := newWorld(t)
	crm := newNoteCRM(t)
	h := w.noteAPI(t)
	w.connect("A")
	w.erpFor(t, "A", &fakeERP{srv: crm.srv})
	hub := "hub:" + w.hub.String()
	convA := w.conv["A"]
	base := func(tenant, conv uuid.UUID) string {
		return "/api/v1/tenants/" + tenant.String() + "/conversations/" + conv.String() + "/ticket/note"
	}
	urlA := base(w.tenant["A"], convA)
	const secretText = "TEXTO-SECRETO-DA-NOTA-123"
	body := func(text string, private bool) string {
		b, _ := json.Marshal(map[string]any{"content": text, "private": private})
		return string(b)
	}

	// the conversation's ticket is linked to the CRM ticket 28180 (as CreateTicket leaves it)
	w.exec(`INSERT INTO tickets (tenant_id, conversation_id, status, subject) VALUES ($1, $2, 'open', '')`, w.tenant["A"], convA)
	w.exec(`UPDATE tickets SET provider = 'k3g', external_ticket_id = '28180', external_status = '1', external_status_label = 'Novo', sync_status = 'synced', last_synced_at = now() WHERE conversation_id = $1`, convA)
	holder := w.tenantMember("A", "tenant_agent", "active")
	w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, convA, holder)
	attempts := func(where string, args ...any) int {
		return w.count(`SELECT count(*) FROM ticket_external_note_attempts WHERE `+where, args...)
	}

	t.Run("the holder sends: ONE request to the contract's path with the instance token, recorded, audited without the text, shown in the timeline without the text", func(t *testing.T) {
		code, b := w.doNote(h, "POST", urlA, body(secretText, true), holder, "", "Idempotency-Key", "note-key-0001")
		if code != 200 || !strings.Contains(b, `"outcome":"sent"`) || !strings.Contains(b, `"private":true`) {
			t.Fatalf("send: %d %s", code, b)
		}
		if crm.n() != 1 {
			t.Fatalf("CRM calls = %d, want exactly 1", crm.n())
		}
		crm.mu.Lock()
		got, auth, path := crm.posts[0], crm.auths[0], crm.paths[0]
		crm.mu.Unlock()
		if path != "POST /api/support/tickets/28180/timeline" || auth != "Bearer "+erpToken || got["content"] != secretText || got["isPrivate"] != true || len(got) != 2 {
			t.Errorf("the CRM received %s %q %v", path, auth, got)
		}
		if strings.Contains(b, erpToken) || strings.Contains(b, crm.srv.URL) || strings.Contains(b, secretText) {
			t.Errorf("the answer leaks the credential, the CRM address or the text: %s", b)
		}
		if w.ownerOne(`SELECT state || ':' || is_private::text || ':' || content_chars::text || ':' || (external_followup_id LIKE 'fu-%')::text FROM ticket_external_note_attempts WHERE idempotency_key = 'note-key-0001'`) != "confirmed_success:true:"+strconv.Itoa(len(secretText))+":true" {
			t.Errorf("attempt row = %q", w.ownerOne(`SELECT row_to_json(a)::text FROM ticket_external_note_attempts a WHERE idempotency_key = 'note-key-0001'`))
		}
		// no text anywhere: not in the attempt, not in the audit
		if w.count(`SELECT count(*) FROM ticket_external_note_attempts a WHERE row_to_json(a)::text LIKE '%'||$1||'%'`, secretText) != 0 {
			t.Error("the note text was stored in the attempt row")
		}
		meta := w.ownerOne(`SELECT metadata::text FROM audit_events WHERE tenant_id = $1 AND action = 'ticket.note_submitted' AND actor_id = $2`, w.tenant["A"], holder)
		if strings.Contains(meta, secretText) || !strings.Contains(meta, `"content_chars"`) || !strings.Contains(meta, `"private": true`) || !strings.Contains(meta, "28180") {
			t.Errorf("audit metadata = %s", meta)
		}
		if w.count(`SELECT count(*) FROM audit_events WHERE action = 'ticket.note_submitted' AND (metadata::text LIKE '%'||$1||'%' OR resource_id IS NULL)`, secretText) != 0 {
			t.Error("the audit carries the text")
		}
		code, tl := w.doNote(h, "GET", "/api/v1/tenants/"+w.tenant["A"].String()+"/conversations/"+convA.String()+"/timeline", "", holder, "")
		if code != 200 || !strings.Contains(tl, `"kind":"ticket_note_added"`) || !strings.Contains(tl, `"ticket":"28180"`) || !strings.Contains(tl, `"detail":"private"`) || strings.Contains(tl, secretText) {
			t.Errorf("timeline: %d %s", code, tl)
		}
	})

	t.Run("the same key again is a replay: nothing is sent, the same follow-up answers", func(t *testing.T) {
		before := crm.n()
		code, b := w.doNote(h, "POST", urlA, body(secretText, true), holder, "", "Idempotency-Key", "note-key-0001")
		if code != 200 || !strings.Contains(b, `"replayed":true`) || crm.n() != before {
			t.Errorf("replay: %d %s with %d new CRM calls", code, b, crm.n()-before)
		}
	})

	t.Run("the same key with another text is refused; the same text under another key right after is a duplicate; another text is a new note", func(t *testing.T) {
		before := crm.n()
		if code, b := w.doNote(h, "POST", urlA, body("outro texto", true), holder, "", "Idempotency-Key", "note-key-0001"); code != 422 || !strings.Contains(b, "IDEMPOTENCY_KEY_REUSED") {
			t.Errorf("key reuse: %d %s", code, b)
		}
		if code, b := w.doNote(h, "POST", urlA, body(secretText, true), holder, "", "Idempotency-Key", "note-key-0002"); code != 409 || !strings.Contains(b, "NOTE_DUPLICATE") {
			t.Errorf("duplicate: %d %s", code, b)
		}
		// the visibility is part of the note: the same text as public is another note
		if code, b := w.doNote(h, "POST", urlA, body(secretText, false), holder, "", "Idempotency-Key", "note-key-0003"); code != 200 {
			t.Errorf("same text, public: %d %s", code, b)
		}
		if crm.n() != before+1 {
			t.Errorf("CRM calls = %d, want %d", crm.n()-before, 1)
		}
	})

	t.Run("two simultaneous clicks with the same key reach the CRM once, and so do two tabs with different keys", func(t *testing.T) {
		crm.setMode("slow")
		defer crm.setMode("ok")
		before := crm.n()
		var wg sync.WaitGroup
		codes := make([]int, 4)
		keys := []string{"note-race-key-1", "note-race-key-1", "note-race-key-2", "note-race-key-3"}
		for i := range codes {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				codes[i], _ = w.doNote(h, "POST", urlA, body("texto da corrida", true), holder, "", "Idempotency-Key", keys[i])
			}(i)
		}
		wg.Wait()
		if crm.n() != before+1 {
			t.Errorf("the CRM got %d requests for one note clicked 4 times (codes %v)", crm.n()-before, codes)
		}
		ok := 0
		for _, c := range codes {
			switch c {
			case 200:
				ok++
			case 409: // another key of the same text, answered as a duplicate
			default:
				t.Errorf("unexpected code in %v", codes)
			}
		}
		// whoever wins: one sender, plus its replay when the same key was a loser's twin (200 x2), else the others are duplicates (409)
		if ok < 1 || ok > 2 {
			t.Errorf("codes = %v, want one 200 (or two when the winner's key was clicked twice) and the rest 409", codes)
		}
	})

	t.Run("an unclassified body, an empty note and an invalid key are refused before anything is touched", func(t *testing.T) {
		before := crm.n()
		for name, c := range map[string]struct {
			body, key string
		}{
			"no private":  {`{"content":"oi"}`, "note-key-bad-1"},
			"empty":       {body("   ", true), "note-key-bad-2"},
			"too long":    {body(strings.Repeat("a", 8001), true), "note-key-bad-3"},
			"extra field": {`{"content":"oi","private":true,"ticket_id":"1"}`, "note-key-bad-4"},
			"bad key":     {body("oi", true), "x"},
			"not json":    {`nope`, "note-key-bad-5"},
		} {
			if code, b := w.doNote(h, "POST", urlA, c.body, holder, "", "Idempotency-Key", c.key); code != 400 {
				t.Errorf("%s: %d %s, want 400", name, code, b)
			}
		}
		if code, _ := w.doNote(h, "POST", urlA, body("oi", true), holder, ""); code != 400 {
			t.Errorf("no Idempotency-Key: %d", code)
		}
		if crm.n() != before {
			t.Errorf("refused requests reached the CRM (%d)", crm.n()-before)
		}
	})

	t.Run("another company's member cannot write to this company's ticket; nor can a colleague who does not hold the conversation", func(t *testing.T) {
		before, attBefore := crm.n(), attempts(`true`)
		outsider := w.tenantMember("B", "tenant_agent", "active")
		if code, _ := w.doNote(h, "POST", urlA, body("invasor", true), outsider, "", "Idempotency-Key", "note-key-b-0001"); code != 403 && code != 404 {
			t.Errorf("tenant B member on tenant A's URL: %d, want 403/404", code)
		}
		// the conversation of tenant B under tenant A's URL does not exist for A
		if code, _ := w.doNote(h, "POST", base(w.tenant["A"], w.conv["B"]), body("invasor", true), holder, "", "Idempotency-Key", "note-key-b-0002"); code != 404 {
			t.Errorf("B's conversation through A: %d, want 404", code)
		}
		colleague := w.tenantMember("A", "tenant_agent", "active")
		if code, _ := w.doNote(h, "POST", urlA, body("colega", true), colleague, "", "Idempotency-Key", "note-key-c-0001"); code != 403 {
			t.Errorf("a colleague who does not hold it: %d, want 403", code)
		}
		if crm.n() != before || attempts(`true`) != attBefore {
			t.Errorf("a refused request reached the CRM or left an attempt (calls %d, attempts %d)", crm.n()-before, attempts(`true`)-attBefore)
		}
	})

	t.Run("a conversation with no linked ticket (another conversation of the company) is refused: a note never goes to a ticket of another conversation", func(t *testing.T) {
		other := w.conv["A2"]
		w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, other, holder)
		before := crm.n()
		if code, b := w.doNote(h, "POST", base(w.tenant["A"], other), body("nota", true), holder, "", "Idempotency-Key", "note-key-o-0001"); code != 404 {
			t.Errorf("conversation without ticket: %d %s, want 404", code, b)
		}
		// a ticket not linked to the CRM yet
		w.exec(`INSERT INTO tickets (tenant_id, conversation_id, status, subject) VALUES ($1, $2, 'open', '')`, w.tenant["A"], other)
		if code, b := w.doNote(h, "POST", base(w.tenant["A"], other), body("nota", true), holder, "", "Idempotency-Key", "note-key-o-0002"); code != 409 {
			t.Errorf("ticket not linked: %d %s, want 409", code, b)
		}
		if crm.n() != before || w.count(`SELECT count(*) FROM ticket_external_note_attempts WHERE conversation_id = $1`, other) != 0 {
			t.Error("a note was sent or recorded for a conversation without a linked ticket")
		}
	})

	t.Run("a member without ticket.update is refused", func(t *testing.T) {
		role := uuid.New()
		w.exec(`INSERT INTO roles (id, tenant_id, key, name) VALUES ($1, $2, $3, 'Sem update')`, role, w.tenant["A"], "no-update-"+role.String())
		w.exec(`INSERT INTO role_permissions (role_id, permission_key) SELECT $1, rp.permission_key FROM role_permissions rp JOIN roles r ON r.id = rp.role_id
			WHERE r.tenant_id IS NULL AND r.key = 'tenant_agent' AND rp.permission_key <> 'ticket.update'`, role)
		u := w.user("no-update")
		w.exec(`INSERT INTO memberships (tenant_id, user_id, role_id, status) VALUES ($1, $2, $3, 'active')`, w.tenant["A"], u, role)
		w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, convA, u)
		before := crm.n()
		code, _ := w.doNote(h, "POST", urlA, body("sem chave", true), u, "", "Idempotency-Key", "note-key-nu-0001")
		w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, convA, holder)
		if code != 403 || crm.n() != before {
			t.Errorf("without ticket.update: %d, %d CRM calls", code, crm.n()-before)
		}
	})

	t.Run("a Hub agent needs ticket.update in the grant; the other instance is not there; the attempt and the audit name the agent", func(t *testing.T) {
		keys := append(append([]string{}, provisioning.ServingPresets["chamados"]...), "ticket.update")
		without := w.ticketAgent(t, "note-nokey", "A")
		w.ceiling("A", keys...)
		agent := w.hubAgent("note-agent")
		w.grantKeys(w.grantReply(agent, "A"), keys...)
		w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, convA, without)
		before := crm.n()
		if code, _ := w.doNote(h, "POST", urlA, body("sem chave", true), without, hub, "Idempotency-Key", "note-key-h-0001"); code != 403 {
			t.Errorf("agent without ticket.update: %d, want 403", code)
		}
		w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, convA, agent)
		if code, b := w.doNote(h, "POST", urlA, body("nota do agente do Hub", true), agent, hub, "Idempotency-Key", "note-key-h-0002"); code != 200 {
			t.Fatalf("agent with ticket.update: %d %s", code, b)
		}
		if crm.n() != before+1 || w.count(`SELECT count(*) FROM ticket_external_note_attempts WHERE actor_user_id = $1 AND state = 'confirmed_success'`, agent) != 1 {
			t.Errorf("the agent's note was not sent once and recorded (calls %d)", crm.n()-before)
		}
		if w.count(`SELECT count(*) FROM audit_events WHERE action = 'ticket.note_submitted' AND actor_id = $1 AND tenant_id = $2`, agent, w.tenant["A"]) != 1 {
			t.Error("the agent's note was not audited")
		}
		// a holder that is not the agent
		w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, convA, holder)
		if code, _ := w.doNote(h, "POST", urlA, body("não é meu", true), agent, hub, "Idempotency-Key", "note-key-h-0003"); code != 403 {
			t.Errorf("agent that does not hold the conversation: %d, want 403", code)
		}
		// an instance the agent has no grant in
		if code, _ := w.doNote(h, "POST", base(w.tenant["B"], w.conv["B"]), body("outra", true), agent, hub, "Idempotency-Key", "note-key-h-0004"); code != 404 {
			t.Errorf("instance with no grant: %d, want 404", code)
		}
	})

	t.Run("a 5xx is UNCERTAIN: recorded, one request only, a replay answers the same without sending, and sending again is an explicit new key", func(t *testing.T) {
		crm.setMode("500")
		before := crm.n()
		code, b := w.doNote(h, "POST", urlA, body("nota incerta", true), holder, "", "Idempotency-Key", "note-key-u-0001")
		if code != 409 || !strings.Contains(b, "NOTE_OUTCOME_UNCERTAIN") || strings.Contains(b, "boom") {
			t.Fatalf("uncertain: %d %s", code, b)
		}
		if crm.n() != before+1 || attempts(`idempotency_key = 'note-key-u-0001' AND state = 'outcome_unknown' AND failure_code = 'WRITE_OUTCOME_UNKNOWN'`) != 1 {
			t.Errorf("not recorded as uncertain after exactly one request (calls %d)", crm.n()-before)
		}
		if code, b := w.doNote(h, "POST", urlA, body("nota incerta", true), holder, "", "Idempotency-Key", "note-key-u-0001"); code != 409 || !strings.Contains(b, "NOTE_OUTCOME_UNCERTAIN") || crm.n() != before+1 {
			t.Errorf("replay of an uncertain note: %d %s, calls %d", code, b, crm.n()-before)
		}
		// the person checked the CRM and sends again: a new key
		crm.setMode("ok")
		if code, b := w.doNote(h, "POST", urlA, body("nota incerta", true), holder, "", "Idempotency-Key", "note-key-u-0002"); code != 200 || crm.n() != before+2 {
			t.Errorf("explicit resend: %d %s, calls %d", code, b, crm.n()-before)
		}
		// an unreadable 2xx is uncertain too
		crm.setMode("badbody")
		if code, b := w.doNote(h, "POST", urlA, body("corpo estranho", true), holder, "", "Idempotency-Key", "note-key-u-0003"); code != 409 || !strings.Contains(b, "NOTE_OUTCOME_UNCERTAIN") {
			t.Errorf("badbody: %d %s", code, b)
		}
		crm.setMode("ok")
	})

	t.Run("the CRM refusing the credential is a definitive failure (422), recorded, nothing written", func(t *testing.T) {
		crm.setMode("401")
		defer crm.setMode("ok")
		code, b := w.doNote(h, "POST", urlA, body("sem credencial", true), holder, "", "Idempotency-Key", "note-key-r-0001")
		if code != 422 || !strings.Contains(b, "NOTE_REJECTED") || strings.Contains(b, erpToken) {
			t.Fatalf("rejected: %d %s", code, b)
		}
		if attempts(`idempotency_key = 'note-key-r-0001' AND state = 'confirmed_failure' AND failure_code = 'UNAUTHORIZED' AND external_followup_id IS NULL`) != 1 {
			t.Error("not recorded as a confirmed failure")
		}
		// a definitive failure does not become a duplicate: the same text can be sent once the CRM accepts it
		crm.setMode("ok")
		if code, b := w.doNote(h, "POST", urlA, body("sem credencial", true), holder, "", "Idempotency-Key", "note-key-r-0002"); code != 200 {
			t.Errorf("after the credential was fixed: %d %s", code, b)
		}
	})

	t.Run("the data layer: the application role cannot DELETE attempts and sees none without a session", func(t *testing.T) {
		if w.count(`SELECT count(*) FROM ticket_external_note_attempts WHERE tenant_id = $1`, w.tenant["A"]) == 0 {
			t.Fatal("no attempts to test against")
		}
		_, err := w.app.Exec(w.ctx, `DELETE FROM ticket_external_note_attempts`)
		if err == nil {
			t.Error("the application role can DELETE attempts")
		}
		var n int
		// no session context at all: nothing is visible
		if err := w.app.QueryRow(w.ctx, `SELECT count(*) FROM ticket_external_note_attempts`).Scan(&n); err == nil && n != 0 {
			t.Errorf("rows visible with no session: %d", n)
		}
	})
}
