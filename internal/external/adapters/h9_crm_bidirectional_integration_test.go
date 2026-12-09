package adapters_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// docs/product/K3G-CRM-BIDIRECIONAL.md §1: what the October 2026 deliveries (ADR-0050..0053) promised the CRM, re-proved on the branch where a WhatsApp group
// became a conversation (ADR-0061) and where the contract report handed to the CRM diverged from the OpenAPI. Real PostgreSQL as omnira_app, real handlers.

// A group's attendance is a conversation (ADR-0061), but an application must still never see or drive it: it is not in the list, not readable as a
// conversation, not claimable/sendable/finalizable (404, same as an id that does not exist), leaves no event in the journal, and the group read surface
// (ADR-0051) keeps naming people only by name — the participant's provider id never leaves.
func TestCRMBidirGroupConversationIsInvisibleAndUnwritableToAnApplication(t *testing.T) {
	e := newEnv(t)
	e.groupsAPI()
	tn, admin, _, _, conn := e.writeEnv()
	app := e.install(admin, tn, "CRM grupos", append(append([]string{}, writeScopes...), "group.read.external")...)
	tok := app.Credential.Token

	g := e.group(tn, conn, "Equipe NOC", true)
	part := e.channelParticipant(tn, conn, "Alice")
	var extID string
	if err := e.seed.QueryRow(e.ctx, `SELECT external_participant_id FROM channel_participants WHERE id=$1`, part).Scan(&extID); err != nil {
		t.Fatal(err)
	}
	gconv := uuid.New()
	e.exec(`INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, status, automation_mode)
	        VALUES ($1,$2,$3,$4,'group','Equipe NOC','open','none')`, gconv, tn, g, conn)
	e.exec(`INSERT INTO messages (tenant_id, conversation_id, channel_connection_id, direction, body, provider_message_id, status, sender_channel_participant_id)
	        VALUES ($1,$2,$3,'inbound','link caiu no POP-3','bidir-g1','received',$4)`, tn, gconv, conn, part)

	// reads: not in the list (any status), not one conversation, no messages through the conversation door
	if code, l := e.list(tok, "?status=all&limit=200"); code != http.StatusOK {
		t.Fatalf("list = %d", code)
	} else {
		for _, id := range ids(l) {
			if id == gconv {
				t.Fatalf("a group conversation is listed to an application")
			}
		}
	}
	for _, p := range []string{"", "/messages"} {
		if code, raw, _ := e.callExt(http.MethodGet, "/api/v1/external/conversations/"+gconv.String()+p, tok, nil); code != http.StatusNotFound {
			t.Errorf("GET conversation%s of a group = %d %s, want 404", p, code, raw)
		}
	}

	// writes: every command of the write side is the uniform 404, and nothing changed or was queued
	before := e.count(`SELECT control_version FROM conversations WHERE id=$1`, gconv)
	q := e.queue(tn)
	cmds := []struct {
		op   string
		body any
	}{
		{"claim", nil},
		{"release", nil},
		{"heartbeat", nil},
		{"messages", map[string]any{"text": "oi grupo"}},
		{"notes", map[string]any{"text": "nota"}},
		{"transfer", map[string]any{"queue_id": q}},
		{"finalize", map[string]any{"reason": "resolved"}},
	}
	for i, c := range cmds {
		ifm := match(1)
		if c.op == "claim" {
			ifm = ""
		}
		if r := e.cmd(tok, gconv, c.op, "bidir-grp-"+strings.Repeat("k", i+8), ifm, c.body); r.Code != http.StatusNotFound {
			t.Errorf("%s on a group conversation = %d %s, want 404", c.op, r.Code, r.Raw)
		}
	}
	var kind *string
	var after int
	if err := e.seed.QueryRow(e.ctx, `SELECT control_kind, control_version FROM conversations WHERE id=$1`, gconv).Scan(&kind, &after); err != nil {
		t.Fatal(err)
	}
	if kind != nil || after != before {
		t.Errorf("a group conversation was touched by an application: control_kind=%v version %d -> %d", kind, before, after)
	}
	if n := e.count(`SELECT count(*) FROM outbox_events WHERE tenant_id=$1 AND event_type LIKE 'job.channel.send%'`, tn); n != 0 {
		t.Errorf("a delivery job was queued for a group conversation: %d", n)
	}
	if n := e.count(`SELECT count(*) FROM messages WHERE conversation_id=$1 AND direction='outbound'`, gconv); n != 0 {
		t.Errorf("an application wrote %d message(s) into a group conversation", n)
	}

	// second barrier, in the database (000209/000212): even a write that skipped the handler is refused for an application's row
	_, err := e.seed.Exec(e.ctx, `INSERT INTO messages (tenant_id, conversation_id, channel_connection_id, direction, body, status, sent_by_installation_id)
	        VALUES ($1,$2,$3,'outbound','forjada','queued',$4)`, tn, gconv, conn, app.Installation.ID)
	if err == nil || !strings.Contains(err.Error(), "42501") {
		t.Errorf("an application's outbound row in a group conversation was accepted by the database: %v", err)
	}

	// the journal tells nothing about it
	e.sequence()
	for _, ev := range e.allEvents(tok, 0) {
		if ev.ConversationID != nil && *ev.ConversationID == gconv {
			t.Errorf("the journal carries a fact of a group conversation: %s", ev.Type)
		}
	}

	// the read surface of groups still shows the message, by name only (no provider id of the participant, no phone-shaped text)
	code, raw, _ := e.callExt(http.MethodGet, "/api/v1/external/groups/"+g.String()+"/messages", tok, nil)
	if code != http.StatusOK || !strings.Contains(string(raw), "link caiu no POP-3") {
		t.Fatalf("group messages = %d %s", code, raw)
	}
	pcode, praw, _ := e.callExt(http.MethodGet, "/api/v1/external/groups/"+g.String()+"/participants", tok, nil)
	if pcode != http.StatusOK || !strings.Contains(string(praw), "Alice") {
		t.Fatalf("participants = %d %s", pcode, praw)
	}
	gcode, graw, _ := e.callExt(http.MethodGet, "/api/v1/external/groups", tok, nil)
	if gcode != http.StatusOK || !strings.Contains(string(graw), "Equipe NOC") {
		t.Fatalf("groups = %d %s", gcode, graw)
	}
	for _, body := range []string{string(raw), string(praw), string(graw)} {
		if strings.Contains(body, extID) || strings.Contains(body, "@lid") || strings.Contains(body, "@s.whatsapp.net") || strings.Contains(body, "@g.us") {
			t.Errorf("a provider id leaked through the group read surface: %s", body)
		}
	}
	// and no explicit "kind"/"is_group" is needed on a conversation: a group is never one (the CRM must not guess from a suffix)
	_, listRaw, _ := e.callExt(http.MethodGet, "/api/v1/external/conversations?status=all", tok, nil)
	if strings.Contains(string(listRaw), "is_group") || strings.Contains(string(listRaw), "@g.us") {
		t.Errorf("a conversation carries a group marker: %s", listRaw)
	}
}

// The report the CRM received in October described three payloads that the API does not have. All of them must be REFUSED, never silently
// understood as something else — above all a "private" message must never become a real one — and the refusal must leave nothing behind.
func TestCRMBidirPayloadsFromTheOctoberReportAreRefusedAndNeverBecomeAMessage(t *testing.T) {
	e := newEnv(t)
	tn, admin, app, conv, conn := e.writeEnv()
	tok := app.Credential.Token
	full := e.install(admin, tn, "Gateway", startScopes...)
	e.message(tn, conv, "inbound", "oi", "received", time.Minute, nil)
	claim := e.cmd(tok, conv, "claim", "bidir-claim-001", "", nil)
	v := claim.Doc.Control.Version

	// 1. "visibility":"private" / "private":true on POST .../messages (the report says note = messages + visibility; the contract says POST .../notes)
	for i, body := range []map[string]any{
		{"text": "nota interna", "visibility": "private"},
		{"text": "nota interna", "private": true},
	} {
		r := e.cmd(tok, conv, "messages", "bidir-priv-0000"+string(rune('1'+i)), match(v), body)
		if r.Code != http.StatusUnprocessableEntity || r.Doc.Code != "invalid_request" {
			t.Errorf("messages with %v = %d %s, want 422 invalid_request", body, r.Code, r.Raw)
		}
	}
	if n := e.count(`SELECT count(*) FROM messages WHERE conversation_id=$1 AND direction='outbound'`, conv); n != 0 {
		t.Fatalf("a refused 'private' message left %d outbound row(s)", n)
	}
	if n := e.count(`SELECT count(*) FROM outbox_events WHERE tenant_id=$1 AND event_type LIKE 'job.channel.send%'`, tn); n != 0 {
		t.Fatalf("a refused 'private' message left %d delivery job(s)", n)
	}

	// 2. template by name/language/components (the report) instead of the id the catalog returns
	r := e.cmd(tok, conv, "messages", "bidir-tpl-00001", match(v), map[string]any{"template": map[string]any{"name": "alerta_rede_fora", "language": "pt_BR", "components": []any{}}})
	if r.Code != http.StatusUnprocessableEntity {
		t.Errorf("template by name = %d %s, want 422", r.Code, r.Raw)
	}
	s := e.start(full.Credential.Token, "bidir-start-0001", map[string]any{"phone_e164": "+5592999991001", "channel_id": conn.String(),
		"message": map[string]any{"template": map[string]any{"name": "alerta_rede_fora", "language": "pt_BR", "components": []any{}}}})
	if s.Code != http.StatusUnprocessableEntity {
		t.Errorf("start with a template by name = %d %s, want 422", s.Code, s.Raw)
	}
	if n := e.count(`SELECT count(*) FROM contacts WHERE tenant_id=$1 AND phone_e164='+5592999991001'`, tn); n != 0 {
		t.Errorf("a refused start created a contact")
	}

	// 3. the start command's own input rules: E.164, Idempotency-Key, unknown fields, a second object
	for name, c := range map[string]struct {
		key  string
		body any
		want int
	}{
		"no plus":      {"bidir-e164-0001", map[string]any{"phone_e164": "5592999991002"}, 422},
		"letters":      {"bidir-e164-0002", map[string]any{"phone_e164": "+55 92 99999-1003"}, 422},
		"too short":    {"bidir-e164-0003", map[string]any{"phone_e164": "+12"}, 422},
		"no key":       {"", map[string]any{"phone_e164": "+5592999991004"}, 400},
		"short key":    {"abc", map[string]any{"phone_e164": "+5592999991004"}, 400},
		"unknown":      {"bidir-e164-0004", map[string]any{"phone_e164": "+5592999991005", "template_name": "x"}, 422},
		"both payload": {"bidir-e164-0005", map[string]any{"phone_e164": "+5592999991006", "message": map[string]any{"text": "a", "template": map[string]any{"id": uuid.New()}}}, 422},
	} {
		if r := e.start(full.Credential.Token, c.key, c.body); r.Code != c.want {
			t.Errorf("start %s = %d %s, want %d", name, r.Code, r.Raw, c.want)
		}
	}
	if n := e.count(`SELECT count(*) FROM contacts WHERE tenant_id=$1 AND phone_e164 LIKE '+559299999100%'`, tn); n != 0 {
		t.Errorf("a refused start created %d contact(s)", n)
	}
}

// ADR-0050 + the Meta rule, in ONE call: a brand-new conversation has no inbound message, so free text is outside the 24 h window and is refused
// 422 window_closed — and the refusal rolls the whole call back (no conversation, no contact, no job), so a retry with a template starts clean.
// On a line with no window rule (WAHA) the same text is accepted: the window is the provider's rule, not the endpoint's.
func TestCRMBidirStartWithTextOutsideTheWindowIsRefusedAtomicallyAndWahaHasNoWindow(t *testing.T) {
	e := newEnv(t)
	e.writeAPI()
	tn := e.tenant()
	admin := e.member(tn, "tenant_admin")
	app := e.install(admin, tn, "Gateway", startScopes...)
	tok := app.Credential.Token
	meta := uuid.New()
	e.exec(`INSERT INTO channel_connections(id,tenant_id,channel,provider,provider_kind,external_number_id,status,capabilities) VALUES($1,$2,'whatsapp','meta_cloud','official',$3,'active','["text"]'::jsonb)`, meta, tn, "m-"+meta.String())
	tpl := uuid.New()
	e.exec(`INSERT INTO channel_message_templates(id,tenant_id,connection_id,name,language,category,status,body_text,variable_count,sendable) VALUES($1,$2,$3,'alerta','pt_BR','UTILITY','APPROVED','Alerta: {{1}}.',1,true)`, tpl, tn, meta)
	phone := "+5592999992001"

	r := e.start(tok, "bidir-win-000001", map[string]any{"phone_e164": phone, "channel_id": meta.String(), "message": map[string]any{"text": "CPU 95%"}})
	if r.Code != http.StatusUnprocessableEntity || r.Doc.Code != "window_closed" {
		t.Fatalf("text on a new Meta conversation = %d %s, want 422 window_closed", r.Code, r.Raw)
	}
	if n := e.count(`SELECT count(*) FROM contacts WHERE tenant_id=$1 AND phone_e164=$2`, tn, phone); n != 0 {
		t.Errorf("window_closed left a contact behind (%d)", n)
	}
	if n := e.count(`SELECT count(*) FROM conversations WHERE tenant_id=$1`, tn); n != 0 {
		t.Errorf("window_closed left %d conversation(s) behind", n)
	}
	if n := e.count(`SELECT count(*) FROM outbox_events WHERE tenant_id=$1`, tn); n != 0 {
		t.Errorf("window_closed left %d job(s) behind", n)
	}
	// the same alert with the approved template goes through on the same phone
	ok := e.start(tok, "bidir-win-000002", map[string]any{"phone_e164": phone, "channel_id": meta.String(), "message": map[string]any{"template": map[string]any{"id": tpl, "params": []string{"CPU 95%"}}}})
	if ok.Code != http.StatusCreated || ok.Doc.Delivery != "queued" {
		t.Fatalf("template start = %d %s", ok.Code, ok.Raw)
	}

	// a template that is not approved/sendable, or that belongs to another line, is refused (and nothing is created)
	pend := uuid.New()
	e.exec(`INSERT INTO channel_message_templates(id,tenant_id,connection_id,name,language,category,status,body_text,variable_count,sendable) VALUES($1,$2,$3,'pendente','pt_BR','UTILITY','PENDING','x',0,true)`, pend, tn, meta)
	if r := e.start(tok, "bidir-win-000003", map[string]any{"phone_e164": "+5592999992002", "channel_id": meta.String(), "message": map[string]any{"template": map[string]any{"id": pend}}}); r.Code != http.StatusUnprocessableEntity || r.Doc.Code != "invalid_template" {
		t.Errorf("unapproved template = %d %s, want 422 invalid_template", r.Code, r.Raw)
	}
	if n := e.count(`SELECT count(*) FROM contacts WHERE tenant_id=$1 AND phone_e164='+5592999992002'`, tn); n != 0 {
		t.Errorf("a refused template left a contact behind")
	}

	// WAHA: no window rule, text goes; a template is not a thing there
	tb := e.tenant()
	adminB := e.member(tb, "tenant_admin")
	appB := e.install(adminB, tb, "Gateway WAHA", startScopes...)
	waha := e.connection(tb)
	w := e.start(appB.Credential.Token, "bidir-win-000004", map[string]any{"phone_e164": phone, "channel_id": waha.String(), "message": map[string]any{"text": "CPU 95%"}})
	if w.Code != http.StatusCreated || w.Doc.Delivery != "queued" || w.Doc.MessageID == nil {
		t.Errorf("text on a WAHA line = %d %s, want 201 queued", w.Code, w.Raw)
	}
}

// ADR-0050 reuse half, fixed (was a KNOWN GAP of the October review): FindOpenConversation looks a phone up WITHOUT the visibility rule every other
// door of the external API uses (queue/line allow-list, contact classified internal or spam). An installation limited to queue A that asks for the
// phone of a contact whose open conversation sits in queue B used to get that conversation's id and control state back (200, or 409 not_holder /
// held_by_other when it named a message), instead of the uniform "not yours".
// The unique index conversations_open_contact_channel_uq makes "create another one" impossible, so the answer is a refusal: `409 held_by_other`,
// the very document a visible conversation held by someone else gets, with no ETag and no id of the conversation. A conversation this installation
// itself holds stays reusable even when it is outside its view (it created it; the ids are already its own).
func TestCRMBidirStartNeverReusesAConversationOutsideTheInstallationsView(t *testing.T) {
	e := newEnv(t)
	e.writeAPI()
	tn := e.tenant()
	admin := e.member(tn, "tenant_admin")
	conn := e.connection(tn)
	qA, qB := e.queue(tn), e.queue(tn)
	code, body := e.admin(admin, tn, http.MethodPost, "", map[string]any{"name": "limitada", "scopes": startScopes, "queue_ids": []string{qA.String()}, "rate_limit_per_min": 6000})
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, body)
	}
	var lim created
	_ = json.Unmarshal(body, &lim)
	phoneOf := func(contact uuid.UUID) string {
		var p string
		if err := e.seed.QueryRow(e.ctx, `SELECT phone_e164 FROM contacts WHERE id=$1`, contact).Scan(&p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	refused := func(what string, r startResp, conv uuid.UUID) {
		t.Helper()
		if r.Code != http.StatusConflict || r.Doc.Code != "held_by_other" {
			t.Errorf("%s = %d %s, want 409 held_by_other", what, r.Code, r.Raw)
		}
		if bytes.Contains(r.Raw, []byte(conv.String())) || r.Doc.ConversationID != uuid.Nil || r.Doc.ContactID != uuid.Nil {
			t.Errorf("%s names the conversation or the contact: %s", what, r.Raw)
		}
	}

	// (a) the conversation sits in a queue the installation may not use
	convB, contactB := e.conv(tn, convOpts{conn: &conn, queue: &qB})
	refused("start for a contact living in a queue outside the allow-list", e.start(lim.Credential.Token, "bidir-gap-000001", map[string]any{"phone_e164": phoneOf(contactB)}), convB)
	// the very same conversation is invisible through every other door
	if code, _, _ := e.callExt(http.MethodGet, "/api/v1/external/conversations/"+convB.String(), lim.Credential.Token, nil); code != http.StatusNotFound {
		t.Errorf("GET of that conversation = %d, want 404", code)
	}

	// (b) the contact is classified internal (staff/partner): the external API never shows it
	convI, contactI := e.conv(tn, convOpts{conn: &conn, queue: &qA, contactKind: "internal"})
	if code, _, _ := e.callExt(http.MethodGet, "/api/v1/external/conversations/"+convI.String(), lim.Credential.Token, nil); code != http.StatusNotFound {
		t.Errorf("GET of an internal contact's conversation = %d, want 404", code)
	}
	refused("start for an internal contact", e.start(lim.Credential.Token, "bidir-gap-000002", map[string]any{"phone_e164": phoneOf(contactI)}), convI)

	// (c) a message toward that conversation: the same refusal, and nothing is queued
	refused("start with a message toward that conversation", e.start(lim.Credential.Token, "bidir-gap-000003", map[string]any{"phone_e164": phoneOf(contactB), "message": map[string]any{"text": "oi"}}), convB)
	if n := e.count(`SELECT count(*) FROM outbox_events WHERE tenant_id=$1`, tn); n != 0 {
		t.Errorf("a job was queued: %d", n)
	}

	// (d) the answer does not depend on what the invisible conversation is like (free, or held by a person): same status, same code, no ETag
	e.exec(`UPDATE conversations SET control_kind='tenant_user', control_holder_id=$2, control_version=control_version+1, control_since=now(), control_origin='workspace' WHERE id=$1`, convB, e.member(tn, "tenant_agent"))
	r := e.start(lim.Credential.Token, "bidir-gap-000004", map[string]any{"phone_e164": phoneOf(contactB)})
	refused("start toward an invisible conversation held by a person", r, convB)

	// (e) what this installation holds itself stays reusable even if the contact is classified internal: it made it, the ids are its own
	e.n++
	phone := fmt.Sprintf("+5592955%06d", e.n)
	e.exec(`INSERT INTO contacts(id,tenant_id,display_name,phone_e164,kind,internal_role) VALUES($1,$2,'Equipe',$3,'internal','partner')`, uuid.New(), tn, phone)
	first := e.start(lim.Credential.Token, "bidir-gap-000005", map[string]any{"phone_e164": phone, "queue_id": qA, "channel_id": conn})
	if first.Code != http.StatusCreated || !first.Doc.Created {
		t.Fatalf("start for a phone with no conversation = %d %s", first.Code, first.Raw)
	}
	again := e.start(lim.Credential.Token, "bidir-gap-000006", map[string]any{"phone_e164": phone, "queue_id": qA, "channel_id": conn})
	if again.Code != http.StatusOK || again.Doc.ConversationID != first.Doc.ConversationID || again.Doc.Created {
		t.Errorf("start again for a conversation this installation holds = %d %s, want 200 with the same conversation", again.Code, again.Raw)
	}
}

// ADR-0053 §4 says a private note is intercalated in the feed WITH its flag. The list preview (OMNIRA_API_PENDENCIAS_CRM.md §3.3) is the same
// message seen through another door, so it must carry the same flag: a CRM that renders last_message as "the last thing said to the customer" would
// otherwise show an internal note as if it had been sent.
func TestCRMBidirListPreviewFlagsAPrivateNoteAsPrivate(t *testing.T) {
	e := newEnv(t)
	tn, _, app, conv, _ := e.writeEnv() // writeEnv leaves one inbound "oi" a minute ago
	tok := app.Credential.Token
	claim := e.cmd(tok, conv, "claim", "bidir-prev-claim1", "", nil)
	if n := e.cmd(tok, conv, "notes", "bidir-prev-note01", match(claim.Doc.Control.Version), map[string]any{"text": "cliente pediu retorno amanhã"}); n.Code != http.StatusCreated {
		t.Fatalf("note = %d %s", n.Code, n.Raw)
	}
	_, raw, _ := e.callExt(http.MethodGet, "/api/v1/external/conversations?status=open", tok, nil)
	var l struct {
		Items []struct {
			ID          uuid.UUID `json:"id"`
			LastMessage *struct {
				Body    string `json:"body"`
				Private bool   `json:"private"`
			} `json:"last_message"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &l); err != nil {
		t.Fatal(err)
	}
	for _, it := range l.Items {
		if it.ID != conv {
			continue
		}
		if it.LastMessage == nil || it.LastMessage.Body != "cliente pediu retorno amanhã" {
			t.Fatalf("preview = %+v, want the note", it.LastMessage)
		}
		if !it.LastMessage.Private {
			t.Errorf("the preview shows an internal note without saying it is private: %s", raw)
		}
		return
	}
	t.Fatalf("conversation %s (tenant %s) not listed: %s", conv, tn, raw)
}
