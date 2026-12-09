package adapters_test

// ADR-0062 "Autor da mensagem de grupo pelo Hub" (migration 000221) on a real PostgreSQL, through the real inbox route as the server mounts it
// (Delegable conversation.read) and the Hub's own tab: a Hub agent attending a group sees who wrote each message (the participant's own name, the
// number masked, the participant id), under exactly the rule that shows it the messages. It never gets the contact bound to the participant, nor a
// participant of a message it cannot read (a private conversation, a group in another queue, another company), nor anything after the grant ends.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
)

type authoredMessage struct {
	ID                  uuid.UUID  `json:"id"`
	Direction           string     `json:"direction"`
	InGroup             bool       `json:"in_group"`
	AuthorParticipantID *uuid.UUID `json:"author_participant_id"`
	AuthorName          string     `json:"author_name"`
	AuthorPhone         string     `json:"author_phone"`
}

func TestGroupMessageAuthorForTheHubAgentAndTheMember(t *testing.T) {
	g := newGroupConvWorld(t)
	tenancyadapters.EnableDelegatedServing(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false) })
	a := g.tenant["A"]

	// participants and their messages, written the way the system writes them
	maria, lid, private, otherQueue, ofB := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	contact := uuid.New()
	g.exec(`INSERT INTO contacts (id, tenant_id, display_name, phone_e164) VALUES ($1, $2, 'Maria Cadastro Completo', '+5511900001111')`, contact, a)
	group2 := g.waGroup("A", g.conn, "120363000000000093@g.us", "Grupo da outra fila", true)
	conv2 := uuid.New()
	connB := g.ownerOne(`SELECT channel_connection_id::text FROM wa_groups WHERE id = $1`, g.groupB)
	convB := uuid.New()
	mMaria, mLid, mPrivate, mOther, mB := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	g.sys(func(ctx context.Context, q platformdb.Querier) {
		exec := func(sql string, args ...any) {
			if _, err := q.Exec(ctx, sql, args...); err != nil {
				t.Fatalf("fixture %q: %v", sql, err)
			}
		}
		exec(`INSERT INTO channel_participants (id, tenant_id, channel_connection_id, provider, external_participant_id, display_name, contact_id) VALUES
		    ($1,$5,$6,'waha','5511987654321@c.us','Maria do Financeiro',$7), ($2,$5,$6,'waha','123456789012345@lid','',NULL),
		    ($3,$5,$6,'waha','5511911112222@c.us','Pessoa do privado',NULL), ($4,$5,$6,'waha','5511933334444@c.us','Pessoa da fila 2',NULL)`,
			maria, lid, private, otherQueue, a, g.conn, contact)
		exec(`INSERT INTO channel_participants (id, tenant_id, channel_connection_id, provider, external_participant_id, display_name) VALUES
		    ($1,$2,$3,'waha','5511955556666@c.us','Pessoa da B')`, ofB, g.tenant["B"], connB)
		exec(`INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, queue_id) VALUES
		    ($1,$2,$3,$4,'group','Grupo da outra fila',$5)`, conv2, a, group2, g.conn, g.queue2["A"])
		exec(`INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, queue_id) VALUES
		    ($1,$2,$3,$4,'group','Grupo do B',$5)`, convB, g.tenant["B"], g.groupB, connB, g.queue1["B"])
		msg := func(id, tenant, conv, conn, sender uuid.UUID, body string) {
			exec(`INSERT INTO messages (id, tenant_id, conversation_id, channel_connection_id, direction, message_type, body, provider_message_id, status, sender_channel_participant_id)
			      VALUES ($1,$2,$3,$4,'inbound','text',$5,$6,'received',$7)`, id, tenant, conv, conn, body, "wamid-"+id.String(), sender)
		}
		cB, _ := uuid.Parse(connB)
		msg(mMaria, a, g.conv, g.conn, maria, "O boleto venceu")
		msg(mLid, a, g.conv, g.conn, lid, "Eu também")
		msg(mPrivate, a, g.world.conv["A"], g.conn, private, "Mensagem privada")
		msg(mOther, a, conv2, g.conn, otherQueue, "Da outra fila")
		msg(mB, g.tenant["B"], convB, cB, ofB, "Da B")
	})

	// a company link on Maria's participant row (the delegate's database role can read the row; no route may hand it out)
	company := g.account("A", "Empresa da Maria")
	g.exec(`UPDATE channel_participants SET company_account_id = $2, company_role = 'employee' WHERE id = $1`, maria, company)

	// the route as the server mounts it
	handler := inboxadapters.NewInboxAPIHandler(g.app).WithGroupConversations(true)
	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(g.app), tenancyadapters.NewPostgresTenantRepository(g.app))
	session := tenancyadapters.AuthorizationMiddleware(g.app, authz)
	who := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if u, err := uuid.Parse(r.Header.Get("X-Test-User")); err == nil {
				r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{UserID: u}))
			}
			next.ServeHTTP(rw, r)
		})
	}
	mux := http.NewServeMux()
	var listRaw func(user uuid.UUID, tenant, conv uuid.UUID, acting bool) (int, map[uuid.UUID]authoredMessage, string)
	mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/messages",
		tenancyadapters.Delegable("conversation.read", who(session(http.HandlerFunc(handler.ListMessages)))))
	list := func(user uuid.UUID, tenant, conv uuid.UUID, acting bool) (int, map[uuid.UUID]authoredMessage) {
		code, out, _ := listRaw(user, tenant, conv, acting)
		return code, out
	}
	listRaw = func(user uuid.UUID, tenant, conv uuid.UUID, acting bool) (int, map[uuid.UUID]authoredMessage, string) {
		req := httptest.NewRequest("GET", "/api/v1/tenants/"+tenant.String()+"/inbox/conversations/"+conv.String()+"/messages", nil)
		req.Header.Set("X-Test-User", user.String())
		if acting {
			req.Header.Set("X-Omnira-Acting-As", "hub:"+g.hub.String())
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var page struct {
			Items []authoredMessage `json:"items"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &page)
		out := map[uuid.UUID]authoredMessage{}
		for _, m := range page.Items {
			out[m.ID] = m
		}
		return rec.Code, out, rec.Body.String()
	}
	participantsSeen := func(user uuid.UUID) (n int) {
		g.inSession(user, func(ctx context.Context, q platformdb.Querier) {
			if !g.enter(ctx, q, user, "A") {
				n = -1
				return
			}
			g.must(q.QueryRow(ctx, `SELECT count(*) FROM channel_participants`).Scan(&n))
		})
		return n
	}

	keys := []string{"conversation.read", "group.read"}
	g.ceiling("A", keys...)
	g.queueScope("A", g.queue1["A"])
	agent := g.hubAgent("author-agent")
	grant := g.grant(agent, "A")
	g.grantKeys(grant, keys...)
	member := g.tenantMember("A", "tenant_agent", "active")

	t.Run("the member sees the bound contact's name and the number", func(t *testing.T) {
		code, msgs := list(member, a, g.conv, false)
		if code != 200 || len(msgs) != 2 {
			t.Fatalf("member list: %d %d", code, len(msgs))
		}
		if m := msgs[mMaria]; m.AuthorName != "Maria Cadastro Completo" || m.AuthorPhone != "+5511900001111" || m.AuthorParticipantID == nil || *m.AuthorParticipantID != maria {
			t.Fatalf("member, Maria: %+v", m)
		}
	})

	t.Run("the hub agent sees the participant's own name, the number masked, never the contact", func(t *testing.T) {
		code, msgs, raw := listRaw(agent, a, g.conv, true)
		noRawIdentity(t, "inbox", raw, contact, company)
		if code != 200 || len(msgs) != 2 {
			t.Fatalf("agent list: %d %d", code, len(msgs))
		}
		m := msgs[mMaria]
		if m.AuthorName != "Maria do Financeiro" || m.AuthorPhone != "+55 ••••• 4321" || m.AuthorParticipantID == nil || *m.AuthorParticipantID != maria {
			t.Fatalf("agent, Maria: %+v", m)
		}
		// an opaque @lid without a declared name: nothing invented (the screen says "Participante")
		if l := msgs[mLid]; l.AuthorName != "" || l.AuthorPhone != "" || l.AuthorParticipantID == nil || *l.AuthorParticipantID != lid {
			t.Fatalf("agent, @lid: %+v", l)
		}
		// by SQL, in the delegated context: exactly the two authors of the group it reads (not the private one, not queue 2's, not B's)
		if n := participantsSeen(agent); n != 2 {
			t.Fatalf("participants readable by the agent = %d, want 2", n)
		}
		g.inSession(agent, func(ctx context.Context, q platformdb.Querier) {
			g.enter(ctx, q, agent, "A")
			var n int
			g.must(q.QueryRow(ctx, `SELECT count(*) FROM contacts WHERE id = $1`, contact).Scan(&n))
			if n != 0 {
				t.Fatal("the agent reads the contact bound to a participant")
			}
		})
	})

	t.Run("a group in a queue the contract does not cover, and another company: nothing", func(t *testing.T) {
		// the list answers an empty page for a conversation the caller cannot see (no existence oracle), the door refuses another company (404)
		if code, msgs := list(agent, a, conv2, true); code != 200 || len(msgs) != 0 {
			t.Fatalf("queue 2: want 200 and no message, got %d %v", code, msgs)
		}
		if code, msgs := list(agent, g.tenant["B"], convB, true); code != 404 || len(msgs) != 0 {
			t.Fatalf("tenant B: want 404, got %d %v", code, msgs)
		}
	})

	t.Run("the Hub's own tab shows the same author", func(t *testing.T) {
		_, err := g.owner.Exec(g.ctx, `INSERT INTO hub_inbox_items (hub_id, tenant_id, conversation_id, queue_id) VALUES ($1,$2,$3,$4)`, g.hub, a, g.conv, g.queue1["A"])
		g.must(err)
		var item uuid.UUID
		g.must(g.owner.QueryRow(g.ctx, `SELECT id FROM hub_inbox_items WHERE conversation_id = $1`, g.conv).Scan(&item))
		code, body := newHubAPI(t, g.world).open(agent, g.hub, item)
		if code != 200 {
			t.Fatalf("open: %d %s", code, body)
		}
		var detail struct {
			Messages []authoredMessage `json:"messages"`
		}
		noRawIdentity(t, "hub tab", body, contact, company)
		g.must(json.Unmarshal([]byte(body), &detail))
		found := false
		for _, m := range detail.Messages {
			if m.ID == mMaria {
				found = true
				if !m.InGroup || m.AuthorName != "Maria do Financeiro" || m.AuthorPhone != "+55 ••••• 4321" {
					t.Fatalf("tab, Maria: %+v", m)
				}
			}
		}
		if !found {
			t.Fatalf("tab: Maria's message missing: %s", body)
		}
	})

	t.Run("group.read withdrawn, then the grant revoked: no message, no author", func(t *testing.T) {
		g.grantKeys(grant, "conversation.read")
		if code, msgs := list(agent, a, g.conv, true); code != 200 || len(msgs) != 0 {
			t.Fatalf("without group.read: want 200 and no message, got %d %d", code, len(msgs))
		}
		if n := participantsSeen(agent); n != 0 {
			t.Fatalf("without group.read the agent reads %d participants", n)
		}
		g.grantKeys(grant, keys...)
		g.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, grant)
		if code, msgs := list(agent, a, g.conv, true); code != 404 || len(msgs) != 0 {
			t.Fatalf("revoked: want 404, got %d %d", code, len(msgs))
		}
		if n := participantsSeen(agent); n != -1 { // the delegated context is not even entered
			t.Fatalf("revoked: the agent reads %d participants", n)
		}
	})
}

// noRawIdentity: what a route hands a Hub agent about a group's author is the projected name and masked number, never the participant's raw row
// (the full number in its channel id, the bound contact, the company link) nor the contact's own data.
func noRawIdentity(t *testing.T, where, body string, contact, company uuid.UUID) {
	t.Helper()
	for _, leak := range []string{"5511987654321", "+5511900001111", "Maria Cadastro Completo", contact.String(), company.String(),
		"contact_id", "company_account_id", "external_participant_id", "@c.us", "@lid"} {
		if strings.Contains(body, leak) {
			t.Errorf("%s: the delegate's JSON carries %q", where, leak)
		}
	}
}
