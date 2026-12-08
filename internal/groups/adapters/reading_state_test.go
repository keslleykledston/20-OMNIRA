package adapters

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	channeldomain "github.com/omnira/omnira/internal/channels/domain"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// Migration 000208 (wa_groups.reading_state) against real Postgres under the runtime role and RLS.

func (e *env) pendingCapture(tenant uuid.UUID, on bool) {
	e.exec(`INSERT INTO tenant_entitlements(tenant_id,capability,enabled) VALUES($1,'group_pending_capture',$2)
		ON CONFLICT (tenant_id,capability) DO UPDATE SET enabled=EXCLUDED.enabled`, tenant, on)
}

func (e *env) stateGroup(tenant uuid.UUID, conn channeldomain.ChannelConnection, jid, state string) uuid.UUID {
	id := uuid.New()
	e.exec(`INSERT INTO wa_groups(id,tenant_id,channel_connection_id,provider_group_id,name,reading_state) VALUES($1,$2,$3,$4,'G',$5)`, id, tenant, conn.ID, jid, state)
	return id
}

func (e *env) readingState(id uuid.UUID) (string, bool) {
	e.t.Helper()
	var state string
	var enabled bool
	if err := e.seed.QueryRow(e.ctx, `SELECT reading_state, enabled FROM wa_groups WHERE id=$1`, id).Scan(&state, &enabled); err != nil {
		e.t.Fatal(err)
	}
	return state, enabled
}

// The database keeps reading_state and enabled coherent whichever one a writer sets, and refuses an incoherent row.
func TestReadingStateAndEnabledStayCoherentInTheDatabase(t *testing.T) {
	e := newEnv(t)
	tenant, conn := e.tenant()
	g := e.group(tenant, conn, jid1, "x", false)
	if s, en := e.readingState(g); s != readingPending || en {
		t.Fatalf("a new disabled row must be pending: %s %v", s, en)
	}
	e.exec(`UPDATE wa_groups SET enabled=true WHERE id=$1`, g)
	if s, en := e.readingState(g); s != readingEnabled || !en {
		t.Fatalf("legacy enable: %s %v", s, en)
	}
	e.exec(`UPDATE wa_groups SET enabled=false WHERE id=$1`, g)
	if s, en := e.readingState(g); s != readingExcluded || en {
		t.Fatalf("legacy disable must mean excluded: %s %v", s, en)
	}
	e.exec(`UPDATE wa_groups SET reading_state='pending' WHERE id=$1`, g)
	if s, en := e.readingState(g); s != readingPending || en {
		t.Fatalf("state write: %s %v", s, en)
	}
	e.exec(`UPDATE wa_groups SET reading_state='enabled' WHERE id=$1`, g)
	if s, en := e.readingState(g); s != readingEnabled || !en {
		t.Fatalf("state write enable: %s %v", s, en)
	}
	if _, err := e.seed.Exec(e.ctx, `UPDATE wa_groups SET reading_state='bogus' WHERE id=$1`, g); err == nil {
		t.Fatal("an unknown reading_state was accepted")
	}
	g2 := e.group(tenant, conn, jid2, "y", true)
	if s, _ := e.readingState(g2); s != readingEnabled {
		t.Fatalf("an inserted enabled row must be enabled: %s", s)
	}
}

// Capture OFF (the default): an unknown or pending group is dropped exactly as before — no group row, no dedup row.
// Capture ON: the unknown group is registered as pending and the message stored (text only, no media enqueued), a
// duplicate is deduplicated, and an excluded group is still never stored. Tenant B is untouched.
func TestIntakePendingCaptureIsOptInAndNeverStoresExcludedGroups(t *testing.T) {
	e := newEnv(t)
	tenantA, connA := e.tenant()
	tenantB, connB := e.tenant()
	excluded := e.stateGroup(tenantA, connA, jid2, readingExcluded)
	pendingB := e.stateGroup(tenantB, connB, jid1, readingPending)
	intake := NewIntake(e.app, channeladapters.NewPostgresWebhookEventStore(e.app))
	sent := time.Now().UTC().Add(-time.Minute)
	process := func(conn channeldomain.ChannelConnection, key string, m channeldomain.InboundGroupMessage) (bool, bool) {
		t.Helper()
		ing, dup, err := intake.ProcessGroupMessage(e.ctx, conn, key, "message.any", "digest-"+key, m)
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		return ing, dup
	}
	dedup := func(key string) int {
		return e.count(`SELECT count(*) FROM channel_webhook_events WHERE provider_event_id=$1`, key)
	}

	// OFF (no entitlement row): unknown group dropped, nothing persisted.
	if ing, dup := process(connA, "off-1", groupMsg(connA, jid1, "m-off", "primeira", sent)); ing || dup {
		t.Fatalf("capture off: ingested=%v duplicate=%v", ing, dup)
	}
	if e.count(`SELECT count(*) FROM wa_groups WHERE tenant_id=$1 AND provider_group_id=$2`, tenantA, jid1) != 0 || dedup("off-1") != 0 {
		t.Fatal("capture off must leave no group row and no dedup row")
	}
	// Explicitly OFF behaves the same.
	e.pendingCapture(tenantA, false)
	if ing, _ := process(connA, "off-2", groupMsg(connA, jid1, "m-off2", "x", sent)); ing {
		t.Fatal("explicit off stored a message")
	}

	e.pendingCapture(tenantA, true)
	// The unknown group: registered as pending and stored WITH its media (an authorized group loses nothing before it is
	// classified; the file goes through the same fetch + antivirus, and AI never reads a pending group).
	m := groupMsg(connA, jid1, "m-on", "primeira mensagem", sent)
	m.Type, m.Media = "image", &channeldomain.InboundMedia{Kind: channeldomain.MediaKindImage, MediaRef: "http://waha/file", MimeType: "image/jpeg"}
	if ing, dup := process(connA, "on-1", m); !ing || dup {
		t.Fatalf("capture on: ingested=%v duplicate=%v", ing, dup)
	}
	var gid uuid.UUID
	if err := e.seed.QueryRow(e.ctx, `SELECT id FROM wa_groups WHERE tenant_id=$1 AND channel_connection_id=$2 AND provider_group_id=$3`, tenantA, connA.ID, jid1).Scan(&gid); err != nil {
		t.Fatalf("pending group not registered: %v", err)
	}
	if s, en := e.readingState(gid); s != readingPending || en {
		t.Fatalf("captured group state = %s enabled=%v, want pending/false", s, en)
	}
	if n := e.count(`SELECT count(*) FROM wa_group_messages WHERE group_id=$1 AND media_ref='http://waha/file' AND body='primeira mensagem'`, gid); n != 1 {
		t.Fatalf("pending message stored with its media ref: %d", n)
	}
	if n := e.count(`SELECT count(*) FROM wa_group_message_media mm JOIN wa_group_messages m ON m.id=mm.group_message_id WHERE m.group_id=$1`, gid); n != 1 {
		t.Fatalf("a captured pending group's media must be enqueued for download (WAHA keeps files minutes): %d", n)
	}
	if dedup("on-1") != 1 {
		t.Fatal("a stored pending message must leave its dedup record")
	}
	// Duplicate: same event, and same message under a new event id.
	if ing, dup := process(connA, "on-1", m); ing || !dup {
		t.Fatalf("duplicate event: ingested=%v duplicate=%v", ing, dup)
	}
	if ing, dup := process(connA, "on-1b", m); ing || !dup {
		t.Fatalf("duplicate message: ingested=%v duplicate=%v", ing, dup)
	}
	if n := e.count(`SELECT count(*) FROM wa_group_messages WHERE group_id=$1`, gid); n != 1 {
		t.Fatalf("pending message stored %d times", n)
	}
	// A second message for the now-known pending group.
	if ing, _ := process(connA, "on-2", groupMsg(connA, jid1, "m-on2", "segunda", sent.Add(time.Second))); !ing {
		t.Fatal("second message of a pending group not stored")
	}
	// Excluded: never stored, no dedup row, even with capture on.
	if ing, dup := process(connA, "exc-1", groupMsg(connA, jid2, "m-exc", "nao", sent)); ing || dup {
		t.Fatalf("excluded: ingested=%v duplicate=%v", ing, dup)
	}
	if e.count(`SELECT count(*) FROM wa_group_messages WHERE group_id=$1`, excluded) != 0 || dedup("exc-1") != 0 {
		t.Fatal("an excluded group left a message or a dedup record")
	}
	if s, _ := e.readingState(excluded); s != readingExcluded {
		t.Fatalf("intake changed an excluded group to %s", s)
	}
	// Tenant B (capture off) is untouched by A's switch.
	if ing, _ := process(connB, "b-1", groupMsg(connB, jid1, "m-b", "b", sent)); ing {
		t.Fatal("tenant B stored a pending message with its own capture off")
	}
	if e.count(`SELECT count(*) FROM wa_group_messages WHERE group_id=$1`, pendingB) != 0 {
		t.Fatal("tenant B's pending group has messages")
	}
}

// The storage cap applies to pending capture too: rejected for retry (error → 503), and nothing persists — not the
// message, not the dedup record, not even the group row the same transaction registered.
func TestIntakePendingCaptureRespectsTheStorageCap(t *testing.T) {
	e := newEnv(t)
	tenant, conn := e.tenant()
	e.pendingCapture(tenant, true)
	intake := NewIntake(e.app, channeladapters.NewPostgresWebhookEventStore(e.app)).WithMaxBytes(1)
	ing, dup, err := intake.ProcessGroupMessage(e.ctx, conn, "cap-1", "message.any", "d-cap-1", groupMsg(conn, jid1, "m-cap", "oi", time.Now()))
	if ing || dup || err == nil {
		t.Fatalf("capacity must reject for retry: ingested=%v duplicate=%v err=%v", ing, dup, err)
	}
	if e.count(`SELECT count(*) FROM wa_groups WHERE tenant_id=$1`, tenant) != 0 ||
		e.count(`SELECT count(*) FROM channel_webhook_events WHERE provider_event_id='cap-1'`) != 0 {
		t.Fatal("a paused pending message must leave no trace")
	}
}

// Classifying/linking promotes only a PENDING group and keeps the history it captured; an EXCLUDED group stays
// excluded. Disable writes excluded; explicit enable re-enables.
func TestClassifyPromotesOnlyPendingGroupsAndKeepsTheirHistory(t *testing.T) {
	e := newEnv(t)
	tenant, conn := e.tenant()
	admin := e.member(tenant, "tenant_admin", "active")
	account := e.account(tenant, "Cliente")
	e.pendingCapture(tenant, true)
	intake := NewIntake(e.app, channeladapters.NewPostgresWebhookEventStore(e.app))
	for i, id := range []string{"h1", "h2"} {
		if ing, _, err := intake.ProcessGroupMessage(e.ctx, conn, "k-"+id, "message.any", "d-"+id, groupMsg(conn, jid1, id, "historico", time.Now().Add(time.Duration(i)*time.Second))); err != nil || !ing {
			t.Fatalf("capture %s: %v %v", id, ing, err)
		}
	}
	var pending uuid.UUID
	if err := e.seed.QueryRow(e.ctx, `SELECT id FROM wa_groups WHERE tenant_id=$1 AND provider_group_id=$2`, tenant, jid1).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	excluded := e.stateGroup(tenant, conn, jid2, readingExcluded)
	h := NewHandler(e.app, auditadapters.NewPostgresAuditEventRepository(e.app), &fakeDir{conn: conn.ID, groups: []channeldomain.ProviderGroup{{JID: jid2, Name: "Excluido"}}})
	patch := func(id uuid.UUID, body string) groupItem {
		t.Helper()
		var it groupItem
		rec := call(t, e.app, tenant, admin, http.MethodPatch, "/", body, map[string]string{"group_id": id.String()}, h.SetEnabled)
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &it) != nil {
			t.Fatalf("patch %s: %d %s", body, rec.Code, rec.Body.String())
		}
		return it
	}

	it := patch(pending, `{"purpose":"client_support"}`)
	if !it.Enabled || it.ReadingState != readingEnabled {
		t.Fatalf("classify pending: enabled=%v state=%s", it.Enabled, it.ReadingState)
	}
	if n := e.count(`SELECT count(*) FROM wa_group_messages WHERE group_id=$1`, pending); n != 2 {
		t.Fatalf("history captured while pending must be kept on promotion, got %d", n)
	}

	it = patch(excluded, `{"purpose":"client_support"}`)
	if it.Enabled || it.ReadingState != readingExcluded || it.Purpose != "client_support" {
		t.Fatalf("classify excluded must only set purpose: %+v", it)
	}
	var linked groupItem
	rec := call(t, e.app, tenant, admin, http.MethodPut, "/", `{"account_id":"`+account.String()+`"}`, map[string]string{"group_id": excluded.String()}, h.LinkAccount)
	if json.Unmarshal(rec.Body.Bytes(), &linked); rec.Code != http.StatusOK || linked.Enabled || linked.ReadingState != readingExcluded {
		t.Fatalf("link account on excluded: %d %s", rec.Code, rec.Body.String())
	}
	other := e.account(tenant, "Outro")
	rec = call(t, e.app, tenant, admin, http.MethodPost, "/", `{"account_id":"`+other.String()+`"}`, map[string]string{"group_id": excluded.String()}, h.AddAdditionalAccount)
	if json.Unmarshal(rec.Body.Bytes(), &linked); rec.Code != http.StatusOK || linked.Enabled || linked.ReadingState != readingExcluded {
		t.Fatalf("additional account on excluded: %d %s", rec.Code, rec.Body.String())
	}

	// Disable writes excluded; a pending group explicitly disabled becomes excluded too (and is audited).
	if it = patch(pending, `{"enabled":false}`); it.ReadingState != readingExcluded {
		t.Fatalf("disable: %s", it.ReadingState)
	}
	p2 := e.stateGroup(tenant, conn, jid3, readingPending)
	if it = patch(p2, `{"enabled":false}`); it.ReadingState != readingExcluded || it.Enabled {
		t.Fatalf("disable pending: %+v", it)
	}
	if n := e.count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND resource_id=$2 AND action='group.disabled'`, tenant, p2.String()); n != 1 {
		t.Fatalf("excluding a pending group must be audited, got %d", n)
	}
	// Explicit enable (PATCH, and POST /enable) re-enables an excluded group.
	if it = patch(pending, `{"enabled":true}`); it.ReadingState != readingEnabled || !it.Enabled {
		t.Fatalf("re-enable: %+v", it)
	}
	rec = call(t, e.app, tenant, admin, http.MethodPost, "/", `{"provider_group_id":"`+jid2+`"}`, nil, h.Enable)
	if json.Unmarshal(rec.Body.Bytes(), &it); rec.Code != http.StatusOK || it.ReadingState != readingEnabled {
		t.Fatalf("enable excluded via POST: %d %s", rec.Code, rec.Body.String())
	}
}

// Every automated consumer ignores a pending group's messages: the AI observer never claims them (even with the
// observer flag forced on), and the List (enabled only) does not show the group.
func TestConsumersIgnorePendingGroups(t *testing.T) {
	e := newEnv(t)
	tenant, conn := e.tenant()
	admin := e.member(tenant, "tenant_admin", "active")
	e.pendingCapture(tenant, true)
	intake := NewIntake(e.app, channeladapters.NewPostgresWebhookEventStore(e.app))
	if ing, _, err := intake.ProcessGroupMessage(e.ctx, conn, "c-1", "message.any", "d-c-1", groupMsg(conn, jid1, "c1", "texto real para o observador", time.Now().Add(-time.Minute))); err != nil || !ing {
		t.Fatalf("capture: %v %v", ing, err)
	}
	var gid uuid.UUID
	if err := e.seed.QueryRow(e.ctx, `SELECT id FROM wa_groups WHERE tenant_id=$1 AND provider_group_id=$2`, tenant, jid1).Scan(&gid); err != nil {
		t.Fatal(err)
	}
	// Force the observer flag directly (the API refuses it on a group that is not reading).
	e.exec(`UPDATE wa_groups SET ai_observer_enabled=true WHERE id=$1`, gid)
	claimed, err := NewPostgresObserverRepository(e.app).Claim(context.Background(), 500)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range claimed {
		if c.GroupID == gid {
			t.Fatal("the AI observer claimed a pending group's message")
		}
	}
	h := NewHandler(e.app, auditadapters.NewPostgresAuditEventRepository(e.app), &fakeDir{})
	var list struct {
		Items []groupItem `json:"items"`
	}
	rec := call(t, e.app, tenant, admin, http.MethodGet, "/", "", nil, h.List)
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil {
		t.Fatalf("list: %d", rec.Code)
	}
	for _, it := range list.Items {
		if it.ID == gid {
			t.Fatal("List (enabled groups) showed a pending group")
		}
	}
}

// A pending group's captured history: group.manage (who classifies) reads it; group.read alone gets 404 until the
// group is enabled; another tenant's admin and a revoked member read nothing; and RLS hides the rows from Tenant B
// even without the handler.
func TestPendingHistoryIsTenantScopedAndOnlyForWhoCanClassify(t *testing.T) {
	e := newEnv(t)
	tenantA, connA := e.tenant()
	tenantB, _ := e.tenant()
	admin := e.member(tenantA, "tenant_admin", "active")
	revoked := e.member(tenantA, "tenant_admin", "revoked")
	adminB := e.member(tenantB, "tenant_admin", "active")
	readerRole := uuid.New()
	e.exec(`INSERT INTO roles(id,tenant_id,key,name) VALUES($1,$2,'group-reader-test','Group reader')`, readerRole, tenantA)
	e.exec(`INSERT INTO role_permissions(role_id,permission_key) VALUES($1,'group.read')`, readerRole)
	reader := uuid.New()
	e.exec(`INSERT INTO users(id,external_subject,email,status) VALUES($1,$2,$3,'active')`, reader, reader, reader.String()+"@invalid")
	t.Cleanup(func() { _, _ = e.seed.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, reader) })
	e.exec(`INSERT INTO memberships(tenant_id,user_id,role_id,status) VALUES($1,$2,$3,'active')`, tenantA, reader, readerRole)

	e.pendingCapture(tenantA, true)
	intake := NewIntake(e.app, channeladapters.NewPostgresWebhookEventStore(e.app))
	if ing, _, err := intake.ProcessGroupMessage(e.ctx, connA, "t-1", "message.any", "d-t-1", groupMsg(connA, jid1, "t1", "segredo do A", time.Now())); err != nil || !ing {
		t.Fatalf("capture: %v %v", ing, err)
	}
	var gid uuid.UUID
	if err := e.seed.QueryRow(e.ctx, `SELECT id FROM wa_groups WHERE tenant_id=$1 AND provider_group_id=$2`, tenantA, jid1).Scan(&gid); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(e.app, auditadapters.NewPostgresAuditEventRepository(e.app), &fakeDir{})
	path := map[string]string{"group_id": gid.String()}

	if rec := call(t, e.app, tenantA, admin, http.MethodGet, "/", "", path, h.ListMessages); rec.Code != http.StatusOK {
		t.Fatalf("group.manage must read pending history: %d", rec.Code)
	}
	for name, fn := range map[string]http.HandlerFunc{"messages": h.ListMessages, "participants": h.Participants} {
		if rec := call(t, e.app, tenantA, reader, http.MethodGet, "/", "", path, fn); rec.Code != http.StatusNotFound {
			t.Errorf("group.read alone, pending %s = %d, want 404", name, rec.Code)
		}
		if rec := call(t, e.app, tenantA, revoked, http.MethodGet, "/", "", path, fn); rec.Code != http.StatusForbidden {
			t.Errorf("revoked member %s = %d, want 403", name, rec.Code)
		}
		// Tenant B's admin, addressing A's group id from its own tenant: the row does not exist for it.
		if rec := call(t, e.app, tenantB, adminB, http.MethodGet, "/", "", path, fn); rec.Code != http.StatusNotFound {
			t.Errorf("tenant B %s = %d, want 404", name, rec.Code)
		}
	}
	// RLS, without the handler: Tenant B's member session sees none of A's pending rows.
	var nGroups, nMsgs int
	if err := platformdb.WithTenantSession(e.ctx, e.app, adminB, false, func(ctx context.Context) error {
		q := platformdb.QuerierFromContext(ctx, e.app)
		if err := q.QueryRow(ctx, `SELECT count(*) FROM wa_groups WHERE id=$1`, gid).Scan(&nGroups); err != nil {
			return err
		}
		return q.QueryRow(ctx, `SELECT count(*) FROM wa_group_messages WHERE group_id=$1`, gid).Scan(&nMsgs)
	}); err != nil {
		t.Fatal(err)
	}
	if nGroups != 0 || nMsgs != 0 {
		t.Fatalf("RLS leaked tenant A's pending group to tenant B: groups=%d messages=%d", nGroups, nMsgs)
	}
	// Once enabled, group.read alone reads it.
	e.exec(`UPDATE wa_groups SET reading_state='enabled' WHERE id=$1`, gid)
	if rec := call(t, e.app, tenantA, reader, http.MethodGet, "/", "", path, h.ListMessages); rec.Code != http.StatusOK {
		t.Fatalf("group.read on an enabled group = %d", rec.Code)
	}
}
