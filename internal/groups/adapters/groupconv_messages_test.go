package adapters

// GROUPCONV.2 (ADR-0061 G2, migration 000210) on a real PostgreSQL, runtime role under RLS: an enabled group's messages reach its conversation in
// `messages` (once, with author, reply and one media download), pending/excluded groups and the flag off change nothing, the lifecycle follows the
// 1:1 rules, a new conversation is backfilled idempotently, and only who may read groups sees any of it.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	channeldomain "github.com/omnira/omnira/internal/channels/domain"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	"github.com/omnira/omnira/internal/worker/delivery"
)

type g2 struct {
	*env
	tenant uuid.UUID
	conn   channeldomain.ChannelConnection
	queue  uuid.UUID // the tenant's default queue
	intake *Intake
}

func newG2(t *testing.T, flag bool) *g2 {
	e := newEnv(t)
	tenant, conn := e.tenant()
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = e.seed.Exec(bg, `DELETE FROM conversations WHERE tenant_id=$1`, tenant)
		_, _ = e.seed.Exec(bg, `DELETE FROM queues WHERE tenant_id=$1`, tenant)
	})
	q := uuid.New()
	e.exec(`INSERT INTO queues (id, tenant_id, name, is_default) VALUES ($1,$2,'Padrão',true)`, q, tenant)
	return &g2{env: e, tenant: tenant, conn: conn, queue: q, intake: NewIntake(e.app, channeladapters.NewPostgresWebhookEventStore(e.app)).WithConversations(flag)}
}

func (g *g2) process(key string, m channeldomain.InboundGroupMessage) (bool, bool) {
	g.t.Helper()
	ing, dup, err := g.intake.ProcessGroupMessage(g.ctx, g.conn, key, "message.any", "digest-"+key, m)
	if err != nil {
		g.t.Fatalf("%s: %v", key, err)
	}
	return ing, dup
}

func (g *g2) openConversations(group uuid.UUID) []uuid.UUID {
	g.t.Helper()
	rows, err := g.seed.Query(g.ctx, `SELECT id FROM conversations WHERE tenant_id=$1 AND wa_group_id=$2 ORDER BY created_at`, g.tenant, group)
	if err != nil {
		g.t.Fatal(err)
	}
	defer rows.Close()
	var out []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			g.t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

// as runs fn as a member of the tenant (RLS applies), in one transaction.
func (g *g2) as(tenant, user uuid.UUID, fn func(ctx context.Context, q platformdb.Querier)) {
	g.t.Helper()
	if err := platformdb.WithTenantSession(g.ctx, g.app, user, false, func(c context.Context) error {
		tc, err := tenancydomain.NewTenantContext(tenant, user, tenancydomain.AccessSourceDirect)
		if err != nil {
			return err
		}
		fn(tenancydomain.WithTenantContext(c, tc), platformdb.QuerierFromContext(c, g.app))
		return nil
	}); err != nil {
		g.t.Fatal(err)
	}
}

func TestG2EnabledGroupMessageReachesItsConversationOnceWithAuthorAndReply(t *testing.T) {
	g := newG2(t, true)
	group := g.group(g.tenant, g.conn, jid1, "Grupo NOC", true)
	now := time.Now().UTC().Add(-time.Minute)

	m1 := groupMsg(g.conn, jid1, "false_"+jid1+"_AAA_111@lid", "o link caiu", now)
	m1.AuthorJID, m1.AuthorName = "5511912345678@c.us", "Rafael"
	if ing, dup := g.process("k1", m1); !ing || dup {
		t.Fatalf("first: ingested=%v duplicate=%v", ing, dup)
	}
	// the same webhook twice, and the same message under another event id
	if ing, dup := g.process("k1", m1); ing || !dup {
		t.Fatalf("same event: ingested=%v duplicate=%v", ing, dup)
	}
	if ing, dup := g.process("k1-again", m1); ing || !dup {
		t.Fatalf("same message, new event: ingested=%v duplicate=%v", ing, dup)
	}
	convs := g.openConversations(group)
	if len(convs) != 1 {
		t.Fatalf("one conversation for the group, got %d", len(convs))
	}
	conv := convs[0]
	var kind, mode, status, title string
	var queue *uuid.UUID
	if err := g.seed.QueryRow(g.ctx, `SELECT conversation_kind, automation_mode, status, title, queue_id FROM conversations WHERE id=$1`, conv).Scan(&kind, &mode, &status, &title, &queue); err != nil {
		t.Fatal(err)
	}
	if kind != "group" || mode != "none" || status != "open" || title != "Grupo NOC" || queue == nil || *queue != g.queue {
		t.Fatalf("conversation shape: %s %s %s %q %v", kind, mode, status, title, queue)
	}
	if n := g.count(`SELECT count(*) FROM messages WHERE conversation_id=$1`, conv); n != 1 {
		t.Fatalf("the message must be in messages exactly once, got %d", n)
	}
	var first uuid.UUID
	var participant *uuid.UUID
	var inGroup bool
	var direction, body, pmid string
	if err := g.seed.QueryRow(g.ctx, `SELECT id, sender_channel_participant_id, in_group_conversation, direction, body, provider_message_id FROM messages WHERE conversation_id=$1`, conv).
		Scan(&first, &participant, &inGroup, &direction, &body, &pmid); err != nil {
		t.Fatal(err)
	}
	if participant == nil || !inGroup || direction != "inbound" || body != "o link caiu" || pmid != m1.ProviderMessageID {
		t.Fatalf("mirrored row: participant=%v group=%v %s %q %s", participant, inGroup, direction, body, pmid)
	}
	if n := g.count(`SELECT count(*) FROM channel_participants WHERE id=$1 AND external_participant_id='5511912345678@c.us'`, *participant); n != 1 {
		t.Fatal("author is not the group participant")
	}

	// a reply quoting m1 by the bare id resolves inside the conversation
	m2 := groupMsg(g.conn, jid1, "false_"+jid1+"_BBB_222@lid", "já verifiquei", now.Add(time.Second))
	m2.ReplyToExternalID = "AAA"
	g.process("k2", m2)
	if n := g.count(`SELECT count(*) FROM messages WHERE conversation_id=$1 AND provider_message_id=$2 AND reply_to_message_id=$3`, conv, m2.ProviderMessageID, first); n != 1 {
		t.Fatal("reply not resolved to the quoted message")
	}

	// none of the 1:1 automation: no routing job, no flow/intelligence event for the copy, no placeholder ticket
	if n := g.count(`SELECT count(*) FROM outbox_events WHERE tenant_id=$1 AND aggregate_id=$2`, g.tenant, conv.String()); n != 0 {
		t.Fatalf("jobs queued for the group conversation: %d", n)
	}
	if n := g.count(`SELECT count(*) FROM outbox_events o JOIN messages m ON m.id::text = o.aggregate_id WHERE m.conversation_id=$1 AND o.payload->>'kind' <> 'group'`, conv); n != 0 {
		t.Fatalf("1:1 intelligence/context events for group messages: %d", n)
	}
	// G3b: the group AI event comes from the one stored row (kind group, the group as container), and nothing is written to the capture
	if n := g.count(`SELECT count(*) FROM outbox_events o JOIN messages m ON m.id::text = o.aggregate_id
		WHERE m.conversation_id=$1 AND o.payload->>'kind'='group' AND o.payload->>'container_id'=$2::text`, conv, group); n != 2 {
		t.Fatalf("one group event per group message, got %d", n)
	}
	if n := g.count(`SELECT count(*) FROM wa_group_messages WHERE group_id=$1`, group); n != 0 {
		t.Fatalf("G3b: a message in the conversation must not also be written to the capture, got %d", n)
	}
	if n := g.count(`SELECT count(*) FROM tickets WHERE conversation_id=$1`, conv); n != 0 {
		t.Fatalf("tickets for the group conversation: %d", n)
	}

	// a from-me message typed on the phone (no OMNIRA send matches it) goes in as a "device" outbound message (G2b), only there (G3b)
	mine := groupMsg(g.conn, jid1, "true_"+jid1+"_CCC", "nós respondemos pelo celular", now.Add(2*time.Second))
	mine.FromMe = true
	if ing, _ := g.process("k3", mine); !ing {
		t.Fatal("from-me group message not stored")
	}
	if n := g.count(`SELECT count(*) FROM wa_group_messages WHERE group_id=$1`, group); n != 0 {
		t.Fatalf("G3b: the phone message must not also be captured, got %d", n)
	}
	if n := g.count(`SELECT count(*) FROM messages WHERE conversation_id=$1 AND provider_message_id=$2 AND direction='outbound' AND status='sent'
		AND sent_by_user_id IS NULL AND sent_by_installation_id IS NULL AND idempotency_key IS NULL`, conv, mine.ProviderMessageID); n != 1 {
		t.Fatal("the phone's message is not in the conversation as a device message")
	}
	if n := g.count(`SELECT count(*) FROM messages WHERE conversation_id=$1`, conv); n != 3 {
		t.Fatalf("messages in the conversation: %d, want 3", n)
	}
}

func TestG2PendingExcludedAndFlagOffAreNeverMirrored(t *testing.T) {
	g := newG2(t, true)
	excluded := g.stateGroup(g.tenant, g.conn, jid2, readingExcluded)
	pending := g.stateGroup(g.tenant, g.conn, jid3, readingPending)
	g.pendingCapture(g.tenant, true) // pending capture stores the pending group's text, which must still never reach the inbox
	now := time.Now().UTC().Add(-time.Minute)
	if ing, _ := g.process("p1", groupMsg(g.conn, jid3, "p1", "pendente", now)); !ing {
		t.Fatal("pending capture did not store the message")
	}
	if ing, _ := g.process("x1", groupMsg(g.conn, jid2, "x1", "excluido", now)); ing {
		t.Fatal("an excluded group's message was stored")
	}
	if n := g.count(`SELECT count(*) FROM conversations WHERE wa_group_id IN ($1,$2)`, excluded, pending); n != 0 {
		t.Fatalf("conversations for pending/excluded groups: %d", n)
	}
	if n := g.count(`SELECT count(*) FROM messages WHERE tenant_id=$1`, g.tenant); n != 0 {
		t.Fatalf("messages for pending/excluded groups: %d", n)
	}

	// flag off: an enabled group behaves exactly as before G2 (group store only)
	off := newG2(t, false)
	enabled := off.group(off.tenant, off.conn, jid1, "Grupo", true)
	m := groupMsg(off.conn, jid1, "o1", "ola", now)
	m.Type, m.Media = "image", &channeldomain.InboundMedia{Kind: channeldomain.MediaKindImage, MediaRef: "http://waha/f1", MimeType: "image/jpeg"}
	if ing, _ := off.process("o1", m); !ing {
		t.Fatal("flag off: the enabled group's message was not stored")
	}
	if n := off.count(`SELECT count(*) FROM conversations WHERE tenant_id=$1`, off.tenant) + off.count(`SELECT count(*) FROM messages WHERE tenant_id=$1`, off.tenant); n != 0 {
		t.Fatalf("flag off wrote %d conversations/messages", n)
	}
	if n := off.count(`SELECT count(*) FROM wa_group_message_media mm JOIN wa_group_messages w ON w.id=mm.group_message_id WHERE w.group_id=$1`, enabled); n != 1 {
		t.Fatalf("flag off: the group pipeline must still own the download, got %d", n)
	}
}

func TestG2MediaIsDownloadedOnceByTheInboxPipeline(t *testing.T) {
	g := newG2(t, true)
	group := g.group(g.tenant, g.conn, jid1, "Grupo", true)
	m := groupMsg(g.conn, jid1, "img1", "", time.Now().UTC())
	m.Type, m.Media = "image", &channeldomain.InboundMedia{Kind: channeldomain.MediaKindImage, MediaRef: "http://waha/api/files/img1.jpg", MimeType: "image/jpeg", SizeBytes: 1234}
	if ing, _ := g.process("img1", m); !ing {
		t.Fatal("not stored")
	}
	if n := g.count(`SELECT count(*) FROM message_media mm JOIN messages x ON x.id=mm.message_id WHERE x.provider_message_id='img1' AND x.tenant_id=$1 AND x.media_ref<>'' AND x.message_type='image'`, g.tenant); n != 1 {
		t.Fatalf("the inbox pipeline must fetch it once, got %d", n)
	}
	if n := g.count(`SELECT count(*) FROM wa_group_message_media mm JOIN wa_group_messages w ON w.id=mm.group_message_id WHERE w.group_id=$1`, group); n != 0 {
		t.Fatalf("the group pipeline would download it a second time: %d", n)
	}
	if n := g.count(`SELECT count(*) FROM wa_group_messages WHERE group_id=$1`, group); n != 0 {
		t.Fatalf("G3b: the message is stored once, in the conversation; the capture got %d rows", n)
	}
}

func TestG2ClosedConversationFollowsTheOneToOneLifecycle(t *testing.T) {
	g := newG2(t, true)
	group := g.group(g.tenant, g.conn, jid1, "Grupo", true)
	other := uuid.New()
	g.exec(`INSERT INTO queues (id, tenant_id, name) VALUES ($1,$2,'Redes')`, other, g.tenant)
	now := time.Now().UTC().Add(-time.Hour)
	g.process("a", groupMsg(g.conn, jid1, "a", "primeira", now))
	first := g.openConversations(group)[0]
	// someone moved it to another queue and finalized it
	g.exec(`UPDATE conversations SET queue_id=$2 WHERE id=$1`, first, other)
	g.exec(`UPDATE conversations SET status='closed', closed_at=now() WHERE id=$1`, first)

	g.process("b", groupMsg(g.conn, jid1, "b", "voltou a cair", now.Add(time.Minute)))
	convs := g.openConversations(group)
	if len(convs) != 2 || convs[0] != first {
		t.Fatalf("a new message after closing must open a NEW conversation (never reopen): %v", convs)
	}
	second := convs[1]
	var status string
	var queue *uuid.UUID
	if err := g.seed.QueryRow(g.ctx, `SELECT status, queue_id FROM conversations WHERE id=$1`, second).Scan(&status, &queue); err != nil {
		t.Fatal(err)
	}
	if status != "open" || queue == nil || *queue != other {
		t.Fatalf("the new conversation: status %s queue %v (want the group's previous queue %s)", status, queue, other)
	}
	if n := g.count(`SELECT count(*) FROM conversations WHERE id=$1 AND status='closed'`, first); n != 1 {
		t.Fatal("the finalized conversation was reopened")
	}
	if n := g.count(`SELECT count(*) FROM messages WHERE conversation_id=$1`, first); n != 1 {
		t.Fatalf("old conversation: %d messages", n)
	}
	// the backfill of the new conversation skips what is already in the old one: only the new message
	if n := g.count(`SELECT count(*) FROM messages WHERE conversation_id=$1`, second); n != 1 {
		t.Fatalf("new conversation: %d messages, want 1", n)
	}
}

func TestG2NewConversationIsBackfilledIdempotently(t *testing.T) {
	// history from before the flag: stored in the group store only
	before := newG2(t, false)
	group := before.group(before.tenant, before.conn, jid1, "Grupo", true)
	base := time.Now().UTC().Add(-2 * time.Hour)
	for i, body := range []string{"um", "dois", "tres"} {
		m := groupMsg(before.conn, jid1, "h"+body, body, base.Add(time.Duration(i)*time.Minute))
		if body == "tres" {
			m.ReplyToExternalID = "hum"
		}
		before.process("h"+body, m)
	}
	img := groupMsg(before.conn, jid1, "himg", "", base.Add(5*time.Minute))
	img.Type, img.Media = "image", &channeldomain.InboundMedia{Kind: channeldomain.MediaKindImage, MediaRef: "http://waha/old.jpg", MimeType: "image/jpeg"}
	before.process("himg", img)
	mine := groupMsg(before.conn, jid1, "hmine", "nosso", base.Add(6*time.Minute))
	mine.FromMe = true
	before.process("hmine", mine)

	// flag on now: the next message opens the conversation, which receives the history
	g := &g2{env: before.env, tenant: before.tenant, conn: before.conn, queue: before.queue,
		intake: NewIntake(before.app, channeladapters.NewPostgresWebhookEventStore(before.app)).WithConversations(true)}
	g.process("live", groupMsg(g.conn, jid1, "live", "agora", time.Now().UTC()))
	conv := g.openConversations(group)[0]
	if n := g.count(`SELECT count(*) FROM messages WHERE conversation_id=$1`, conv); n != 5 {
		t.Fatalf("3 texts + 1 image + the live message, from-me excluded: got %d", n)
	}
	if n := g.count(`SELECT count(*) FROM messages WHERE conversation_id=$1 AND provider_message_id='htres' AND reply_to_message_id = (SELECT id FROM messages WHERE conversation_id=$1 AND provider_message_id='hum')`, conv); n != 1 {
		t.Fatal("backfilled reply not resolved")
	}
	if n := g.count(`SELECT count(*) FROM messages WHERE conversation_id=$1 AND provider_message_id='hum' AND created_at < (SELECT created_at FROM messages WHERE conversation_id=$1 AND provider_message_id='live')`, conv); n != 1 {
		t.Fatal("history must sort before the live message (created_at = sent_at)")
	}
	// the copied image keeps its type but is not downloaded again
	if n := g.count(`SELECT count(*) FROM messages x WHERE x.conversation_id=$1 AND x.provider_message_id='himg' AND x.message_type='image' AND x.media_ref=''
	                  AND NOT EXISTS (SELECT 1 FROM message_media mm WHERE mm.message_id=x.id)`, conv); n != 1 {
		t.Fatal("the backfilled image must not be fetched again")
	}
	var again int64
	if err := platformdb.WithSystemTenantSession(g.ctx, g.app, g.tenant, func(c context.Context) error {
		var err error
		again, err = BackfillGroupConversation(c, platformdb.QuerierFromContext(c, g.app), g.tenant, group, conv)
		return err
	}); err != nil || again != 0 {
		t.Fatalf("second backfill: %d rows, %v", again, err)
	}
	if n := g.count(`SELECT count(*) FROM messages WHERE conversation_id=$1`, conv); n != 5 {
		t.Fatalf("after a second backfill: %d", n)
	}
}

// The manual endpoint (GROUPCONV.1) backfills the conversation it creates, once, as the person (RLS), and never twice.
func TestG2AttendanceEndpointBackfills(t *testing.T) {
	g := newG2(t, false) // history arrives while the flag is off
	group := g.group(g.tenant, g.conn, jid1, "Grupo", true)
	for i := 0; i < 3; i++ {
		id := []string{"e1", "e2", "e3"}[i]
		g.process(id, groupMsg(g.conn, jid1, id, "msg "+id, time.Now().UTC().Add(time.Duration(i-10)*time.Minute)))
	}
	supervisor := g.member(g.tenant, "tenant_supervisor", "active")
	h := NewHandler(g.app, auditadapters.NewPostgresAuditEventRepository(g.app), &fakeDir{}).WithConversations(true)
	open := func() (int, string) {
		rec := call(t, g.app, g.tenant, supervisor, http.MethodPost, "/x", `{}`, map[string]string{"group_id": group.String()}, h.OpenAttendance)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		id, _ := out["conversation_id"].(string)
		return rec.Code, id
	}
	code, conv := open()
	if code != http.StatusCreated {
		t.Fatalf("open: %d", code)
	}
	if n := g.count(`SELECT count(*) FROM messages WHERE conversation_id=$1`, conv); n != 3 {
		t.Fatalf("backfill by the endpoint: %d", n)
	}
	if code, again := open(); code != http.StatusOK || again != conv {
		t.Fatalf("second open: %d %s", code, again)
	}
	if n := g.count(`SELECT count(*) FROM messages WHERE conversation_id=$1`, conv); n != 3 {
		t.Fatalf("after a second open: %d", n)
	}
}

// Only who may read groups sees the copies, their media and their DTO; tenant B sees nothing; nobody without group.read can write into one.
func TestG2GroupMessagesAreOnlyForWhoMayReadGroups(t *testing.T) {
	g := newG2(t, true)
	group := g.group(g.tenant, g.conn, jid1, "Grupo NOC", true)
	acct := g.account(g.tenant, "Cliente X")
	g.exec(`UPDATE wa_groups SET account_id=$2 WHERE id=$1`, group, acct)
	m := groupMsg(g.conn, jid1, "v1", "segredo do grupo", time.Now().UTC())
	m.AuthorJID, m.AuthorName = "5511987654321@c.us", "Ana"
	g.process("v1", m)
	img := groupMsg(g.conn, jid1, "v2", "", time.Now().UTC())
	img.Type, img.Media = "image", &channeldomain.InboundMedia{Kind: channeldomain.MediaKindImage, MediaRef: "http://waha/v2.jpg", MimeType: "image/jpeg"}
	g.process("v2", img)
	conv := g.openConversations(group)[0]

	supervisor := g.member(g.tenant, "tenant_supervisor", "active")
	agent := g.memberWithoutGroups(g.tenant)                   // a custom role without group keys
	plainAgent := g.member(g.tenant, "tenant_agent", "active") // group.read since 000211 (ADR-0061 "Agentes")
	tenantB, _ := g.env.tenant()
	outsider := g.member(tenantB, "tenant_admin", "active")

	seen := func(tenant, user uuid.UUID) (msgs, media int) {
		g.as(tenant, user, func(ctx context.Context, q platformdb.Querier) {
			if err := q.QueryRow(ctx, `SELECT count(*) FROM messages WHERE conversation_id=$1`, conv).Scan(&msgs); err != nil {
				t.Fatal(err)
			}
			if err := q.QueryRow(ctx, `SELECT count(*) FROM message_media mm JOIN messages x ON true WHERE x.conversation_id=$1 AND mm.message_id=x.id`, conv).Scan(&media); err != nil {
				t.Fatal(err)
			}
		})
		return
	}
	if msgs, media := seen(g.tenant, supervisor); msgs != 2 || media != 1 {
		t.Fatalf("supervisor (group.read): %d messages, %d media", msgs, media)
	}
	if msgs, media := seen(g.tenant, agent); msgs != 0 || media != 0 {
		t.Fatalf("agent without group.read: %d messages, %d media", msgs, media)
	}
	if msgs, media := seen(g.tenant, plainAgent); msgs != 2 || media != 1 {
		t.Fatalf("tenant_agent (group.read): %d messages, %d media", msgs, media)
	}
	if msgs, media := seen(tenantB, outsider); msgs != 0 || media != 0 {
		t.Fatalf("tenant B: %d messages, %d media", msgs, media)
	}
	// the media row read directly by its message id (what the media route does)
	var mediaRows int
	g.as(g.tenant, agent, func(ctx context.Context, q platformdb.Querier) {
		_ = q.QueryRow(ctx, `SELECT count(*) FROM message_media WHERE tenant_id=$1 AND message_id IN (SELECT id FROM messages WHERE provider_message_id='v2')`, g.tenant).Scan(&mediaRows)
	})
	if n := g.count(`SELECT count(*) FROM message_media mm JOIN messages x ON x.id=mm.message_id WHERE x.provider_message_id='v2'`); n != 1 || mediaRows != 0 {
		t.Fatalf("media row exists (%d) but must be invisible to the agent (%d)", n, mediaRows)
	}
	// writing: an agent cannot slip a message into the group conversation (even claiming it is not a group's)
	werr := platformdb.WithTenantSession(g.ctx, g.app, agent, false, func(c context.Context) error {
		_, err := platformdb.QuerierFromContext(c, g.app).Exec(c, `INSERT INTO messages (tenant_id, conversation_id, direction, body, in_group_conversation) VALUES ($1,$2,'inbound','x',false)`, g.tenant, conv)
		return err
	})
	if werr == nil || !strings.Contains(werr.Error(), "row-level security") {
		t.Fatalf("an agent without group.read wrote into a group conversation (want an RLS refusal): %v", werr)
	}

	// the inbox DTO: kind, group name, company, author
	list := func(user uuid.UUID) (int, map[string]any, []map[string]any) {
		var conversation map[string]any
		var messages []map[string]any
		code := 0
		g.as(g.tenant, user, func(ctx context.Context, _ platformdb.Querier) {
			h := inboxadapters.NewInboxAPIHandler(g.app).WithGroupConversations(true)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/x", nil).WithContext(ctx)
			req.SetPathValue("conversation_id", conv.String())
			h.GetConversation(rec, req)
			code = rec.Code
			_ = json.Unmarshal(rec.Body.Bytes(), &conversation)
			rec = httptest.NewRecorder()
			h.ListMessages(rec, req)
			var page struct {
				Items []map[string]any `json:"items"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &page)
			messages = page.Items
		})
		return code, conversation, messages
	}
	code, c, msgs := list(supervisor)
	if code != http.StatusOK || c["conversation_kind"] != "group" || c["group_name"] != "Grupo NOC" || c["group_account_id"] != acct.String() || c["group_account_name"] != "Cliente X" {
		t.Fatalf("conversation DTO: %d %v", code, c)
	}
	var text map[string]any
	for _, it := range msgs {
		if it["body"] == "segredo do grupo" {
			text = it
		}
	}
	if text == nil || text["author_name"] != "Ana" || text["author_phone"] != "+5511987654321" || text["author_participant_id"] == nil {
		t.Fatalf("message DTO: %v", msgs)
	}
	if code, _, msgs := list(agent); code != http.StatusNotFound || len(msgs) != 0 {
		t.Fatalf("agent DTO: %d, %d messages", code, len(msgs))
	}
	// the plain agent attends the group like a private conversation: same DTO, author identity included
	if code, c, msgs := list(plainAgent); code != http.StatusOK || c["conversation_kind"] != "group" || len(msgs) != 2 {
		t.Fatalf("tenant_agent DTO: %d %v, %d messages", code, c, len(msgs))
	}
}

// G2b: WAHA echoes what OMNIRA sends to a group as a from-me group message. The message is stored ONCE (by the send path, with its author):
// the echo matches the reserved id (text, before or after the send's answer) or the stored provider id; a file's echo that beats the send's
// answer is a "device" row until the delivery worker names the id and removes it. G3b: the raw echo is not stored anywhere else either. A
// message typed on the phone itself appears as "device", the kind the inbox already shows, and the inbox reads it so; with no attendance open
// it is captured.
func TestG2bTheEchoOfOurSendIsStoredOnceAndPhoneMessagesAreDevice(t *testing.T) {
	g := newG2(t, true)
	group := g.group(g.tenant, g.conn, jid1, "Grupo NOC", true)
	g.process("in1", groupMsg(g.conn, jid1, "false_"+jid1+"_IN1_111@lid", "bom dia", time.Now().UTC().Add(-time.Minute)))
	conv := g.openConversations(group)[0]
	supervisor := g.member(g.tenant, "tenant_supervisor", "active")
	echo := func(key, id, body string) {
		m := groupMsg(g.conn, jid1, id, body, time.Now().UTC())
		m.FromMe, m.AuthorJID = true, "5511900000000@c.us"
		if ing, dup := g.process(key, m); !ing && !dup {
			t.Fatalf("%s: the echo must be recognized (stored or a duplicate)", key)
		}
	}
	rows := func() int { return g.count(`SELECT count(*) FROM messages WHERE conversation_id=$1`, conv) }

	// text: the reserved id is committed before WAHA is called, so the echo is recognized even before the answer
	text := uuid.New()
	g.exec(`INSERT INTO messages (id, tenant_id, conversation_id, channel_connection_id, direction, body, status, sent_by_user_id, idempotency_key, reserved_provider_message_id)
		VALUES ($1,$2,$3,$4,'outbound','já verificamos','queued',$5,'g2b-echo-1','RSV77')`, text, g.tenant, conv, g.conn.ID, supervisor)
	echo("e1", "true_"+jid1+"_RSV77_5511900000000@c.us", "já verificamos")
	if n := rows(); n != 2 {
		t.Fatalf("text echo before the answer duplicated the message: %d rows", n)
	}
	g.exec(`UPDATE messages SET status='sent', provider_message_id=$2 WHERE id=$1`, text, "true_"+jid1+"_RSV77_5511900000000@c.us")
	echo("e1-again", "true_"+jid1+"_RSV77_5511900000000@lid", "já verificamos") // the same message under another event and participant form
	if n := rows(); n != 2 {
		t.Fatalf("text echo after the answer duplicated the message: %d rows", n)
	}

	// a file: no reserved id; its echo arrives while the delivery still waits for WAHA's answer
	file := uuid.New()
	g.exec(`INSERT INTO messages (id, tenant_id, conversation_id, channel_connection_id, direction, message_type, body, status, sent_by_user_id, idempotency_key)
		VALUES ($1,$2,$3,$4,'outbound','image','print','queued',$5,'g2b-echo-2')`, file, g.tenant, conv, g.conn.ID, supervisor)
	fileID := "true_" + jid1 + "_MED77_5511900000000@c.us"
	echo("e2", fileID, "print")
	if n := g.count(`SELECT count(*) FROM messages WHERE conversation_id=$1 AND provider_message_id=$2 AND sent_by_user_id IS NULL`, conv, fileID); n != 1 {
		t.Fatal("the early file echo must be a device row for now")
	}
	ds := delivery.NewPostgresOutboundStore(g.app)
	if err := ds.RunForMessage(g.ctx, file, func(ctx context.Context) error { return ds.MarkSent(ctx, file, fileID) }); err != nil {
		t.Fatalf("MarkSent with an early echo: %v", err)
	}
	if n := g.count(`SELECT count(*) FROM messages WHERE conversation_id=$1 AND provider_message_id=$2`, conv, fileID); n != 1 {
		t.Fatal("the file must be stored once")
	}
	if n := g.count(`SELECT count(*) FROM messages WHERE id=$1 AND provider_message_id=$2 AND status='sent' AND sent_by_user_id=$3`, file, fileID, supervisor); n != 1 {
		t.Fatal("the person's file message must keep the provider id and its author")
	}
	echo("e2-late", fileID, "print") // a late redelivery of the same echo (a duplicate for the group store too)
	if n := rows(); n != 3 {
		t.Fatalf("after the file: %d rows, want 3 (inbound, text, file)", n)
	}
	if n := g.count(`SELECT count(*) FROM wa_group_messages WHERE group_id=$1`, group); n != 0 {
		t.Fatalf("G3b: echoes of our sends are not captured: %d", n)
	}

	// typed on the phone: a device message, read by the inbox as sender_kind "device"
	phone := "true_" + jid1 + "_PHN77_5511900000000@c.us"
	echo("e3", phone, "respondi pelo celular")
	if n := rows(); n != 4 {
		t.Fatalf("the phone's message: %d rows, want 4", n)
	}
	var kinds map[string]string
	g.as(g.tenant, supervisor, func(ctx context.Context, _ platformdb.Querier) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/x", nil).WithContext(ctx)
		req.SetPathValue("conversation_id", conv.String())
		inboxadapters.NewInboxAPIHandler(g.app).WithGroupConversations(true).ListMessages(rec, req)
		var page struct {
			Items []struct {
				ID         string `json:"id"`
				Body       string `json:"body"`
				SenderKind string `json:"sender_kind"`
			} `json:"items"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &page)
		kinds = map[string]string{}
		for _, it := range page.Items {
			kinds[it.Body] = it.SenderKind
		}
	})
	if kinds["respondi pelo celular"] != "device" || kinds["já verificamos"] != "agent" || kinds["print"] != "agent" || kinds["bom dia"] != "" {
		t.Fatalf("sender kinds in the inbox: %v", kinds)
	}

	// with no attendance open, a phone message never opens one
	g.exec(`UPDATE conversations SET status='closed' WHERE id=$1`, conv)
	echo("e4", "true_"+jid1+"_PHN78_5511900000000@c.us", "depois de encerrar")
	if n := g.count(`SELECT count(*) FROM conversations WHERE tenant_id=$1 AND wa_group_id=$2`, g.tenant, group); n != 1 {
		t.Fatalf("a phone message opened an attendance: %d conversations", n)
	}
	if n := g.count(`SELECT count(*) FROM wa_group_messages WHERE group_id=$1 AND from_me AND provider_message_id LIKE '%PHN78%'`, group); n != 1 {
		t.Fatalf("G3b: a phone message with no attendance open is captured, got %d", n)
	}
}

// Codex MEDIUM (G2b): a file's echo that arrives WHILE the delivery worker is recording the provider id (its transaction not committed yet)
// used to miss both guards: the intake could not see the uncommitted id, and the worker's DELETE could not see the intake's row. With the
// group-echo lock on both sides the intake waits for the worker's commit and then recognizes the message as ours: stored once.
func TestG2bAnEchoDuringTheSendAnswerIsNotDuplicated(t *testing.T) {
	g := newG2(t, true)
	group := g.group(g.tenant, g.conn, jid1, "Grupo NOC", true)
	g.process("in1", groupMsg(g.conn, jid1, "false_"+jid1+"_IN1_111@lid", "bom dia", time.Now().UTC().Add(-time.Minute)))
	conv := g.openConversations(group)[0]
	supervisor := g.member(g.tenant, "tenant_supervisor", "active")
	file := uuid.New()
	g.exec(`INSERT INTO messages (id, tenant_id, conversation_id, channel_connection_id, direction, message_type, body, status, sent_by_user_id, idempotency_key)
		VALUES ($1,$2,$3,$4,'outbound','image','print','queued',$5,'g2b-race-1')`, file, g.tenant, conv, g.conn.ID, supervisor)
	sentID := "true_" + jid1 + "_RACE1_5511900000000@c.us"
	echoID := "true_" + jid1 + "_RACE1_5511900000000@lid" // the same message under the other participant form: no unique-key collision to hide the race

	ds := delivery.NewPostgresOutboundStore(g.app)
	marked, release, sent := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		sent <- ds.RunForMessage(g.ctx, file, func(ctx context.Context) error {
			if err := ds.MarkSent(ctx, file, sentID); err != nil {
				return err
			}
			close(marked)
			<-release // the worker's transaction stays open while the echo arrives
			return nil
		})
	}()
	select {
	case <-marked:
	case err := <-sent:
		t.Fatalf("MarkSent: %v", err)
	}
	echoed := make(chan error, 1)
	go func() {
		m := groupMsg(g.conn, jid1, echoID, "print", time.Now().UTC())
		m.FromMe, m.AuthorJID = true, "5511900000000@c.us"
		_, _, err := g.intake.ProcessGroupMessage(g.ctx, g.conn, "race-echo", "message.any", "digest-race-echo", m)
		echoed <- err
	}()
	time.Sleep(500 * time.Millisecond) // the echo now runs (or waits) against the uncommitted send
	close(release)
	if err := <-sent; err != nil {
		t.Fatalf("send transaction: %v", err)
	}
	if err := <-echoed; err != nil {
		t.Fatalf("echo intake: %v", err)
	}
	if n := g.count(`SELECT count(*) FROM messages WHERE conversation_id=$1 AND direction='outbound'`, conv); n != 1 {
		t.Fatalf("the file was stored %d times, want once", n)
	}
	if n := g.count(`SELECT count(*) FROM messages WHERE id=$1 AND status='sent' AND provider_message_id=$2 AND sent_by_user_id=$3`, file, sentID, supervisor); n != 1 {
		t.Fatal("the person's message must keep the provider id and its author")
	}
}
