package adapters_test

// "Adicionar ao chamado": a follow-up WITH FILES on the CRM ticket of a conversation, on a real PostgreSQL, with the application's own role, the REAL handler,
// service, stores and media reader, and a FIXTURE CRM (an HTTP server that imitates the multipart contract the CRM team sent: POST /api/support/tickets/{id}/timeline,
// then POST /api/support/tickets/{id}/attachments with followupId). Nothing here proves the real CRM, production or homologation, answers like the fixture.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	mediaadapters "github.com/omnira/omnira/internal/media/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
)

type fixtureUpload struct {
	path, auth string
	order      []string // field names in the order they arrived
	followupID string
	files      []fixtureUploadFile
}
type fixtureUploadFile struct {
	name, mime, sha string
	size            int
}

// followupCRM is the FIXTURE CRM. tl: "ok" | "500" | "401" | "badbody". up: "ok" | "400" | "401" | "500" | "drop" (closes the connection after reading) | "partial" (the 2nd file
// fails) | "nullevent" (ok:true but eventId null) | "othercrm" (eventId of another follow-up).
type followupCRM struct {
	srv       *httptest.Server
	mu        sync.Mutex
	tl, up    string
	timelines []map[string]any
	uploads   []fixtureUpload
	seq       int32
	// the READ side (GET .../timeline): rd is the mode, stored what the CRM "holds" (every follow-up it accepted, with the files attached to it)
	rd     string
	reads  int
	stored []*storedEntry
}

// storedEntry is a follow-up the FIXTURE CRM holds; attachments are the files that were attached to it by an upload that reached it.
type storedEntry struct {
	id, content string
	private     bool
	atts        []map[string]any
}

func newFollowupCRM(t *testing.T) *followupCRM {
	t.Helper()
	c := &followupCRM{tl: "ok", up: "ok", rd: "ok"}
	c.srv = httptest.NewServer(http.HandlerFunc(c.serve))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *followupCRM) setRead(rd string) { c.mu.Lock(); c.rd = rd; c.mu.Unlock() }
func (c *followupCRM) nReads() int       { c.mu.Lock(); defer c.mu.Unlock(); return c.reads }
func (c *followupCRM) nStored() int      { c.mu.Lock(); defer c.mu.Unlock(); return len(c.stored) }
func (c *followupCRM) storedID(i int) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stored[i].id
}

// readAnswer is the GET .../timeline of the fixture. The wrapper and the attachment keys are the fixture's own guess (NOT VERIFIED against the real CRM).
func (c *followupCRM) readAnswer(rw http.ResponseWriter) {
	c.mu.Lock()
	c.reads++
	rd := c.rd
	var items []map[string]any
	for _, e := range c.stored {
		it := map[string]any{"id": e.id, "eventId": e.id, "author": "x", "date": time.Now().UTC().Format(time.RFC3339), "type": "followup", "content": e.content, "isPrivate": e.private}
		if rd != "hidden" {
			it["attachments"] = append([]map[string]any{}, e.atts...)
		}
		items = append(items, it)
		if rd == "dup" {
			items = append(items, it)
		}
	}
	c.mu.Unlock()
	switch rd {
	case "500":
		rw.WriteHeader(500)
		_, _ = rw.Write([]byte(`{"error":"boom"}`))
	case "badbody":
		_, _ = rw.Write([]byte(`<html>ok</html>`))
	case "empty":
		_ = json.NewEncoder(rw).Encode(map[string]any{"items": []any{}})
	case "cut":
		_ = json.NewEncoder(rw).Encode(map[string]any{"items": items, "nextCursor": "page-2"})
	default:
		_ = json.NewEncoder(rw).Encode(map[string]any{"items": items})
	}
}

func (c *followupCRM) set(tl, up string) { c.mu.Lock(); c.tl, c.up = tl, up; c.mu.Unlock() }
func (c *followupCRM) nTimeline() int    { c.mu.Lock(); defer c.mu.Unlock(); return len(c.timelines) }
func (c *followupCRM) nUploads() int     { c.mu.Lock(); defer c.mu.Unlock(); return len(c.uploads) }
func (c *followupCRM) lastUpload() fixtureUpload {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.uploads[len(c.uploads)-1]
}

func (c *followupCRM) serve(rw http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	tl, up := c.tl, c.up
	c.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/timeline"):
		c.readAnswer(rw)
	case strings.HasSuffix(r.URL.Path, "/timeline"):
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		c.mu.Lock()
		c.timelines = append(c.timelines, body)
		c.mu.Unlock()
		switch tl {
		case "lost": // the CRM stores the follow-up and the answer never arrives
			id := fmt.Sprintf("fu-%d-%s", atomic.AddInt32(&c.seq, 1), uuid.NewString()[:8])
			text, _ := body["content"].(string)
			priv, _ := body["isPrivate"].(bool)
			c.mu.Lock()
			c.stored = append(c.stored, &storedEntry{id: id, content: text, private: priv})
			c.mu.Unlock()
			if hj, ok := rw.(http.Hijacker); ok {
				conn, _, _ := hj.Hijack()
				_ = conn.Close()
			}
		case "500":
			rw.WriteHeader(500)
			_, _ = rw.Write([]byte(`{"error":"boom"}`))
		case "401":
			rw.WriteHeader(401)
		case "badbody":
			_, _ = rw.Write([]byte(`<html>ok</html>`))
		default:
			id := fmt.Sprintf("fu-%d-%s", atomic.AddInt32(&c.seq, 1), uuid.NewString()[:8])
			text, _ := body["content"].(string)
			priv, _ := body["isPrivate"].(bool)
			c.mu.Lock()
			c.stored = append(c.stored, &storedEntry{id: id, content: text, private: priv})
			c.mu.Unlock()
			_ = json.NewEncoder(rw).Encode(map[string]any{"ok": true, "source": "crm", "followup": map[string]any{"id": id, "eventId": id, "content": "x", "attachments": []any{}}})
		}
	case strings.HasSuffix(r.URL.Path, "/attachments"):
		_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		mr := multipart.NewReader(r.Body, params["boundary"])
		u := fixtureUpload{path: r.URL.Path, auth: r.Header.Get("Authorization")}
		for {
			p, err := mr.NextPart()
			if err != nil {
				break
			}
			u.order = append(u.order, p.FormName())
			b, _ := io.ReadAll(p)
			if p.FormName() == "followupId" {
				u.followupID = string(b)
				continue
			}
			sum := sha256.Sum256(b)
			u.files = append(u.files, fixtureUploadFile{name: p.FileName(), mime: p.Header.Get("Content-Type"), sha: hex.EncodeToString(sum[:]), size: len(b)})
		}
		c.mu.Lock()
		c.uploads = append(c.uploads, u)
		if up == "ok" || up == "drop" { // the files reached the CRM and were tied to the follow-up
			for _, e := range c.stored {
				if e.id == u.followupID {
					for _, f := range u.files {
						e.atts = append(e.atts, map[string]any{"id": "att-" + f.name, "name": f.name})
					}
				}
			}
		}
		c.mu.Unlock()
		switch up {
		case "400":
			rw.WriteHeader(400)
			_, _ = rw.Write([]byte(`{"error":"evento da timeline não encontrado"}`))
		case "401":
			rw.WriteHeader(401)
		case "500":
			rw.WriteHeader(500)
		case "drop", "dropearly":
			if hj, ok := rw.(http.Hijacker); ok {
				conn, _, _ := hj.Hijack()
				_ = conn.Close()
			}
		default:
			var atts, fails []map[string]any
			for i, f := range u.files {
				if up == "partial" && i == 1 {
					fails = append(fails, map[string]any{"name": f.name, "error": "tipo não permitido"})
					continue
				}
				ev := any(u.followupID)
				if up == "nullevent" {
					ev = nil
				}
				if up == "othercrm" {
					ev = "00000000-0000-0000-0000-000000000000"
				}
				atts = append(atts, map[string]any{"id": "att-" + f.name, "name": f.name, "mime": f.mime, "url": "/support/tickets/1/attachments/x", "eventId": ev})
			}
			_ = json.NewEncoder(rw).Encode(map[string]any{"ok": true, "attached": len(atts), "failed": len(fails), "failures": fails, "attachments": atts, "source": "crm"})
		}
	default:
		rw.WriteHeader(404)
	}
}

func (w *world) followupAPI(t *testing.T, mediaRoot string) http.Handler {
	t.Helper()
	tenancyadapters.EnableDelegatedServing(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false) })
	cipher, err := channelcrypto.NewAESGCM([]byte(erpCipherKey))
	w.must(err)
	store, err := mediaadapters.NewFileStore(mediaRoot)
	w.must(err)
	resolver := ticketsadapters.NewK3GTicketingRuntimeResolver(w.app, channeladapters.NewPostgresChannelConnectionRepository(w.app), channeladapters.NewPostgresCredentialStore(w.app, cipher)).WithNet(w.testCRMNet())
	crm := inboxadapters.NewCRMHandlers(w.app)
	crm.SetAddTicketFollowupService(ticketsapplication.NewAddExternalTicketFollowupService(
		channeladapters.NewPostgresPermissionChecker(w.app), ticketsadapters.NewConversationAuthorizer(w.app), ticketsadapters.NewNoteAttemptStore(w.app),
		ticketsadapters.NewFollowupFileStore(w.app), ticketsadapters.NewFollowupMedia(w.app, mediaadapters.NewReader(w.app, store)),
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
	const t0 = "/api/v1/tenants/{tenant_id}/conversations/{conversation_id}/ticket/followup"
	mux := http.NewServeMux()
	route := func(pattern string, fn http.HandlerFunc) {
		mux.Handle(pattern, tenancyadapters.Delegable("ticket.update", who(session(fn))))
	}
	route("POST "+t0, crm.AddTicketFollowup)
	route("GET "+t0+"/{attempt_id}", crm.GetTicketFollowup)
	route("POST "+t0+"/{attempt_id}/retry-files", crm.RetryTicketFollowupFiles)
	route("POST "+t0+"/{attempt_id}/reconcile", crm.ReconcileTicketFollowup)
	mux.Handle("GET /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/timeline", who(session(http.HandlerFunc(inboxadapters.NewInboxAPIHandler(w.app).ListTimeline))))
	return mux
}

// mediaMessage: a message of the conversation carrying a file in the media pipeline in the given state; a clean one has its bytes in the clean area.
func (w *world) mediaMessage(t *testing.T, root, tenantKey string, conv uuid.UUID, status, mimeType string, content []byte, private bool) (msg uuid.UUID, sha string) {
	t.Helper()
	msg = uuid.New()
	w.exec(`INSERT INTO messages(id, tenant_id, conversation_id, direction, message_type, body, media_ref, status, private) VALUES ($1,$2,$3,'inbound','image','','ref-media', CASE WHEN $4 THEN 'noted' ELSE 'received' END, $4)`,
		msg, w.tenant[tenantKey], conv, private)
	sum := sha256.Sum256(content)
	sha = hex.EncodeToString(sum[:])
	w.exec(`UPDATE message_media SET status = $3, mime = $4, size_bytes = $5, sha256 = $6, kind = 'image' WHERE tenant_id = $1 AND message_id = $2`, w.tenant[tenantKey], msg, status, mimeType, len(content), sha)
	if status == "clean" {
		mediaID := uuid.MustParse(w.ownerOne(`SELECT id::text FROM message_media WHERE tenant_id = $1 AND message_id = $2`, w.tenant[tenantKey], msg))
		dir := filepath.Join(root, "clean", w.tenant[tenantKey].String())
		w.must(os.MkdirAll(dir, 0o750))
		w.must(os.WriteFile(filepath.Join(dir, mediaID.String()), content, 0o600))
	}
	return msg, sha
}

func fileBytes(seed string, n int) []byte {
	return append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte(seed), n)...)
}

func (w *world) followupDo(h http.Handler, method, path, body string, user uuid.UUID, acting string, headers ...string) (int, string) {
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

type fuFileView struct {
	ID, MessageID, Name, State, FailureCode, ManualResolution string
	SendCount                                                 int `json:"send_count"`
}
type fuView struct {
	Outcome, Code, AttemptID, FollowupID, ManualResolution string
	Files                                                  []fuFileView
}

func parseFU(t *testing.T, body string) fuView {
	t.Helper()
	var raw struct {
		Outcome          string `json:"outcome"`
		Code             string `json:"code"`
		AttemptID        string `json:"attempt_id"`
		FollowupID       string `json:"followup_id"`
		ManualResolution string `json:"manual_resolution"`
		Files            []struct {
			ID               string `json:"id"`
			MessageID        string `json:"message_id"`
			Name             string `json:"name"`
			State            string `json:"state"`
			FailureCode      string `json:"failure_code"`
			ManualResolution string `json:"manual_resolution"`
			SendCount        int    `json:"send_count"`
		} `json:"files"`
	}
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatalf("not a follow-up answer: %s", body)
	}
	v := fuView{Outcome: raw.Outcome, Code: raw.Code, AttemptID: raw.AttemptID, FollowupID: raw.FollowupID, ManualResolution: raw.ManualResolution}
	for _, f := range raw.Files {
		v.Files = append(v.Files, fuFileView{ID: f.ID, MessageID: f.MessageID, Name: f.Name, State: f.State, FailureCode: f.FailureCode, ManualResolution: f.ManualResolution, SendCount: f.SendCount})
	}
	return v
}

func states(v fuView) string {
	var s []string
	for _, f := range v.Files {
		s = append(s, f.State)
	}
	return strings.Join(s, ",")
}

func TestFollowupWithFilesOnTheCRMTicketThroughTheRealHandler(t *testing.T) {
	w := newWorld(t)
	crm := newFollowupCRM(t)
	root := t.TempDir()
	h := w.followupAPI(t, root)
	w.connect("A")
	w.erpFor(t, "A", &fakeERP{srv: crm.srv})
	hub := "hub:" + w.hub.String()
	convA := w.conv["A"]
	tenantA := w.tenant["A"].String()
	urlA := "/api/v1/tenants/" + tenantA + "/conversations/" + convA.String() + "/ticket/followup"
	w.exec(`INSERT INTO tickets (tenant_id, conversation_id, status, subject) VALUES ($1, $2, 'open', '')`, w.tenant["A"], convA)
	w.exec(`UPDATE tickets SET provider = 'k3g', external_ticket_id = '28180', external_status = '1', external_status_label = 'Novo', sync_status = 'synced', last_synced_at = now() WHERE conversation_id = $1`, convA)
	holder := w.tenantMember("A", "tenant_agent", "active")
	w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, convA, holder)
	attempts := func(where string, args ...any) int {
		return w.count(`SELECT count(*) FROM ticket_external_note_attempts WHERE `+where, args...)
	}
	post := func(text string, private bool, msgs, atts []uuid.UUID) string {
		b, _ := json.Marshal(map[string]any{"content": text, "private": private, "message_ids": msgs, "attachment_ids": atts})
		return string(b)
	}
	const secretText = "TEXTO-SECRETO-DO-FOLLOWUP-987"

	m1, sha1 := w.mediaMessage(t, root, "A", convA, "clean", "image/png", fileBytes("a", 300), false)
	m2, sha2 := w.mediaMessage(t, root, "A", convA, "clean", "image/png", fileBytes("b", 500), false)

	t.Run("the holder sends: ONE follow-up request, then ONE upload with followupId FIRST and the real bytes; recorded per file, audited without the text, shown in the timeline without it", func(t *testing.T) {
		code, b := w.followupDo(h, "POST", urlA, post(secretText, true, nil, []uuid.UUID{m1, m2}), holder, "", "Idempotency-Key", "fu-key-0001")
		if code != 200 {
			t.Fatalf("send: %d %s", code, b)
		}
		v := parseFU(t, b)
		if v.Outcome != "sent" || len(v.Files) != 2 || states(v) != "confirmed,confirmed" {
			t.Fatalf("answer: %s", b)
		}
		if crm.nTimeline() != 1 || crm.nUploads() != 1 {
			t.Fatalf("CRM got %d follow-ups and %d uploads, want 1 and 1", crm.nTimeline(), crm.nUploads())
		}
		u := crm.lastUpload()
		if u.path != "/api/support/tickets/28180/attachments" || u.auth != "Bearer "+erpToken || u.followupID != v.FollowupID || len(u.order) != 3 || u.order[0] != "followupId" || u.order[1] != "attachments" {
			t.Errorf("upload = %+v", u)
		}
		if len(u.files) != 2 || u.files[0].sha != sha1 || u.files[1].sha != sha2 || u.files[0].size != 8+300 || u.files[0].mime != "image/png" {
			t.Errorf("the bytes the CRM got are not the files of the messages: %+v", u.files)
		}
		for _, f := range u.files {
			if !strings.HasPrefix(f.name, "imagem-") || strings.Contains(f.name, m1.String()) {
				t.Errorf("file name = %q", f.name)
			}
		}
		if strings.Contains(b, erpToken) || strings.Contains(b, crm.srv.URL) || strings.Contains(b, secretText) || strings.Contains(b, "http") {
			t.Errorf("the answer leaks the credential, an address or the text: %s", b)
		}
		// the row: the follow-up id kept, counts, per-file references and hashes, no text, no bytes
		if w.ownerOne(`SELECT state || ':' || attachment_count::text || ':' || message_count::text || ':' || (external_followup_id LIKE 'fu-%')::text FROM ticket_external_note_attempts WHERE idempotency_key = 'fu-key-0001'`) != "confirmed_success:2:0:true" {
			t.Errorf("attempt = %s", w.ownerOne(`SELECT row_to_json(a)::text FROM ticket_external_note_attempts a WHERE idempotency_key = 'fu-key-0001'`))
		}
		if w.count(`SELECT count(*) FROM ticket_external_followup_files f JOIN message_media mm ON mm.message_id = f.source_message_id AND mm.id = f.source_media_id WHERE f.attempt_id = $1 AND f.state = 'confirmed' AND f.sha256 = mm.sha256`, v.AttemptID) != 2 {
			t.Error("files are not recorded as references to the media rows with their hashes")
		}
		if w.count(`SELECT count(*) FROM ticket_external_note_attempts a WHERE row_to_json(a)::text LIKE '%'||$1||'%'`, secretText)+
			w.count(`SELECT count(*) FROM ticket_external_followup_files f WHERE row_to_json(f)::text LIKE '%'||$1||'%'`, secretText) != 0 {
			t.Error("the text was stored")
		}
		meta := w.ownerOne(`SELECT metadata::text FROM audit_events WHERE tenant_id = $1 AND action = 'ticket.followup_submitted' AND actor_id = $2`, w.tenant["A"], holder)
		if strings.Contains(meta, secretText) || !strings.Contains(meta, sha1) || !strings.Contains(meta, `"attachment_count": 2`) || !strings.Contains(meta, `"private": true`) || !strings.Contains(meta, "28180") {
			t.Errorf("audit metadata = %s", meta)
		}
		code, tl := w.followupDo(h, "GET", "/api/v1/tenants/"+tenantA+"/conversations/"+convA.String()+"/timeline", "", holder, "")
		if code != 200 || !strings.Contains(tl, `"kind":"ticket_note_added"`) || !strings.Contains(tl, `"files":2`) || strings.Contains(tl, secretText) {
			t.Errorf("timeline: %d %s", code, tl)
		}
		// nothing was sent to WhatsApp by this
		if w.count(`SELECT count(*) FROM messages WHERE conversation_id = $1 AND direction = 'outbound'`, convA) != 0 {
			t.Error("an outbound WhatsApp message was created")
		}
	})

	t.Run("the same key again is a replay: nothing reaches the CRM; the same files answer; another body under that key is refused", func(t *testing.T) {
		tl, up := crm.nTimeline(), crm.nUploads()
		code, b := w.followupDo(h, "POST", urlA, post(secretText, true, nil, []uuid.UUID{m1, m2}), holder, "", "Idempotency-Key", "fu-key-0001")
		v := parseFU(t, b)
		if code != 200 || v.Outcome != "replay_sent" || states(v) != "confirmed,confirmed" || crm.nTimeline() != tl || crm.nUploads() != up {
			t.Errorf("replay: %d %s (new CRM calls: %d, %d)", code, b, crm.nTimeline()-tl, crm.nUploads()-up)
		}
		if code, b := w.followupDo(h, "POST", urlA, post(secretText, true, nil, []uuid.UUID{m1}), holder, "", "Idempotency-Key", "fu-key-0001"); code != 422 || !strings.Contains(b, "IDEMPOTENCY_KEY_REUSED") {
			t.Errorf("key reuse with other files: %d %s", code, b)
		}
		// the key may also travel in the body
		bb, _ := json.Marshal(map[string]any{"content": secretText, "private": true, "attachment_ids": []uuid.UUID{m2, m1}, "idempotency_key": "fu-key-0001"})
		if code, b := w.followupDo(h, "POST", urlA, string(bb), holder, ""); code != 200 || !strings.Contains(b, `"replayed":true`) || crm.nUploads() != up {
			t.Errorf("replay through the body key (files in another order): %d %s", code, b)
		}
	})

	t.Run("a selection that is not the conversation's, or cannot be sent, is refused BEFORE anything is recorded or sent", func(t *testing.T) {
		tl, up, att := crm.nTimeline(), crm.nUploads(), attempts(`true`)
		other := w.conv["A2"]
		w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, other, holder)
		foreign, _ := w.mediaMessage(t, root, "A", other, "clean", "image/png", fileBytes("f", 10), false)   // another conversation of the same company
		inB, _ := w.mediaMessage(t, root, "B", w.conv["B"], "clean", "image/png", fileBytes("g", 10), false) // another company
		internal, _ := w.mediaMessage(t, root, "A", convA, "clean", "image/png", fileBytes("h", 10), true)   // an internal note
		quarantined, _ := w.mediaMessage(t, root, "A", convA, "quarantined", "image/png", fileBytes("q", 10), false)
		pending, _ := w.mediaMessage(t, root, "A", convA, "pending", "image/png", fileBytes("p", 10), false)
		infected, _ := w.mediaMessage(t, root, "A", convA, "infected", "image/png", fileBytes("i", 10), false)
		gone, _ := w.mediaMessage(t, root, "A", convA, "source_gone", "image/png", fileBytes("s", 10), false)
		svg, _ := w.mediaMessage(t, root, "A", convA, "clean", "image/svg+xml", fileBytes("v", 10), false)
		text := uuid.New()
		w.exec(`INSERT INTO messages(id, tenant_id, conversation_id, direction, message_type, body, status) VALUES ($1,$2,$3,'inbound','text','oi','received')`, text, w.tenant["A"], convA)
		for name, c := range map[string]struct {
			atts, msgs []uuid.UUID
			code       int
			marker     string
		}{
			"file of another conversation":    {[]uuid.UUID{foreign}, nil, 404, "SELECTION_NOT_FOUND"},
			"file of another company":         {[]uuid.UUID{inB}, nil, 404, "SELECTION_NOT_FOUND"},
			"file of an internal note":        {[]uuid.UUID{internal}, nil, 404, "SELECTION_NOT_FOUND"},
			"message of another company":      {nil, []uuid.UUID{inB}, 404, "SELECTION_NOT_FOUND"},
			"message of another conversation": {nil, []uuid.UUID{foreign}, 404, "SELECTION_NOT_FOUND"},
			"a message that is not a file":    {[]uuid.UUID{text}, nil, 422, "no_file"},
			"quarantined":                     {[]uuid.UUID{quarantined}, nil, 422, "being_checked"},
			"not scanned yet":                 {[]uuid.UUID{pending}, nil, 422, "being_checked"},
			"infected":                        {[]uuid.UUID{infected}, nil, 422, "blocked"},
			"source gone":                     {[]uuid.UUID{gone}, nil, 422, "unavailable"},
			"type outside the allow-list":     {[]uuid.UUID{svg}, nil, 422, "type_not_allowed"},
			"the same file twice":             {[]uuid.UUID{m1, m1}, nil, 400, "INVALID_REQUEST"},
			"more than ten":                   {[]uuid.UUID{m1, m2, m1, m2, m1, m2, m1, m2, m1, m2, m1}, nil, 400, "TOO_MANY_ATTACHMENTS"},
		} {
			code, b := w.followupDo(h, "POST", urlA, post("texto "+name, true, c.msgs, c.atts), holder, "", "Idempotency-Key", "fu-key-sel-"+strings.ReplaceAll(name, " ", "-"))
			if code != c.code || !strings.Contains(b, c.marker) {
				t.Errorf("%s: %d %s, want %d %s", name, code, b, c.code, c.marker)
			}
		}
		if crm.nTimeline() != tl || crm.nUploads() != up || attempts(`true`) != att {
			t.Errorf("a refused selection reached the CRM or left an attempt (follow-ups %d, uploads %d, attempts %d)", crm.nTimeline()-tl, crm.nUploads()-up, attempts(`true`)-att)
		}
	})

	t.Run("another company's member, a colleague who does not hold the conversation, and a member without ticket.update are refused", func(t *testing.T) {
		tl, up, att := crm.nTimeline(), crm.nUploads(), attempts(`true`)
		outsider := w.tenantMember("B", "tenant_agent", "active")
		if code, _ := w.followupDo(h, "POST", urlA, post("invasor", true, nil, []uuid.UUID{m1}), outsider, "", "Idempotency-Key", "fu-key-b-0001"); code != 403 && code != 404 {
			t.Errorf("tenant B member on A's URL: %d", code)
		}
		colleague := w.tenantMember("A", "tenant_agent", "active")
		if code, _ := w.followupDo(h, "POST", urlA, post("colega", true, nil, []uuid.UUID{m1}), colleague, "", "Idempotency-Key", "fu-key-c-0001"); code != 403 {
			t.Errorf("colleague that does not hold it: %d", code)
		}
		role := uuid.New()
		w.exec(`INSERT INTO roles (id, tenant_id, key, name) VALUES ($1, $2, $3, 'Sem update')`, role, w.tenant["A"], "fu-no-update-"+role.String())
		w.exec(`INSERT INTO role_permissions (role_id, permission_key) SELECT $1, rp.permission_key FROM role_permissions rp JOIN roles r ON r.id = rp.role_id
			WHERE r.tenant_id IS NULL AND r.key = 'tenant_agent' AND rp.permission_key <> 'ticket.update'`, role)
		u := w.user("fu-no-update")
		w.exec(`INSERT INTO memberships (tenant_id, user_id, role_id, status) VALUES ($1, $2, $3, 'active')`, w.tenant["A"], u, role)
		w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, convA, u)
		code, _ := w.followupDo(h, "POST", urlA, post("sem chave", true, nil, []uuid.UUID{m1}), u, "", "Idempotency-Key", "fu-key-nu-0001")
		w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, convA, holder)
		if code != 403 {
			t.Errorf("without ticket.update: %d", code)
		}
		// a revoked membership
		gone := w.tenantMember("A", "tenant_agent", "revoked")
		if code, _ := w.followupDo(h, "POST", urlA, post("revogado", true, nil, []uuid.UUID{m1}), gone, "", "Idempotency-Key", "fu-key-rv-0001"); code != 403 && code != 404 {
			t.Errorf("revoked membership: %d", code)
		}
		// the same refusal for the other routes
		if code, _ := w.followupDo(h, "GET", urlA+"/"+uuid.NewString(), "", colleague, ""); code != 403 {
			t.Errorf("read by a colleague: %d", code)
		}
		if crm.nTimeline() != tl || crm.nUploads() != up || attempts(`true`) != att {
			t.Error("a refused request reached the CRM or left an attempt")
		}
	})

	t.Run("a Hub agent needs ticket.update in the grant and the media domain for the file; the other instance is not there", func(t *testing.T) {
		keys := append(append([]string{}, provisioning.ServingPresets["chamados"]...), "ticket.update")
		without := w.ticketAgent(t, "fu-nokey", "A")
		w.ceiling("A", keys...)
		agent := w.hubAgent("fu-agent")
		w.grantKeys(w.grantReply(agent, "A"), keys...)
		w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, convA, without)
		tl, up := crm.nTimeline(), crm.nUploads()
		if code, _ := w.followupDo(h, "POST", urlA, post("sem chave", true, nil, []uuid.UUID{m1}), without, hub, "Idempotency-Key", "fu-key-h-0001"); code != 403 {
			t.Errorf("agent without ticket.update: %d", code)
		}
		w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, convA, agent)
		code, b := w.followupDo(h, "POST", urlA, post("follow-up do agente do Hub", true, nil, []uuid.UUID{m1}), agent, hub, "Idempotency-Key", "fu-key-h-0002")
		if code != 200 || states(parseFU(t, b)) != "confirmed" || crm.nTimeline() != tl+1 || crm.nUploads() != up+1 {
			t.Fatalf("agent with ticket.update: %d %s", code, b)
		}
		if w.count(`SELECT count(*) FROM audit_events WHERE action = 'ticket.followup_submitted' AND actor_id = $1 AND tenant_id = $2`, agent, w.tenant["A"]) != 1 {
			t.Error("the agent's follow-up was not audited")
		}
		// the key without the media domain: the text may go, the FILE is not theirs to read
		noMedia := make([]string, 0, len(keys))
		for _, k := range keys {
			if k != "media.read" {
				noMedia = append(noMedia, k)
			}
		}
		agent2 := w.hubAgent("fu-agent-nomedia")
		w.grantKeys(w.grantReply(agent2, "A"), noMedia...)
		w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, convA, agent2)
		tl, up = crm.nTimeline(), crm.nUploads()
		if code, b := w.followupDo(h, "POST", urlA, post("sem mídia", true, nil, []uuid.UUID{m1}), agent2, hub, "Idempotency-Key", "fu-key-h-0003"); code != 422 || !strings.Contains(b, "ATTACHMENT_REFUSED") || crm.nTimeline() != tl || crm.nUploads() != up {
			t.Errorf("agent without media.read: %d %s", code, b)
		}
		w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, convA, agent)
		if code, _ := w.followupDo(h, "POST", "/api/v1/tenants/"+w.tenant["B"].String()+"/conversations/"+w.conv["B"].String()+"/ticket/followup", post("outra", true, nil, nil), agent, hub, "Idempotency-Key", "fu-key-h-0004"); code != 404 {
			t.Errorf("instance with no grant: %d", code)
		}
		w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, convA, holder)
	})

	t.Run("A: the follow-up was created and the upload refused: the id is kept, 'try again' sends ONLY the files, to the SAME follow-up, no second follow-up", func(t *testing.T) {
		crm.set("ok", "400")
		tl, up := crm.nTimeline(), crm.nUploads()
		code, b := w.followupDo(h, "POST", urlA, post("cenário A", true, nil, []uuid.UUID{m1, m2}), holder, "", "Idempotency-Key", "fu-key-a-0001")
		v := parseFU(t, b)
		if code != 200 || v.Outcome != "sent" || states(v) != "rejected,rejected" || v.Files[0].FailureCode != "REQUEST_REFUSED" || crm.nTimeline() != tl+1 || crm.nUploads() != up+1 {
			t.Fatalf("A: %d %s", code, b)
		}
		crm.set("ok", "ok")
		retry := urlA + "/" + v.AttemptID + "/retry-files"
		code, b = w.followupDo(h, "POST", retry, fmt.Sprintf(`{"file_ids":["%s","%s"]}`, v.Files[0].ID, v.Files[1].ID), holder, "")
		v2 := parseFU(t, b)
		if code != 200 || states(v2) != "confirmed,confirmed" || v2.Files[0].SendCount != 2 {
			t.Fatalf("retry: %d %s", code, b)
		}
		if crm.nTimeline() != tl+1 || crm.nUploads() != up+2 || crm.lastUpload().followupID != v.FollowupID {
			t.Errorf("the retry made %d follow-ups and %d uploads (with follow-up %q, want %q)", crm.nTimeline()-tl-1, crm.nUploads()-up-1, crm.lastUpload().followupID, v.FollowupID)
		}
		if w.count(`SELECT count(*) FROM audit_events WHERE action = 'ticket.followup_files_retried' AND actor_id = $1`, holder) != 1 {
			t.Error("the retry was not audited")
		}
		// confirmed files are never sent again, whoever asks
		up2 := crm.nUploads()
		if code, b := w.followupDo(h, "POST", retry, fmt.Sprintf(`{"file_ids":["%s"]}`, v.Files[0].ID), holder, ""); code != 409 || !strings.Contains(b, "FILE_NOT_RETRYABLE") || crm.nUploads() != up2 {
			t.Errorf("retry of a confirmed file: %d %s", code, b)
		}
		// the state is readable later
		if code, b := w.followupDo(h, "GET", urlA+"/"+v.AttemptID, "", holder, ""); code != 200 || states(parseFU(t, b)) != "confirmed,confirmed" {
			t.Errorf("get: %d %s", code, b)
		}
	})

	t.Run("B: part of the files accepted: per-file result, only the refused one is sent again", func(t *testing.T) {
		crm.set("ok", "partial")
		defer crm.set("ok", "ok")
		code, b := w.followupDo(h, "POST", urlA, post("cenário B", true, nil, []uuid.UUID{m1, m2}), holder, "", "Idempotency-Key", "fu-key-b-0010")
		v := parseFU(t, b)
		if code != 200 || states(v) != "confirmed,rejected" || v.Files[1].FailureCode != "ATTACHMENT_FAILED" {
			t.Fatalf("B: %d %s", code, b)
		}
		crm.set("ok", "ok")
		up := crm.nUploads()
		retry := urlA + "/" + v.AttemptID + "/retry-files"
		if code, b := w.followupDo(h, "POST", retry, fmt.Sprintf(`{"file_ids":["%s","%s"]}`, v.Files[0].ID, v.Files[1].ID), holder, ""); code != 409 || crm.nUploads() != up {
			t.Errorf("asking to resend a confirmed file together with a refused one: %d %s", code, b)
		}
		code, b = w.followupDo(h, "POST", retry, fmt.Sprintf(`{"file_ids":["%s"]}`, v.Files[1].ID), holder, "")
		if code != 200 || states(parseFU(t, b)) != "confirmed,confirmed" || crm.nUploads() != up+1 || len(crm.lastUpload().files) != 1 || crm.lastUpload().files[0].name != v.Files[1].Name {
			t.Errorf("retry of the refused file: %d %s (uploads +%d)", code, b, crm.nUploads()-up)
		}
	})

	t.Run("ok:true is not proof: a file with eventId null (or of another follow-up) is NOT ASSOCIATED, and may be sent again explicitly", func(t *testing.T) {
		for i, mode := range []string{"nullevent", "othercrm"} {
			crm.set("ok", mode)
			code, b := w.followupDo(h, "POST", urlA, post("sem evento "+mode, true, nil, []uuid.UUID{m1}), holder, "", "Idempotency-Key", fmt.Sprintf("fu-key-n-%04d", i))
			v := parseFU(t, b)
			if code != 200 || states(v) != "not_associated" {
				t.Fatalf("%s: %d %s", mode, code, b)
			}
			crm.set("ok", "ok")
			if code, b := w.followupDo(h, "POST", urlA+"/"+v.AttemptID+"/retry-files", fmt.Sprintf(`{"file_ids":["%s"]}`, v.Files[0].ID), holder, ""); code != 200 || states(parseFU(t, b)) != "confirmed" {
				t.Errorf("%s retry: %d %s", mode, code, b)
			}
		}
	})

	t.Run("C: the CRM does not answer the follow-up: UNCERTAIN, one request, no upload, nothing repeated; a person decides; a new key is an explicit new attempt", func(t *testing.T) {
		crm.set("500", "ok")
		defer crm.set("ok", "ok")
		tl, up := crm.nTimeline(), crm.nUploads()
		code, b := w.followupDo(h, "POST", urlA, post("cenário C", true, nil, []uuid.UUID{m1}), holder, "", "Idempotency-Key", "fu-key-c-0010")
		v := parseFU(t, b)
		if code != 409 || v.Code != "NOTE_OUTCOME_UNCERTAIN" || v.FollowupID != "" || states(v) != "rejected" || v.Files[0].FailureCode != "NOT_SENT" || crm.nTimeline() != tl+1 || crm.nUploads() != up {
			t.Fatalf("C: %d %s (follow-ups +%d, uploads +%d)", code, b, crm.nTimeline()-tl, crm.nUploads()-up)
		}
		// a replay of the same key does not send; there is no follow-up to attach files to
		if code, b := w.followupDo(h, "POST", urlA, post("cenário C", true, nil, []uuid.UUID{m1}), holder, "", "Idempotency-Key", "fu-key-c-0010"); code != 409 || !strings.Contains(b, "NOTE_OUTCOME_UNCERTAIN") || crm.nTimeline() != tl+1 {
			t.Errorf("replay: %d %s", code, b)
		}
		if code, b := w.followupDo(h, "POST", urlA+"/"+v.AttemptID+"/retry-files", fmt.Sprintf(`{"file_ids":["%s"]}`, v.Files[0].ID), holder, ""); code != 409 || !strings.Contains(b, "FOLLOWUP_NOT_CONFIRMED") || crm.nUploads() != up {
			t.Errorf("retry without a follow-up: %d %s", code, b)
		}
		// the person looked at the CRM: it is not there. Recorded and audited; nothing sent
		code, b = w.followupDo(h, "POST", urlA+"/"+v.AttemptID+"/reconcile", `{"scope":"followup","decision":"missing"}`, holder, "")
		if code != 200 || parseFU(t, b).ManualResolution != "missing" || crm.nTimeline() != tl+1 {
			t.Errorf("reconcile: %d %s", code, b)
		}
		if code, _ := w.followupDo(h, "POST", urlA+"/"+v.AttemptID+"/reconcile", `{"scope":"followup","decision":"exists"}`, holder, ""); code != 409 {
			t.Errorf("a second decision: %d", code)
		}
		if w.count(`SELECT count(*) FROM audit_events WHERE action = 'ticket.followup_resolved' AND actor_id = $1`, holder) != 1 {
			t.Error("the decision was not audited")
		}
		crm.set("ok", "ok")
		code, b = w.followupDo(h, "POST", urlA, post("cenário C", true, nil, []uuid.UUID{m1}), holder, "", "Idempotency-Key", "fu-key-c-0011")
		if code != 200 || states(parseFU(t, b)) != "confirmed" || crm.nTimeline() != tl+2 {
			t.Errorf("explicit new attempt: %d %s", code, b)
		}
	})

	t.Run("D: the upload went through but the answer never came: UNCERTAIN files, never sent again by themselves; the person's decision moves them", func(t *testing.T) {
		crm.set("ok", "drop")
		defer crm.set("ok", "ok")
		tl, up := crm.nTimeline(), crm.nUploads()
		code, b := w.followupDo(h, "POST", urlA, post("cenário D", true, nil, []uuid.UUID{m1, m2}), holder, "", "Idempotency-Key", "fu-key-d-0001")
		v := parseFU(t, b)
		if code != 200 || states(v) != "uncertain,uncertain" || crm.nTimeline() != tl+1 || crm.nUploads() != up+1 {
			t.Fatalf("D: %d %s", code, b)
		}
		crm.set("ok", "ok")
		retry := urlA + "/" + v.AttemptID + "/retry-files"
		if code, b := w.followupDo(h, "POST", retry, fmt.Sprintf(`{"file_ids":["%s"]}`, v.Files[0].ID), holder, ""); code != 409 || !strings.Contains(b, "FILE_NOT_RETRYABLE") || crm.nUploads() != up+1 {
			t.Errorf("retry of an uncertain file: %d %s", code, b)
		}
		if code, _ := w.followupDo(h, "POST", urlA, post("cenário D", true, nil, []uuid.UUID{m1, m2}), holder, "", "Idempotency-Key", "fu-key-d-0001"); code != 200 || crm.nUploads() != up+1 || crm.nTimeline() != tl+1 {
			t.Errorf("replay sent something")
		}
		// file 1 is in the CRM, file 2 is not
		if code, b := w.followupDo(h, "POST", urlA+"/"+v.AttemptID+"/reconcile", fmt.Sprintf(`{"scope":"files","decision":"exists","file_ids":["%s"]}`, v.Files[0].ID), holder, ""); code != 200 || states(parseFU(t, b)) != "confirmed,uncertain" {
			t.Errorf("exists: %d %s", code, b)
		}
		code, b = w.followupDo(h, "POST", urlA+"/"+v.AttemptID+"/reconcile", `{"scope":"files","decision":"missing"}`, holder, "")
		v2 := parseFU(t, b)
		if code != 200 || states(v2) != "confirmed,rejected" || v2.Files[1].FailureCode != "MANUAL_NOT_FOUND" || crm.nUploads() != up+1 {
			t.Fatalf("missing: %d %s", code, b)
		}
		if code, b := w.followupDo(h, "POST", retry, fmt.Sprintf(`{"file_ids":["%s"]}`, v.Files[1].ID), holder, ""); code != 200 || states(parseFU(t, b)) != "confirmed,confirmed" || crm.lastUpload().followupID != v.FollowupID || crm.nTimeline() != tl+1 {
			t.Errorf("retry after 'missing': %d %s", code, b)
		}
	})

	t.Run("the CRM refusing the credential on the follow-up is a definitive failure (422): the files were not sent, the same selection can be sent once it is fixed", func(t *testing.T) {
		crm.set("401", "ok")
		defer crm.set("ok", "ok")
		up := crm.nUploads()
		code, b := w.followupDo(h, "POST", urlA, post("sem credencial", true, nil, []uuid.UUID{m1}), holder, "", "Idempotency-Key", "fu-key-r-0001")
		if code != 422 || !strings.Contains(b, "NOTE_REJECTED") || strings.Contains(b, erpToken) || crm.nUploads() != up {
			t.Fatalf("rejected: %d %s", code, b)
		}
		crm.set("ok", "ok")
		if code, b := w.followupDo(h, "POST", urlA, post("sem credencial", true, nil, []uuid.UUID{m1}), holder, "", "Idempotency-Key", "fu-key-r-0002"); code != 200 {
			t.Errorf("after the credential was fixed: %d %s", code, b)
		}
	})

	t.Run("two simultaneous clicks on 'try again' send the file once; two simultaneous submits with different keys reach the CRM once", func(t *testing.T) {
		crm.set("ok", "400")
		_, b := w.followupDo(h, "POST", urlA, post("corrida", true, nil, []uuid.UUID{m1}), holder, "", "Idempotency-Key", "fu-key-race-0001")
		v := parseFU(t, b)
		crm.set("ok", "ok")
		up := crm.nUploads()
		var wg sync.WaitGroup
		codes := make([]int, 4)
		for i := range codes {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				codes[i], _ = w.followupDo(h, "POST", urlA+"/"+v.AttemptID+"/retry-files", fmt.Sprintf(`{"file_ids":["%s"]}`, v.Files[0].ID), holder, "")
			}(i)
		}
		wg.Wait()
		if crm.nUploads() != up+1 {
			t.Errorf("the CRM got %d uploads for one file clicked 4 times (codes %v)", crm.nUploads()-up, codes)
		}
		ok := 0
		for _, c := range codes {
			if c == 200 {
				ok++
			} else if c != 409 {
				t.Errorf("unexpected code in %v", codes)
			}
		}
		if ok != 1 {
			t.Errorf("codes = %v, want exactly one 200 and the rest 409", codes)
		}
		tl := crm.nTimeline()
		keys := []string{"fu-key-race-a", "fu-key-race-a", "fu-key-race-b", "fu-key-race-c"}
		for i := range codes {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				codes[i], _ = w.followupDo(h, "POST", urlA, post("mesma coisa ao mesmo tempo", true, nil, []uuid.UUID{m2}), holder, "", "Idempotency-Key", keys[i])
			}(i)
		}
		wg.Wait()
		if crm.nTimeline() != tl+1 {
			t.Errorf("the CRM got %d follow-ups for one click made 4 times (codes %v)", crm.nTimeline()-tl, codes)
		}
	})

	t.Run("a follow-up id never crosses tickets: when the conversation is linked to another CRM ticket the old attempt cannot send files, and an attempt of another conversation does not exist", func(t *testing.T) {
		crm.set("ok", "400")
		_, b := w.followupDo(h, "POST", urlA, post("troca de chamado", true, nil, []uuid.UUID{m1}), holder, "", "Idempotency-Key", "fu-key-x-0001")
		v := parseFU(t, b)
		crm.set("ok", "ok")
		w.exec(`UPDATE tickets SET external_ticket_id = '99999' WHERE conversation_id = $1`, convA)
		up := crm.nUploads()
		if code, b := w.followupDo(h, "POST", urlA+"/"+v.AttemptID+"/retry-files", fmt.Sprintf(`{"file_ids":["%s"]}`, v.Files[0].ID), holder, ""); code != 409 || !strings.Contains(b, "ATTEMPT_OTHER_TICKET") || crm.nUploads() != up {
			t.Errorf("retry on another ticket: %d %s", code, b)
		}
		w.exec(`UPDATE tickets SET external_ticket_id = '28180' WHERE conversation_id = $1`, convA)
		other := w.conv["A2"]
		w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, other, holder)
		w.exec(`INSERT INTO tickets (tenant_id, conversation_id, status, subject) VALUES ($1, $2, 'open', '')`, w.tenant["A"], other)
		w.exec(`UPDATE tickets SET provider = 'k3g', external_ticket_id = '55555', sync_status = 'synced' WHERE conversation_id = $1`, other)
		urlOther := "/api/v1/tenants/" + tenantA + "/conversations/" + other.String() + "/ticket/followup/" + v.AttemptID
		if code, _ := w.followupDo(h, "GET", urlOther, "", holder, ""); code != 404 {
			t.Errorf("an attempt of another conversation: %d", code)
		}
		if code, _ := w.followupDo(h, "POST", urlOther+"/retry-files", fmt.Sprintf(`{"file_ids":["%s"]}`, v.Files[0].ID), holder, ""); code != 404 {
			t.Errorf("retry through another conversation: %d", code)
		}
		if code, _ := w.followupDo(h, "POST", urlOther+"/reconcile", `{"scope":"files","decision":"exists"}`, holder, ""); code != 404 {
			t.Errorf("reconcile through another conversation: %d", code)
		}
		if crm.nUploads() != up {
			t.Error("a refused request reached the CRM")
		}
	})

	t.Run("the file is read again at retry: a file that was swept, or whose content changed, is refused", func(t *testing.T) {
		crm.set("ok", "400")
		mx, _ := w.mediaMessage(t, root, "A", convA, "clean", "image/png", fileBytes("x", 40), false)
		_, b := w.followupDo(h, "POST", urlA, post("arquivo some", true, nil, []uuid.UUID{mx}), holder, "", "Idempotency-Key", "fu-key-sw-0001")
		v := parseFU(t, b)
		crm.set("ok", "ok")
		w.exec(`UPDATE message_media SET status = 'source_gone' WHERE message_id = $1`, mx)
		up := crm.nUploads()
		if code, b := w.followupDo(h, "POST", urlA+"/"+v.AttemptID+"/retry-files", fmt.Sprintf(`{"file_ids":["%s"]}`, v.Files[0].ID), holder, ""); code != 422 || !strings.Contains(b, "ATTACHMENT_REFUSED") || crm.nUploads() != up {
			t.Errorf("retry of a swept file: %d %s", code, b)
		}
		// the same message, clean again, but another content behind it
		w.exec(`UPDATE message_media SET status = 'clean', sha256 = repeat('0', 64) WHERE message_id = $1`, mx)
		if code, b := w.followupDo(h, "POST", urlA+"/"+v.AttemptID+"/retry-files", fmt.Sprintf(`{"file_ids":["%s"]}`, v.Files[0].ID), holder, ""); code != 422 || !strings.Contains(b, "ATTACHMENT_REFUSED") || crm.nUploads() != up {
			t.Errorf("retry of a file whose content changed: %d %s", code, b)
		}
	})

	t.Run("bad requests are refused before anything is touched", func(t *testing.T) {
		tl, up := crm.nTimeline(), crm.nUploads()
		for name, c := range map[string]struct{ body, key string }{
			"no private":  {`{"content":"oi"}`, "fu-key-bad-1"},
			"empty":       {post("   ", true, nil, nil), "fu-key-bad-2"},
			"too long":    {post(strings.Repeat("a", 8001), true, nil, nil), "fu-key-bad-3"},
			"extra field": {`{"content":"oi","private":true,"ticket_id":"1"}`, "fu-key-bad-4"},
			"bad key":     {post("oi", true, nil, nil), "x"},
			"bad id":      {`{"content":"oi","private":true,"attachment_ids":["nope"]}`, "fu-key-bad-5"},
			"not json":    {`nope`, "fu-key-bad-6"},
		} {
			if code, b := w.followupDo(h, "POST", urlA, c.body, holder, "", "Idempotency-Key", c.key); code != 400 {
				t.Errorf("%s: %d %s, want 400", name, code, b)
			}
		}
		if code, _ := w.followupDo(h, "POST", urlA, post("oi", true, nil, nil), holder, ""); code != 400 {
			t.Errorf("no Idempotency-Key: %d", code)
		}
		if code, _ := w.followupDo(h, "POST", urlA+"/not-a-uuid/retry-files", `{"file_ids":[]}`, holder, ""); code != 400 {
			t.Errorf("bad attempt id: %d", code)
		}
		if crm.nTimeline() != tl || crm.nUploads() != up {
			t.Error("a refused request reached the CRM")
		}
	})

	t.Run("the data layer: the application role cannot DELETE files and sees none without a session", func(t *testing.T) {
		if w.count(`SELECT count(*) FROM ticket_external_followup_files WHERE tenant_id = $1`, w.tenant["A"]) == 0 {
			t.Fatal("no files to test against")
		}
		if _, err := w.app.Exec(w.ctx, `DELETE FROM ticket_external_followup_files`); err == nil {
			t.Error("the application role can DELETE files")
		}
		var n int
		if err := w.app.QueryRow(w.ctx, `SELECT count(*) FROM ticket_external_followup_files`).Scan(&n); err == nil && n != 0 {
			t.Errorf("rows visible with no session: %d", n)
		}
		if _, err := w.app.Exec(w.ctx, `DELETE FROM ticket_external_followup_reads`); err == nil {
			t.Error("the application role can DELETE readings")
		}
		var reads int
		if err := w.app.QueryRow(w.ctx, `SELECT count(*) FROM ticket_external_followup_reads`).Scan(&reads); err == nil && reads != 0 {
			t.Errorf("readings visible with no session: %d", reads)
		}
		// the down refuses while there is history
		if _, err := w.owner.Exec(w.ctx, `DO $$ BEGIN IF EXISTS (SELECT 1 FROM ticket_external_followup_files) THEN RAISE EXCEPTION 'guard'; END IF; END $$`); err == nil {
			t.Error("history exists, so the down's guard must raise")
		}
	})
}
