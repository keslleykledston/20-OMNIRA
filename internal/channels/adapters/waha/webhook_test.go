package waha_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/channels/adapters/waha"
	"github.com/omnira/omnira/internal/channels/domain"
	"github.com/omnira/omnira/internal/channels/ports"
)

type credentialStore struct {
	credential ports.Credential
	err        error
}

func (s credentialStore) Store(context.Context, uuid.UUID, ports.Credential) (string, error) {
	return "", nil
}
func (s credentialStore) Resolve(context.Context, string) (ports.Credential, error) {
	return s.credential, s.err
}
func (s credentialStore) Rotate(context.Context, string, ports.Credential) error { return nil }

type wahaResolver struct {
	conn *domain.ChannelConnection
	err  error
}

type webhookEventStore struct {
	duplicate bool
	keys      []string
}

type webhookIntake struct {
	calls     int
	message   *domain.InboundMessage
	status    *domain.DeliveryStatusUpdate
	duplicate bool
	err       error
}

func (i *webhookIntake) ProcessWebhook(_ context.Context, _ domain.ChannelConnection, _, _ string, _ string, message *domain.InboundMessage, status *domain.DeliveryStatusUpdate) (bool, error) {
	i.calls++
	i.message = message
	i.status = status
	duplicate := i.duplicate
	i.duplicate = true
	return duplicate, i.err
}

func TestWebhookHandlerNormalizesAckForIntake(t *testing.T) {
	conn := webhookConnection()
	conn.SecretRef = "credential-a"
	intake := &webhookIntake{}
	handler := waha.NewWebhookHandler(newProvider(t, "hmac-secret"), wahaResolver{conn: &conn}).UseIntake(intake)
	body := []byte(`{"id":"evt-ack","event":"message.ack","session":"` + sessionName(conn) + `","payload":{"id":"msg-out","ackName":"DEVICE","timestamp":1710000000}}`)
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, signedRequest("/webhooks/v1/whatsapp/waha/"+conn.ID.String(), body, "hmac-secret"))
	if res.Code != http.StatusOK || intake.status == nil || intake.status.State != domain.DeliveryStateDelivered {
		t.Fatalf("ack not normalized: code=%d status=%+v", res.Code, intake.status)
	}
}

func (s *webhookEventStore) MarkReceived(_ context.Context, _ domain.ChannelConnection, eventID, eventType, digest string) (bool, error) {
	s.keys = append(s.keys, eventID+":"+eventType+":"+digest)
	duplicate := s.duplicate
	s.duplicate = true
	return duplicate, nil
}

func (r wahaResolver) ResolveWahaConnection(context.Context, string) (*domain.ChannelConnection, error) {
	return r.conn, r.err
}

func TestVerifyWebhookUsesSHA512RawBody(t *testing.T) {
	conn := webhookConnection()
	conn.SecretRef = "credential-a"
	body := []byte(`{"event":"message.any","session":"omnira_ignored"}`)
	provider := newProvider(t, "hmac-secret")
	sig := hmacSignature(body, "hmac-secret")
	req := ports.WebhookVerificationRequest{Body: body, Headers: map[string]string{
		"X-Webhook-Hmac": sig, "X-Webhook-Hmac-Algorithm": "sha512",
	}}
	if err := provider.VerifyWebhook(context.Background(), conn, req); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []ports.WebhookVerificationRequest{
		{Body: body, Headers: map[string]string{"X-Webhook-Hmac": "", "X-Webhook-Hmac-Algorithm": "sha512"}},
		{Body: body, Headers: map[string]string{"X-Webhook-Hmac": sig, "X-Webhook-Hmac-Algorithm": "sha256"}},
		{Body: []byte("changed"), Headers: map[string]string{"X-Webhook-Hmac": sig, "X-Webhook-Hmac-Algorithm": "sha512"}},
	} {
		if err := provider.VerifyWebhook(context.Background(), conn, tc); !errors.Is(err, waha.ErrInvalidWebhookSignature) {
			t.Fatalf("invalid webhook accepted: %v", err)
		}
	}
}

func TestParseInboundCanonicalizesMessageAndRejectsProviderEcho(t *testing.T) {
	conn := webhookConnection()
	provider := newProvider(t, "secret")
	body := []byte(`{"id":"evt-1","event":"message.any","session":"` + sessionName(conn) + `","payload":{"id":"msg-1","timestamp":1710000000.25,"from":"5511999999999@c.us","fromMe":false,"body":"oi","hasMedia":true,"media":{"url":"http://waha/api/file","mimetype":"image/jpeg"}}}`)
	parsed, err := provider.ParseWebhook(conn, body)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.EventID != "evt-1" || parsed.Message == nil {
		t.Fatalf("unexpected parsed event: %+v", parsed)
	}
	if parsed.Message.ProviderMessageID != "msg-1" || parsed.Message.FromE164 != "+5511999999999" || parsed.Message.Text != "oi" {
		t.Fatalf("unexpected canonical message: %+v", parsed.Message)
	}
	if parsed.Message.Media == nil || parsed.Message.Media.Kind != domain.MediaKindImage {
		t.Fatalf("media not normalized: %+v", parsed.Message.Media)
	}

	echo := strings.Replace(string(body), `"fromMe":false`, `"fromMe":true`, 1)
	_, err = provider.ParseWebhook(conn, []byte(echo))
	if !errors.Is(err, waha.ErrIgnoredWebhookMessage) {
		t.Fatalf("provider echo not ignored: %v", err)
	}
}

// O WhatsApp entrega remetentes como "@lid" (Linked ID), um identificador
// opaco que não é telefone. O número real vem em _data.Info.SenderAlt e é ele
// que deve virar o E.164 do contato — caso contrário a mensagem é recusada
// (observado em produção 2026-09-20: 400 "malformed webhook") ou, pior, o
// contato nasceria com uma identidade falsa derivada do LID.
func TestParseInboundResolvesLinkedIDSenderFromSenderAlt(t *testing.T) {
	conn := webhookConnection()
	provider := newProvider(t, "secret")
	body := []byte(`{"id":"evt-lid","event":"message.any","session":"` + sessionName(conn) + `","payload":{"id":"false_175222334484588@lid_2A6E","timestamp":1710000000,"from":"175222334484588@lid","fromMe":false,"body":"oi","hasMedia":false,"_data":{"Info":{"SenderAlt":"559291740090@s.whatsapp.net"}}}}`)
	parsed, err := provider.ParseWebhook(conn, body)
	if err != nil {
		t.Fatalf("lid sender rejected: %v", err)
	}
	if parsed.Message == nil {
		t.Fatal("no message parsed")
	}
	if parsed.Message.FromE164 != "+559291740090" {
		t.Fatalf("sender not resolved from SenderAlt: %q", parsed.Message.FromE164)
	}
	// O LID nunca pode virar telefone: seria um contato com identidade falsa.
	if strings.Contains(parsed.Message.FromE164, "175222334484588") {
		t.Fatalf("opaque LID leaked into E.164: %q", parsed.Message.FromE164)
	}

	// Sem SenderAlt não há número confiável: o LID segue só como participante (a ingestão resolve por um participante já
	// ligado a um contato, ou não ingere), nunca como telefone.
	noAlt := `{"id":"evt-lid2","event":"message.any","session":"` + sessionName(conn) + `","payload":{"id":"m2","timestamp":1710000000,"from":"175222334484588@lid","fromMe":false,"body":"oi"}}`
	if p, err := provider.ParseWebhook(conn, []byte(noAlt)); err != nil || p.Message == nil || p.Message.FromE164 != "" || p.Message.ParticipantID != "175222334484588@lid" {
		t.Fatalf("lid without SenderAlt must carry the LID as participant and no phone: %+v err=%v", p.Message, err)
	}
}

// Mensagem de grupo: `from` é o JID do GRUPO (@g.us), nunca o de um indivíduo — tratá-lo como
// remetente sempre falhou em normalizeSender e virava um 400 retentado até 15x pelo WAHA (medido em
// 2026-09-21: 176 de 196 eventos distintos em 40 minutos). Desde o ADR-0015 o grupo tem ramo próprio:
// a mensagem sai como InboundGroupMessage (autor = participante), nunca como contato 1:1, e qualquer
// coisa que não dê para aproveitar é "não suportado" (202, sem retry), jamais "malformado" (400).
func TestParseWebhookReadsGroupMessagesOnTheirOwnBranch(t *testing.T) {
	conn := webhookConnection()
	provider := newProvider(t, "secret")
	env := func(payload string) []byte {
		return []byte(`{"id":"evt-grp","event":"message.any","session":"` + sessionName(conn) + `","payload":` + payload + `}`)
	}

	parsed, err := provider.ParseWebhook(conn, env(`{"id":"grp-1","timestamp":1710000000,"from":"120363428576999954@g.us","fromMe":false,"body":"certo","participant":"138122474053653@lid","_data":{"Info":{"PushName":"  Rafael\n K3G "}}}`))
	g := parsed.Group
	if err != nil || g == nil || parsed.Message != nil {
		t.Fatalf("group message must parse as a group message and never as a 1:1 one: %+v err=%v", parsed, err)
	}
	if g.GroupJID != "120363428576999954@g.us" || g.AuthorJID != "138122474053653@lid" || g.AuthorName != "Rafael K3G" ||
		g.Text != "certo" || g.Type != "text" || g.FromMe || g.ProviderMessageID != "grp-1" || g.SentAt.Unix() != 1710000000 {
		t.Fatalf("unexpected group message: %+v", g)
	}
	if parsed.DeduplicationKey != "grp-1" {
		t.Fatalf("dedup key = %q", parsed.DeduplicationKey)
	}

	// Our own message in the group is read too (the linked phone writes there), labelled "Você".
	mine, err := provider.ParseWebhook(conn, env(`{"id":"grp-2","timestamp":1710000001,"from":"120363428576999954@g.us","fromMe":true,"body":"ok"}`))
	if err != nil || mine.Group == nil || !mine.Group.FromMe || mine.Group.AuthorName != "Você" {
		t.Fatalf("own group message: %+v err=%v", mine.Group, err)
	}

	// Media without text is kept as a typed placeholder (no media is downloaded in this phase).
	media, err := provider.ParseWebhook(conn, env(`{"id":"grp-3","timestamp":1710000002,"from":"120363428576999954@g.us","fromMe":false,"hasMedia":true,"participant":"138122474053653@lid","media":{"mimetype":"image/jpeg","url":"http://waha/x"}}`))
	if err != nil || media.Group == nil || media.Group.Type != "image" || media.Group.Text != "" {
		t.Fatalf("group media: %+v err=%v", media.Group, err)
	}

	// An author id that is not an opaque WhatsApp address is dropped, not stored; huge bodies are capped.
	odd, err := provider.ParseWebhook(conn, env(`{"id":"grp-4","timestamp":1710000003,"from":"120363428576999954@g.us","fromMe":false,"body":"`+strings.Repeat("x", 9000)+`","participant":"<script>@evil"}`))
	if err != nil || odd.Group == nil || odd.Group.AuthorJID != "" || len([]rune(odd.Group.Text)) != 8000 {
		t.Fatalf("odd author / long body: %+v err=%v", odd.Group, err)
	}

	// Never a 400: unusable group events are "unsupported".
	for name, payload := range map[string]string{
		"id too short":  `{"id":"g","timestamp":1710000000,"from":"123@g.us","body":"x"}`,
		"bad timestamp": `{"id":"g","timestamp":0,"from":"120363428576999954@g.us","body":"x"}`,
	} {
		if _, err := provider.ParseWebhook(conn, env(payload)); !errors.Is(err, waha.ErrUnsupportedWebhookEvent) {
			t.Errorf("%s: want unsupported, got %v", name, err)
		}
	}

	status := `{"id":"evt-status","event":"message.any","session":"` + sessionName(conn) + `","payload":{"id":"st-1","timestamp":1710000000,"from":"status@broadcast","fromMe":false,"hasMedia":true,"_data":{"Info":{"SenderAlt":""}}}}`
	if _, err := provider.ParseWebhook(conn, []byte(status)); !errors.Is(err, waha.ErrUnsupportedWebhookEvent) {
		t.Fatalf("status broadcast not classified as unsupported/ignored: %v", err)
	}
}

// JID multi-device carrega ":<deviceID>" na parte local (observado em
// produção 2026-09-21: "559293477602:7@s.whatsapp.net") — o índice do
// dispositivo não é parte da identidade e não pode chegar à validação de
// dígitos, senão todo remetente resolvido por SenderAlt (o único caminho
// para o número real de um remetente @lid) é rejeitado como "invalid sender
// address".
func TestParseInboundStripsMultiDeviceSuffixFromSenderAlt(t *testing.T) {
	conn := webhookConnection()
	provider := newProvider(t, "secret")
	body := []byte(`{"id":"evt-dev","event":"message.any","session":"` + sessionName(conn) + `","payload":{"id":"dev-1","timestamp":1710000000,"from":"138122474053653@lid","fromMe":false,"body":"certo","_data":{"Info":{"SenderAlt":"559293477602:7@s.whatsapp.net"}}}}`)
	parsed, err := provider.ParseWebhook(conn, body)
	if err != nil {
		t.Fatalf("multi-device SenderAlt rejected: %v", err)
	}
	if parsed.Message == nil || parsed.Message.FromE164 != "+559293477602" {
		t.Fatalf("device suffix leaked into E.164: %+v", parsed.Message)
	}
}

// O nome de perfil (pushName) é escolhido por quem envia, então serve como
// rótulo de exibição e nunca como identidade — e precisa ser higienizado antes
// de chegar à UI e aos logs.
func TestParseInboundCarriesSanitizedSenderName(t *testing.T) {
	conn := webhookConnection()
	provider := newProvider(t, "secret")
	msg := func(push string) []byte {
		return []byte(`{"id":"evt-n","event":"message.any","session":"` + sessionName(conn) + `","payload":{"id":"m1","timestamp":1710000000,"from":"5511999999999@c.us","fromMe":false,"body":"oi","_data":{"Info":{"PushName":` + push + `}}}}`)
	}
	parsed, err := provider.ParseWebhook(conn, msg(`"K3G Solutions"`))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Message.SenderName != "K3G Solutions" {
		t.Fatalf("sender name not carried: %q", parsed.Message.SenderName)
	}
	// A identidade continua sendo o telefone, não o nome.
	if parsed.Message.FromE164 != "+5511999999999" {
		t.Fatalf("identity changed by sender name: %q", parsed.Message.FromE164)
	}

	dirty, err := provider.ParseWebhook(conn, msg(`"  Evil\u0000Corp\nSupport  "`))
	if err != nil {
		t.Fatal(err)
	}
	if dirty.Message.SenderName != "EvilCorp Support" {
		t.Fatalf("control characters survived: %q", dirty.Message.SenderName)
	}

	long, err := provider.ParseWebhook(conn, msg(`"`+strings.Repeat("a", 200)+`"`))
	if err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(long.Message.SenderName)); n != 80 {
		t.Fatalf("sender name not truncated: %d runes", n)
	}

	none, err := provider.ParseWebhook(conn, []byte(`{"id":"evt-n2","event":"message.any","session":"`+sessionName(conn)+`","payload":{"id":"m2","timestamp":1710000000,"from":"5511999999999@c.us","fromMe":false,"body":"oi"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if none.Message.SenderName != "" {
		t.Fatalf("expected empty sender name, got %q", none.Message.SenderName)
	}
}

func TestParseInboundRejectsSessionConfusionAndMalformedSender(t *testing.T) {
	conn := webhookConnection()
	provider := newProvider(t, "secret")
	wrongSession := `{"id":"evt-1","event":"message","session":"other","payload":{"id":"msg-1","timestamp":1710000000,"from":"5511999999999@c.us","body":"oi"}}`
	if _, err := provider.ParseWebhook(conn, []byte(wrongSession)); !errors.Is(err, waha.ErrSessionOwnership) {
		t.Fatalf("wrong session accepted: %v", err)
	}
	group := `{"id":"evt-1","event":"message","session":"` + sessionName(conn) + `","payload":{"id":"msg-1","timestamp":1710000000,"from":"123@g.us","body":"oi"}}`
	if _, err := provider.ParseWebhook(conn, []byte(group)); err == nil {
		t.Fatal("group sender accepted as E.164")
	}
}

func TestWebhookHandlerAuthenticatesResolvesAndLimits(t *testing.T) {
	conn := webhookConnection()
	conn.SecretRef = "credential-a"
	provider := newProvider(t, "hmac-secret")
	handler := waha.NewWebhookHandler(provider, wahaResolver{conn: &conn})
	body := []byte(`{"id":"evt-1","event":"message.any","session":"` + sessionName(conn) + `","payload":{"id":"msg-1","timestamp":1710000000,"from":"5511999999999@c.us","body":"oi"}}`)
	path := "/webhooks/v1/whatsapp/waha/" + conn.ID.String()

	valid := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(body)))
	valid.Header.Set("X-Webhook-Hmac", hmacSignature(body, "hmac-secret"))
	valid.Header.Set("X-Webhook-Hmac-Algorithm", "sha512")
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, valid)
	if res.Code != http.StatusOK {
		t.Fatalf("valid webhook got %d: %s", res.Code, res.Body.String())
	}

	for name, signature := range map[string]string{"missing": "", "wrong": hmacSignature(body, "wrong-secret")} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(body)))
		req.Header.Set("X-Webhook-Hmac", signature)
		req.Header.Set("X-Webhook-Hmac-Algorithm", "sha512")
		got := httptest.NewRecorder()
		handler.ServeHTTP(got, req)
		if got.Code != http.StatusUnauthorized {
			t.Fatalf("%s signature got %d", name, got.Code)
		}
	}

	limited := waha.NewWebhookHandler(provider, wahaResolver{conn: &conn})
	limited.MaxBody = 8
	large := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(body)))
	large.Header.Set("X-Webhook-Hmac", hmacSignature(body, "hmac-secret"))
	large.Header.Set("X-Webhook-Hmac-Algorithm", "sha512")
	tooLarge := httptest.NewRecorder()
	limited.ServeHTTP(tooLarge, large)
	if tooLarge.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("body limit got %d", tooLarge.Code)
	}
}

func TestWebhookHandlerRejectsUnknownInactiveAndProviderConfusion(t *testing.T) {
	conn := webhookConnection()
	provider := newProvider(t, "hmac-secret")
	body := []byte(`{"id":"evt-1","event":"session.status","session":"` + sessionName(conn) + `","payload":{"status":"WORKING"}}`)
	path := "/webhooks/v1/whatsapp/waha/" + conn.ID.String()

	unknown := waha.NewWebhookHandler(provider, wahaResolver{err: errors.New("not found")})
	req := signedRequest(path, body, "hmac-secret")
	res := httptest.NewRecorder()
	unknown.ServeHTTP(res, req)
	if res.Code != http.StatusNotFound {
		t.Fatalf("unknown got %d", res.Code)
	}

	inactive := conn
	inactive.Status = domain.ConnectionStatusDisconnected
	h := waha.NewWebhookHandler(provider, wahaResolver{conn: &inactive})
	res = httptest.NewRecorder()
	h.ServeHTTP(res, signedRequest(path, body, "hmac-secret"))
	if res.Code != http.StatusConflict {
		t.Fatalf("inactive got %d", res.Code)
	}

	official := conn
	official.Provider = domain.ProviderMetaCloud
	official.ProviderKind = domain.ProviderKindOfficial
	h = waha.NewWebhookHandler(provider, wahaResolver{conn: &official})
	res = httptest.NewRecorder()
	h.ServeHTTP(res, signedRequest(path, body, "hmac-secret"))
	if res.Code != http.StatusConflict {
		t.Fatalf("provider confusion got %d", res.Code)
	}
}

func TestWebhookHandlerAcknowledgesRedeliveryAfterDurableReservation(t *testing.T) {
	conn := webhookConnection()
	conn.SecretRef = "credential-a"
	provider := newProvider(t, "hmac-secret")
	events := &webhookEventStore{}
	handler := waha.NewWebhookHandler(provider, wahaResolver{conn: &conn}, events)
	body := []byte(`{"id":"evt-1","event":"message.any","session":"` + sessionName(conn) + `","payload":{"id":"msg-1","timestamp":1710000000,"from":"5511999999999@c.us","body":"oi"}}`)
	path := "/webhooks/v1/whatsapp/waha/" + conn.ID.String()
	for i := 0; i < 2; i++ {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, signedRequest(path, body, "hmac-secret"))
		if res.Code != http.StatusOK {
			t.Fatalf("delivery %d got %d", i+1, res.Code)
		}
	}
	if len(events.keys) != 2 || !strings.HasPrefix(events.keys[0], "msg-1:message.any:") {
		t.Fatalf("dedupe key not prepared: %#v", events.keys)
	}
}

func TestWebhookHandlerSendsCanonicalMessageToAtomicIntake(t *testing.T) {
	conn := webhookConnection()
	conn.SecretRef = "credential-a"
	provider := newProvider(t, "hmac-secret")
	intake := &webhookIntake{}
	handler := waha.NewWebhookHandler(provider, wahaResolver{conn: &conn}).UseIntake(intake)
	body := []byte(`{"id":"evt-1","event":"message.any","session":"` + sessionName(conn) + `","payload":{"id":"msg-1","timestamp":1710000000,"from":"5511999999999@c.us","body":"oi"}}`)
	path := "/webhooks/v1/whatsapp/waha/" + conn.ID.String()
	for range 2 {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, signedRequest(path, body, "hmac-secret"))
		if res.Code != http.StatusOK {
			t.Fatalf("webhook got %d: %s", res.Code, res.Body.String())
		}
	}
	if intake.calls != 2 || intake.message == nil || intake.message.ProviderMessageID != "msg-1" {
		t.Fatalf("canonical intake not called: %+v", intake)
	}
}

func newProvider(t *testing.T, secret string) *waha.WahaProvider {
	t.Helper()
	client, err := waha.NewClient("http://waha:3000", "api-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	provider, err := waha.NewProvider(client, credentialStore{credential: ports.Credential{Fields: map[string]string{"webhook_hmac_key": secret}}})
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

func webhookConnection() domain.ChannelConnection {
	return domain.ChannelConnection{ID: uuid.New(), TenantID: uuid.New(), Channel: domain.ChannelWhatsApp, Provider: domain.ProviderWAHA, ProviderKind: domain.ProviderKindUnofficial, Status: domain.ConnectionStatusActive}
}

func sessionName(conn domain.ChannelConnection) string { return "omnira_" + conn.ID.String() }

func hmacSignature(body []byte, secret string) string {
	h := hmac.New(sha512.New, []byte(secret))
	_, _ = h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

func signedRequest(path string, body []byte, secret string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(body)))
	req.Header.Set("X-Webhook-Hmac", hmacSignature(body, secret))
	req.Header.Set("X-Webhook-Hmac-Algorithm", "sha512")
	return req
}

// A failure to read the connection's credential is ours, not the sender's: 503 (WAHA retries), not 401.
// The session runner wraps verification (needed for RLS) and receives the connection's tenant.
func TestWebhookHandlerDistinguishesUnreadableKeyFromBadSignatureAndScopesSession(t *testing.T) {
	conn := webhookConnection()
	conn.SecretRef = "credential-a"
	body := []byte(`{"id":"evt-1","event":"message.any","session":"` + sessionName(conn) + `","payload":{"id":"msg-1","timestamp":1710000000,"from":"5511999999999@c.us","body":"oi"}}`)
	path := "/webhooks/v1/whatsapp/waha/" + conn.ID.String()
	post := func(h *waha.WebhookHandler) int {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(body)))
		req.Header.Set("X-Webhook-Hmac", hmacSignature(body, "hmac-secret"))
		req.Header.Set("X-Webhook-Hmac-Algorithm", "sha512")
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		return res.Code
	}

	// Provider without a credential store: not configured -> 503.
	client, err := waha.NewClient("http://waha:3000", "api-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	bare, err := waha.NewProvider(client)
	if err != nil {
		t.Fatal(err)
	}
	if code := post(waha.NewWebhookHandler(bare, wahaResolver{conn: &conn})); code != http.StatusServiceUnavailable {
		t.Fatalf("unreadable key got %d, want 503", code)
	}

	// The session runner receives the resolved connection's tenant and wraps verification.
	var gotTenant uuid.UUID
	ran := false
	handler := waha.NewWebhookHandler(newProvider(t, "hmac-secret"), wahaResolver{conn: &conn}).
		UseSession(func(ctx context.Context, tenantID uuid.UUID, fn func(context.Context) error) error {
			gotTenant, ran = tenantID, true
			return fn(ctx)
		})
	if code := post(handler); code != http.StatusOK || !ran || gotTenant != conn.TenantID {
		t.Fatalf("session runner: code=%d ran=%v tenant=%s want %s", code, ran, gotTenant, conn.TenantID)
	}
}

// Responder no endereço em que a mensagem chegou não é detalhe: com contatos
// endereçados por LID, derivar "<telefone>@c.us" produz um destino que o
// WhatsApp aceita e não entrega — falha silenciosa observada em produção.
func TestOutboundUsesProviderChatIDWhenKnown(t *testing.T) {
	conn := webhookConnection()
	provider := newProvider(t, "secret")

	// O parser precisa carregar o endereço original para o envio poder usá-lo.
	body := []byte(`{"id":"evt-chat","event":"message.any","session":"` + sessionName(conn) + `","payload":{"id":"m1","timestamp":1710000000,"from":"175222334484588@lid","fromMe":false,"body":"oi","_data":{"Info":{"SenderAlt":"559291740090@s.whatsapp.net"}}}}`)
	parsed, err := provider.ParseWebhook(conn, body)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Message.ProviderChatID != "175222334484588@lid" {
		t.Fatalf("endereço da conversa não preservado: %q", parsed.Message.ProviderChatID)
	}
}

type groupIntakeStub struct {
	ingested, duplicate bool
	err                 error
	got                 *domain.InboundGroupMessage
	calls               int
}

func (g *groupIntakeStub) ProcessGroupMessage(_ context.Context, _ domain.ChannelConnection, _, _, _ string, msg domain.InboundGroupMessage) (bool, bool, error) {
	g.calls++
	g.got = &msg
	return g.ingested, g.duplicate, g.err
}

// ADR-0015: without a group intake wired, a group event is ignored exactly as before (202). With one,
// the answer reflects what happened: stored/duplicate = 200, a group nobody enabled = 202 (no retry),
// a storage failure = 503 (WAHA retries).
func TestWebhookHandlerRoutesGroupMessagesToTheGroupIntake(t *testing.T) {
	conn := webhookConnection()
	conn.SecretRef = "credential-a"
	body := []byte(`{"id":"evt-grp","event":"message.any","session":"` + sessionName(conn) + `","payload":{"id":"grp-1","timestamp":1710000000,"from":"120363428576999954@g.us","fromMe":false,"body":"certo","participant":"138122474053653@lid"}}`)
	send := func(h *waha.WebhookHandler) int {
		res := httptest.NewRecorder()
		h.ServeHTTP(res, signedRequest("/webhooks/v1/whatsapp/waha/"+conn.ID.String(), body, "hmac-secret"))
		return res.Code
	}
	oneToOne := &webhookIntake{}

	if code := send(waha.NewWebhookHandler(newProvider(t, "hmac-secret"), wahaResolver{conn: &conn}).UseIntake(oneToOne)); code != http.StatusAccepted {
		t.Fatalf("no group intake: %d, want 202 (unchanged behaviour)", code)
	}
	if oneToOne.message != nil {
		t.Fatal("a group message must never reach the 1:1 intake")
	}
	for name, tc := range map[string]struct {
		stub *groupIntakeStub
		want int
	}{
		"stored":            {&groupIntakeStub{ingested: true}, http.StatusOK},
		"duplicate":         {&groupIntakeStub{duplicate: true}, http.StatusOK},
		"group not enabled": {&groupIntakeStub{}, http.StatusAccepted},
		"storage failure":   {&groupIntakeStub{err: errors.New("db down")}, http.StatusServiceUnavailable},
	} {
		oneToOne := &webhookIntake{}
		h := waha.NewWebhookHandler(newProvider(t, "hmac-secret"), wahaResolver{conn: &conn}).UseIntake(oneToOne).UseGroups(tc.stub)
		if code := send(h); code != tc.want {
			t.Errorf("%s: %d, want %d", name, code, tc.want)
		}
		if tc.stub.calls != 1 || tc.stub.got == nil || tc.stub.got.GroupJID != "120363428576999954@g.us" || oneToOne.message != nil {
			t.Errorf("%s: group intake calls=%d got=%+v 1:1 message=%v", name, tc.stub.calls, tc.stub.got, oneToOne.message)
		}
	}
}

// ADR-0017 Wave 2. Real GOWS payloads carry the quoted message in payload.replyTo with the BARE id (the middle segment
// of the serialized id), and the author of a group message in payload.participant. Everything is validated; anything
// unusable is dropped without failing the message.
func TestParseWebhookKeepsReplyAndParticipantMetadata(t *testing.T) {
	conn := webhookConnection()
	provider := newProvider(t, "secret")
	env := func(payload string) []byte {
		return []byte(`{"id":"evt-r","event":"message.any","session":"` + sessionName(conn) + `","payload":` + payload + `}`)
	}

	// 1:1 reply: the sender id is the chat the message came from; the quoted id is kept as the provider gave it
	one, err := provider.ParseWebhook(conn, env(`{"id":"false_175222334484588@lid_3EB0AAAA11","timestamp":1710000000,"from":"175222334484588@lid","fromMe":false,"body":"sim","replyTo":{"id":"3EB0BBBB22","participant":"175222334484588@lid","body":"quer confirmar?"},"_data":{"Info":{"SenderAlt":"5592991110000@s.whatsapp.net"}}}`))
	if err != nil || one.Message == nil {
		t.Fatalf("1:1 reply: %+v %v", one, err)
	}
	if one.Message.ParticipantID != "175222334484588@lid" || one.Message.ReplyToExternalID != "3EB0BBBB22" {
		t.Fatalf("metadata = participant %q reply %q", one.Message.ParticipantID, one.Message.ReplyToExternalID)
	}

	// group reply keeps the quoted id on the group message
	grp, err := provider.ParseWebhook(conn, env(`{"id":"false_120363428576999954@g.us_3EB0CCCC33_138122474053653@lid","timestamp":1710000000,"from":"120363428576999954@g.us","fromMe":false,"body":"concordo","participant":"138122474053653@lid","replyTo":{"id":"3EB0DDDD44","participant":"99887766554433@lid","body":"x"}}`))
	if err != nil || grp.Group == nil || grp.Group.ReplyToExternalID != "3EB0DDDD44" || grp.Group.AuthorJID != "138122474053653@lid" {
		t.Fatalf("group reply: %+v %v", grp.Group, err)
	}

	// degrade gracefully: no replyTo, hostile or oversized ids, unknown sender format
	for name, payload := range map[string]string{
		"no reply":          `{"id":"m1","timestamp":1710000000,"from":"175222334484588@lid","body":"oi","_data":{"Info":{"SenderAlt":"5592991110000@s.whatsapp.net"}}}`,
		"empty reply id":    `{"id":"m2","timestamp":1710000000,"from":"175222334484588@lid","body":"oi","replyTo":{"id":""},"_data":{"Info":{"SenderAlt":"5592991110000@s.whatsapp.net"}}}`,
		"control chars":     `{"id":"m3","timestamp":1710000000,"from":"175222334484588@lid","body":"oi","replyTo":{"id":"abc\u0000def"},"_data":{"Info":{"SenderAlt":"5592991110000@s.whatsapp.net"}}}`,
		"spaces and markup": `{"id":"m4","timestamp":1710000000,"from":"175222334484588@lid","body":"oi","replyTo":{"id":"<script> x"},"_data":{"Info":{"SenderAlt":"5592991110000@s.whatsapp.net"}}}`,
		"oversized":         `{"id":"m5","timestamp":1710000000,"from":"175222334484588@lid","body":"oi","replyTo":{"id":"` + strings.Repeat("A", 400) + `"},"_data":{"Info":{"SenderAlt":"5592991110000@s.whatsapp.net"}}}`,
	} {
		got, err := provider.ParseWebhook(conn, env(payload))
		if err != nil || got.Message == nil {
			t.Fatalf("%s: the message itself must still parse: %+v %v", name, got, err)
		}
		if got.Message.ReplyToExternalID != "" {
			t.Errorf("%s: reply id %q must be dropped", name, got.Message.ReplyToExternalID)
		}
	}
	odd, err := provider.ParseWebhook(conn, env(`{"id":"m6","timestamp":1710000000,"from":"not a jid","body":"oi","_data":{"Info":{"SenderAlt":"5592991110000@s.whatsapp.net"}}}`))
	if err == nil && odd.Message != nil && odd.Message.ParticipantID != "" {
		t.Errorf("an unrecognised sender format must not become a participant id: %q", odd.Message.ParticipantID)
	}
}

// Audit "Perdas silenciosas": a private message without text or media is never dropped silently. Location, shared contacts
// and polls become a readable message; anything unknown becomes the "unsupported" placeholder; only a reaction and a
// protocol message (delete/edit) are deliberately not messages (202, counted). Fixtures: testdata/special_content.json.
func TestParseWebhookSpecialContentBecomesVisible(t *testing.T) {
	conn := webhookConnection()
	provider := newProvider(t, "secret")
	fx := loadSpecialFixtures(t)
	parse := func(name string) (waha.ParsedWebhook, error) {
		return provider.ParseWebhook(conn, []byte(`{"id":"evt-`+name+`","event":"message.any","session":"`+sessionName(conn)+`","payload":`+string(fx[name])+`}`))
	}
	want := map[string]struct {
		kind     domain.ContentKind
		contains []string
	}{
		"location_data":       {domain.ContentLocation, []string{"MASP", "Av. Paulista, 1578", "-23.561414,-46.655881", "https://www.google.com/maps/search/?api=1&query=-23.561414%2C-46.655881"}},
		"location_normalized": {domain.ContentLocation, []string{"Teatro Amazonas", "-3.119028,-60.021731"}},
		"location_ephemeral":  {domain.ContentLocation, []string{"-3.100000,-60.020000"}},
		"vcard_normalized":    {domain.ContentContact, []string{"Maria Silva", "Telefone: +55 92 99111-0000", "Telefone: +55 92 3333-4444"}},
		"vcard_data":          {domain.ContentContact, []string{"João Souza", "Telefone: +55 11 97777-6666", "Ana", "Telefone: +55 11 3000-0000"}},
		"poll_data":           {domain.ContentPoll, []string{"Qual o melhor horário?", "• Manhã", "• Tarde"}},
		"unknown_data":        {domain.ContentUnsupported, []string{domain.UnsupportedText}},
		"empty":               {domain.ContentUnsupported, []string{domain.UnsupportedText}},
	}
	for name, w := range want {
		parsed, err := parse(name)
		if err != nil || parsed.Message == nil {
			t.Errorf("%s: err=%v message=%v", name, err, parsed.Message)
			continue
		}
		m := parsed.Message
		if m.ContentKind != w.kind || m.Media != nil || m.FromE164 != "+5511988887777" || parsed.DeduplicationKey != m.ProviderMessageID {
			t.Errorf("%s: kind=%q media=%v from=%q", name, m.ContentKind, m.Media, m.FromE164)
		}
		for _, c := range w.contains {
			if !strings.Contains(m.Text, c) {
				t.Errorf("%s: text %q lacks %q", name, m.Text, c)
			}
		}
	}
	for name, sentinel := range map[string]error{"reaction_data": waha.ErrReaction, "protocol_data": waha.ErrProtocolMessage} {
		if _, err := parse(name); !errors.Is(err, sentinel) || !errors.Is(err, waha.ErrUnsupportedWebhookEvent) {
			t.Errorf("%s: %v, want %v (acknowledged, not a message)", name, err, sentinel)
		}
	}
}

// An @lid sender without SenderAlt is no longer refused by the parser: the message carries the LID as participant and no
// phone, and the intake decides (a participant already bound to a contact on this connection resolves it; otherwise the
// intake answers domain.ErrUnresolvedSender and the handler acknowledges 202, counted, without a 5xx retry storm).
func TestWebhookLIDWithoutSenderAltGoesToIntakeAndUnresolvedIs202(t *testing.T) {
	conn := webhookConnection()
	conn.SecretRef = "credential-a"
	provider := newProvider(t, "hmac-secret")
	fx := loadSpecialFixtures(t)
	body := []byte(`{"id":"evt-lid","event":"message.any","session":"` + sessionName(conn) + `","payload":` + string(fx["lid_without_alt"]) + `}`)
	parsed, err := provider.ParseWebhook(conn, body)
	if err != nil || parsed.Message == nil {
		t.Fatalf("lid without SenderAlt: err=%v", err)
	}
	if m := parsed.Message; m.FromE164 != "" || m.ParticipantID != "175222334484588@lid" || m.ProviderChatID != "175222334484588@lid" || m.Text != "oi, tudo bem?" {
		t.Fatalf("lid message: %+v", m)
	}
	path := "/webhooks/v1/whatsapp/waha/" + conn.ID.String()
	send := func(intake waha.WebhookIntake, b []byte) int {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(b)))
		req.Header.Set("X-Webhook-Hmac", hmacSignature(b, "hmac-secret"))
		req.Header.Set("X-Webhook-Hmac-Algorithm", "sha512")
		res := httptest.NewRecorder()
		waha.NewWebhookHandler(provider, wahaResolver{conn: &conn}).UseIntake(intake).ServeHTTP(res, req)
		return res.Code
	}
	unresolved := &countingIntake{err: domain.ErrUnresolvedSender}
	if code := send(unresolved, body); code != http.StatusAccepted || unresolved.calls != 1 {
		t.Fatalf("unresolved lid: status %d calls %d, want 202 after one intake call", code, unresolved.calls)
	}
	if code := send(&countingIntake{err: errors.New("db down")}, body); code != http.StatusServiceUnavailable {
		t.Fatalf("an intake failure is still a 503 (retry), got %d", code)
	}
	// Reaction / protocol: 202 without reaching the intake. A truly malformed sender is still a 400.
	counting := &countingIntake{}
	for _, name := range []string{"reaction_data", "protocol_data"} {
		b := []byte(`{"id":"evt-` + name + `","event":"message.any","session":"` + sessionName(conn) + `","payload":` + string(fx[name]) + `}`)
		if code := send(counting, b); code != http.StatusAccepted {
			t.Errorf("%s: %d, want 202", name, code)
		}
	}
	if counting.calls != 0 {
		t.Fatalf("a reaction/protocol message reached the intake %d times", counting.calls)
	}
	bad := []byte(`{"id":"evt-bad","event":"message.any","session":"` + sessionName(conn) + `","payload":{"id":"b1","timestamp":1710000000,"from":"abc@c.us","body":"oi"}}`)
	if code := send(counting, bad); code != http.StatusBadRequest {
		t.Fatalf("malformed sender: %d, want 400", code)
	}
}

func loadSpecialFixtures(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile("testdata/special_content.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	return fx
}

type countingIntake struct {
	calls int
	err   error
}

func (c *countingIntake) ProcessWebhook(context.Context, domain.ChannelConnection, string, string, string, *domain.InboundMessage, *domain.DeliveryStatusUpdate) (bool, error) {
	c.calls++
	return false, c.err
}

// The new content fields are decoded only for a message without text or media, and best effort: an unexpected shape in
// them never turns an ordinary private or group message into a malformed webhook (a 400 WAHA would retry).
func TestUnexpectedContentShapesNeverBreakOrdinaryMessages(t *testing.T) {
	conn := webhookConnection()
	provider := newProvider(t, "secret")
	odd := `"location":"x","vCards":{"a":1},"_data":{"Info":{"SenderAlt":""},"Message":{"locationMessage":"oops","pollCreationMessageV3":{"options":"no"}}}`
	for name, payload := range map[string]string{
		"private text": `{"id":"o1","timestamp":1710000000,"from":"5511988887777@c.us","fromMe":false,"body":"oi",` + odd + `}`,
		"group text":   `{"id":"o2","timestamp":1710000000,"from":"120363000000000001@g.us","participant":"175222334484588@lid","fromMe":false,"body":"oi grupo",` + odd + `}`,
	} {
		parsed, err := provider.ParseWebhook(conn, []byte(`{"id":"evt-`+name+`","event":"message.any","session":"`+sessionName(conn)+`","payload":`+payload+`}`))
		if err != nil || (parsed.Message == nil && parsed.Group == nil) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	empty := `{"id":"o3","timestamp":1710000000,"from":"5511988887777@c.us","fromMe":false,"body":"",` + odd + `}`
	parsed, err := provider.ParseWebhook(conn, []byte(`{"id":"evt-o3","event":"message.any","session":"`+sessionName(conn)+`","payload":`+empty+`}`))
	if err != nil || parsed.Message == nil || parsed.Message.ContentKind != domain.ContentUnsupported {
		t.Fatalf("an undecodable special content must fall back to the placeholder: %+v %v", parsed.Message, err)
	}
}

// Codex MEDIUM 2: in a group, location / vCard / poll / anything unknown without text or media is a visible group message
// (readable body; type "location" or "other", the types wa_group_messages accepts — the inbox shows both as text), never a
// 202 that loses it. Reaction / protocol stay acknowledged without a message.
func TestGroupSpecialContentBecomesVisible(t *testing.T) {
	conn := webhookConnection()
	provider := newProvider(t, "secret")
	fx := loadSpecialFixtures(t)
	group := func(name string) string {
		var m map[string]any
		if err := json.Unmarshal(fx[name], &m); err != nil {
			t.Fatal(err)
		}
		m["from"], m["participant"] = "120363428576999954@g.us", "138122474053653@lid"
		b, _ := json.Marshal(m)
		return `{"id":"evt-g-` + name + `","event":"message.any","session":"` + sessionName(conn) + `","payload":` + string(b) + `}`
	}
	for name, w := range map[string]struct{ typ, contains string }{
		"location_data":    {"location", "https://www.google.com/maps/search/?api=1&query=-23.561414%2C-46.655881"},
		"vcard_normalized": {"other", "Telefone: +55 92 99111-0000"},
		"poll_data":        {"other", "• Manhã"},
		"unknown_data":     {"other", domain.UnsupportedText},
		"empty":            {"other", domain.UnsupportedText},
	} {
		parsed, err := provider.ParseWebhook(conn, []byte(group(name)))
		if err != nil || parsed.Group == nil || parsed.Group.Type != w.typ || !strings.Contains(parsed.Group.Text, w.contains) || parsed.Group.AuthorJID != "138122474053653@lid" {
			t.Errorf("%s: %+v err=%v", name, parsed.Group, err)
		}
	}
	for _, name := range []string{"reaction_data", "protocol_data"} {
		if _, err := provider.ParseWebhook(conn, []byte(group(name))); !errors.Is(err, waha.ErrUnsupportedWebhookEvent) {
			t.Errorf("%s in a group: %v, want acknowledged without a message", name, err)
		}
	}
}
