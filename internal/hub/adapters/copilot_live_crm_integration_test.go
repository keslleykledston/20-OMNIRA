package adapters_test

// Controlled homologation of the Copilot executor against the REAL K3G CRM, on a ticket that exists only for tests (created by OMNIRA for the K3G
// Solutions test company). Never part of the normal suite. It needs, from the environment and never from a file in the repository:
//
//	OMNIRA_CRM_HML_CIPHERTEXT_HEX  the encrypted credential row of the dev connection (hex), OMNIRA_CRM_HML_CREDKEY the key that opens it,
//	OMNIRA_CRM_HML_TICKET          the test ticket id, OMNIRA_CRM_HML_COMPANY_MATCH a fragment of the company name that must match (default "K3G").
//
// Before any write the test READS the ticket and refuses to continue unless it belongs to the test company. Writes are PRIVATE notes only, each carries the
// marker below, nothing is ever deleted, and the number of writes is fixed (one private note through the Copilot, one private note with a synthetic
// attachment through the Workspace follow-up route). The credential is decrypted in memory and never printed.

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	accountsadapters "github.com/omnira/omnira/internal/accounts/adapters"
	aiports "github.com/omnira/omnira/internal/ai/ports"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	channelcrypto "github.com/omnira/omnira/internal/channels/adapters/crypto"
	channelports "github.com/omnira/omnira/internal/channels/ports"
	copilotadapters "github.com/omnira/omnira/internal/copilot/adapters"
	copilotapp "github.com/omnira/omnira/internal/copilot/application"
	mediaadapters "github.com/omnira/omnira/internal/media/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
	"github.com/omnira/omnira/internal/tool/connectors"
)

const hmlMarker = "[OMNIRA COPILOT — HOMOLOGAÇÃO]"

func TestCopilotLiveCRM(t *testing.T) {
	ctHex, credKey, ticket := os.Getenv("OMNIRA_CRM_HML_CIPHERTEXT_HEX"), os.Getenv("OMNIRA_CRM_HML_CREDKEY"), os.Getenv("OMNIRA_CRM_HML_TICKET")
	if ctHex == "" || credKey == "" || ticket == "" {
		t.Skip("CRM homologation environment not set")
	}
	match := strings.ToLower(os.Getenv("OMNIRA_CRM_HML_COMPANY_MATCH"))
	if match == "" {
		match = "k3g"
	}
	w := newWorld(t)
	rep := map[string]any{}
	step := func(k string, v any) { rep[k] = v; t.Logf("%s: %v", k, v) }

	// ---- the credential of the dev connection, decrypted in memory only ----
	keyBytes := []byte(credKey)
	if raw, derr := base64.StdEncoding.DecodeString(credKey); derr == nil && len(raw) == 32 { // OMNIRA_CREDENTIALS_KEY is the base64 of 32 bytes
		keyBytes = raw
	}
	devCipher, err := channelcrypto.NewAESGCM(keyBytes)
	w.must(err)
	ct, err := hex.DecodeString(ctHex)
	w.must(err)
	plain, err := devCipher.Decrypt(ct)
	w.must(err)
	var fields map[string]string
	w.must(json.Unmarshal(plain, &fields))
	if fields["base_url"] == "" || fields["token"] == "" {
		t.Fatal("credential without base_url/token")
	}
	step("credential_shape", "opaque bearer token + base_url (values not recorded)")
	step("base_url_host", hostOf(fields["base_url"]))

	// ---- read-only preflight: authentication, permissions of the key, the test ticket and its company ----
	net := w.testCRMNet()
	httpc, err := net.Client(w.tenant["A"].String(), 30*time.Second)
	w.must(err)
	conn, err := connectors.NewK3GTicketingConnector(connectors.K3GTicketingConfig{BaseURL: fields["base_url"], Token: fields["token"], Client: httpc})
	w.must(err)
	detail, err := conn.GetTicketDetail(context.Background(), ticket)
	if err != nil {
		t.Fatalf("preflight read of the test ticket failed (authentication or permission): %v", connectors.TicketingErrorCodeOf(err))
	}
	step("auth_and_read_ticket", "ok")
	step("ticket", fmt.Sprintf("id=%s company=%q status=%s title=%q", detail.ExternalID, detail.CompanyName, detail.StatusCode, clip(detail.Title, 80)))
	if !strings.Contains(strings.ToLower(detail.CompanyName), match) {
		t.Fatalf("REFUSING TO WRITE: ticket %s belongs to company %q, not the test company (%q)", ticket, detail.CompanyName, match)
	}
	companyID := detail.CompanyID
	timelineBefore := 0
	if detail.Timeline != nil {
		timelineBefore = len(detail.Timeline.Items)
	}
	step("timeline_before", timelineBefore)
	// permission probe: a credential must not read a company it was not meant for; a bogus company is refused or empty, never data
	if page, perr := conn.BrowseTickets(context.Background(), connectors.BrowseFilter{CompanyID: "00000000-0000-0000-0000-000000000000", StatusCodes: []string{"1"}, Page: 1, PageSize: 5}); perr != nil {
		step("probe_unknown_company", "refused: "+string(connectors.TicketingErrorCodeOf(perr)))
	} else {
		step("probe_unknown_company", fmt.Sprintf("answered with %d rows", len(page.Items)))
		if len(page.Items) != 0 {
			t.Errorf("an unknown company returned %d tickets", len(page.Items))
		}
	}

	if os.Getenv("OMNIRA_CRM_HML_WRITE") != "1" {
		t.Skip("preflight only (read-only); set OMNIRA_CRM_HML_WRITE=1 to run the writes")
	}

	// ---- the world: the dev connection re-stored under the test cipher, a conversation linked to the test company and to the test ticket ----
	cipher, err := channelcrypto.NewAESGCM([]byte(erpCipherKey))
	w.must(err)
	connID := uuid.New()
	w.exec(`INSERT INTO channel_connections(id, tenant_id, channel, provider, provider_kind, external_number_id, status, capabilities) VALUES($1,$2,'erp','k3g_crm','official',$3,'active','[]')`,
		connID, w.tenant["A"], "erp-"+connID.String())
	ref, err := channeladapters.NewPostgresCredentialStore(w.owner, cipher).Store(w.ctx, connID, channelports.Credential{Fields: fields})
	w.must(err)
	w.exec(`UPDATE channel_connections SET secret_ref = $2 WHERE id = $1`, connID, ref)
	wa := w.channelConnection("A")
	group := w.waGroup("A", wa, "120363000000000433@g.us", "K3G Solutions - homologação", true)
	acct := w.account("A", detail.CompanyName)
	w.exec(`INSERT INTO account_external_links (tenant_id, account_id, provider, connection_id, external_company_id, source) VALUES ($1,$2,'k3g',$3,$4,'directory_selection')`, w.tenant["A"], acct, connID, companyID)
	w.exec(`UPDATE wa_groups SET account_id = $2 WHERE id = $1`, group, acct)
	conv := uuid.New()
	w.exec(`INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, queue_id) VALUES ($1,$2,$3,$4,'group','K3G Solutions - homologação',$5)`,
		conv, w.tenant["A"], group, wa, w.queue1["A"])
	w.exec(`INSERT INTO messages (tenant_id, conversation_id, direction, body, status) VALUES ($1,$2,'inbound',$3,'received')`, w.tenant["A"], conv, hmlMarker+" mensagem sintética")
	agent := w.tenantMember("A", "tenant_agent", "active")
	w.exec(`UPDATE conversations SET assigned_to_user_id = $2, status = 'open' WHERE id = $1`, conv, agent)
	w.exec(`INSERT INTO tickets (tenant_id, conversation_id, status, subject) VALUES ($1,$2,'open','')`, w.tenant["A"], conv)
	w.exec(`UPDATE tickets SET provider='k3g', external_ticket_id=$2, external_status=$3, sync_status='synced', last_synced_at=now() WHERE conversation_id=$1`, conv, ticket, detail.StatusCode)

	perms := channeladapters.NewPostgresPermissionChecker(w.app)
	authorizer := ticketsadapters.NewConversationAuthorizer(w.app)
	local := ticketsadapters.NewLocalTicketStore(w.app)
	audit := auditadapters.NewPostgresAuditEventRepository(w.app)
	resolver := ticketsadapters.NewK3GTicketingRuntimeResolver(w.app, channeladapters.NewPostgresChannelConnectionRepository(w.app), channeladapters.NewPostgresCredentialStore(w.app, cipher)).WithNet(net)
	root := t.TempDir()
	store, err := mediaadapters.NewFileStore(root)
	w.must(err)
	create := ticketsapplication.NewService(perms, authorizer, ticketsadapters.NewAttemptStore(w.app), local, resolver).
		WithAccounts(accountsadapters.NewTicketAccountResolver(w.app)).WithCompanyScope(local)
	status := ticketsapplication.NewUpdateExternalTicketStatusService(perms, authorizer, ticketsadapters.NewStatusMutationAttemptStore(w.app), local, resolver)
	follow := ticketsapplication.NewAddExternalTicketFollowupService(perms, authorizer, ticketsadapters.NewNoteAttemptStore(w.app), ticketsadapters.NewFollowupFileStore(w.app),
		ticketsadapters.NewFollowupMedia(w.app, mediaadapters.NewReader(w.app, store)), local, resolver, audit)
	browse := ticketsapplication.NewCRMBrowseService(perms, authorizer, local, resolver)
	chat := &scriptChat{}
	svc := copilotapp.NewService(copilotadapters.NewStore(w.app), copilotadapters.NewBackend(w.app, browse), chat, true, 600).
		WithExecutor(copilotadapters.NewExecutor(w.app, local, create, status, follow))
	h := copilotadapters.NewHandler(w.app, svc, audit)
	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(w.app), tenancyadapters.NewPostgresTenantRepository(w.app))
	session := tenancyadapters.AuthorizationMiddleware(w.app, authz)
	mux := http.NewServeMux()
	h.Routes(mux, func(fn http.HandlerFunc) http.Handler { return session(fn) })
	api := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{UserID: agent}))
		mux.ServeHTTP(rw, r)
	})
	base := "/api/v1/tenants/" + w.tenant["A"].String() + "/conversations/" + conv.String() + "/copilot"
	do := func(method, path, body string) (int, map[string]any, string) {
		req := httptest.NewRequest(method, base+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		var m map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
		return rec.Code, m, rec.Body.String()
	}
	timeline := func() []connectors.TimelineItem {
		d, err := conn.GetTicketDetail(context.Background(), ticket)
		if err != nil || d.Timeline == nil {
			t.Fatalf("timeline unreadable: %v", err)
		}
		return d.Timeline.Items
	}
	count := func(tag string) (n int, private *bool, id string, attachments int) {
		for _, it := range timeline() {
			if strings.Contains(it.Content, tag) {
				n++
				private, id, attachments = it.Private, it.ID, len(it.Attachments)
			}
		}
		return
	}

	// ---- 1. Copilot proposal -> human confirmation -> ONE private note in the CRM ----
	tag := "run-" + strings.ToUpper(uuid.NewString()[:8])
	noteText := hmlMarker + " Nota PRIVADA de teste do executor do Copiloto (" + tag + "). Nenhuma ação é necessária."
	chat.replies = []aiports.ChatResponse{
		{Calls: []aiports.ToolCall{tcall("propose_ticket_followup", mustJSON(map[string]any{"external_ticket_id": ticket, "text": noteText, "private": true}))}},
		{Text: "Preparei o follow-up privado."},
	}
	code, m, b := do("POST", "/messages", `{"text":"prepare o follow-up privado de teste","client_request_id":"hml-crm-ask-0001"}`)
	props, _ := m["proposals"].([]any)
	if code != 200 || len(props) != 1 {
		t.Fatalf("propose: %d %s", code, b)
	}
	prop := props[0].(map[string]any)
	if n, _, _, _ := count(tag); n != 0 {
		t.Fatal("a proposal must not write to the CRM")
	}
	step("proposal_state", prop["state"])
	code, m, b = do("POST", "/proposals/"+prop["id"].(string)+"/confirm", fmt.Sprintf(`{"payload_hash":%q,"client_request_id":"hml-crm-conf-0001"}`, prop["payload_hash"]))
	if code != 200 || m["proposal"].(map[string]any)["state"] != "done" {
		t.Fatalf("confirm: %d %s", code, b)
	}
	n1, priv, fid, _ := count(tag)
	step("crm_note_count_after_confirm", n1)
	if n1 != 1 || priv == nil || !*priv {
		t.Fatalf("the CRM must hold exactly ONE PRIVATE note (count=%d private=%v)", n1, priv)
	}
	step("crm_note_is_private", true)
	step("crm_followup_id_present", fid != "")
	attemptRow := w.ownerOne(`SELECT state || ':' || COALESCE(external_followup_id,'') FROM ticket_external_note_attempts WHERE idempotency_key LIKE 'copilot:%' ORDER BY created_at DESC LIMIT 1`)
	step("attempt_row", strings.HasPrefix(attemptRow, "confirmed_success:") && strings.TrimPrefix(attemptRow, "confirmed_success:") == fid)
	if !strings.HasPrefix(attemptRow, "confirmed_success:") || strings.TrimPrefix(attemptRow, "confirmed_success:") == "" {
		t.Errorf("the follow-up id was not persisted: %q", attemptRow)
	}

	// ---- 2. duplicate prevention: the same proposal cannot write again; the same text is a NEW proposal only by a new human confirmation ----
	if code, _, b := do("POST", "/proposals/"+prop["id"].(string)+"/confirm", fmt.Sprintf(`{"payload_hash":%q,"client_request_id":"hml-crm-conf-0002"}`, prop["payload_hash"])); code != 409 {
		t.Fatalf("second confirmation: %d %s", code, b)
	}
	if n, _, _, _ := count(tag); n != 1 {
		t.Fatalf("duplicate in the CRM after a second confirmation: %d", n)
	}
	step("duplicate_prevented_after_second_confirm", true)

	// ---- 3. audit and no outward message ----
	step("audit_confirm_events", w.n(agent, `SELECT count(*) FROM audit_events WHERE action = 'copilot.proposal_confirm'`))
	step("outbound_messages_created", w.n(agent, `SELECT count(*) FROM messages WHERE conversation_id = $1 AND direction = 'outbound'`, conv))
	if w.n(agent, `SELECT count(*) FROM messages WHERE conversation_id = $1 AND direction = 'outbound'`, conv) != 0 {
		t.Error("a private note must never create a message to the customer")
	}

	// ---- 4. private note WITH a synthetic attachment, through the Workspace follow-up route the executor also uses ----
	fu := w.followupAPI(t, root)
	msg, _ := w.mediaMessage(t, root, "A", conv, "clean", "image/png", fileBytes("hml", 200), false)
	tag2 := "run-" + strings.ToUpper(uuid.NewString()[:8])
	body, _ := json.Marshal(map[string]any{"content": hmlMarker + " Nota PRIVADA com anexo sintético (" + tag2 + ").", "private": true, "message_ids": []uuid.UUID{}, "attachment_ids": []uuid.UUID{msg}})
	urlFU := "/api/v1/tenants/" + w.tenant["A"].String() + "/conversations/" + conv.String() + "/ticket/followup"
	code2, b2 := w.followupDo(fu, "POST", urlFU, string(body), agent, "", "Idempotency-Key", "hml-crm-att-0001")
	if code2 != 200 {
		t.Fatalf("follow-up with attachment: %d %s", code2, b2)
	}
	n2, priv2, _, atts := count(tag2)
	step("attachment_note_count", n2)
	step("attachment_listed_in_crm_timeline", atts)
	if n2 != 1 || priv2 == nil || !*priv2 {
		t.Fatalf("attachment note: count=%d private=%v", n2, priv2)
	}
	if code3, b3 := w.followupDo(fu, "POST", urlFU, string(body), agent, "", "Idempotency-Key", "hml-crm-att-0001"); code3 != 200 || !strings.Contains(b3, `"replayed":true`) {
		t.Errorf("replay of the same click: %d %s", code3, b3)
	}
	if n, _, _, _ := count(tag2); n != 1 {
		t.Fatalf("duplicate attachment note after a replay: %d", n)
	}
	step("attachment_replay_no_duplicate", true)
	step("attachment_attempt_row", w.ownerOne(`SELECT state || ':files=' || attachment_count::text FROM ticket_external_note_attempts WHERE idempotency_key = 'hml-crm-att-0001'`))

	step("timeline_after", len(timeline()))
	if out := os.Getenv("OMNIRA_CRM_HML_OUT"); out != "" {
		bb, _ := json.MarshalIndent(rep, "", "  ")
		w.must(os.WriteFile(out, bb, 0o600))
	}
}

func hostOf(raw string) string {
	raw = strings.TrimPrefix(strings.TrimPrefix(raw, "https://"), "http://")
	if i := strings.IndexAny(raw, "/:"); i >= 0 {
		raw = raw[:i]
	}
	return raw
}

func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }
