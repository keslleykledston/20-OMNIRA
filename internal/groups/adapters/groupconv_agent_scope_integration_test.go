package adapters

// ADR-0061 "Agentes" (owner decision 2026-12-08, migration 000211) on a real PostgreSQL, runtime role under RLS, session context enforced:
// the plain agent (tenant_agent) attends WhatsApp group conversations like private ones, under EXACTLY the same scope - tenant RLS, the
// company's sector scope (ADR-0043 S3: their queues, what is assigned to them, unqueued, co-attendance) and the routing rules - and the raw
// group archive never shows them more than the Inbox would. Administration of groups stays with group.manage.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/google/uuid"

	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	mediaadapters "github.com/omnira/omnira/internal/media/adapters"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	routingadapters "github.com/omnira/omnira/internal/routing/adapters"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// scopeEnv: one tenant with a WAHA connection, queue X, an enabled group with its attendance conversation in X and a private conversation
// in X (the same fixture as the adapters_test gcEnv, in this package so the archive handler helpers - call, fakeDir - are reachable).
type scopeEnv struct {
	*env
	tenant, conn, queue, group, conv, plain uuid.UUID
}

func newScopeEnv(t *testing.T) *scopeEnv {
	base := newEnv(t)
	tenant, conn := base.tenant()
	e := &scopeEnv{env: base, tenant: tenant, conn: conn.ID, queue: uuid.New(), group: uuid.New(), conv: uuid.New(), plain: uuid.New()}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = e.seed.Exec(bg, `DELETE FROM conversations WHERE tenant_id=$1`, tenant)
		_, _ = e.seed.Exec(bg, `DELETE FROM contacts WHERE tenant_id=$1`, tenant)
		_, _ = e.seed.Exec(bg, `DELETE FROM queues WHERE tenant_id=$1`, tenant)
		_, _ = e.seed.Exec(bg, `DELETE FROM roles WHERE tenant_id=$1`, tenant)
	})
	contact := uuid.New()
	e.sys(`INSERT INTO wa_groups (id, tenant_id, channel_connection_id, provider_group_id, name, enabled) VALUES ($1,$2,$3,'120363000000000077@g.us','Grupo Operação',true)`, e.group, e.tenant, e.conn)
	e.sys(`INSERT INTO queues (id, tenant_id, name, mode) VALUES ($1,$2,'Suporte','round_robin')`, e.queue, e.tenant)
	e.sys(`INSERT INTO contacts (id, tenant_id, display_name, phone_e164) VALUES ($1,$2,'Cliente','+5511912345678')`, contact, e.tenant)
	e.sys(`INSERT INTO conversations (id, tenant_id, contact_id, channel_connection_id, conversation_kind, queue_id) VALUES ($1,$2,$3,$4,'unclassified',$5)`, e.plain, e.tenant, contact, e.conn, e.queue)
	e.sys(`INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, queue_id) VALUES ($1,$2,$3,$4,'group','Grupo Operação',$5)`,
		e.conv, e.tenant, e.group, e.conn, e.queue)
	return e
}

func (e *scopeEnv) sys(sql string, args ...any) { e.t.Helper(); e.exec(sql, args...) }

func (e *scopeEnv) person(role string) uuid.UUID {
	var roleID uuid.UUID
	if err := e.seed.QueryRow(e.ctx, `SELECT id FROM roles WHERE key=$1 AND tenant_id IS NULL`, role).Scan(&roleID); err != nil {
		e.t.Fatal(err)
	}
	return e.personWithRole(roleID, "active", e.queue)
}

// personWithRole: a member with any role id (a tenant custom role too) and status, an active agent profile and a seat in queue (uuid.Nil = none).
func (e *scopeEnv) personWithRole(roleID uuid.UUID, status string, queue uuid.UUID) uuid.UUID {
	u, m := uuid.New(), uuid.New()
	e.sys(`INSERT INTO users (id, external_subject, email, display_name, status) VALUES ($1,$2,$3,'p','active')`, u, u.String(), u.String()+"@example.com")
	e.t.Cleanup(func() { _, _ = e.seed.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, u) })
	e.sys(`INSERT INTO memberships (id, tenant_id, user_id, role_id, status) VALUES ($1,$2,$3,$4,$5)`, m, e.tenant, u, roleID, status)
	e.sys(`INSERT INTO agent_profiles (tenant_id, membership_id, status) VALUES ($1,$2,'active')`, e.tenant, m)
	if queue != uuid.Nil {
		e.sys(`INSERT INTO queue_members (tenant_id, queue_id, user_id, active, available, capacity) VALUES ($1,$2,$3,true,true,0)`, e.tenant, queue, u)
	}
	return u
}

func (e *scopeEnv) customRole(keys ...string) uuid.UUID {
	role := uuid.New()
	e.sys(`INSERT INTO roles (id, tenant_id, key, name) VALUES ($1,$2,$3,'Custom')`, role, e.tenant, "custom-"+role.String())
	e.sys(`INSERT INTO role_permissions (role_id, permission_key) SELECT $1, unnest($2::text[])`, role, keys)
	return role
}

func (e *scopeEnv) agentKeys(withGroups bool) []string {
	var keys []string
	if err := e.seed.QueryRow(e.ctx, `SELECT coalesce(array_agg(rp.permission_key ORDER BY rp.permission_key), '{}') FROM role_permissions rp JOIN roles r ON r.id=rp.role_id
		WHERE r.tenant_id IS NULL AND r.key='tenant_agent' AND ($1 OR rp.permission_key NOT LIKE 'group.%')`, withGroups).Scan(&keys); err != nil {
		e.t.Fatal(err)
	}
	return keys
}

func (e *scopeEnv) personWithoutGroups() uuid.UUID {
	return e.personWithRole(e.customRole(e.agentKeys(false)...), "active", e.queue)
}

func (e *scopeEnv) asUser(user uuid.UUID, fn func(ctx context.Context) error) error {
	return platformdb.WithTenantSession(e.ctx, e.app, user, false, func(c context.Context) error {
		tc, err := tenancydomain.NewTenantContext(e.tenant, user, tenancydomain.AccessSourceDirect)
		if err != nil {
			return err
		}
		return fn(tenancydomain.WithTenantContext(c, tc))
	})
}

func TestAgentAttendsGroupConversationsUnderTheSameScopeAsPrivateOnes(t *testing.T) {
	e := newScopeEnv(t)
	// queue Y: a second group with its conversation, and a private conversation, both outside queue X (e.queue)
	queueY, group2, conv2, plain2, contact2 := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	e.sys(`INSERT INTO queues (id, tenant_id, name, mode) VALUES ($1,$2,'Financeiro','round_robin')`, queueY, e.tenant)
	e.sys(`INSERT INTO wa_groups (id, tenant_id, channel_connection_id, provider_group_id, name, enabled) VALUES ($1,$2,$3,'120363000000000078@g.us','Grupo Financeiro',true)`, group2, e.tenant, e.conn)
	e.sys(`INSERT INTO contacts (id, tenant_id, display_name, phone_e164) VALUES ($1,$2,'Outro','+5511912345679')`, contact2, e.tenant)
	e.sys(`INSERT INTO conversations (id, tenant_id, contact_id, channel_connection_id, conversation_kind, queue_id) VALUES ($1,$2,$3,$4,'unclassified',$5)`, plain2, e.tenant, contact2, e.conn, queueY)
	e.sys(`INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, queue_id) VALUES ($1,$2,$3,$4,'group','Grupo Financeiro',$5)`,
		conv2, e.tenant, group2, e.conn, queueY)
	msgX, msgY := uuid.New(), uuid.New()
	e.sys(`INSERT INTO messages (id, tenant_id, conversation_id, direction, body) VALUES ($1,$2,$3,'inbound','no X'), ($4,$2,$5,'inbound','no Y')`, msgX, e.tenant, e.conv, msgY, conv2)
	// the archive side: one message with media per group, and group2 linked to a company
	archX, archY := uuid.New(), uuid.New()
	e.sys(`INSERT INTO wa_group_messages (id, tenant_id, group_id, provider_message_id, author_name, message_type, body, sent_at, media_ref, mime_type)
		VALUES ($1,$2,$3,$6,'Ana','image','',now(),'/f/x.jpg','image/jpeg'), ($4,$2,$5,$7,'Bia','image','',now(),'/f/y.jpg','image/jpeg')`, archX, e.tenant, e.group, archY, group2, archX.String(), archY.String())
	company := uuid.New()
	e.sys(`INSERT INTO customer_accounts (id, tenant_id, name) VALUES ($1,$2,'Cliente Y')`, company, e.tenant)
	e.sys(`UPDATE wa_groups SET account_id=$2 WHERE id=$1`, group2, company)

	var agentRole uuid.UUID
	if err := e.seed.QueryRow(e.ctx, `SELECT id FROM roles WHERE key='tenant_agent' AND tenant_id IS NULL`).Scan(&agentRole); err != nil {
		t.Fatal(err)
	}
	agent := e.person("tenant_agent") // seat in queue X only
	noGroups := e.personWithoutGroups()
	revoked := e.personWithRole(agentRole, "revoked", e.queue)
	supervisor := e.person("tenant_supervisor")
	// a tenant custom role with group.read + group.manage but WITHOUT conversation.read_all_queues: keeps the full archive (it classifies groups)
	customManager := e.personWithRole(e.customRole(append(e.agentKeys(false), "group.read", "group.manage")...), "active", e.queue)
	envB := newScopeEnv(t)
	adminB := envB.person("tenant_admin")

	inbox := func(user uuid.UUID) map[uuid.UUID]bool {
		t.Helper()
		rec := httptest.NewRecorder()
		if err := e.asUser(user, func(ctx context.Context) error {
			req := httptest.NewRequest(http.MethodGet, "/x", nil).WithContext(ctx)
			inboxadapters.NewInboxAPIHandler(e.app).WithGroupConversations(true).ListConversations(rec, req)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		var page struct {
			Items []struct {
				ID uuid.UUID `json:"id"`
			} `json:"items"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &page)
		ids := map[uuid.UUID]bool{}
		for _, it := range page.Items {
			ids[it.ID] = true
		}
		return ids
	}
	// the route guard every /conversations/{conversation_id}/... and .../messages/{message_id}/... route goes through (claim, transfer,
	// finalize, service records, tickets, media of a message)
	refused := func(user uuid.UUID, key string, id uuid.UUID) bool {
		t.Helper()
		var out bool
		if err := e.asUser(user, func(ctx context.Context) error {
			req := httptest.NewRequest(http.MethodGet, "/x", nil).WithContext(ctx)
			req.SetPathValue(key, id.String())
			tc, err := tenancydomain.FromContext(ctx)
			if err != nil {
				return err
			}
			out, err = tenancyadapters.RefusesOutOfSectorScope(ctx, platformdb.QuerierFromContext(ctx, e.app), req, tc)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	store, err := mediaadapters.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	groups := NewHandler(e.app, auditadapters.NewPostgresAuditEventRepository(e.app), &fakeDir{}).WithConversations(true).WithMediaReader(NewGroupMediaReader(e.app, store))
	archive := func(user uuid.UUID) (int, map[uuid.UUID]bool) {
		t.Helper()
		rec := call(t, e.app, e.tenant, user, http.MethodGet, "/", "", nil, groups.List)
		var page struct {
			Items []struct {
				ID uuid.UUID `json:"id"`
			} `json:"items"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &page)
		ids := map[uuid.UUID]bool{}
		for _, it := range page.Items {
			ids[it.ID] = true
		}
		return rec.Code, ids
	}
	groupGet := func(user, group uuid.UUID, fn http.HandlerFunc, extra map[string]string) int {
		t.Helper()
		path := map[string]string{"group_id": group.String()}
		for k, v := range extra {
			path[k] = v
		}
		return call(t, e.app, e.tenant, user, http.MethodGet, "/", "", path, fn).Code
	}
	companyCount := func(user uuid.UUID) int {
		t.Helper()
		rec := call(t, e.app, e.tenant, user, http.MethodGet, "/", "", nil, groups.AccountsSummary)
		var page struct {
			Items []struct {
				AccountID  uuid.UUID `json:"account_id"`
				GroupCount int       `json:"group_count"`
			} `json:"items"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &page) != nil {
			t.Fatalf("accounts summary: %d %s", rec.Code, rec.Body.String())
		}
		for _, it := range page.Items {
			if it.AccountID == company {
				return it.GroupCount
			}
		}
		return -1
	}

	t.Run("sector scope off: the agent sees every group conversation exactly as every private one", func(t *testing.T) {
		ids := inbox(agent)
		if !ids[e.conv] || !ids[conv2] || !ids[e.plain] || !ids[plain2] {
			t.Fatalf("agent inbox: %v", ids)
		}
		if refused(agent, "conversation_id", conv2) || refused(agent, "message_id", msgY) {
			t.Fatal("scope off refused a conversation")
		}
		if code, arch := archive(agent); code != http.StatusOK || !arch[e.group] || !arch[group2] {
			t.Fatalf("agent archive: %d %v", code, arch)
		}
		if ids := inbox(noGroups); ids[e.conv] || ids[conv2] || !ids[e.plain] || !ids[plain2] {
			t.Fatalf("a role without group.read sees no group conversation: %v", ids)
		}
	})

	t.Run("media of the archive: the path's group must own the message, and a pending group's media is only for group.manage", func(t *testing.T) {
		pending, pendingMsg := uuid.New(), uuid.New()
		e.sys(`INSERT INTO wa_groups (id, tenant_id, channel_connection_id, provider_group_id, name, enabled, reading_state) VALUES ($1,$2,$3,'120363000000000079@g.us','Pendente',false,'pending')`, pending, e.tenant, e.conn)
		e.sys(`INSERT INTO wa_group_messages (id, tenant_id, group_id, provider_message_id, author_name, message_type, body, sent_at, media_ref, mime_type)
			VALUES ($1,$2,$3,$4,'Caio','image','',now(),'/f/p.jpg','image/jpeg')`, pendingMsg, e.tenant, pending, pendingMsg.String())
		media := func(user, group, msg uuid.UUID) int {
			return groupGet(user, group, groups.Media, map[string]string{"message_id": msg.String()})
		}
		for name, c := range map[string]struct {
			user, group, msg uuid.UUID
			want             int
		}{
			"agent, own group":                   {agent, e.group, archX, http.StatusConflict}, // visible, still being checked
			"agent, wrong group in the path":     {agent, group2, archX, http.StatusNotFound},
			"supervisor, wrong group":            {supervisor, e.group, archY, http.StatusNotFound},
			"agent (group.read only), pending":   {agent, pending, pendingMsg, http.StatusNotFound},
			"supervisor (group.manage), pending": {supervisor, pending, pendingMsg, http.StatusConflict},
			"no group keys":                      {noGroups, e.group, archX, http.StatusForbidden},
		} {
			if got := media(c.user, c.group, c.msg); got != c.want {
				t.Errorf("%s: %d, want %d", name, got, c.want)
			}
		}
	})

	e.sys(`INSERT INTO tenant_entitlements (tenant_id, capability, enabled) VALUES ($1,'sector_scope',true)`, e.tenant)

	t.Run("sector scope on: queue X only, for groups and private conversations alike", func(t *testing.T) {
		ids := inbox(agent)
		if !ids[e.conv] || !ids[e.plain] || ids[conv2] || ids[plain2] {
			t.Fatalf("agent inbox under the sector scope: %v", ids)
		}
		for name, c := range map[string]struct {
			key  string
			id   uuid.UUID
			want bool
		}{
			"group conversation of X": {"conversation_id", e.conv, false},
			"group conversation of Y": {"conversation_id", conv2, true},
			"private of Y":            {"conversation_id", plain2, true},
			"group message of X":      {"message_id", msgX, false},
			"group message of Y":      {"message_id", msgY, true},
		} {
			if got := refused(agent, c.key, c.id); got != c.want {
				t.Errorf("%s: refused=%v, want %v", name, got, c.want)
			}
		}
		if ids := inbox(supervisor); !ids[e.conv] || !ids[conv2] {
			t.Fatalf("supervisor (read_all_queues): %v", ids)
		}
	})

	t.Run("sector scope on: the archive shows the agent only the groups whose conversation they can see", func(t *testing.T) {
		if code, arch := archive(agent); code != http.StatusOK || !arch[e.group] || arch[group2] {
			t.Fatalf("agent archive: %d %v", code, arch)
		}
		for name, c := range map[string]struct {
			group uuid.UUID
			fn    http.HandlerFunc
			extra map[string]string
			want  int
		}{
			"messages of X":     {e.group, groups.ListMessages, nil, http.StatusOK},
			"messages of Y":     {group2, groups.ListMessages, nil, http.StatusNotFound},
			"participants of X": {e.group, groups.Participants, nil, http.StatusOK},
			"participants of Y": {group2, groups.Participants, nil, http.StatusNotFound},
			"media of X":        {e.group, groups.Media, map[string]string{"message_id": archX.String()}, http.StatusConflict}, // in scope, still pending
			"media of Y":        {group2, groups.Media, map[string]string{"message_id": archY.String()}, http.StatusNotFound},
			"media of Y via X":  {e.group, groups.Media, map[string]string{"message_id": archY.String()}, http.StatusNotFound}, // the path's group must own the message
		} {
			if got := groupGet(agent, c.group, c.fn, c.extra); got != c.want {
				t.Errorf("agent %s: %d, want %d", name, got, c.want)
			}
		}
		if n := companyCount(agent); n != 0 {
			t.Fatalf("agent company count: %d, want 0 (group2 is out of scope)", n)
		}
		for name, u := range map[string]uuid.UUID{"supervisor": supervisor, "custom role with group.manage": customManager} {
			if code, arch := archive(u); code != http.StatusOK || !arch[e.group] || !arch[group2] {
				t.Fatalf("%s keeps the full archive: %d %v", name, code, arch)
			}
			if got := groupGet(u, group2, groups.ListMessages, nil); got != http.StatusOK {
				t.Fatalf("%s messages of Y: %d", name, got)
			}
			if n := companyCount(u); n != 1 {
				t.Fatalf("%s company count: %d", name, n)
			}
		}
	})

	t.Run("a transfer into the agent's queue brings the group into their reach, like a private conversation", func(t *testing.T) {
		if err := e.asUser(supervisor, func(ctx context.Context) error {
			_, _, err := routingadapters.NewPostgresConversationAssigner(e.app).MoveToQueue(ctx, conv2, e.queue, supervisor)
			return err
		}); err != nil {
			t.Fatalf("transfer: %v", err)
		}
		if ids := inbox(agent); !ids[conv2] {
			t.Fatalf("after the transfer: %v", ids)
		}
		if code, arch := archive(agent); code != http.StatusOK || !arch[group2] {
			t.Fatalf("archive after the transfer: %d %v", code, arch)
		}
	})

	t.Run("the agent administers nothing (group.manage stays with admins)", func(t *testing.T) {
		gp := map[string]string{"group_id": e.group.String()}
		for name, rec := range map[string]*httptest.ResponseRecorder{
			"exclude":       call(t, e.app, e.tenant, agent, http.MethodPatch, "/", `{"enabled":false}`, gp, groups.SetEnabled),
			"ai observer":   call(t, e.app, e.tenant, agent, http.MethodPatch, "/", `{"ai_observer_enabled":true}`, gp, groups.SetEnabled),
			"alert channel": call(t, e.app, e.tenant, agent, http.MethodPatch, "/", `{"is_alert_channel":true}`, gp, groups.SetEnabled),
			"purpose":       call(t, e.app, e.tenant, agent, http.MethodPatch, "/", `{"purpose":"client_support"}`, gp, groups.SetEnabled),
			"delete":        call(t, e.app, e.tenant, agent, http.MethodDelete, "/", "", gp, groups.DeleteHistory),
			"enable":        call(t, e.app, e.tenant, agent, http.MethodPost, "/", `{"provider_group_id":"120363000000000099@g.us"}`, nil, groups.Enable),
			"available":     call(t, e.app, e.tenant, agent, http.MethodGet, "/", "", nil, groups.Available),
			"link company":  call(t, e.app, e.tenant, agent, http.MethodPut, "/", `{"account_id":"`+company.String()+`"}`, gp, groups.LinkAccount),
			"attendance":    call(t, e.app, e.tenant, agent, http.MethodPost, "/", `{}`, gp, groups.OpenAttendance),
		} {
			if rec.Code != http.StatusForbidden {
				t.Errorf("agent %s: %d, want 403", name, rec.Code)
			}
		}
		if n := e.count(`SELECT count(*) FROM wa_groups WHERE id=$1 AND reading_state='enabled' AND NOT ai_observer_enabled AND NOT is_alert_channel`, e.group); n != 1 {
			t.Fatal("a refused request changed the group")
		}
	})

	t.Run("revoked membership and another tenant see nothing", func(t *testing.T) {
		if code, _ := archive(revoked); code != http.StatusForbidden {
			t.Fatalf("revoked archive: %d", code)
		}
		for name, u := range map[string]uuid.UUID{"revoked": revoked, "tenant B admin": adminB} {
			var n int
			if err := platformdb.WithTenantSession(e.ctx, e.app, u, false, func(c context.Context) error {
				return platformdb.QuerierFromContext(c, e.app).QueryRow(c, `SELECT count(*) FROM conversations WHERE tenant_id=$1`, e.tenant).Scan(&n)
			}); err != nil {
				t.Fatal(err)
			}
			if n != 0 {
				t.Fatalf("%s sees %d conversations of tenant A", name, n)
			}
		}
		if code, _ := archive(adminB); code != http.StatusForbidden {
			t.Fatalf("tenant B admin on tenant A's archive: %d", code)
		}
	})
}

// Migration 000211 data roundtrip (the schema roundtrip script cannot see a grant): up gives group.read to the SYSTEM tenant_agent only,
// down takes exactly that away, and a tenant custom role - even one keyed 'tenant_agent' - is never touched either way. Runs in one
// transaction that is rolled back.
func TestMigration000211GrantsGroupReadToTheSystemAgentOnly(t *testing.T) {
	e := newScopeEnv(t)
	up, err := os.ReadFile("../../../migrations/000211_tenant_agent_group_read.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	down, err := os.ReadFile("../../../migrations/000211_tenant_agent_group_read.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := e.seed.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(e.ctx)
	withRead, withoutRead := uuid.New(), uuid.New()
	if _, err := tx.Exec(e.ctx, `INSERT INTO roles (id, tenant_id, key, name) VALUES ($1,$3,'tenant_agent','Agente (custom)'), ($2,$3,'agente-sem-grupos','Sem grupos')`, withRead, withoutRead, e.tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(e.ctx, `INSERT INTO role_permissions (role_id, permission_key) VALUES ($1,'group.read'), ($1,'conversation.claim'), ($2,'conversation.claim')`, withRead, withoutRead); err != nil {
		t.Fatal(err)
	}
	state := func(stage string, wantSystem bool) {
		t.Helper()
		var system, custom, customOther bool
		if err := tx.QueryRow(e.ctx, `SELECT
			EXISTS (SELECT 1 FROM role_permissions rp JOIN roles r ON r.id=rp.role_id WHERE r.tenant_id IS NULL AND r.key='tenant_agent' AND rp.permission_key='group.read'),
			EXISTS (SELECT 1 FROM role_permissions WHERE role_id=$1 AND permission_key='group.read'),
			EXISTS (SELECT 1 FROM role_permissions WHERE role_id=$2 AND permission_key='group.read')`, withRead, withoutRead).Scan(&system, &custom, &customOther); err != nil {
			t.Fatal(err)
		}
		if system != wantSystem || !custom || customOther {
			t.Fatalf("%s: system tenant_agent group.read=%v (want %v), custom 'tenant_agent' keeps it=%v, other custom has it=%v", stage, system, wantSystem, custom, customOther)
		}
	}
	state("after the migrations", true)
	if _, err := tx.Exec(e.ctx, string(down)); err != nil {
		t.Fatal(err)
	}
	state("after down", false)
	var supervisorKeeps bool
	if err := tx.QueryRow(e.ctx, `SELECT EXISTS (SELECT 1 FROM role_permissions rp JOIN roles r ON r.id=rp.role_id WHERE r.tenant_id IS NULL AND r.key='tenant_supervisor' AND rp.permission_key='group.read')`).Scan(&supervisorKeeps); err != nil || !supervisorKeeps {
		t.Fatalf("down touched the supervisor: %v %v", supervisorKeeps, err)
	}
	if _, err := tx.Exec(e.ctx, string(up)); err != nil {
		t.Fatal(err)
	}
	state("after up again", true)
	if _, err := tx.Exec(e.ctx, string(up)); err != nil { // idempotent
		t.Fatal(err)
	}
	state("after a second up", true)
}
