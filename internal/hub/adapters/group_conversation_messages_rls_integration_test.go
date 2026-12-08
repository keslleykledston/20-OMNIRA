package adapters_test

// GROUPCONV.2 (migration 000210) on a real PostgreSQL, runtime role under RLS: the messages copied into a group conversation, their media and
// their transcript are reachable only by a person of the tenant whose role holds group.read (or a system session). A Hub delegate whose contract
// covers the queue WITHOUT group.read delegated, an agent without group.read and tenant B's admin see none of it; with group.read delegated (G4,
// migration 000214) the delegate reads the messages, and the files and transcripts by their own key (media.read).

import (
	"context"
	"testing"

	"github.com/google/uuid"

	platformdb "github.com/omnira/omnira/internal/platform/db"
)

type groupMessagesSeen struct{ messages, media, analysis, plainMessages int }

func TestGroupConversationMessagesAreOnlyForWhoMayReadGroups(t *testing.T) {
	g := newGroupConvWorld(t)
	a := g.tenant["A"]
	msg, media, plainMsg := uuid.New(), uuid.New(), uuid.New()
	g.sys(func(ctx context.Context, q platformdb.Querier) {
		for _, st := range []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO messages (id, tenant_id, conversation_id, channel_connection_id, direction, message_type, body, media_ref, provider_message_id, status)
			  VALUES ($1,$2,$3,$4,'inbound','audio','segredo do grupo','http://waha/f.ogg','g2-rls','received')`, []any{msg, a, g.conv, g.conn}},
			{`INSERT INTO messages (id, tenant_id, conversation_id, direction, body, status) VALUES ($1,$2,$3,'inbound','comum','received')`, []any{plainMsg, a, g.conv0()}},
			{`INSERT INTO message_media_analysis (tenant_id, message_id, kind, engine, status, body) VALUES ($1,$2,'transcript','whisper','done','transcricao do grupo')`, []any{a, msg}},
		} {
			if _, err := q.Exec(ctx, st.sql, st.args...); err != nil {
				t.Fatalf("fixture %q: %v", st.sql, err)
			}
		}
		// the inbound media row is enqueued by the messages trigger
		if err := q.QueryRow(ctx, `SELECT id FROM message_media WHERE tenant_id=$1 AND message_id=$2`, a, msg).Scan(&media); err != nil {
			t.Fatalf("media not enqueued: %v", err)
		}
	})
	seen := func(user uuid.UUID, acting bool) groupMessagesSeen {
		t.Helper()
		var s groupMessagesSeen
		g.inSession(user, func(ctx context.Context, q platformdb.Querier) {
			if acting && !g.enter(ctx, q, user, "A") {
				t.Fatal("could not enter the delegated context")
			}
			one := func(dst *int, sql string, args ...any) { g.must(q.QueryRow(ctx, sql, args...).Scan(dst)) }
			one(&s.messages, `SELECT count(*) FROM messages WHERE id = $1`, msg)
			one(&s.media, `SELECT count(*) FROM message_media WHERE id = $1`, media)
			one(&s.analysis, `SELECT count(*) FROM message_media_analysis WHERE message_id = $1`, msg)
			one(&s.plainMessages, `SELECT count(*) FROM messages WHERE id = $1`, plainMsg)
		})
		return s
	}

	supervisor := g.tenantMember("A", "tenant_supervisor", "active")
	agent := g.memberWithoutGroups("A")                         // custom role without group keys
	plainAgent := g.tenantMember("A", "tenant_agent", "active") // group.read since 000211
	outsider := g.tenantMember("B", "tenant_admin", "active")
	if s := seen(supervisor, false); s != (groupMessagesSeen{1, 1, 1, 1}) {
		t.Fatalf("supervisor (group.read): %+v", s)
	}
	if s := seen(agent, false); s != (groupMessagesSeen{plainMessages: 1}) {
		t.Fatalf("agent without group.read: %+v", s)
	}
	if s := seen(plainAgent, false); s != (groupMessagesSeen{1, 1, 1, 1}) {
		t.Fatalf("tenant_agent (group.read): %+v", s)
	}
	if s := seen(outsider, false); s != (groupMessagesSeen{}) {
		t.Fatalf("tenant B's admin: %+v", s)
	}

	g.queueScope("A", g.queue1["A"])
	keys := []string{"conversation.read", "service.read", "media.read", "group.manage"} // group.manage is never delegable: it opens nothing
	g.ceiling("A", append(keys, "group.read")...)
	delegate := g.hubAgent("group-messages-delegate")
	dg := g.grant(delegate, "A")
	g.grantKeys(dg, keys...)
	if s := seen(delegate, true); s.messages != 0 || s.media != 0 || s.analysis != 0 {
		t.Fatalf("Hub delegate acting without group.read: %+v", s)
	}
	if s := seen(delegate, false); s.messages != 0 || s.media != 0 || s.analysis != 0 {
		t.Fatalf("Hub delegate through reach without group.read: %+v", s)
	}
	g.grantKeys(dg, append(keys, "group.read")...)
	if s := seen(delegate, true); s != (groupMessagesSeen{1, 1, 1, 1}) {
		t.Fatalf("Hub delegate acting with group.read in scope: %+v", s)
	}
	if s := seen(delegate, false); s.messages != 1 {
		t.Fatalf("Hub delegate on the Hub tab with group.read in scope: %+v", s)
	}
	g.queueScope("A", g.queue2["A"])
	if s := seen(delegate, true); s.messages != 0 || s.media != 0 || s.analysis != 0 {
		t.Fatalf("Hub delegate acting, the group outside the contract's queues: %+v", s)
	}
	if s := seen(delegate, false); s.messages != 0 {
		t.Fatalf("Hub tab, the group outside the contract's queues: %+v", s)
	}

	// an agent cannot write into the group conversation, even by claiming the row is not a group's
	if _, err := g.write(agent, `INSERT INTO messages (tenant_id, conversation_id, direction, body, in_group_conversation) VALUES ($1,$2,'inbound','x',false)`, a, g.conv); pgErrCode(err) != "42501" {
		t.Fatalf("agent insert into a group conversation: want 42501, got %v", err)
	}
	if n, err := g.write(agent, `UPDATE messages SET body = 'x' WHERE id = $1`, msg); err != nil || n != 0 {
		t.Fatalf("agent update: %d rows, %v", n, err)
	}
	// a message cannot be moved out of the group world by an update of the flag
	if n, err := g.write(supervisor, `UPDATE messages SET in_group_conversation = false WHERE id = $1`, msg); err != nil || n != 1 {
		t.Fatalf("supervisor update: %d rows, %v", n, err)
	}
	if s := seen(agent, false); s.messages != 0 {
		t.Fatal("clearing in_group_conversation exposed the message: the trigger must keep it")
	}
}
