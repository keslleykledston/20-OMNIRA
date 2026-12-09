package adapters

// ADR-0062 G2b on a real PostgreSQL: GET .../conversations/{id}/channel tells the composer whether a WhatsApp group's conversation can be
// answered from OMNIRA: on a WAHA line it can (no 24 h window), on a WhatsApp Cloud API line it cannot (group_send_supported=false, nothing
// may be sent), and someone without group.read does not see the conversation at all.

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	"github.com/omnira/omnira/internal/testhelpers"
)

func TestGroupConversationChannelSaysWhetherTheGroupCanBeAnswered(t *testing.T) {
	seedURL, appURL := testhelpers.RequireIntegrationDatabase(t)
	ctx := context.Background()
	seed, err := pgxpool.New(ctx, seedURL)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Close()
	app, err := pgxpool.New(ctx, appURL)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := seed.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	tenant := uuid.New()
	exec(`INSERT INTO tenants(id,legal_name,status) VALUES($1,$2,'active')`, tenant, tenant.String())
	t.Cleanup(func() {
		_, _ = seed.Exec(context.Background(), `DELETE FROM conversations WHERE tenant_id=$1`, tenant)
		_, _ = seed.Exec(context.Background(), `DELETE FROM tenants WHERE id=$1`, tenant)
	})
	member := func(role string) uuid.UUID {
		u := uuid.New()
		exec(`INSERT INTO users (id, external_subject, email, status) VALUES ($1,$2,$3,'active')`, u, u.String(), u.String()+"@example.com")
		exec(`INSERT INTO memberships (tenant_id, user_id, role_id, status) SELECT $1,$2,id,'active' FROM roles WHERE key=$3 AND tenant_id IS NULL`, tenant, u, role)
		t.Cleanup(func() { _, _ = seed.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, u) })
		return u
	}
	supervisor, plainAgent := member("tenant_supervisor"), member("tenant_agent")
	// a custom role without group permissions (tenant_agent holds group.read since 000214)
	noGroupsRole := uuid.New()
	exec(`INSERT INTO roles (id, tenant_id, key, name) VALUES ($1,$2,$3,'Agente sem grupos')`, noGroupsRole, tenant, "agent-no-groups-"+noGroupsRole.String())
	exec(`INSERT INTO role_permissions (role_id, permission_key) SELECT $1, rp.permission_key FROM role_permissions rp JOIN roles r ON r.id = rp.role_id
		WHERE r.tenant_id IS NULL AND r.key = 'tenant_agent' AND rp.permission_key NOT LIKE 'group.%'`, noGroupsRole)
	agent := uuid.New()
	exec(`INSERT INTO users (id, external_subject, email, status) VALUES ($1,$2,$3,'active')`, agent, agent.String(), agent.String()+"@example.com")
	exec(`INSERT INTO memberships (tenant_id, user_id, role_id, status) VALUES ($1,$2,$3,'active')`, tenant, agent, noGroupsRole)
	t.Cleanup(func() { _, _ = seed.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, agent) })
	groupConv := func(provider, kind, jid string) uuid.UUID {
		conn, group, conv := uuid.New(), uuid.New(), uuid.New()
		exec(`INSERT INTO channel_connections(id,tenant_id,channel,provider,provider_kind,external_number_id,status,capabilities)
			VALUES($1,$2,'whatsapp',$3,$4,$5,'active','["text"]')`, conn, tenant, provider, kind, "gc-"+conn.String())
		exec(`INSERT INTO wa_groups (id, tenant_id, channel_connection_id, provider_group_id, name, enabled) VALUES ($1,$2,$3,$4,'Grupo',true)`, group, tenant, conn, jid)
		exec(`INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title) VALUES ($1,$2,$3,$4,'group','Grupo')`,
			conv, tenant, group, conn)
		return conv
	}
	onWaha := groupConv("waha", "unofficial", "120363000000000101@g.us")
	onMeta := groupConv("meta_cloud", "official", "120363000000000102@g.us")

	h := NewChannelLinesHandler(app, channeladapters.NewPostgresPermissionChecker(app)).WithOutboundMedia(true, func(string) bool { return true })
	channel := func(user, conv uuid.UUID) (int, conversationChannel) {
		rec := clCall(t, app, tenant, user, http.MethodGet, "", map[string]string{"conversation_id": conv.String()}, h.Channel)
		var out conversationChannel
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	if code, w := channel(supervisor, onWaha); code != http.StatusOK || !w.Group || !w.GroupSendSupported || !w.CanSendText || !w.CanSendMedia || w.WindowRequired || !w.WindowOpen {
		t.Fatalf("WAHA group: %d %+v", code, w)
	}
	if code, m := channel(supervisor, onMeta); code != http.StatusOK || !m.Group || m.GroupSendSupported || m.CanSendText || m.CanSendMedia || m.WindowRequired {
		t.Fatalf("Cloud API group: %d %+v", code, m)
	}
	if code, _ := channel(agent, onWaha); code != http.StatusNotFound {
		t.Fatalf("an agent without group.read: %d, want 404", code)
	}
	if code, _ := channel(plainAgent, onWaha); code != http.StatusOK {
		t.Fatalf("a tenant_agent (group.read since 000214): %d, want 200", code)
	}
}
