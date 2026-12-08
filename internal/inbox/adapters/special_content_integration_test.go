package adapters_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	"github.com/omnira/omnira/internal/channels/adapters/waha"
	channeldomain "github.com/omnira/omnira/internal/channels/domain"
	"github.com/omnira/omnira/internal/channels/meta"
	"github.com/omnira/omnira/internal/channels/ports"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// Audit "Perdas silenciosas" on real Postgres (runtime role, FORCE RLS), through the real WAHA and Meta webhook handlers and
// the real intake: location / shared contact / poll / unknown content become a visible message of their own type in the
// customer's conversation, deduplicated on redelivery; a reaction stores nothing; an @lid sender without SenderAlt is
// ingested only through a participant bound on THE SAME connection, otherwise acknowledged (202), kept as a deduplicated,
// queryable event and never a message; tenant B never resolves or sees tenant A's data.

type fixedCreds struct{}

func (fixedCreds) Store(context.Context, uuid.UUID, ports.Credential) (string, error) { return "", nil }
func (fixedCreds) Resolve(context.Context, string) (ports.Credential, error) {
	return ports.Credential{Fields: map[string]string{"webhook_hmac_key": "hmac-secret"}}, nil
}
func (fixedCreds) Rotate(context.Context, string, ports.Credential) error { return nil }

// credResolver loads the real connection row and only fills the credential reference (the HMAC key is not under test here).
type credResolver struct {
	inner *channeladapters.WahaWebhookConnectionResolver
}

func (r credResolver) ResolveWahaConnection(ctx context.Context, token string) (*channeldomain.ChannelConnection, error) {
	c, err := r.inner.ResolveWahaConnection(ctx, token)
	if c != nil {
		c.SecretRef = "test-credential"
	}
	return c, err
}

func TestSpecialContentAndLIDSendersOnRealPostgres(t *testing.T) {
	e := newKindEnv(t)
	tenantA, tenantB := e.tenant(), e.tenant()
	for _, tn := range []uuid.UUID{tenantA, tenantB} {
		e.exec(`INSERT INTO queues(id,tenant_id,name,mode,is_default) VALUES($1,$2,'Default','manual',true)`, uuid.New(), tn)
	}
	// capabilities as the connection repository reads them (a JSON array)
	wahaConn := func(tenant uuid.UUID) channeldomain.ChannelConnection {
		id := uuid.New()
		e.exec(`INSERT INTO channel_connections(id,tenant_id,channel,provider,provider_kind,external_number_id,status,capabilities)
		        VALUES($1,$2,'whatsapp','waha','unofficial',$3,'active','["text"]')`, id, tenant, "wa-"+id.String())
		return channeldomain.ChannelConnection{ID: id, TenantID: tenant, Channel: "whatsapp", Provider: "waha"}
	}
	connA, connB := wahaConn(tenantA), wahaConn(tenantB)
	svc := e.service(svcOpts{})
	intake := inboxadapters.NewWebhookIntake(e.app, channeladapters.NewPostgresWebhookEventStore(e.app), svc)
	client, err := waha.NewClient("http://waha.invalid:3000", "k", nil)
	if err != nil {
		t.Fatal(err)
	}
	provider, err := waha.NewProvider(client, fixedCreds{})
	if err != nil {
		t.Fatal(err)
	}
	repo := channeladapters.NewPostgresChannelConnectionRepository(e.app)
	handler := waha.NewWebhookHandler(provider, credResolver{channeladapters.NewWahaWebhookConnectionResolver(e.app, repo)}).UseIntake(intake)

	raw, err := os.ReadFile("../../channels/adapters/waha/testdata/special_content.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	post := func(conn channeldomain.ChannelConnection, payload string) int {
		t.Helper()
		body := []byte(`{"id":"evt-` + uuid.NewString() + `","event":"message.any","session":"omnira_` + conn.ID.String() + `","payload":` + payload + `}`)
		mac := hmac.New(sha512.New, []byte("hmac-secret"))
		mac.Write(body)
		req := httptest.NewRequest(http.MethodPost, "/webhooks/v1/whatsapp/waha/"+conn.ID.String(), strings.NewReader(string(body)))
		req.Header.Set("X-Webhook-Hmac", hex.EncodeToString(mac.Sum(nil)))
		req.Header.Set("X-Webhook-Hmac-Algorithm", "sha512")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}
	msgs := func(tenant uuid.UUID, typ string) int {
		return e.n(`SELECT count(*) FROM messages WHERE tenant_id=$1 AND message_type=$2`, tenant, typ)
	}

	// 1. Each special content is a visible message of its type; a WAHA redelivery (same message id) is deduplicated.
	for name, typ := range map[string]string{"location_data": "location", "vcard_normalized": "contact", "poll_data": "poll", "unknown_data": "unsupported"} {
		for i := 0; i < 2; i++ {
			if code := post(connA, string(fx[name])); code != http.StatusOK {
				t.Fatalf("%s delivery %d: %d", name, i, code)
			}
		}
		if n := msgs(tenantA, typ); n != 1 {
			t.Fatalf("%s: %d messages of type %s, want 1 (deduplicated)", name, n, typ)
		}
	}
	if body := e.str(`SELECT body FROM messages WHERE tenant_id=$1 AND message_type='location'`, tenantA); !strings.Contains(body, "MASP") || !strings.Contains(body, "https://www.google.com/maps/search/?api=1&query=-23.561414%2C-46.655881") {
		t.Fatalf("location body: %q", body)
	}
	if body := e.str(`SELECT body FROM messages WHERE tenant_id=$1 AND message_type='unsupported'`, tenantA); body != channeldomain.UnsupportedText {
		t.Fatalf("placeholder body: %q", body)
	}
	// all four landed in ONE conversation of the same contact (the same attendance)
	if n := e.n(`SELECT count(DISTINCT conversation_id) FROM messages WHERE tenant_id=$1`, tenantA); n != 1 {
		t.Fatalf("special content spread over %d conversations", n)
	}
	// reaction: nothing stored
	before := e.n(`SELECT count(*) FROM messages WHERE tenant_id=$1`, tenantA)
	if code := post(connA, string(fx["reaction_data"])); code != http.StatusAccepted {
		t.Fatalf("reaction: %d, want 202", code)
	}
	if n := e.n(`SELECT count(*) FROM messages WHERE tenant_id=$1`, tenantA); n != before {
		t.Fatal("a reaction became a message")
	}

	// 2. @lid without SenderAlt, LID never seen: 202, no contact/conversation/message, one queryable event, redelivery dedup.
	const lid = "175222334484588@lid"
	unknown := `{"id":"false_` + lid + `_3EB0LIDA1","timestamp":1765000100,"from":"` + lid + `","fromMe":false,"body":"preciso de ajuda"}`
	contactsA := e.n(`SELECT count(*) FROM contacts WHERE tenant_id=$1`, tenantA)
	if code := post(connA, unknown); code != http.StatusAccepted {
		t.Fatalf("unresolved lid: %d, want 202", code)
	}
	if code := post(connA, unknown); code != http.StatusOK {
		t.Fatalf("unresolved lid redelivery: %d, want 200 (duplicate)", code)
	}
	if n := e.n(`SELECT count(*) FROM messages WHERE tenant_id=$1 AND body='preciso de ajuda'`, tenantA); n != 0 {
		t.Fatal("an unresolved sender's message was stored")
	}
	if n := e.n(`SELECT count(*) FROM contacts WHERE tenant_id=$1`, tenantA); n != contactsA {
		t.Fatal("an unresolved sender created a contact")
	}
	if n := e.n(`SELECT count(*) FROM channel_webhook_events WHERE tenant_id=$1 AND connection_id=$2 AND provider_event_id=$3 AND event_type=$4`,
		tenantA, connA.ID, "false_"+lid+"_3EB0LIDA1"+inboxadapters.UnresolvedSenderEventSuffix, "message.any"+inboxadapters.UnresolvedSenderEventSuffix); n != 1 {
		t.Fatalf("unresolved event records: %d, want 1", n)
	}

	// 2b. Codex MEDIUM 1: the unresolved event must not consume the message's dedup key. Once the LID is bound (below, step 4)
	//     a redelivery of THIS message enters exactly once (checked after step 4).

	// 3. The same LID binds to a contact in tenant B (message with SenderAlt there). Tenant A must still not resolve it.
	withAltB := `{"id":"false_` + lid + `_3EB0LIDB1","timestamp":1765000101,"from":"` + lid + `","fromMe":false,"body":"oi B","_data":{"Info":{"SenderAlt":"5592991740090@s.whatsapp.net"}}}`
	if code := post(connB, withAltB); code != http.StatusOK {
		t.Fatalf("B with SenderAlt: %d", code)
	}
	if code := post(connA, `{"id":"false_`+lid+`_3EB0LIDA2","timestamp":1765000102,"from":"`+lid+`","fromMe":false,"body":"ainda A"}`); code != http.StatusAccepted {
		t.Fatalf("tenant B's binding resolved a sender in tenant A: %d", code)
	}
	// and a second connection of tenant A does not borrow the binding of the first either (checked after step 4)
	connA2 := wahaConn(tenantA)

	// 4. Tenant A learns the LID (message with SenderAlt): afterwards a phoneless message from it lands in that conversation.
	withAltA := `{"id":"false_` + lid + `_3EB0LIDA3","timestamp":1765000103,"from":"` + lid + `","fromMe":false,"body":"com alt","_data":{"Info":{"SenderAlt":"5592991740090@s.whatsapp.net","PushName":"Ana"}}}`
	if code := post(connA, withAltA); code != http.StatusOK {
		t.Fatalf("A with SenderAlt: %d", code)
	}
	noAltA := `{"id":"false_` + lid + `_3EB0LIDA4","timestamp":1765000104,"from":"` + lid + `","fromMe":false,"body":"sem alt"}`
	for i := 0; i < 2; i++ {
		if code := post(connA, noAltA); code != http.StatusOK {
			t.Fatalf("known lid delivery %d: %d, want 200", i, code)
		}
	}
	if n := e.n(`SELECT count(*) FROM messages WHERE tenant_id=$1 AND body='sem alt'`, tenantA); n != 1 {
		t.Fatalf("known lid messages: %d, want 1", n)
	}
	if n := e.n(`SELECT count(DISTINCT m.conversation_id) FROM messages m WHERE m.tenant_id=$1 AND m.body IN ('com alt','sem alt')`, tenantA); n != 1 {
		t.Fatal("the resolved message did not join the conversation of the same contact")
	}
	if p := e.str(`SELECT ct.phone_e164 FROM messages m JOIN conversations c ON c.tenant_id=m.tenant_id AND c.id=m.conversation_id JOIN contacts ct ON ct.tenant_id=c.tenant_id AND ct.id=c.contact_id WHERE m.tenant_id=$1 AND m.body='sem alt'`, tenantA); p != "+5592991740090" {
		t.Fatalf("resolved contact phone %q", p)
	}
	// the first message, unresolved at the time (step 2), is redelivered now that the LID is known: it enters once, and a
	// second redelivery is a duplicate
	for i, want := range []int{http.StatusOK, http.StatusOK} {
		if code := post(connA, unknown); code != want {
			t.Fatalf("redelivery %d of the once-unresolved message: %d", i, code)
		}
	}
	if n := e.n(`SELECT count(*) FROM messages WHERE tenant_id=$1 AND body='preciso de ajuda'`, tenantA); n != 1 {
		t.Fatalf("once-unresolved message after the LID was bound: %d rows, want 1", n)
	}
	if code := post(connA2, `{"id":"false_`+lid+`_3EB0LIDA5","timestamp":1765000105,"from":"`+lid+`","fromMe":false,"body":"outra linha"}`); code != http.StatusAccepted {
		t.Fatalf("another line of the same company borrowed the participant binding: %d", code)
	}
	if n := e.n(`SELECT count(*) FROM messages WHERE tenant_id=$1`, tenantB); n != 1 {
		t.Fatalf("tenant B messages: %d, want only its own", n)
	}

	// 5. Read isolation of the new types: a tenant B agent sees none of tenant A's location/contact/poll/placeholder rows,
	//    and a tenant A agent whose membership was revoked sees none either.
	agentB := e.member(tenantB, "tenant_agent")
	e.asUser(tenantB, agentB, func(ctx context.Context) {
		var n int
		if err := platformdb.QuerierFromContext(ctx, e.app).QueryRow(ctx, `SELECT count(*) FROM messages WHERE message_type IN ('location','contact','poll','unsupported')`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("tenant B sees %d special messages of tenant A", n)
		}
	})
	agentA := e.member(tenantA, "tenant_admin")
	seen := func() (n int) {
		e.asUser(tenantA, agentA, func(ctx context.Context) {
			if err := platformdb.QuerierFromContext(ctx, e.app).QueryRow(ctx, `SELECT count(*) FROM messages WHERE message_type IN ('location','contact','poll','unsupported')`).Scan(&n); err != nil {
				t.Fatal(err)
			}
		})
		return
	}
	if n := seen(); n != 4 {
		t.Fatalf("tenant A admin sees %d special messages, want 4", n)
	}
	e.exec(`UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, tenantA, agentA)
	if n := seen(); n != 0 {
		t.Fatalf("revoked member still sees %d special messages", n)
	}
}

// Meta: location / contacts / unknown type stored with their type through the real handler + intake; reaction stores nothing;
// a Meta redelivery is deduplicated; tenant B's connection never receives tenant A's messages.
func TestMetaSpecialContentOnRealPostgres(t *testing.T) {
	e := newKindEnv(t)
	tenantA, tenantB := e.tenant(), e.tenant()
	phoneA, phoneB := "sc-a-"+uuid.NewString(), "sc-b-"+uuid.NewString()
	for tn, phone := range map[uuid.UUID]string{tenantA: phoneA, tenantB: phoneB} {
		e.exec(`INSERT INTO queues(id,tenant_id,name,mode,is_default) VALUES($1,$2,'Default','manual',true)`, uuid.New(), tn)
		e.exec(`INSERT INTO channel_connections(id,tenant_id,channel,provider,provider_kind,external_number_id,status) VALUES($1,$2,'whatsapp','meta_cloud','official',$3,'active')`, uuid.New(), tn, phone)
	}
	svc := e.service(svcOpts{})
	h := meta.Handler{
		Secrets:  e2eSecretsPublic{},
		Resolver: channeladapters.NewMetaWebhookConnectionResolver(e.app, channeladapters.NewPostgresChannelConnectionRepository(e.app)),
		Intake:   inboxadapters.NewWebhookIntake(e.app, channeladapters.NewPostgresWebhookEventStore(e.app), svc),
	}
	raw, err := os.ReadFile("../../channels/meta/testdata/inbound_special_types.json")
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(string(raw), `"phone_number_id": "pn1"`, `"phone_number_id": "`+phoneA+`"`, 1)
	post := func(b string) int {
		mac := hmac.New(sha256.New, []byte("secret"))
		mac.Write([]byte(b))
		req := httptest.NewRequest(http.MethodPost, "/webhooks/v1/whatsapp/meta", strings.NewReader(b))
		req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	for i := 0; i < 2; i++ {
		if code := post(body); code != http.StatusOK {
			t.Fatalf("delivery %d: %d", i, code)
		}
	}
	for typ, want := range map[string]int{"location": 1, "contact": 1, "unsupported": 3} {
		if n := e.n(`SELECT count(*) FROM messages WHERE tenant_id=$1 AND message_type=$2`, tenantA, typ); n != want {
			t.Fatalf("type %s: %d, want %d", typ, n, want)
		}
	}
	if n := e.n(`SELECT count(*) FROM messages WHERE tenant_id=$1`, tenantA); n != 5 {
		t.Fatalf("tenant A messages: %d, want 5 (reaction and request_welcome are not messages)", n)
	}
	if n := e.n(`SELECT count(*) FROM messages WHERE tenant_id=$1`, tenantB); n != 0 {
		t.Fatalf("tenant B got %d messages", n)
	}
	if b := e.str(`SELECT body FROM messages WHERE tenant_id=$1 AND message_type='contact'`, tenantA); !strings.Contains(b, "Barbara J. Johnson") {
		t.Fatalf("contact body: %q", b)
	}
}

type e2eSecretsPublic struct{}

func (e2eSecretsPublic) AppSecret(context.Context, *channeldomain.ChannelConnection) (string, error) {
	return "secret", nil
}
func (e2eSecretsPublic) CheckVerifyToken(context.Context, string) (bool, error) { return false, nil }
