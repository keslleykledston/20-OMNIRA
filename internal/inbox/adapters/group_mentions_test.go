package adapters

// On a real PostgreSQL: a mention in a group message ("@<digits of the participant's id>") is shown by the participant's name in the conversation,
// as in the Grupos tab. The team's alias wins over the name the person gave themselves; an id nobody knows stays as written; a participant of
// ANOTHER company's line is never used; a private conversation is left alone.

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/omnira/omnira/internal/testhelpers"
)

func TestGroupConversationMessagesShowMentionsByName(t *testing.T) {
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
	type company struct{ tenant, user, conn, conv uuid.UUID }
	newCompany := func(jid string) company {
		c := company{tenant: uuid.New(), user: uuid.New(), conn: uuid.New(), conv: uuid.New()}
		exec(`INSERT INTO tenants(id,legal_name,status) VALUES($1,$2,'active')`, c.tenant, c.tenant.String())
		exec(`INSERT INTO users (id, external_subject, email, status) VALUES ($1,$2,$3,'active')`, c.user, c.user.String(), c.user.String()+"@example.com")
		exec(`INSERT INTO memberships (tenant_id, user_id, role_id, status) SELECT $1,$2,id,'active' FROM roles WHERE key='tenant_supervisor' AND tenant_id IS NULL`, c.tenant, c.user)
		exec(`INSERT INTO channel_connections(id,tenant_id,channel,provider,provider_kind,external_number_id,status,capabilities)
			VALUES($1,$2,'whatsapp','waha','unofficial',$3,'active','["text"]')`, c.conn, c.tenant, "gm-"+c.conn.String())
		group := uuid.New()
		exec(`INSERT INTO wa_groups (id, tenant_id, channel_connection_id, provider_group_id, name, enabled) VALUES ($1,$2,$3,$4,'Grupo',true)`, group, c.tenant, c.conn, jid)
		exec(`INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title) VALUES ($1,$2,$3,$4,'group','Grupo')`,
			c.conv, c.tenant, group, c.conn)
		t.Cleanup(func() {
			bg := context.Background()
			_, _ = seed.Exec(bg, `DELETE FROM conversations WHERE tenant_id=$1`, c.tenant)
			_, _ = seed.Exec(bg, `DELETE FROM wa_groups WHERE tenant_id=$1`, c.tenant)
			_, _ = seed.Exec(bg, `DELETE FROM channel_participants WHERE tenant_id=$1`, c.tenant)
			_, _ = seed.Exec(bg, `DELETE FROM tenants WHERE id=$1`, c.tenant)
			_, _ = seed.Exec(bg, `DELETE FROM users WHERE id=$1`, c.user)
		})
		return c
	}
	participant := func(c company, externalID, pushName, alias string) uuid.UUID {
		id := uuid.New()
		exec(`INSERT INTO channel_participants (id, tenant_id, channel_connection_id, provider, external_participant_id, display_name, alias)
			VALUES ($1,$2,$3,'waha',$4,$5,NULLIF($6,''))`, id, c.tenant, c.conn, externalID, pushName, alias)
		return id
	}
	a, b := newCompany("120363000000000201@g.us"), newCompany("120363000000000202@g.us")
	author := participant(a, "205200000000001@lid", "Felipe", "")
	participant(a, "205200000000002@lid", "gabriel.l", "")               // the name the person gave themselves
	participant(a, "205200000000003@lid", "bia", "Beatriz (financeiro)") // the team edited it: the alias wins
	participant(b, "205200000000009@lid", "De outra empresa", "")

	const text = "@205200000000002 e @205200000000003 vejam; @205200000000009 e @205200000000777 não"
	exec(`INSERT INTO messages (tenant_id, conversation_id, channel_connection_id, direction, body, provider_message_id, status, sender_channel_participant_id)
		VALUES ($1,$2,$3,'inbound',$4,'gm-1','received',$5)`, a.tenant, a.conv, a.conn, text, author)

	// a private conversation of the same company, same words: nothing is a mention there
	contact, private := uuid.New(), uuid.New()
	exec(`INSERT INTO contacts (id, tenant_id, phone_e164, display_name) VALUES ($1,$2,'+5511900000201','Cliente')`, contact, a.tenant)
	exec(`INSERT INTO conversations (id, tenant_id, contact_id, channel_connection_id, title) VALUES ($1,$2,$3,$4,'Cliente')`, private, a.tenant, contact, a.conn)
	exec(`INSERT INTO messages (tenant_id, conversation_id, channel_connection_id, direction, body, provider_message_id, status)
		VALUES ($1,$2,$3,'inbound',$4,'gm-2','received')`, a.tenant, private, a.conn, text)

	h := NewInboxAPIHandler(app).WithGroupConversations(true)
	bodies := func(c company, user, conv uuid.UUID) (int, []string) {
		rec := clCall(t, app, c.tenant, user, http.MethodGet, "", map[string]string{"conversation_id": conv.String()}, h.ListMessages)
		var page struct {
			Items []struct {
				Body string `json:"body"`
			} `json:"items"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &page)
		out := make([]string, 0, len(page.Items))
		for _, it := range page.Items {
			out = append(out, it.Body)
		}
		return rec.Code, out
	}

	code, got := bodies(a, a.user, a.conv)
	want := "@gabriel.l e @Beatriz (financeiro) vejam; @205200000000009 e @205200000000777 não"
	if code != http.StatusOK || len(got) != 1 || got[0] != want {
		t.Fatalf("group conversation = %d %q, want %q", code, got, want)
	}
	if code, got := bodies(a, a.user, private); code != http.StatusOK || len(got) != 1 || got[0] != text {
		t.Fatalf("private conversation = %d %q, want the text as written", code, got)
	}
	// the other company reads neither the conversation nor anything of it
	if code, got := bodies(b, b.user, a.conv); len(got) != 0 {
		t.Fatalf("another company read the group conversation: %d %q", code, got)
	}
	// what is stored never changes: the name is only how it is shown
	var stored string
	if err := seed.QueryRow(ctx, `SELECT body FROM messages WHERE tenant_id=$1 AND conversation_id=$2`, a.tenant, a.conv).Scan(&stored); err != nil || stored != text {
		t.Fatalf("stored body = %q (%v)", stored, err)
	}
}
