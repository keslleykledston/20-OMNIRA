package adapters

// ADR-0061 G3 on a real PostgreSQL, runtime role under RLS: the media of a group message that is in attendance has ONE copy (message_media,
// the inbox pipeline, G2) and every group reader reaches it there: the Groups tab archive serves the file and the image caption, the AI
// observer reads the caption, and the vision step analyses it exactly once, under the group consent (group_media_enabled), never under the
// 1:1 consent alone. Flag off, pending groups and history captured before the attendance keep the group pipeline, exactly as before.

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	channeldomain "github.com/omnira/omnira/internal/channels/domain"
	mediaadapters "github.com/omnira/omnira/internal/media/adapters"
	mediaports "github.com/omnira/omnira/internal/media/ports"
)

type g3 struct {
	*g2
	group uuid.UUID
	store *mediaadapters.FileStore
	h     *Handler
	admin uuid.UUID
}

func newG3(t *testing.T, flag bool, groupMedia bool) *g3 {
	g := newG2(t, flag)
	store, err := mediaadapters.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g.exec(`INSERT INTO tenant_ai_integrations(tenant_id, provider, enabled, secret_ciphertext, consent_at, group_media_enabled) VALUES($1,'gemini',true,'\x00','now'::timestamptz,$2)`,
		g.tenant, groupMedia)
	return &g3{
		g2:    g,
		group: g.group(g.tenant, g.conn, jid1, "Grupo NOC", true),
		store: store,
		h:     NewHandler(g.app, auditadapters.NewPostgresAuditEventRepository(g.app), &fakeDir{}).WithMediaReader(NewGroupMediaReader(g.app, store)),
		admin: g.member(g.tenant, "tenant_admin", "active"),
	}
}

// image ingests a text-less image of the group and returns its id as the group readers see it (group_message_log, G3b).
func (g *g3) image(jid, pmid string) uuid.UUID {
	g.t.Helper()
	m := groupMsg(g.conn, jid, pmid, "", time.Now().UTC().Add(-time.Minute))
	m.Type, m.Media = "image", &channeldomain.InboundMedia{Kind: channeldomain.MediaKindImage, MediaRef: "http://waha/api/files/" + pmid + ".jpg", MimeType: "image/jpeg", SizeBytes: 10}
	if ing, _ := g.process(pmid, m); !ing {
		g.t.Fatalf("%s not stored", pmid)
	}
	var id uuid.UUID
	if err := g.seed.QueryRow(g.ctx, `SELECT id FROM group_message_log WHERE tenant_id=$1 AND provider_message_id=$2`, g.tenant, pmid).Scan(&id); err != nil {
		g.t.Fatal(err)
	}
	return id
}

// clean publishes a file for a media row of either pipeline (same clean area, keyed by the media row id) and marks the row clean.
func (g *g3) clean(table string, mediaID uuid.UUID, bytes string) {
	g.t.Helper()
	w := mediaports.Work{ID: mediaID, TenantID: g.tenant}
	if err := g.store.PutQuarantine(w, []byte(bytes)); err != nil {
		g.t.Fatal(err)
	}
	if err := g.store.Promote(w); err != nil {
		g.t.Fatal(err)
	}
	g.exec(`UPDATE `+table+` SET status='clean', mime='image/jpeg', sha256='sha-'||id::text WHERE id=$1`, mediaID)
}

func (g *g3) inboxMediaOf(pmid string) uuid.UUID {
	g.t.Helper()
	var id uuid.UUID
	if err := g.seed.QueryRow(g.ctx, `SELECT mm.id FROM message_media mm JOIN messages m ON m.tenant_id=mm.tenant_id AND m.id=mm.message_id
		WHERE m.tenant_id=$1 AND m.provider_message_id=$2`, g.tenant, pmid).Scan(&id); err != nil {
		g.t.Fatalf("inbox media of %s: %v", pmid, err)
	}
	return id
}

func (g *g3) media(user, group, message uuid.UUID) (int, string) {
	g.t.Helper()
	rec := call(g.t, g.app, g.tenant, user, http.MethodGet, "/", "", map[string]string{"group_id": group.String(), "message_id": message.String()}, g.h.Media)
	b, _ := io.ReadAll(rec.Body)
	return rec.Code, string(b)
}

// captions returns the archive's image_caption per message id (nil = none).
func (g *g3) captions(user uuid.UUID) map[string]*string { return g.captionsOf(user, g.group) }

func (g *g3) captionsOf(user, group uuid.UUID) map[string]*string {
	g.t.Helper()
	rec := call(g.t, g.app, g.tenant, user, http.MethodGet, "/?limit=50", "", map[string]string{"group_id": group.String()}, g.h.ListMessages)
	if rec.Code != http.StatusOK {
		g.t.Fatalf("archive list: %d %s", rec.Code, rec.Body.String())
	}
	var page struct {
		Items []struct {
			ID           string  `json:"id"`
			ImageCaption *string `json:"image_caption"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		g.t.Fatal(err)
	}
	out := map[string]*string{}
	for _, it := range page.Items {
		out[it.ID] = it.ImageCaption
	}
	return out
}

func (g *g3) observerCaption(message uuid.UUID) (string, bool) {
	g.t.Helper()
	cands, err := NewPostgresObserverRepository(g.app).Claim(g.ctx, 10000)
	if err != nil {
		g.t.Fatal(err)
	}
	for _, c := range cands {
		if c.ID == message {
			return c.ImageCaption, true
		}
	}
	return "", false
}

func TestG3ArchiveServesTheMediaOfAMessageInAttendance(t *testing.T) {
	g := newG3(t, true, true)
	gm := g.image(jid1, "img-att")
	if n := g.count(`SELECT count(*) FROM wa_group_message_media WHERE group_message_id=$1`, gm); n != 0 {
		t.Fatalf("G2 precondition: the group pipeline must not hold the attended message's media, got %d", n)
	}
	// still being checked by the inbox pipeline: the archive says so (409), not "no media" (404)
	if code, _ := g.media(g.admin, g.group, gm); code != http.StatusConflict {
		t.Fatalf("pending inbox media through the archive: %d, want 409", code)
	}
	g.clean("message_media", g.inboxMediaOf("img-att"), "jpeg-bytes-of-the-attendance")
	if code, body := g.media(g.admin, g.group, gm); code != http.StatusOK || body != "jpeg-bytes-of-the-attendance" {
		t.Fatalf("archive media of an attended message: %d %q, want 200 with the inbox file", code, body)
	}

	// the caption comes from the one analysis (message_media_analysis of the conversation's copy)
	var copyID uuid.UUID
	if err := g.seed.QueryRow(g.ctx, `SELECT id FROM messages WHERE tenant_id=$1 AND provider_message_id='img-att'`, g.tenant).Scan(&copyID); err != nil {
		t.Fatal(err)
	}
	g.exec(`INSERT INTO message_media_analysis(tenant_id, message_id, kind, engine, status, body) VALUES($1,$2,'description','gemini','done','um roteador com a luz vermelha')`, g.tenant, copyID)
	if c := g.captions(g.admin)[gm.String()]; c == nil || *c != "um roteador com a luz vermelha" {
		t.Fatalf("archive caption of an attended image: %v", c)
	}

	// the same rules as before: no group.read = 403, another group's path = 404, tenant B = 404
	if code, _ := g.media(g.memberWithoutGroups(g.tenant), g.group, gm); code != http.StatusForbidden {
		t.Fatalf("member without group.read: %d, want 403", code)
	}
	other := g.env.group(g.tenant, g.conn, jid2, "Outro", true)
	if code, _ := g.media(g.admin, other, gm); code != http.StatusNotFound {
		t.Fatalf("message under another group's path: %d, want 404", code)
	}
	tenantB, _ := g.env.tenant()
	adminB := g.member(tenantB, "tenant_admin", "active")
	rec := call(t, g.app, tenantB, adminB, http.MethodGet, "/", "", map[string]string{"group_id": g.group.String(), "message_id": gm.String()}, g.h.Media)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("tenant B reading A's attended media: %d, want 404", rec.Code)
	}

	// no duplicate rows anywhere (G3b): no capture row, one message, one media row (inbox)
	if n := g.count(`SELECT count(*) FROM wa_group_messages WHERE tenant_id=$1 AND provider_message_id='img-att'`, g.tenant); n != 0 {
		t.Fatalf("capture rows: %d, want 0", n)
	}
	if n := g.count(`SELECT count(*) FROM messages WHERE tenant_id=$1 AND provider_message_id='img-att'`, g.tenant); n != 1 {
		t.Fatalf("conversation messages: %d", n)
	}
	if gm != g.copyOf("img-att") {
		t.Fatal("the group readers must see the message by its id in messages")
	}
	if n := g.count(`SELECT (SELECT count(*) FROM message_media WHERE tenant_id=$1) + (SELECT count(*) FROM wa_group_message_media WHERE tenant_id=$1)`, g.tenant); n != 1 {
		t.Fatalf("media rows across both pipelines: %d, want 1", n)
	}
}

// History captured before the attendance existed keeps its group-pipeline media; the backfill copies it into the conversation without a
// file (G2) and promotes the capture row (G3b): the archive lists the message once, under its conversation id, and still serves the group
// pipeline's file and caption through the promoted row, not "no media".
func TestG3HistoryBeforeTheAttendanceKeepsTheGroupPipeline(t *testing.T) {
	g := newG3(t, false, true) // the history arrives while the flag is still off
	old := g.image(jid1, "img-old")
	var groupMedia uuid.UUID
	if err := g.seed.QueryRow(g.ctx, `SELECT id FROM wa_group_message_media WHERE group_message_id=$1`, old).Scan(&groupMedia); err != nil {
		t.Fatal(err)
	}
	g.clean("wa_group_message_media", groupMedia, "jpeg-bytes-from-the-group-pipeline")
	g.intake.WithConversations(true)
	g.process("t1", groupMsg(g.conn, jid1, "t1", "agora com atendimento", time.Now().UTC())) // opens the conversation; backfill copies img-old
	if n := g.count(`SELECT count(*) FROM messages WHERE tenant_id=$1 AND provider_message_id='img-old' AND media_ref=''`, g.tenant); n != 1 {
		t.Fatalf("backfilled copy without a file: %d", n)
	}
	copyID := g.copyOf("img-old")
	if n := g.count(`SELECT count(*) FROM wa_group_messages WHERE id=$1 AND message_id=$2`, old, copyID); n != 1 {
		t.Fatal("the copied capture row must be promoted to its copy")
	}
	if code, body := g.media(g.admin, g.group, copyID); code != http.StatusOK || body != "jpeg-bytes-from-the-group-pipeline" {
		t.Fatalf("archive media of pre-attendance history: %d %q", code, body)
	}
	g.exec(`INSERT INTO wa_group_message_analysis(tenant_id, group_message_id, kind, engine, status, body) VALUES($1,$2,'description','gemini','done','foto antiga')`, g.tenant, old)
	caps := g.captions(g.admin)
	if c := caps[copyID.String()]; c == nil || *c != "foto antiga" {
		t.Fatalf("caption of promoted history: %v", c)
	}
	if _, listed := caps[old.String()]; listed {
		t.Fatal("the promoted capture row must not be listed next to its copy")
	}
	if code, _ := g.media(g.admin, g.group, old); code != http.StatusNotFound {
		t.Fatalf("the promoted capture id is no longer a message of the archive: %d, want 404", code)
	}
}

// copyOf is the id of the message in `messages` with that provider id.
func (g *g3) copyOf(pmid string) uuid.UUID {
	g.t.Helper()
	var id uuid.UUID
	if err := g.seed.QueryRow(g.ctx, `SELECT id FROM messages WHERE tenant_id=$1 AND provider_message_id=$2`, g.tenant, pmid).Scan(&id); err != nil {
		g.t.Fatalf("message %s: %v", pmid, err)
	}
	return id
}

func TestG3VisionAnalysesAnAttendedImageExactlyOnceUnderTheGroupConsent(t *testing.T) {
	g := newG3(t, true, true)
	g.exec(`UPDATE wa_groups SET ai_observer_enabled=true WHERE id=$1`, g.group)
	gm := g.image(jid1, "img-vis")
	g.clean("message_media", g.inboxMediaOf("img-vis"), "jpeg")

	groupRepo, inboxRepo := NewGroupMediaRepository(g.app), mediaadapters.NewPostgresRepository(g.app)
	for i := 0; i < 2; i++ { // both vision steps, twice: one analysis in total
		if _, err := groupRepo.EnqueueVision(g.ctx, time.Now().Add(-time.Hour), 1000); err != nil {
			t.Fatal(err)
		}
		if _, err := inboxRepo.EnqueueVision(g.ctx, time.Now().Add(-time.Hour), 1000); err != nil {
			t.Fatal(err)
		}
	}
	if n := g.count(`SELECT (SELECT count(*) FROM message_media_analysis WHERE tenant_id=$1) + (SELECT count(*) FROM wa_group_message_analysis WHERE tenant_id=$1)`, g.tenant); n != 1 {
		t.Fatalf("analyses of the attended image across both pipelines: %d, want exactly 1", n)
	}
	// the observer waits for it, then reads its caption
	if _, ok := g.observerCaption(gm); ok {
		t.Fatal("a text-less image without a finished analysis must wait")
	}
	g.exec(`UPDATE message_media_analysis SET status='done', body='print do painel com alarme' WHERE tenant_id=$1`, g.tenant)
	if c, ok := g.observerCaption(gm); !ok || c != "print do painel com alarme" {
		t.Fatalf("observer caption of an attended image: %q ok=%v", c, ok)
	}
	later := groupMsg(g.conn, jid1, "after-img", "e agora?", time.Now().UTC())
	g.process("after-img", later)
	var laterID uuid.UUID
	if err := g.seed.QueryRow(g.ctx, `SELECT id FROM group_message_log WHERE tenant_id=$1 AND provider_message_id='after-img'`, g.tenant).Scan(&laterID); err != nil {
		t.Fatal(err)
	}
	ctxMsgs, err := NewPostgresObserverRepository(g.app).Context(g.ctx, g.tenant, g.group, laterID, time.Now().Add(time.Minute), time.Now().Add(-time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxMsgs) != 1 || ctxMsgs[0].Body != "[imagem] print do painel com alarme" {
		t.Fatalf("observer context: %+v", ctxMsgs)
	}
}

// 1:1 consent alone never sends a group's image to the AI: the attended copy is a group's, so group_media_enabled decides (as it always did
// for the group pipeline). A group that is no longer enabled is not analysed either.
func TestG3OneToOneConsentAloneNeverAnalysesAGroupsImage(t *testing.T) {
	g := newG3(t, true, false)
	g.image(jid1, "img-noconsent")
	g.clean("message_media", g.inboxMediaOf("img-noconsent"), "jpeg")
	inboxRepo := mediaadapters.NewPostgresRepository(g.app)
	if _, err := inboxRepo.EnqueueVision(g.ctx, time.Now().Add(-time.Hour), 1000); err != nil {
		t.Fatal(err)
	}
	if n := g.count(`SELECT count(*) FROM message_media_analysis WHERE tenant_id=$1`, g.tenant); n != 0 {
		t.Fatalf("a group image was analysed under the 1:1 consent only: %d", n)
	}
	// with the group consent but the group excluded afterwards: still nothing
	g.exec(`UPDATE tenant_ai_integrations SET group_media_enabled=true WHERE tenant_id=$1`, g.tenant)
	g.exec(`UPDATE wa_groups SET reading_state='excluded', enabled=false WHERE id=$1`, g.group)
	if _, err := inboxRepo.EnqueueVision(g.ctx, time.Now().Add(-time.Hour), 1000); err != nil {
		t.Fatal(err)
	}
	if n := g.count(`SELECT count(*) FROM message_media_analysis WHERE tenant_id=$1`, g.tenant); n != 0 {
		t.Fatalf("an excluded group's image was analysed: %d", n)
	}
	// a private (1:1) image of the same tenant is still analysed under the 1:1 consent: nothing changes there
	conv, msg := g.conversation(g.tenant, g.conn.ID), uuid.New()
	g.exec(`INSERT INTO messages(id, tenant_id, conversation_id, channel_connection_id, direction, message_type, body, media_ref, mime_type, provider_message_id, status)
		VALUES($1,$2,$3,$4,'inbound','image','','http://waha/x.jpg','image/jpeg','priv-1','received')`, msg, g.tenant, conv, g.conn.ID)
	g.clean("message_media", g.inboxMediaOf("priv-1"), "jpeg")
	if _, err := inboxRepo.EnqueueVision(g.ctx, time.Now().Add(-time.Hour), 1000); err != nil {
		t.Fatal(err)
	}
	if n := g.count(`SELECT count(*) FROM message_media_analysis WHERE tenant_id=$1 AND message_id=$2`, g.tenant, msg); n != 1 {
		t.Fatalf("the private image must still be analysed: %d", n)
	}
}

// Flag off: exactly the pre-G3 behaviour. The group pipeline owns the file, its analysis and the caption; nothing reaches `messages`.
// A pending group under capture also keeps the group pipeline (and is never analysed).
func TestG3FlagOffAndPendingGroupsKeepTheGroupPipeline(t *testing.T) {
	g := newG3(t, false, true)
	gm := g.image(jid1, "img-off")
	var groupMedia uuid.UUID
	if err := g.seed.QueryRow(g.ctx, `SELECT id FROM wa_group_message_media WHERE group_message_id=$1`, gm).Scan(&groupMedia); err != nil {
		t.Fatalf("flag off: the group pipeline must own the download: %v", err)
	}
	g.clean("wa_group_message_media", groupMedia, "group-bytes")
	if code, body := g.media(g.admin, g.group, gm); code != http.StatusOK || body != "group-bytes" {
		t.Fatalf("flag off archive media: %d %q", code, body)
	}
	if _, err := NewGroupMediaRepository(g.app).EnqueueVision(g.ctx, time.Now().Add(-time.Hour), 1000); err != nil {
		t.Fatal(err)
	}
	if _, err := mediaadapters.NewPostgresRepository(g.app).EnqueueVision(g.ctx, time.Now().Add(-time.Hour), 1000); err != nil {
		t.Fatal(err)
	}
	if n := g.count(`SELECT count(*) FROM wa_group_message_analysis WHERE group_message_id=$1`, gm); n != 1 {
		t.Fatalf("flag off: the group vision step analyses it: %d", n)
	}
	if n := g.count(`SELECT (SELECT count(*) FROM messages WHERE tenant_id=$1) + (SELECT count(*) FROM message_media_analysis WHERE tenant_id=$1)`, g.tenant); n != 0 {
		t.Fatalf("flag off wrote %d inbox rows", n)
	}
	g.exec(`UPDATE wa_group_message_analysis SET status='done', body='legenda do grupo' WHERE group_message_id=$1`, gm)
	if c := g.captions(g.admin)[gm.String()]; c == nil || *c != "legenda do grupo" {
		t.Fatalf("flag off caption: %v", c)
	}

	// pending group under capture, flag on: group pipeline, visible only to group.manage, never analysed
	on := newG3(t, true, true)
	pending := on.stateGroup(on.tenant, on.conn, jid3, readingPending)
	on.pendingCapture(on.tenant, true)
	pm := on.image(jid3, "img-pending")
	if n := on.count(`SELECT count(*) FROM wa_group_message_media WHERE group_message_id=$1`, pm); n != 1 {
		t.Fatalf("pending capture: group pipeline row = %d", n)
	}
	if n := on.count(`SELECT count(*) FROM messages WHERE tenant_id=$1`, on.tenant); n != 0 {
		t.Fatalf("pending group reached messages: %d", n)
	}
	agent := on.member(on.tenant, "tenant_agent", "active") // group.read, no group.manage
	if code, _ := on.media(agent, pending, pm); code != http.StatusNotFound {
		t.Fatalf("pending media to an agent without group.manage: %d, want 404", code)
	}
}

// Codex MEDIUM: a provider id is not proven unique across the groups of one line. A message of ANOTHER group with the same provider id
// must never borrow this group's conversation copy (its file or its caption).
func TestG3TheCopyOfOneGroupNeverServesAnotherGroupWithTheSameProviderID(t *testing.T) {
	g := newG3(t, true, true)
	g.image(jid1, "img-shared")
	g.clean("message_media", g.inboxMediaOf("img-shared"), "bytes-of-group-one")
	var copyID uuid.UUID
	if err := g.seed.QueryRow(g.ctx, `SELECT id FROM messages WHERE tenant_id=$1 AND provider_message_id='img-shared'`, g.tenant).Scan(&copyID); err != nil {
		t.Fatal(err)
	}
	g.exec(`INSERT INTO message_media_analysis(tenant_id, message_id, kind, engine, status, body) VALUES($1,$2,'description','gemini','done','legenda do grupo um')`, g.tenant, copyID)

	other := g.env.group(g.tenant, g.conn, jid2, "Outro", true)
	var foreign uuid.UUID
	if err := g.seed.QueryRow(g.ctx, `INSERT INTO wa_group_messages(tenant_id, group_id, provider_message_id, author_name, body, sent_at, media_ref)
		VALUES($1,$2,'img-shared','Autor','', now(), 'ref-other') RETURNING id`, g.tenant, other).Scan(&foreign); err != nil {
		t.Fatal(err)
	}
	// without a file of its own (its own pipeline row gone), the only way to answer 200 would be to borrow the other group's copy
	g.exec(`DELETE FROM wa_group_message_media WHERE tenant_id=$1 AND group_message_id=$2`, g.tenant, foreign)
	code, body := g.media(g.admin, other, foreign)
	if code != http.StatusNotFound || body == "bytes-of-group-one" {
		t.Fatalf("another group's message with the same provider id got this group's file: %d %q", code, body)
	}
	caps := g.captionsOf(g.admin, other)
	if _, listed := caps[foreign.String()]; !listed {
		t.Fatalf("the foreign message must be listed in its own group's archive: %v", caps)
	}
	if c := caps[foreign.String()]; c != nil && *c == "legenda do grupo um" {
		t.Fatal("another group's message with the same provider id got this group's caption")
	}
}
