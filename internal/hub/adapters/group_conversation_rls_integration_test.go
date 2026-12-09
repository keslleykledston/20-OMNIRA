package adapters_test

// GROUPCONV.1 (migration 000212) on a real PostgreSQL, runtime role under RLS: a WhatsApp group's conversation and everything that hangs off it
// (service session, case, task, context event) is reachable only by a person of the tenant whose active role holds group.read, or by a system
// session. A Hub delegate whose contract covers the group's queue reaches none of it WITHOUT group.read delegated (G4, migration 000217, opens it
// with the key: group_hub_scope_integration_test.go), and a case/task can never bridge a group session to a session the delegate does see.

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/platform/sessionctx"
	servicectxadapters "github.com/omnira/omnira/internal/servicectx/adapters"
	servicectxapplication "github.com/omnira/omnira/internal/servicectx/application"
	servicectxdomain "github.com/omnira/omnira/internal/servicectx/domain"
	servicectxports "github.com/omnira/omnira/internal/servicectx/ports"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

type groupConvWorld struct {
	*world
	conn, group, groupB uuid.UUID
	conv                uuid.UUID // the group conversation of tenant A, in queue1[A] (the queue the delegate's contract covers)
	session, caseID     uuid.UUID // a service session on it and a case born from that session
	task, event         uuid.UUID
	plainSession        uuid.UUID // a session on the ordinary conversation conv["A"] (same queue): what the delegate DOES see
}

// sys runs statements as the system (owner pool + a system session context): fixtures that pass every trigger the way a worker would.
func (w *world) sys(fn func(ctx context.Context, q platformdb.Querier)) {
	w.t.Helper()
	tx, err := w.owner.Begin(w.ctx)
	w.must(err)
	defer tx.Rollback(w.ctx)
	w.must(sessionctx.Set(w.ctx, tx, uuid.Nil, true))
	fn(w.ctx, tx)
	w.must(tx.Commit(w.ctx))
}

func (w *world) tenantMember(tenantKey, role, status string) uuid.UUID {
	u := w.user("member-" + role)
	w.exec(`INSERT INTO memberships (tenant_id, user_id, role_id, status) VALUES ($1, $2, $3, $4)`, w.tenant[tenantKey], u, w.role(role), status)
	return u
}

// memberWithoutGroups (ADR-0062 "Agentes"): the system tenant_agent holds group.read since migration 000214, so "a member who may not read
// groups" is a tenant custom role with the plain agent's keys minus every group.* key.
func (w *world) memberWithoutGroups(tenantKey string) uuid.UUID {
	role := uuid.New()
	w.exec(`INSERT INTO roles (id, tenant_id, key, name) VALUES ($1, $2, $3, 'Agente sem grupos')`, role, w.tenant[tenantKey], "agent-no-groups-"+role.String())
	w.exec(`INSERT INTO role_permissions (role_id, permission_key) SELECT $1, rp.permission_key FROM role_permissions rp JOIN roles r ON r.id = rp.role_id
		WHERE r.tenant_id IS NULL AND r.key = 'tenant_agent' AND rp.permission_key NOT LIKE 'group.%'`, role)
	u := w.user("member-no-groups")
	w.exec(`INSERT INTO memberships (tenant_id, user_id, role_id, status) VALUES ($1, $2, $3, 'active')`, w.tenant[tenantKey], u, role)
	return u
}

func newGroupConvWorld(t *testing.T) *groupConvWorld {
	w := newWorld(t)
	g := &groupConvWorld{world: w}
	g.conn = w.channelConnection("A")
	g.group = w.waGroup("A", g.conn, "120363000000000091@g.us", "Grupo do cliente", true)
	connB := w.channelConnection("B")
	g.groupB = w.waGroup("B", connB, "120363000000000092@g.us", "Grupo do B", true)
	g.conv, g.session, g.caseID, g.task, g.event, g.plainSession = uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	a := w.tenant["A"]
	w.sys(func(ctx context.Context, q platformdb.Querier) {
		for _, st := range []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, queue_id) VALUES ($1,$2,$3,$4,'group','Grupo do cliente',$5)`,
				[]any{g.conv, a, g.group, g.conn, w.queue1["A"]}},
			{`INSERT INTO service_sessions (id, tenant_id, protocol, protocol_sequence, conversation_id, queue_id, opened_source) VALUES ($1,$2,'GC-1',1,$3,$4,'system')`,
				[]any{g.session, a, g.conv, w.queue1["A"]}},
			{`INSERT INTO service_sessions (id, tenant_id, protocol, protocol_sequence, conversation_id, queue_id, opened_source) VALUES ($1,$2,'GC-2',2,$3,$4,'system')`,
				[]any{g.plainSession, a, w.conv["A"], w.queue1["A"]}},
			{`INSERT INTO service_cases (id, tenant_id, case_number, case_sequence, title, origin_session_id) VALUES ($1,$2,'GC-1',1,'Link do grupo',$3)`,
				[]any{g.caseID, a, g.session}},
			{`INSERT INTO service_case_sessions (tenant_id, case_id, session_id, relation) VALUES ($1,$2,$3,'origin')`, []any{a, g.caseID, g.session}},
			{`INSERT INTO service_tasks (id, tenant_id, title, origin_type, session_id, case_id) VALUES ($1,$2,'Ligar','human',$3,$4)`,
				[]any{g.task, a, g.session, g.caseID}},
			{`INSERT INTO context_events (id, tenant_id, event_type, entity_type, entity_id, session_id, conversation_id, actor_type, occurred_at)
			  VALUES ($1,$2,'service_session.opened','service_session',$3,$3,$4,'system',now())`, []any{g.event, a, g.session, g.conv}},
		} {
			if _, err := q.Exec(ctx, st.sql, st.args...); err != nil {
				t.Fatalf("fixture %q: %v", st.sql, err)
			}
		}
	})
	return g
}

// visible counts, in one transaction as the user (optionally acting for the hub on tenant A), what each table shows of the group world.
type groupSeen struct{ conv, sessions, cases, caseLinks, tasks, events, plainConv, plainSessions int }

func (g *groupConvWorld) seen(user uuid.UUID, acting bool) groupSeen {
	g.t.Helper()
	var s groupSeen
	g.inSession(user, func(ctx context.Context, q platformdb.Querier) {
		if acting && !g.enter(ctx, q, user, "A") {
			g.t.Fatalf("could not enter the delegated context")
		}
		one := func(dst *int, sql string, args ...any) { g.must(q.QueryRow(ctx, sql, args...).Scan(dst)) }
		one(&s.conv, `SELECT count(*) FROM conversations WHERE id = $1`, g.conv)
		one(&s.sessions, `SELECT count(*) FROM service_sessions WHERE id = $1`, g.session)
		one(&s.cases, `SELECT count(*) FROM service_cases WHERE id = $1`, g.caseID)
		one(&s.caseLinks, `SELECT count(*) FROM service_case_sessions WHERE case_id = $1`, g.caseID)
		one(&s.tasks, `SELECT count(*) FROM service_tasks WHERE id = $1`, g.task)
		one(&s.events, `SELECT count(*) FROM context_events WHERE id = $1`, g.event)
		one(&s.plainConv, `SELECT count(*) FROM conversations WHERE id = $1`, g.conv0())
		one(&s.plainSessions, `SELECT count(*) FROM service_sessions WHERE id = $1`, g.plainSession)
	})
	return s
}

func (g *groupConvWorld) conv0() uuid.UUID { return g.world.conv["A"] }

func pgErrCode(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code
	}
	return ""
}

func TestGroupConversationIsOnlyForWhoMayReadGroups(t *testing.T) {
	g := newGroupConvWorld(t)
	supervisor := g.tenantMember("A", "tenant_supervisor", "active") // holds group.read
	agent := g.memberWithoutGroups("A")                              // service.read, no group.read (custom role)
	plainAgent := g.tenantMember("A", "tenant_agent", "active")      // group.read since 000214 (ADR-0062 "Agentes")
	revoked := g.tenantMember("A", "tenant_supervisor", "revoked")
	outsider := g.tenantMember("B", "tenant_admin", "active") // group.read, but in tenant B

	if s := g.seen(supervisor, false); s != (groupSeen{1, 1, 1, 1, 1, 1, 1, 1}) {
		t.Fatalf("a supervisor of A (group.read) sees the group world and the ordinary one: %+v", s)
	}
	if s := g.seen(agent, false); s != (groupSeen{plainConv: 1, plainSessions: 1}) {
		t.Fatalf("an agent of A without group.read sees only the ordinary conversation and session: %+v", s)
	}
	if s := g.seen(plainAgent, false); s != (groupSeen{1, 1, 1, 1, 1, 1, 1, 1}) {
		t.Fatalf("the plain agent of A (group.read) sees the group world (occurrences included) like the ordinary one: %+v", s)
	}
	if s := g.seen(revoked, false); s != (groupSeen{}) {
		t.Fatalf("a revoked member sees nothing: %+v", s)
	}
	if s := g.seen(outsider, false); s != (groupSeen{}) {
		t.Fatalf("tenant B's admin sees nothing of A: %+v", s)
	}

	t.Run("an agent without group.read can neither change nor create a group conversation", func(t *testing.T) {
		if n, err := g.write(agent, `UPDATE conversations SET title = 'x' WHERE id = $1`, g.conv); err != nil || n != 0 {
			t.Fatalf("update: %d rows, %v (want 0 rows)", n, err)
		}
		if n, err := g.write(agent, `UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, g.conv, agent); err != nil || n != 0 {
			t.Fatalf("self-assign by update: %d rows, %v", n, err)
		}
		if n, err := g.write(agent, `DELETE FROM conversations WHERE id = $1`, g.conv); err != nil || n != 0 {
			t.Fatalf("delete: %d rows, %v", n, err)
		}
		_, err := g.write(agent, `INSERT INTO conversations (tenant_id, wa_group_id, channel_connection_id, conversation_kind) VALUES ($1,$2,$3,'group')`,
			g.tenant["A"], g.group, g.conn)
		if pgErrCode(err) != "42501" {
			t.Fatalf("insert: want 42501, got %v", err)
		}
		if n, err := g.write(agent, `UPDATE service_sessions SET status = 'in_progress' WHERE id = $1`, g.session); err != nil || n != 0 {
			t.Fatalf("session update: %d rows, %v", n, err)
		}
	})

	t.Run("a revoked member cannot write either", func(t *testing.T) {
		if n, err := g.write(revoked, `UPDATE conversations SET title = 'x' WHERE id = $1`, g.conv); err != nil || n != 0 {
			t.Fatalf("update: %d rows, %v", n, err)
		}
	})

	t.Run("tenant A's admin cannot point a conversation at tenant B's group", func(t *testing.T) {
		admin := g.tenantMember("A", "tenant_admin", "active")
		_, err := g.write(admin, `INSERT INTO conversations (tenant_id, wa_group_id, channel_connection_id, conversation_kind) VALUES ($1,$2,$3,'group')`,
			g.tenant["A"], g.groupB, g.conn)
		if pgErrCode(err) != "23503" {
			t.Fatalf("a group of another tenant: want FK violation 23503, got %v", err)
		}
		_, err = g.write(admin, `INSERT INTO conversations (tenant_id, wa_group_id, conversation_kind) VALUES ($1,$2,'group')`, g.tenant["B"], g.groupB)
		if pgErrCode(err) != "42501" {
			t.Fatalf("a row of another tenant: want 42501, got %v", err)
		}
		_, err = g.write(admin, `INSERT INTO conversations (tenant_id, wa_group_id, channel_connection_id, conversation_kind) VALUES ($1,$2,$3,'group')`,
			g.tenant["A"], g.group, g.conn)
		if pgErrCode(err) != "23505" {
			t.Fatalf("a second open conversation for the same group: want 23505, got %v", err)
		}
	})
}

// Without group.read delegated (G4): group.manage in the ceiling and the grant opens nothing (it is never delegable), and the projection refuses the item.
func TestHubDelegateWithoutGroupReadNeverReachesAGroupConversation(t *testing.T) {
	g := newGroupConvWorld(t)
	g.queueScope("A", g.queue1["A"]) // the contract covers exactly the group conversation's queue
	keys := []string{"conversation.read", "service.read", "service.create", "service.update", "group.manage"}
	g.ceiling("A", keys...)
	agent := g.hubAgent("group-delegate")
	g.grantKeys(g.grant(agent, "A"), keys...)

	if s := g.seen(agent, true); s != (groupSeen{plainConv: 1, plainSessions: 1}) {
		t.Fatalf("acting for the hub (no group.read): only the ordinary conversation and session: %+v", s)
	}
	if s := g.seen(agent, false); s.conv != 0 || s.sessions != 0 || s.cases != 0 || s.caseLinks != 0 || s.tasks != 0 || s.events != 0 || s.plainConv != 1 {
		t.Fatalf("through hub reach (not acting): the ordinary conversation, nothing of the group: %+v", s)
	}
	g.inSession(agent, func(ctx context.Context, q platformdb.Querier) {
		if !g.enter(ctx, q, agent, "A") {
			t.Fatal("could not enter the delegated context")
		}
		tag, err := q.Exec(ctx, `UPDATE conversations SET title = 'x' WHERE id = $1`, g.conv)
		if err == nil && tag.RowsAffected() != 0 {
			t.Fatalf("a delegate changed a group conversation")
		}
	})
	// the Hub projection (written by a system session) never carries it
	err := func() error {
		_, err := g.owner.Exec(g.ctx, `INSERT INTO hub_inbox_items (hub_id, tenant_id, conversation_id, queue_id) VALUES ($1,$2,$3,$4)`, g.hub, g.tenant["A"], g.conv, g.queue1["A"])
		return err
	}()
	if pgErrCode(err) != "42501" {
		t.Fatalf("hub_inbox_items refuses a group conversation: %v", err)
	}
}

// ADR-0062 "Agentes" / G4: since 000214 the plain agent's OWN membership holds group.read. A person who is both a tenant_agent of A and a Hub
// agent with a live grant on A WITHOUT group.read sees the group world as a member, and NOTHING of it while acting for the Hub: in the delegated
// context only the grant AND the ceiling count, never the membership.
func TestHubDelegateWhoIsAlsoATenantAgentGetsNoGroupWhileActingWithoutGroupRead(t *testing.T) {
	g := newGroupConvWorld(t)
	g.queueScope("A", g.queue1["A"])
	keys := []string{"conversation.read", "service.read"}
	g.ceiling("A", "conversation.read", "service.read", "group.read") // the contract would allow it; this grant does not hold it
	person := g.hubAgent("agent-and-delegate")
	g.grantKeys(g.grant(person, "A"), keys...)
	g.directMember(person, "A") // tenant_agent of A: group.read on the membership itself

	if s := g.seen(person, false); s != (groupSeen{1, 1, 1, 1, 1, 1, 1, 1}) {
		t.Fatalf("as a member of A (tenant_agent, group.read): the group world: %+v", s)
	}
	if s := g.seen(person, true); s.conv != 0 || s.sessions != 0 || s.cases != 0 || s.caseLinks != 0 || s.tasks != 0 || s.events != 0 || s.plainConv != 1 {
		t.Fatalf("acting for the hub with a live grant: nothing of the group, the ordinary conversation still: %+v", s)
	}
	g.inSession(person, func(ctx context.Context, q platformdb.Querier) {
		if !g.enter(ctx, q, person, "A") {
			t.Fatal("could not enter the delegated context")
		}
		var readable bool
		g.must(q.QueryRow(ctx, `SELECT group_conversation_readable($1)`, g.tenant["A"]).Scan(&readable))
		if readable {
			t.Fatal("group_conversation_readable is true in a delegated context")
		}
		tag, err := q.Exec(ctx, `UPDATE conversations SET title = 'x' WHERE id = $1`, g.conv)
		if err == nil && tag.RowsAffected() != 0 {
			t.Fatal("a delegate changed a group conversation")
		}
	})
}

func TestACaseNeverBridgesAGroupSessionAndAnOrdinaryOne(t *testing.T) {
	g := newGroupConvWorld(t)
	a := g.tenant["A"]
	try := func(sql string, args ...any) error {
		var out error
		g.sys(func(ctx context.Context, q platformdb.Querier) { out = g.try(ctx, q, sql, args...) })
		return out
	}
	// the group case linked to the session the delegate sees
	if err := try(`INSERT INTO service_case_sessions (tenant_id, case_id, session_id, relation) VALUES ($1,$2,$3,'reference')`, a, g.caseID, g.plainSession); pgErrCode(err) != "23514" {
		t.Fatalf("group case + ordinary session: want 23514, got %v", err)
	}
	// and the other way round: an ordinary case (origin: the delegate's session) linked to the group session
	plainCase := uuid.New()
	if err := try(`INSERT INTO service_cases (id, tenant_id, case_number, case_sequence, title, origin_session_id) VALUES ($1,$2,'GC-9',9,'Comum',$3)`, plainCase, a, g.plainSession); err != nil {
		t.Fatalf("ordinary case: %v", err)
	}
	if err := try(`INSERT INTO service_case_sessions (tenant_id, case_id, session_id, relation) VALUES ($1,$2,$3,'reference')`, a, plainCase, g.session); pgErrCode(err) != "23514" {
		t.Fatalf("ordinary case + group session: want 23514, got %v", err)
	}
	// a task (or an event) naming a group session and an ordinary case
	if err := try(`INSERT INTO service_tasks (tenant_id, title, origin_type, session_id, case_id) VALUES ($1,'Mista','human',$2,$3)`, a, g.session, plainCase); pgErrCode(err) != "23514" {
		t.Fatalf("task group session + ordinary case: want 23514, got %v", err)
	}
	if err := try(`INSERT INTO service_tasks (tenant_id, title, origin_type, session_id, case_id) VALUES ($1,'Mista','human',$2,$3)`, a, g.plainSession, g.caseID); pgErrCode(err) != "23514" {
		t.Fatalf("task ordinary session + group case: want 23514, got %v", err)
	}
	if err := try(`INSERT INTO context_events (id, tenant_id, event_type, entity_type, entity_id, session_id, case_id, actor_type, occurred_at)
		VALUES ($1,$2,'service_case.opened','service_case',$3,$4,$3,'system',now())`, uuid.New(), a, plainCase, g.session); pgErrCode(err) != "23514" {
		t.Fatalf("event group session + ordinary case: want 23514, got %v", err)
	}
	// moving a case's origin into the other world
	if err := try(`UPDATE service_cases SET origin_session_id = $2 WHERE id = $1`, plainCase, g.session); err == nil {
		t.Fatalf("an ordinary case's origin moved to a group session")
	}
	// nothing is ever sent to the group conversation
	if err := try(`INSERT INTO messages (tenant_id, conversation_id, direction, body, status) VALUES ($1,$2,'outbound','oi','queued')`, a, g.conv); pgErrCode(err) != "42501" {
		t.Fatalf("an outbound message into a group conversation: want 42501, got %v", err)
	}
	// no automation, no change of group
	if err := try(`UPDATE conversations SET automation_mode = 'bot' WHERE id = $1`, g.conv); pgErrCode(err) != "23514" {
		t.Fatalf("automation on a group conversation: want 23514, got %v", err)
	}
	if err := try(`UPDATE conversations SET wa_group_id = NULL, conversation_kind = 'unclassified' WHERE id = $1`, g.conv); pgErrCode(err) != "23514" {
		t.Fatalf("a group conversation stops being one: want 23514, got %v", err)
	}
}

// ADR-0062 "Demandas no grupo": the service module's own use cases, called by a Hub delegate acting for the instance (a live grant with every
// service key but NOT group.read, the contract covering the group's queue, AND a tenant_agent membership of their own), find nothing of the group's
// attendance and change nothing of it; the same person as a member sees it all. (With group.read: TestG4DemandsOfAGroupThroughTheServiceModule.)
func TestHubDelegateWithoutGroupReadGetsNothingOfAGroupsDemandsThroughTheServiceModule(t *testing.T) {
	g := newGroupConvWorld(t)
	g.queueScope("A", g.queue1["A"])
	keys := []string{"conversation.read", "service.read", "service.create", "service.update", "service.close"}
	g.ceiling("A", keys...)
	person := g.hubAgent("demands-delegate")
	g.grantKeys(g.grant(person, "A"), keys...)
	g.directMember(person, "A")
	svc, _, _ := servicectxadapters.Build(g.app, servicectxadapters.Options{})
	a := g.tenant["A"]

	delegated := func(fn func(ctx context.Context) error) error {
		var out error
		g.inSession(person, func(ctx context.Context, q platformdb.Querier) {
			if !g.enter(ctx, q, person, "A") {
				t.Fatal("could not enter the delegated context")
			}
			tc := &tenancydomain.TenantContext{TenantID: a, ActorID: person, Source: tenancydomain.AccessSourceHubServe, HubID: &g.hub}
			out = fn(tenancydomain.WithTenantContext(ctx, tc))
		})
		return out
	}
	if err := delegated(func(ctx context.Context) error {
		sess, _, err := svc.ForConversation(ctx, g.conv)
		if sess != nil {
			return errors.New("the delegate read the group's session")
		}
		return err
	}); !errors.Is(err, servicectxdomain.ErrNotFound) {
		t.Fatalf("delegate reading the group's attendance: want ErrNotFound, got %v", err)
	}
	if err := delegated(func(ctx context.Context) error {
		_, err := svc.Open(ctx, servicectxdomain.OpenInput{ConversationID: &g.conv})
		return err
	}); !errors.Is(err, servicectxdomain.ErrNotFound) {
		t.Fatalf("delegate opening the group's attendance: want ErrNotFound, got %v", err)
	}
	if err := delegated(func(ctx context.Context) error {
		_, err := svc.CreateTask(ctx, servicectxdomain.TaskOpenInput{Title: "pelo Hub", SessionID: &g.session})
		return err
	}); !errors.Is(err, servicectxdomain.ErrNotFound) {
		t.Fatalf("delegate adding a demand: want ErrNotFound, got %v", err)
	}
	if err := delegated(func(ctx context.Context) error {
		_, err := svc.ActTask(ctx, g.task, servicectxapplication.TaskComplete, "", 1)
		return err
	}); !errors.Is(err, servicectxdomain.ErrNotFound) {
		t.Fatalf("delegate concluding a demand: want ErrNotFound, got %v", err)
	}
	if err := delegated(func(ctx context.Context) error {
		tasks, _, err := svc.ListTasks(ctx, servicectxports.TaskFilter{SessionID: &g.session})
		if err == nil && len(tasks) != 0 {
			return errors.New("the delegate listed the group's demands")
		}
		return err
	}); err != nil {
		t.Fatalf("delegate listing demands: %v", err)
	}
	if n := g.count(`SELECT count(*) FROM service_tasks WHERE session_id = $1`, g.session); n != 1 {
		t.Fatalf("the delegate changed the group's demands: %d", n)
	}
	if n := g.count(`SELECT count(*) FROM service_tasks WHERE id = $1 AND status = 'open'`, g.task); n != 1 {
		t.Fatal("the delegate concluded the group's demand")
	}

	// the same person as a member of A (tenant_agent: group.read) sees the attendance and its demand
	var seen int
	g.inSession(person, func(ctx context.Context, q platformdb.Querier) {
		tc, err := tenancydomain.NewTenantContext(a, person, tenancydomain.AccessSourceDirect)
		g.must(err)
		tasks, _, err := svc.ListTasks(tenancydomain.WithTenantContext(ctx, tc), servicectxports.TaskFilter{SessionID: &g.session})
		g.must(err)
		seen = len(tasks)
	})
	if seen != 1 {
		t.Fatalf("as a member: %d demands", seen)
	}
}

// Migration 000216: service_sessions.in_group_conversation is what the group guard reads, so nobody may set it. It is derived from the
// conversation by a BEFORE trigger on every write that names it; an attempt to clear it (to expose a group session) or to set it (to hide an
// ordinary one) leaves it as the conversation says, and the guard keeps hiding the group session from a member without group.read.
func TestGroupConversationSessionFlagCannotBeForged(t *testing.T) {
	g := newGroupConvWorld(t)
	supervisor := g.tenantMember("A", "tenant_supervisor", "active") // group.read + service.update
	agent := g.memberWithoutGroups("A")                              // service.update, no group.read
	flag := func(id uuid.UUID) (v bool) {
		g.sys(func(ctx context.Context, q platformdb.Querier) {
			g.must(q.QueryRow(ctx, `SELECT in_group_conversation FROM service_sessions WHERE id = $1`, id).Scan(&v))
		})
		return v
	}
	if !flag(g.session) || flag(g.plainSession) {
		t.Fatalf("flags after insert: group=%v plain=%v, want true/false", flag(g.session), flag(g.plainSession))
	}
	// a write that names the column, by each person; an error (refused) and a silent recompute are both acceptable, a changed flag is not
	attempt := func(user uuid.UUID, sql string, args ...any) {
		_ = platformdb.WithTenantSession(g.ctx, g.app, user, false, func(c context.Context) error {
			_, err := platformdb.QuerierFromContext(c, g.app).Exec(c, sql, args...)
			return err
		})
	}
	attempt(supervisor, `UPDATE service_sessions SET in_group_conversation = false WHERE id = $1`, g.session)
	attempt(agent, `UPDATE service_sessions SET in_group_conversation = false WHERE id = $1`, g.session)
	attempt(agent, `UPDATE service_sessions SET in_group_conversation = true WHERE id = $1`, g.plainSession)
	attempt(supervisor, `UPDATE service_sessions SET in_group_conversation = true WHERE id = $1`, g.plainSession)
	g.sys(func(ctx context.Context, q platformdb.Querier) { // even the system session cannot set it by hand
		_, err := q.Exec(ctx, `UPDATE service_sessions SET in_group_conversation = false WHERE id = $1`, g.session)
		g.must(err)
	})
	if !flag(g.session) || flag(g.plainSession) {
		t.Fatalf("flags after forging attempts: group=%v plain=%v, want true/false", flag(g.session), flag(g.plainSession))
	}
	// an insert that claims a value gets the derived one (no conversation: never a group session)
	loose := uuid.New()
	g.sys(func(ctx context.Context, q platformdb.Querier) {
		_, err := q.Exec(ctx, `INSERT INTO service_sessions (id, tenant_id, protocol, protocol_sequence, opened_source, in_group_conversation)
			VALUES ($1,$2,'GC-3',3,'system',true)`, loose, g.tenant["A"])
		g.must(err)
	})
	if flag(loose) {
		t.Fatal("a session without a conversation was stored as a group session")
	}
	// Codex LOW: a person WITH group.read who inserts a session of a GROUP conversation claiming it is not a group one gets the derived flag,
	// so a member without group.read still cannot read it
	group2 := g.waGroup("A", g.conn, "120363000000000093@g.us", "Outro grupo", true)
	conv2, forged := uuid.New(), uuid.New()
	g.sys(func(ctx context.Context, q platformdb.Querier) {
		_, err := q.Exec(ctx, `INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, status, automation_mode)
			VALUES ($1,$2,$3,$4,'group','Outro grupo','open','none')`, conv2, g.tenant["A"], group2, g.conn)
		g.must(err)
	})
	if err := platformdb.WithTenantSession(g.ctx, g.app, supervisor, false, func(c context.Context) error {
		_, err := platformdb.QuerierFromContext(c, g.app).Exec(c, `INSERT INTO service_sessions (id, tenant_id, protocol, protocol_sequence, conversation_id,
			opened_source, opened_by_user_id, in_group_conversation) VALUES ($1,$2,'GC-4',4,$3,'operator',$4,false)`, forged, g.tenant["A"], conv2, supervisor)
		return err
	}); err != nil {
		t.Fatalf("supervisor inserting a group session: %v", err)
	}
	if !flag(forged) {
		t.Fatal("a group conversation's session was stored with a forged false flag")
	}
	var leaked int
	_ = platformdb.WithTenantSession(g.ctx, g.app, agent, false, func(c context.Context) error {
		return platformdb.QuerierFromContext(c, g.app).QueryRow(c, `SELECT count(*) FROM service_sessions WHERE id = $1`, forged).Scan(&leaked)
	})
	if leaked != 0 {
		t.Fatal("a member without group.read reads a group session inserted with a forged flag")
	}
	// and the stored flag agrees with the conversation for every session of the tenant
	var disagree int
	g.sys(func(ctx context.Context, q platformdb.Querier) {
		g.must(q.QueryRow(ctx, `SELECT count(*) FROM service_sessions s WHERE s.tenant_id = $1
			AND s.in_group_conversation <> conversation_is_group(s.tenant_id, s.conversation_id)`, g.tenant["A"]).Scan(&disagree))
	})
	if disagree != 0 {
		t.Fatalf("%d sessions whose flag disagrees with their conversation", disagree)
	}
	if s := g.seen(agent, false); s.sessions != 0 || s.plainSessions != 1 {
		t.Fatalf("member without group.read sees group session=%d plain session=%d, want 0/1", s.sessions, s.plainSessions)
	}
	if s := g.seen(supervisor, false); s.sessions != 1 || s.plainSessions != 1 {
		t.Fatalf("supervisor sees group session=%d plain session=%d, want 1/1", s.sessions, s.plainSessions)
	}
}
