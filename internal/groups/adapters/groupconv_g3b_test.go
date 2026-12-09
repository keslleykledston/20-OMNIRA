package adapters

// ADR-0062 G3b (migration 000222) on a real PostgreSQL, runtime role under RLS: a group message is stored ONCE. A message that goes into the
// group's conversation lives only in `messages`; the capture (wa_group_messages) keeps what has no conversation. Opening a conversation
// promotes the copied capture rows and moves what hung off them (AI suggestion, topic link, routing decision, ambiguity, intelligence job) onto
// the copy without losing or duplicating a row. Every group reader sees one row per message through group_message_log, and only who may.

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// logCount counts group_message_log rows of a group as a given person (RLS of the person's session).
func (g *g2) logCount(tenant, user, group uuid.UUID) int {
	g.t.Helper()
	var n int
	g.as(tenant, user, func(ctx context.Context, q platformdb.Querier) {
		if err := q.QueryRow(ctx, `SELECT count(*) FROM group_message_log WHERE group_id=$1`, group).Scan(&n); err != nil {
			g.t.Fatal(err)
		}
	})
	return n
}

func TestG3bAMessageInAttendanceIsStoredOnceAndReadOnce(t *testing.T) {
	g := newG2(t, true)
	group := g.group(g.tenant, g.conn, jid1, "Grupo NOC", true)
	now := time.Now().UTC().Add(-time.Minute)
	for i, body := range []string{"o link caiu", "já verifiquei", "voltou"} {
		g.process("s"+body, groupMsg(g.conn, jid1, "false_"+jid1+"_S"+string(rune('A'+i))+"_1@lid", body, now.Add(time.Duration(i)*time.Second)))
	}
	if n := g.count(`SELECT count(*) FROM wa_group_messages WHERE group_id=$1`, group); n != 0 {
		t.Fatalf("capture rows for messages in attendance: %d, want 0", n)
	}
	if n := g.count(`SELECT count(*) FROM messages m JOIN conversations c ON c.id=m.conversation_id WHERE c.wa_group_id=$1`, group); n != 3 {
		t.Fatalf("messages: %d, want 3", n)
	}
	if n := g.count(`SELECT count(*) FROM group_message_log WHERE group_id=$1`, group); n != 3 {
		t.Fatalf("group_message_log rows: %d, want 3", n)
	}
	// the Groups tab lists them once, by their id in messages
	h := NewHandler(g.app, auditadapters.NewPostgresAuditEventRepository(g.app), &fakeDir{})
	admin := g.member(g.tenant, "tenant_admin", "active")
	rec := call(t, g.app, g.tenant, admin, http.MethodGet, "/?limit=50", "", map[string]string{"group_id": group.String()}, h.ListMessages)
	if rec.Code != http.StatusOK {
		t.Fatalf("archive list: %d %s", rec.Code, rec.Body.String())
	}
	if n := g.count(`SELECT count(*) FROM messages m JOIN conversations c ON c.id=m.conversation_id WHERE c.wa_group_id=$1 AND position(m.id::text in $2) > 0`, group, rec.Body.String()); n != 3 {
		t.Fatalf("the archive must list the 3 messages by their messages id, found %d", n)
	}

	// a private note of the attendance and an unsent send are never part of the group's history
	conv := g.openConversations(group)[0]
	g.exec(`INSERT INTO messages (tenant_id, conversation_id, channel_connection_id, direction, body, status, private, sent_by_user_id)
		VALUES ($1,$2,$3,'outbound','nota interna','noted',true,$4)`, g.tenant, conv, g.conn.ID, admin)
	g.exec(`INSERT INTO messages (tenant_id, conversation_id, channel_connection_id, direction, body, status, sent_by_user_id, idempotency_key)
		VALUES ($1,$2,$3,'outbound','ainda na fila','queued',$4,'g3b-queued')`, g.tenant, conv, g.conn.ID, admin)
	if n := g.count(`SELECT count(*) FROM group_message_log WHERE group_id=$1`, group); n != 3 {
		t.Fatalf("a note or an unsent message reached the group history: %d rows", n)
	}
	// once sent it is part of it, and feeds the group AI once (our send used to reach it as WAHA's echo)
	g.exec(`UPDATE messages SET status='sent', provider_message_id='true_g3b_sent' WHERE tenant_id=$1 AND idempotency_key='g3b-queued'`, g.tenant)
	if n := g.count(`SELECT count(*) FROM group_message_log WHERE group_id=$1 AND from_me`, group); n != 1 {
		t.Fatalf("our sent message in the group history: %d, want 1", n)
	}
	if n := g.count(`SELECT count(*) FROM outbox_events o JOIN messages m ON m.id::text=o.aggregate_id WHERE m.idempotency_key='g3b-queued' AND o.payload->>'kind'='group'`); n != 1 {
		t.Fatalf("group AI events for our send: %d, want 1", n)
	}
	if n := g.count(`SELECT count(*) FROM outbox_events o JOIN messages m ON m.id::text=o.aggregate_id WHERE m.private`); n != 0 {
		t.Fatalf("a private note fed the group AI: %d", n)
	}

	// "Apagar histórico" empties the GROUP ARCHIVE (Groups tab, external API, group AI) up to now; the attendance keeps its own history
	g.exec(`INSERT INTO wa_group_message_suggestions (tenant_id, message_id, category, summary, confidence)
		SELECT $1, m.id, 'info', 'resumo', 0.8 FROM messages m WHERE m.tenant_id=$1 AND m.provider_message_id='true_g3b_sent'`, g.tenant)
	g.process("late-phone", groupMsg(g.conn, jid2, "x", "outro grupo", now)) // unrelated noise in another (unknown) group: dropped
	attended := g.count(`SELECT count(*) FROM messages WHERE tenant_id=$1 AND conversation_id=$2`, g.tenant, conv)
	rec = call(t, g.app, g.tenant, admin, http.MethodDelete, "/", "", map[string]string{"group_id": group.String()}, h.DeleteHistory)
	if rec.Code/100 != 2 {
		t.Fatalf("delete history: %d %s", rec.Code, rec.Body.String())
	}
	if n := g.logCount(g.tenant, admin, group); n != 0 {
		t.Fatalf("group archive after deleting the history: %d rows, want 0", n)
	}
	rec = call(t, g.app, g.tenant, admin, http.MethodGet, "/?limit=50", "", map[string]string{"group_id": group.String()}, h.ListMessages)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "o link caiu") {
		t.Fatalf("the Groups tab still lists the deleted history: %d %s", rec.Code, rec.Body.String())
	}
	if n := g.count(`SELECT count(*) FROM messages WHERE tenant_id=$1 AND conversation_id=$2`, g.tenant, conv); n != attended || n < 5 {
		t.Fatalf("the attendance lost messages: %d, want %d (nothing of the attendance is deleted)", n, attended)
	}
	if n := g.count(`SELECT count(*) FROM wa_group_message_suggestions WHERE tenant_id=$1`, g.tenant); n != 0 {
		t.Fatalf("group AI suggestions of the deleted history: %d, want 0", n)
	}
	// what arrives afterwards is the new archive
	g.process("after", groupMsg(g.conn, jid1, "false_"+jid1+"_AFTER_1@lid", "depois de apagar", time.Now().UTC().Add(time.Second)))
	if n := g.logCount(g.tenant, admin, group); n != 1 {
		t.Fatalf("archive after a new message: %d, want 1", n)
	}
}

// Rows captured BEFORE the attendance (flag off, then on) are copied into the new conversation and promoted: every AI row that hung off them
// moves to the copy, the counts stay the same, the capture rows stay (with their file) and the readers see each message once.
func TestG3bOpeningTheAttendancePromotesTheCaptureAndMovesItsDependents(t *testing.T) {
	g := newG2(t, false)
	group := g.group(g.tenant, g.conn, jid1, "Grupo NOC", true)
	now := time.Now().UTC().Add(-time.Hour)
	for i := 0; i < 3; i++ {
		g.process("h"+string(rune('0'+i)), groupMsg(g.conn, jid1, "hist-"+string(rune('0'+i)), "histórico "+string(rune('0'+i)), now.Add(time.Duration(i)*time.Minute)))
	}
	var first uuid.UUID
	if err := g.seed.QueryRow(g.ctx, `SELECT id FROM wa_group_messages WHERE group_id=$1 AND provider_message_id='hist-0'`, group).Scan(&first); err != nil {
		t.Fatal(err)
	}
	topic := uuid.New()
	g.exec(`INSERT INTO topic_threads (id, tenant_id, title, status, privacy_policy, source, last_activity_at) VALUES ($1,$2,'Link','open','public','ai',now())`, topic, g.tenant)
	g.exec(`INSERT INTO wa_group_message_suggestions (tenant_id, group_message_id, category, summary, confidence) VALUES ($1,$2,'request','pede verificação',0.9)`, g.tenant, first)
	g.exec(`INSERT INTO group_message_topic_links (tenant_id, group_message_id, topic_thread_id, relation, decision_source) VALUES ($1,$2,$3,'primary','ai')`, g.tenant, first, topic)
	g.exec(`INSERT INTO routing_decisions (tenant_id, group_message_id, status, selected_topic_thread_id, decision_source) VALUES ($1,$2,'assigned',$3,'ai')`, g.tenant, first, topic)
	g.exec(`INSERT INTO ambiguity_cases (tenant_id, group_message_id) VALUES ($1,$2)`, g.tenant, first)
	g.exec(`INSERT INTO intelligence_jobs (tenant_id, group_message_id, pipeline_version) VALUES ($1,$2,'g3b-test')`, g.tenant, first)
	deps := func() int {
		return g.count(`SELECT (SELECT count(*) FROM wa_group_message_suggestions WHERE tenant_id=$1) + (SELECT count(*) FROM group_message_topic_links WHERE tenant_id=$1)
			+ (SELECT count(*) FROM routing_decisions WHERE tenant_id=$1) + (SELECT count(*) FROM ambiguity_cases WHERE tenant_id=$1)
			+ (SELECT count(*) FROM intelligence_jobs WHERE tenant_id=$1)`, g.tenant)
	}
	before := deps()
	if before != 5 {
		t.Fatalf("setup: %d dependent rows", before)
	}

	g.intake.WithConversations(true)
	g.process("live", groupMsg(g.conn, jid1, "live-1", "agora com atendimento", time.Now().UTC())) // opens the conversation; backfill + promotion
	copyID := uuid.Nil
	if err := g.seed.QueryRow(g.ctx, `SELECT id FROM messages WHERE tenant_id=$1 AND provider_message_id='hist-0'`, g.tenant).Scan(&copyID); err != nil {
		t.Fatal(err)
	}
	if n := g.count(`SELECT count(*) FROM wa_group_messages WHERE group_id=$1 AND message_id IS NOT NULL`, group); n != 3 {
		t.Fatalf("promoted capture rows: %d, want 3 (kept, never deleted)", n)
	}
	if after := deps(); after != before {
		t.Fatalf("dependent rows: %d before, %d after", before, after)
	}
	for _, table := range []string{"wa_group_message_suggestions", "group_message_topic_links", "routing_decisions", "ambiguity_cases", "intelligence_jobs"} {
		if n := g.count(`SELECT count(*) FROM `+table+` WHERE tenant_id=$1 AND message_id=$2 AND group_message_id IS NULL`, g.tenant, copyID); n != 1 {
			t.Fatalf("%s: not moved to the copy (%d)", table, n)
		}
	}
	if n := g.count(`SELECT count(*) FROM group_message_log WHERE group_id=$1`, group); n != 4 {
		t.Fatalf("one row per message: %d, want 4", n)
	}
	if n := g.count(`SELECT count(*) FROM group_message_log WHERE group_id=$1 AND source='capture'`, group); n != 0 {
		t.Fatalf("a promoted capture row is still listed: %d", n)
	}
	// the backfill copy does not feed the AI a second time (its capture row already did, flag off or not)
	if n := g.count(`SELECT count(*) FROM outbox_events o JOIN messages m ON m.id::text=o.aggregate_id WHERE m.provider_message_id LIKE 'hist-%' AND m.tenant_id=$1`, g.tenant); n != 0 {
		t.Fatalf("AI events for backfill copies: %d", n)
	}
	// the observer's suggestion, read by the archive, is still there
	h := NewHandler(g.app, auditadapters.NewPostgresAuditEventRepository(g.app), &fakeDir{})
	admin := g.member(g.tenant, "tenant_admin", "active")
	rec := call(t, g.app, g.tenant, admin, http.MethodGet, "/?limit=50", "", map[string]string{"group_id": group.String()}, h.ListMessages)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), copyID.String()) || !strings.Contains(rec.Body.String(), "pede verificação") {
		t.Fatalf("archive after promotion: %d %s", rec.Code, rec.Body.String())
	}
	// promoting again changes nothing
	var again int
	if err := g.seed.QueryRow(g.ctx, `SELECT promote_group_capture($1,$2)`, g.tenant, group).Scan(&again); err != nil || again != 0 {
		t.Fatalf("second promotion: %d %v", again, err)
	}
}

// Tenancy of the one view: Tenant B sees nothing of A; a member of A without group.read sees the capture (as before) but not the messages of an
// attendance; a revoked membership sees nothing; Tenant B cannot promote A's capture nor attach a suggestion to A's message.
func TestG3bGroupMessageLogFollowsTenancyAndGroupRead(t *testing.T) {
	g := newG2(t, true)
	group := g.group(g.tenant, g.conn, jid1, "Grupo NOC", true)
	g.process("a1", groupMsg(g.conn, jid1, "a1", "em atendimento", time.Now().UTC()))
	phone := groupMsg(g.conn, jid1, "true_"+jid1+"_P1", "pelo celular", time.Now().UTC())
	phone.FromMe = true
	g.exec(`UPDATE conversations SET status='closed' WHERE tenant_id=$1 AND wa_group_id=$2`, g.tenant, group)
	g.process("p1", phone) // no attendance open: captured
	if n := g.count(`SELECT count(*) FROM group_message_log WHERE group_id=$1`, group); n != 2 {
		t.Fatalf("setup: %d rows", n)
	}

	admin := g.member(g.tenant, "tenant_admin", "active")
	if n := g.logCount(g.tenant, admin, group); n != 2 {
		t.Fatalf("admin of A: %d, want 2", n)
	}
	noGroups := g.memberWithoutGroups(g.tenant)
	if n := g.logCount(g.tenant, noGroups, group); n != 1 {
		t.Fatalf("member of A without group.read: %d, want 1 (the capture only)", n)
	}
	tenantB, _ := g.env.tenant()
	adminB := g.member(tenantB, "tenant_admin", "active")
	if n := g.logCount(tenantB, adminB, group); n != 0 {
		t.Fatalf("tenant B reads A's group messages: %d", n)
	}
	g.exec(`UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, g.tenant, admin)
	if n := g.logCount(g.tenant, admin, group); n != 0 {
		t.Fatalf("revoked membership still reads: %d", n)
	}

	// writes: B cannot promote A's capture (nothing visible) nor hang a suggestion on A's message
	var msgID uuid.UUID
	if err := g.seed.QueryRow(g.ctx, `SELECT id FROM group_message_log WHERE group_id=$1 AND source='conversation'`, group).Scan(&msgID); err != nil {
		t.Fatal(err)
	}
	g.as(tenantB, adminB, func(ctx context.Context, q platformdb.Querier) {
		var n int
		if err := q.QueryRow(ctx, `SELECT promote_group_capture($1,$2)`, g.tenant, group).Scan(&n); err != nil || n != 0 {
			t.Fatalf("tenant B promoted A's capture: %d %v", n, err)
		}
	})
	err := platformdb.WithTenantSession(g.ctx, g.app, adminB, false, func(c context.Context) error {
		_, err := platformdb.QuerierFromContext(c, g.app).Exec(c, `INSERT INTO wa_group_message_suggestions (tenant_id, message_id, category) VALUES ($1,$2,'info')`, g.tenant, msgID)
		return err
	})
	if err == nil {
		t.Fatal("tenant B attached a suggestion to A's message")
	}
	if n := g.count(`SELECT count(*) FROM wa_group_message_suggestions WHERE message_id=$1`, msgID); n != 0 {
		t.Fatalf("suggestions on A's message: %d", n)
	}
}

// A message captured while no attendance was open (a phone message) and redelivered under another event once one is open stays one row.
func TestG3bARedeliveryOfACapturedMessageIsNotStoredTwice(t *testing.T) {
	g := newG2(t, true)
	group := g.group(g.tenant, g.conn, jid1, "Grupo NOC", true)
	phone := groupMsg(g.conn, jid1, "true_"+jid1+"_RD1", "pelo celular", time.Now().UTC().Add(-time.Minute))
	phone.FromMe = true
	if ing, _ := g.process("rd-1", phone); !ing {
		t.Fatal("not captured")
	}
	g.process("open", groupMsg(g.conn, jid1, "open-1", "abre o atendimento", time.Now().UTC()))
	if ing, dup := g.process("rd-1-again", phone); ing || !dup {
		t.Fatalf("redelivery: ingested=%v duplicate=%v", ing, dup)
	}
	if n := g.count(`SELECT count(*) FROM group_message_log WHERE group_id=$1 AND provider_message_id=$2`, group, phone.ProviderMessageID); n != 1 {
		t.Fatalf("rows for the redelivered message: %d, want 1", n)
	}
}

// The group kind is computed from every sender (capture AND attendance), whoever triggers it, but no function hands the senders out: a member
// without group.read, a member of another tenant or a revoked one get no participant id of A's group attendance.
func TestG3bTheGroupKindNeverLeaksTheSendersOfTheAttendance(t *testing.T) {
	g := newG2(t, true)
	group := g.group(g.tenant, g.conn, jid1, "Grupo NOC", true)
	g.process("k1", groupMsg(g.conn, jid1, "false_"+jid1+"_K1_1@lid", "o link caiu", time.Now().UTC())) // unknown sender, in the attendance
	if n := g.count(`SELECT count(*) FROM wa_groups WHERE id=$1 AND has_unclassified_participants`, group); n != 1 {
		t.Fatal("setup: the unknown sender must flag the group")
	}
	noGroups := g.memberWithoutGroups(g.tenant)
	tenantB, _ := g.env.tenant()
	adminB := g.member(tenantB, "tenant_admin", "active")
	revoked := g.member(g.tenant, "tenant_admin", "revoked")
	for name, who := range map[string][2]uuid.UUID{"without group.read": {g.tenant, noGroups}, "tenant B": {tenantB, adminB}, "revoked": {g.tenant, revoked}} {
		for _, fn := range []string{"group_sender_participants($1,$2)", "contact_sender_groups($1,(SELECT contact_id FROM channel_participants WHERE id = $2))"} {
			err := platformdb.WithTenantSession(g.ctx, g.app, who[1], false, func(c context.Context) error {
				var n int
				if err := platformdb.QuerierFromContext(c, g.app).QueryRow(c, `SELECT count(*) FROM `+fn, g.tenant, group).Scan(&n); err != nil {
					return err
				}
				if n != 0 {
					t.Errorf("%s obtains %d sender rows of A's group through %s", name, n, fn)
				}
				return nil
			})
			if err != nil && !strings.Contains(err.Error(), "does not exist") {
				t.Fatalf("%s: %v", name, err)
			}
		}
		_ = who[0]
	}
	// the member without group.read still recomputes from every sender (a contact reclassification must not halve the group)
	g.exec(`UPDATE wa_groups SET has_unclassified_participants=false WHERE id=$1`, group)
	// ... but is not told the kind (who does not read groups learns nothing of them)
	recompute := func(user uuid.UUID) *string {
		var k *string
		if err := platformdb.WithTenantSession(g.ctx, g.app, user, false, func(c context.Context) error {
			return platformdb.QuerierFromContext(c, g.app).QueryRow(c, `SELECT recompute_group_kind($1,$2)`, g.tenant, group).Scan(&k)
		}); err != nil {
			t.Fatal(err)
		}
		return k
	}
	if k := recompute(noGroups); k != nil {
		t.Fatalf("a member without group.read was told the group kind: %s", *k)
	}
	if n := g.count(`SELECT count(*) FROM wa_groups WHERE id=$1 AND has_unclassified_participants`, group); n != 1 {
		t.Fatal("the recompute by a member without group.read missed the attendance's sender")
	}
	if k := recompute(g.member(g.tenant, "tenant_admin", "active")); k == nil {
		t.Fatal("an admin (group.read) must get the kind")
	}
	// tenant B cannot recompute (nor learn) A's group kind
	g.exec(`UPDATE wa_groups SET has_unclassified_participants=false WHERE id=$1`, group)
	var kind *string
	if err := platformdb.WithTenantSession(g.ctx, g.app, adminB, false, func(c context.Context) error {
		return platformdb.QuerierFromContext(c, g.app).QueryRow(c, `SELECT recompute_group_kind($1,$2)`, g.tenant, group).Scan(&kind)
	}); err != nil {
		t.Fatal(err)
	}
	if kind != nil || g.count(`SELECT count(*) FROM wa_groups WHERE id=$1 AND has_unclassified_participants`, group) != 0 {
		t.Fatalf("tenant B recomputed A's group kind: %v", kind)
	}
}

// An observer suggestion without a confidence (the column is nullable) is listed, not a panic.
func TestG3bASuggestionWithoutConfidenceIsListed(t *testing.T) {
	g := newG2(t, false)
	group := g.group(g.tenant, g.conn, jid1, "Grupo NOC", true)
	g.process("c1", groupMsg(g.conn, jid1, "c-1", "pedido 9 atrasou", time.Now().UTC()))
	g.exec(`INSERT INTO wa_group_message_suggestions (tenant_id, group_message_id, category) SELECT tenant_id, id, 'complaint' FROM wa_group_messages WHERE group_id=$1`, group)
	h := NewHandler(g.app, auditadapters.NewPostgresAuditEventRepository(g.app), &fakeDir{})
	admin := g.member(g.tenant, "tenant_admin", "active")
	rec := call(t, g.app, g.tenant, admin, http.MethodGet, "/?limit=50", "", map[string]string{"group_id": group.String()}, h.ListMessages)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"category":"complaint"`) || !strings.Contains(rec.Body.String(), `"confidence":null`) {
		t.Fatalf("list with a suggestion without confidence: %d %s", rec.Code, rec.Body.String())
	}
}

// A person who is a member of A (with group.read) AND acts for a Hub delegated by A with group.read is not told the group kind while acting
// for the Hub: the delegated context has a queue scope the tenant-level kind cannot honour.
func TestG3bTheGroupKindIsNotToldInsideAHubDelegation(t *testing.T) {
	g := newG2(t, true)
	group := g.group(g.tenant, g.conn, jid1, "Grupo NOC", true)
	g.process("k1", groupMsg(g.conn, jid1, "false_"+jid1+"_K1_1@lid", "o link caiu", time.Now().UTC()))
	person := g.member(g.tenant, "tenant_admin", "active")
	hub, contract, grant := uuid.New(), uuid.New(), uuid.New()
	g.exec(`INSERT INTO service_hubs(id,name) VALUES($1,$2)`, hub, "hub-"+hub.String()[:8])
	g.exec(`INSERT INTO hub_memberships(hub_id,user_id,role_id) SELECT $1,$2,id FROM roles WHERE tenant_id IS NULL AND key='hub_agent'`, hub, person)
	g.exec(`INSERT INTO hub_tenant_service_contracts(id,hub_id,tenant_id,valid_from,delegable_permissions) VALUES($1,$2,$3,now()-interval '1 day',$4)`,
		contract, hub, g.tenant, []string{"conversation.read", "group.read"})
	g.exec(`INSERT INTO effective_access_grants(id,hub_id,user_id,tenant_id,service_contract_id,valid_from,permissions) VALUES($1,$2,$3,$4,$5,now()-interval '1 day',$6)`,
		grant, hub, person, g.tenant, contract, []string{"conversation.read", "group.read"})
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = g.seed.Exec(bg, `DELETE FROM effective_access_grants WHERE id=$1`, grant)
		_, _ = g.seed.Exec(bg, `DELETE FROM hub_tenant_service_contracts WHERE id=$1`, contract)
		_, _ = g.seed.Exec(bg, `DELETE FROM hub_memberships WHERE hub_id=$1`, hub)
		_, _ = g.seed.Exec(bg, `DELETE FROM service_hubs WHERE id=$1`, hub)
	})
	var asMember, asHub *string
	if err := platformdb.WithTenantSession(g.ctx, g.app, person, false, func(c context.Context) error {
		return platformdb.QuerierFromContext(c, g.app).QueryRow(c, `SELECT recompute_group_kind($1,$2)`, g.tenant, group).Scan(&asMember)
	}); err != nil {
		t.Fatal(err)
	}
	if asMember == nil {
		t.Fatal("as a member with group.read the person must get the kind")
	}
	if err := platformdb.WithTenantSession(g.ctx, g.app, person, false, func(c context.Context) error {
		q := platformdb.QuerierFromContext(c, g.app)
		var locked *bool
		if err := q.QueryRow(c, `SELECT lock_served_tenant($1,$2,$3)`, g.tenant, person, hub).Scan(&locked); err != nil {
			return err
		}
		if locked == nil || !*locked {
			t.Fatal("setup: lock_served_tenant refused the delegated context")
		}
		return q.QueryRow(c, `SELECT recompute_group_kind($1,$2)`, g.tenant, group).Scan(&asHub)
	}); err != nil {
		t.Fatal(err)
	}
	if asHub != nil {
		t.Fatalf("acting for the Hub the person was told the group kind: %s", *asHub)
	}
}
