package adapters_test

// ADR-0062 G2b on a real PostgreSQL, runtime role under RLS: a person answers a WhatsApp group's conversation from the composer through the
// ordinary pipeline (POST .../messages -> outbox job -> delivery worker -> WAHA, here an httptest WAHA behind the real adapter). Only who may
// operate the conversation sends (claim/assignment as in 1:1, group.read through RLS); tenant B, a Hub session and every automatic path
// (system sender, notices) never reach a group; a Cloud API line answers group_send_unsupported.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	"github.com/omnira/omnira/internal/channels/adapters/waha"
	channeldomain "github.com/omnira/omnira/internal/channels/domain"
	channelports "github.com/omnira/omnira/internal/channels/ports"
	messagesadapters "github.com/omnira/omnira/internal/messages/adapters"
	messagesapplication "github.com/omnira/omnira/internal/messages/application"
	"github.com/omnira/omnira/internal/messages/ports"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	"github.com/omnira/omnira/internal/worker/delivery"
)

const g2bJID = "120363000000000201@g.us"

type groupFixture struct {
	*attEnv
	wahaConn, metaConn    uuid.UUID
	conv, metaConv, convB uuid.UUID
	quoted, foreignMsg    uuid.UUID
	quotedPID             string
}

func newGroupFixture(t *testing.T) *groupFixture {
	a := newAttEnv(t)
	f := &groupFixture{attEnv: a, wahaConn: uuid.New(), metaConn: uuid.New(), conv: uuid.New(), metaConv: uuid.New(), convB: uuid.New(), quoted: uuid.New(), foreignMsg: uuid.New()}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = a.seed.Exec(bg, `DELETE FROM conversations WHERE tenant_id IN ($1,$2)`, a.tenantA, a.tenantB)
	})
	conn := func(id, tenant uuid.UUID, provider, kind string) {
		a.exec(`INSERT INTO channel_connections(id,tenant_id,channel,provider,provider_kind,external_number_id,status,capabilities) VALUES($1,$2,'whatsapp',$3,$4,$5,'active','["text"]')`,
			id, tenant, provider, kind, "g2b-"+id.String())
	}
	group := func(conv, tenant, connID uuid.UUID, jid string, assignee uuid.UUID) {
		g := uuid.New()
		a.exec(`INSERT INTO wa_groups (id, tenant_id, channel_connection_id, provider_group_id, name, enabled) VALUES ($1,$2,$3,$4,'Grupo NOC',true)`, g, tenant, connID, jid)
		a.exec(`INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, status, assigned_to_user_id)
			VALUES ($1,$2,$3,$4,'group','Grupo NOC','open',$5)`, conv, tenant, g, connID, assignee)
	}
	conn(f.wahaConn, a.tenantA, "waha", "unofficial")
	conn(f.metaConn, a.tenantA, "meta_cloud", "official")
	group(f.conv, a.tenantA, f.wahaConn, g2bJID, a.supervisor)
	group(f.metaConv, a.tenantA, f.metaConn, "120363000000000202@g.us", a.supervisor)
	connB := uuid.New()
	conn(connB, a.tenantB, "waha", "unofficial")
	group(f.convB, a.tenantB, connB, "120363000000000203@g.us", a.supervisor)
	// a participant's message in the group, and a message of another conversation
	f.quotedPID = "false_" + g2bJID + "_AAA1_5511912345678@c.us"
	a.exec(`INSERT INTO messages (id, tenant_id, conversation_id, channel_connection_id, direction, body, status, provider_message_id) VALUES ($1,$2,$3,$4,'inbound','o link caiu','received',$5)`,
		f.quoted, a.tenantA, f.conv, f.wahaConn, f.quotedPID)
	a.exec(`INSERT INTO messages (id, tenant_id, conversation_id, direction, body, status) VALUES ($1,$2,$3,'inbound','outra conversa','received')`, f.foreignMsg, a.tenantA, a.convA)
	return f
}

// fakeWAHA records what the real WAHA adapter sent.
type fakeWAHA struct {
	mu    sync.Mutex
	calls []wahaCall
}

type wahaCall struct {
	path string
	body map[string]any
}

func (w *fakeWAHA) server(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		w.mu.Lock()
		w.calls = append(w.calls, wahaCall{path: r.URL.Path, body: body})
		w.mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/new-message-id"):
			_, _ = rw.Write([]byte(`{"id":"RSVG2B01"}`))
		case r.URL.Path == "/api/sendText":
			_, _ = rw.Write([]byte(`{"id":"true_` + g2bJID + `_` + body["id"].(string) + `_5511900000000@c.us"}`))
		default:
			_, _ = rw.Write([]byte(`{"id":"true_` + g2bJID + `_MEDIA01_5511900000000@c.us"}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// wahaSender routes every delivery to one WAHA connection through the REAL adapter (what the worker's router does after resolving it).
type wahaSender struct {
	p    *waha.WahaProvider
	conn channeldomain.ChannelConnection
}

func (s wahaSender) SendText(ctx context.Context, _ uuid.UUID, m channeldomain.OutboundTextMessage) (*channeldomain.SendResult, error) {
	return s.p.SendText(ctx, s.conn, m)
}
func (s wahaSender) NewMessageID(ctx context.Context, _ uuid.UUID) (string, error) {
	return s.p.NewMessageID(ctx, s.conn)
}
func (s wahaSender) SendTemplate(context.Context, uuid.UUID, channeldomain.OutboundTemplateMessage) (*channeldomain.SendResult, error) {
	return nil, channelports.ErrCapabilityNotSupported
}
func (s wahaSender) SendInteractive(context.Context, uuid.UUID, channeldomain.OutboundInteractiveMessage) (*channeldomain.SendResult, error) {
	return nil, channelports.ErrCapabilityNotSupported
}
func (s wahaSender) SendMedia(ctx context.Context, _ uuid.UUID, m channeldomain.OutboundMediaMessage) (*channeldomain.SendResult, error) {
	return s.p.SendMedia(ctx, s.conn, m)
}

func (f *groupFixture) deliver(t *testing.T, fake *fakeWAHA, msgID string) {
	t.Helper()
	client, err := waha.NewClient(fake.server(t).URL, "secret", http.DefaultClient)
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
}

func TestAPersonAnswersAGroupFromTheComposerThroughTheOrdinaryPipeline(t *testing.T) {
	f := newGroupFixture(t)
	ctx := context.Background()

	// text, quoting a participant's message
	r := f.sendReq(f.supervisor, f.tenantA, f.conv, "g2b-text-0001", `{"text":"já estamos verificando","reply_to_message_id":"`+f.quoted.String()+`"}`)
	code(t, r, 202, "the assignee answers the group")
	msgID := r.m["id"].(string)
	if n := f.count(`SELECT count(*) FROM messages WHERE id=$1 AND conversation_id=$2 AND direction='outbound' AND status='queued' AND sent_by_user_id=$3
		AND reply_to_message_id=$4 AND in_group_conversation`, msgID, f.conv, f.supervisor, f.quoted); n != 1 {
		t.Fatal("the message row (author, quote, group) is not what was sent")
	}
	if n := f.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id=$1 AND event_type='job.channel.send_text.v1' AND payload='{}'::jsonb`, msgID); n != 1 {
		t.Fatal("the ordinary delivery job was not queued")
	}
	// replay with the same key and body: the same message; another quote under the same key is a different request
	again := f.sendReq(f.supervisor, f.tenantA, f.conv, "g2b-text-0001", `{"text":"já estamos verificando","reply_to_message_id":"`+f.quoted.String()+`"}`)
	if again.code != 200 || again.m["id"] != msgID {
		t.Fatalf("replay: %d %s", again.code, again.body)
	}
	code(t, f.sendReq(f.supervisor, f.tenantA, f.conv, "g2b-text-0001", `{"text":"já estamos verificando"}`), 422, "same key without the quote")
	// a quote from another conversation is refused
	code(t, f.sendReq(f.supervisor, f.tenantA, f.conv, "g2b-text-0002", `{"text":"x","reply_to_message_id":"`+f.foreignMsg.String()+`"}`), 422, "quote from elsewhere")

	fake := &fakeWAHA{}
	f.deliver(t, fake, msgID)
	var send *wahaCall
	for i := range fake.calls {
		if fake.calls[i].path == "/api/sendText" {
			send = &fake.calls[i]
		}
	}
	if send == nil || send.body["chatId"] != g2bJID || send.body["reply_to"] != f.quotedPID || send.body["id"] != "RSVG2B01" || send.body["text"] != "já estamos verificando" {
		t.Fatalf("WAHA got %+v", fake.calls)
	}
	var status, pid string
	if err := f.seed.QueryRow(ctx, `SELECT status, provider_message_id FROM messages WHERE id=$1`, msgID).Scan(&status, &pid); err != nil || status != "sent" || !strings.Contains(pid, "RSVG2B01") {
		t.Fatalf("after delivery: %s %s %v", status, pid, err)
	}

	// media: the same upload/attachment flow, addressed to the group
	up := f.upload(f.supervisor, f.tenantA, f.conv, "foto.png", "image/png", pngFile(t))
	if up.code != 201 {
		t.Fatalf("upload to a group: %d %s", up.code, up.body)
	}
	s := f.sendReq(f.supervisor, f.tenantA, f.conv, "g2b-media-0001", `{"attachment_id":"`+up.m["id"].(string)+`","text":"print do erro","reply_to_message_id":"`+f.quoted.String()+`"}`)
	code(t, s, 202, "a file to the group")
	media := &fakeWAHA{}
	f.deliver(t, media, s.m["id"].(string))
	if len(media.calls) != 1 || media.calls[0].path != "/api/sendImage" || media.calls[0].body["chatId"] != g2bJID || media.calls[0].body["reply_to"] != f.quotedPID ||
		media.calls[0].body["caption"] != "print do erro" {
		t.Fatalf("WAHA media call: %+v", media.calls)
	}
	if n := f.count(`SELECT count(*) FROM messages WHERE id=$1 AND status='sent' AND sent_by_user_id=$2`, s.m["id"], f.supervisor); n != 1 {
		t.Fatal("the file was not marked sent")
	}
}

func TestOnlyWhoMayOperateTheGroupConversationSendsToIt(t *testing.T) {
	f := newGroupFixture(t)
	// a custom role without group.read (tenant_agent holds it since 000214): RLS hides the conversation even when (forced here) it is
	// assigned to them
	noGroupsRole, noGroups := uuid.New(), uuid.New()
	f.exec(`INSERT INTO roles (id, tenant_id, key, name) VALUES ($1,$2,$3,'Agente sem grupos')`, noGroupsRole, f.tenantA, "agent-no-groups-"+noGroupsRole.String())
	f.exec(`INSERT INTO role_permissions (role_id, permission_key) SELECT $1, rp.permission_key FROM role_permissions rp JOIN roles r ON r.id = rp.role_id
		WHERE r.tenant_id IS NULL AND r.key = 'tenant_agent' AND rp.permission_key NOT LIKE 'group.%'`, noGroupsRole)
	f.exec(`INSERT INTO users (id, external_subject, email, status) VALUES ($1,$2,$3,'active')`, noGroups, noGroups.String(), noGroups.String()+"@invalid")
	f.exec(`INSERT INTO memberships (tenant_id, user_id, role_id, status) VALUES ($1,$2,$3,'active')`, f.tenantA, noGroups, noGroupsRole)
	t.Cleanup(func() {
		f.exec(`DELETE FROM memberships WHERE user_id=$1`, noGroups)
		f.exec(`DELETE FROM users WHERE id=$1`, noGroups)
	})
	f.exec(`UPDATE conversations SET assigned_to_user_id=$2 WHERE id=$1`, f.conv, noGroups)
	code(t, f.sendReq(noGroups, f.tenantA, f.conv, "g2b-deny-0001", `{"text":"oi"}`), 404, "a member without group.read")
	// the assignee tenant_agent answers the group like a private conversation (owner decision 2026-12-08)
	f.exec(`UPDATE conversations SET assigned_to_user_id=$2 WHERE id=$1`, f.conv, f.agent1)
	code(t, f.sendReq(f.agent1, f.tenantA, f.conv, "g2b-agent-0001", `{"text":"oi"}`), 202, "the assigned tenant_agent")
	// shared attendance (owner decision 2026-12-23): a colleague's claim does not stop anyone, and nobody has to claim the group
	f.exec(`UPDATE conversations SET assigned_to_user_id=$2 WHERE id=$1`, f.conv, f.supervisor)
	code(t, f.sendReq(f.agent1, f.tenantA, f.conv, "g2b-shared-01", `{"text":"oi"}`), 202, "an agent in a group a colleague holds")
	code(t, f.sendReq(f.agent2, f.tenantA, f.conv, "g2b-shared-02", `{"text":"oi"}`), 202, "another agent in the same group")
	if up := f.upload(f.agent1, f.tenantA, f.conv, "foto.png", "image/png", pngFile(t)); up.code != 201 {
		t.Fatalf("a file in a group a colleague holds: %d %s", up.code, up.body)
	} else {
		code(t, f.sendReq(f.agent1, f.tenantA, f.conv, "g2b-shared-03", `{"attachment_id":"`+up.m["id"].(string)+`"}`), 202, "the file goes out")
	}
	f.exec(`UPDATE conversations SET assigned_to_user_id=NULL WHERE id=$1`, f.conv)
	code(t, f.sendReq(f.agent2, f.tenantA, f.conv, "g2b-unas-0001", `{"text":"oi"}`), 202, "a group nobody holds")
	if n := f.count(`SELECT count(*) FROM conversations WHERE id=$1 AND assigned_to_user_id IS NULL`, f.conv); n != 1 {
		t.Fatal("writing in a group claimed it")
	}
	// a private conversation keeps its rule, and a revoked membership writes nowhere
	f.exec(`UPDATE conversations SET assigned_to_user_id=$2 WHERE id=$1`, f.convA, f.agent1)
	code(t, f.sendReq(f.agent2, f.tenantA, f.convA, "g2b-priv-0001", `{"text":"oi"}`), 403, "a private conversation of a colleague")
	f.exec(`UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, f.tenantA, f.agent2)
	if r := f.sendReq(f.agent2, f.tenantA, f.conv, "g2b-revok-001", `{"text":"oi"}`); r.code != 403 && r.code != 404 {
		t.Fatalf("a revoked membership: %d %s", r.code, r.body)
	}
	// another tenant's group: through tenant A it does not exist, through tenant B the supervisor is no member (404 from the tenant middleware)
	code(t, f.sendReq(f.supervisor, f.tenantA, f.convB, "g2b-xten-0001", `{"text":"oi"}`), 404, "tenant B's group through tenant A")
	code(t, f.sendReq(f.supervisor, f.tenantB, f.convB, "g2b-xten-0002", `{"text":"oi"}`), 404, "tenant B's group as a non-member (the tenant does not exist for them)")
	// a Cloud API line cannot send to a group: an explicit, stable code
	r := f.sendReq(f.supervisor, f.tenantA, f.metaConv, "g2b-meta-0001", `{"text":"oi"}`)
	if r.code != 422 || !strings.HasPrefix(r.body, "group_send_unsupported") {
		t.Fatalf("Cloud API group: %d %q", r.code, r.body)
	}
	if n := f.count(`SELECT count(*) FROM messages WHERE conversation_id IN ($1,$2,$3) AND direction='outbound'`, f.conv, f.metaConv, f.convB); n != 5 {
		t.Fatalf("outbound rows: %d, want the assignee's, the colleagues' three and the unclaimed group's", n)
	}
}

var errHubGuardRefused = errors.New("hub guard: no group.read through the hub")

func TestNoAutomaticPathAndNoHubSessionEverSendsToAGroup(t *testing.T) {
	f := newGroupFixture(t)
	store := messagesadapters.NewPostgresOutboundStore(f.app)
	in := func(user uuid.UUID, source tenancydomain.AccessSource, fn func(ctx context.Context) error) error {
		return platformdb.WithTenantSession(context.Background(), f.app, user, false, func(c context.Context) error {
			tc, err := tenancydomain.NewTenantContext(f.tenantA, user, source)
			if err != nil {
				return err
			}
			return fn(tenancydomain.WithTenantContext(c, tc))
		})
	}
	sender := messagesapplication.NewSender(store, channeladapters.NewPostgresPermissionChecker(f.app))

	// a notice a person's action triggers (ticket opened, protocol, farewell) goes through Send, never Compose: "no channel"
	if err := in(f.supervisor, tenancydomain.AccessSourceDirect, func(ctx context.Context) error {
		_, err := sender.Send(ctx, f.conv, "Protocolo 123 aberto", "ticket-opened-g2b")
		return err
	}); !errors.Is(err, messagesapplication.ErrChannelUnavailable) {
		t.Fatalf("a notice to a group: %v", err)
	}
	// the ticket-opened notice itself
	if err := in(f.supervisor, tenancydomain.AccessSourceDirect, func(ctx context.Context) error {
		return messagesapplication.NewTicketOpenedNotice(sender, store).NotifyTicketOpened(ctx, f.conv, uuid.New(), "T-1")
	}); !errors.Is(err, messagesapplication.ErrChannelUnavailable) {
		t.Fatalf("ticket opened notice: %v", err)
	}
	// the bot / flows / routing notices (system sender)
	var st messagesapplication.SystemSendStatus
	if err := platformdb.WithSystemTenantSession(context.Background(), f.app, f.tenantA, func(ctx context.Context) error {
		var err error
		st, err = messagesapplication.NewSystemSender(store).Send(ctx, f.conv, "Olá! Escolha uma opção", "routing-opened:g2b:1")
		return err
	}); err != nil || st != messagesapplication.SystemNoChannel {
		t.Fatalf("system sender on a group: %s %v", st, err)
	}
	// a Hub session (delegated source) is refused by the member's composer itself. The Hub's write path (the delegated sender, which runs in a
	// system session) answers a group since ADR-0062 G4, but only after its guard proves the delegation (group.read through the hub, queue scope,
	// reply grant: internal/hub/adapters TestG4DelegateClaimsAnswersAndFinalizesAGroup); a guard that refuses leaves nothing written
	if err := platformdb.WithTenantSession(context.Background(), f.app, f.supervisor, false, func(c context.Context) error {
		tc, err := tenancydomain.NewHubServeTenantContext(f.tenantA, f.supervisor, uuid.New(), uuid.New(), uuid.New(), []string{"conversation.reply", "group.read"}, "g2b")
		if err != nil {
			return err
		}
		_, err = sender.Compose(tenancydomain.WithTenantContext(c, tc), f.conv, "oi", "g2b-hub-00001", messagesapplication.ComposeOptions{})
		return err
	}); !errors.Is(err, messagesapplication.ErrForbidden) {
		t.Fatalf("a Hub session composing to a group: %v", err)
	}
	if err := platformdb.WithSystemTenantSession(context.Background(), f.app, f.tenantA, func(ctx context.Context) error {
		_, err := messagesapplication.NewDelegatedSender(store).Send(ctx, f.supervisor, f.conv, "oi", "g2b-hub-00002",
			func(context.Context, *ports.SendContext) error { return errHubGuardRefused })
		return err
	}); !errors.Is(err, errHubGuardRefused) {
		t.Fatalf("the delegated (Hub) sender on a group whose guard refuses: %v", err)
	}
	if n := f.count(`SELECT count(*) FROM messages WHERE conversation_id=$1 AND direction='outbound'`, f.conv); n != 0 {
		t.Fatalf("outbound rows written by automatic paths: %d", n)
	}
	if n := f.count(`SELECT count(*) FROM conversations WHERE id=$1 AND automation_mode='none'`, f.conv); n != 1 {
		t.Fatal("the group conversation left automation_mode none")
	}
}
