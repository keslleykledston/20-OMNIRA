package adapters_test

// GROUPCONV.1 guards on a real PostgreSQL: a WhatsApp group's conversation (migration 000209) is opened and then left alone by every automatic
// path - routing engine, legacy distributor, flow runtime, delivery worker, Hub projection, external API - and the Inbox shows it only with
// the flag on. Assignment by a person works through the existing routing service, and only to someone who may read groups.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	externaladapters "github.com/omnira/omnira/internal/external/adapters"
	flowsadapters "github.com/omnira/omnira/internal/flows/adapters"
	flowsdomain "github.com/omnira/omnira/internal/flows/domain"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/platform/sessionctx"
	routingadapters "github.com/omnira/omnira/internal/routing/adapters"
	routingapplication "github.com/omnira/omnira/internal/routing/application"
	"github.com/omnira/omnira/internal/routing/engine"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	"github.com/omnira/omnira/internal/testhelpers"
	"github.com/omnira/omnira/internal/worker/delivery"
)

type gcEnv struct {
	t           *testing.T
	ctx         context.Context
	owner, app  *pgxpool.Pool
	tenant      uuid.UUID
	conn, group uuid.UUID
	queue       uuid.UUID
	conv        uuid.UUID // the group conversation
	plain       uuid.UUID // an ordinary 1:1 conversation of the same tenant
}

func (e *gcEnv) sys(sql string, args ...any) {
	e.t.Helper()
	tx, err := e.owner.Begin(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	defer tx.Rollback(e.ctx)
	if err := sessionctx.Set(e.ctx, tx, uuid.Nil, true); err != nil {
		e.t.Fatal(err)
	}
	if _, err := tx.Exec(e.ctx, sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
	if err := tx.Commit(e.ctx); err != nil {
		e.t.Fatal(err)
	}
}

func (e *gcEnv) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.owner.QueryRow(e.ctx, sql, args...).Scan(&n); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// person makes an active member with the role, an active agent profile and an available seat in the env's queue.
func (e *gcEnv) person(role string) uuid.UUID {
	var roleID uuid.UUID
	if err := e.owner.QueryRow(e.ctx, `SELECT id FROM roles WHERE key=$1 AND tenant_id IS NULL`, role).Scan(&roleID); err != nil {
		e.t.Fatal(err)
	}
	return e.personWithRole(roleID, "active", e.queue)
}

// personWithRole: like person, with any role id (a tenant custom role too), membership status and queue (uuid.Nil = no queue seat).
func (e *gcEnv) personWithRole(roleID uuid.UUID, status string, queue uuid.UUID) uuid.UUID {
	u, m := uuid.New(), uuid.New()
	e.sys(`INSERT INTO users (id, external_subject, email, display_name, status) VALUES ($1,$2,$3,'p','active')`, u, u.String(), u.String()+"@example.com")
	e.sys(`INSERT INTO memberships (id, tenant_id, user_id, role_id, status) VALUES ($1,$2,$3,$4,$5)`, m, e.tenant, u, roleID, status)
	e.sys(`INSERT INTO agent_profiles (tenant_id, membership_id, status) VALUES ($1,$2,'active')`, e.tenant, m)
	if queue != uuid.Nil {
		e.sys(`INSERT INTO queue_members (tenant_id, queue_id, user_id, active, available, capacity) VALUES ($1,$2,$3,true,true,0)`, e.tenant, queue, u)
	}
	return u
}

// customRole makes a tenant custom role holding exactly keys.
func (e *gcEnv) customRole(keys ...string) uuid.UUID {
	role := uuid.New()
	e.sys(`INSERT INTO roles (id, tenant_id, key, name) VALUES ($1,$2,$3,'Custom')`, role, e.tenant, "custom-"+role.String())
	e.sys(`INSERT INTO role_permissions (role_id, permission_key) SELECT $1, unnest($2::text[])`, role, keys)
	return role
}

// agentKeys: the keys of the system tenant_agent, optionally without the group.* ones (a "member who may not read groups" since 000211).
func (e *gcEnv) agentKeys(withGroups bool) []string {
	var keys []string
	if err := e.owner.QueryRow(e.ctx, `SELECT coalesce(array_agg(rp.permission_key ORDER BY rp.permission_key), '{}') FROM role_permissions rp JOIN roles r ON r.id=rp.role_id
		WHERE r.tenant_id IS NULL AND r.key='tenant_agent' AND ($1 OR rp.permission_key NOT LIKE 'group.%')`, withGroups).Scan(&keys); err != nil {
		e.t.Fatal(err)
	}
	return keys
}

// personWithoutGroups: an agent of the env's queue whose (custom) role has the plain agent's keys minus every group.* key.
func (e *gcEnv) personWithoutGroups() uuid.UUID {
	return e.personWithRole(e.customRole(e.agentKeys(false)...), "active", e.queue)
}

func newGCEnv(t *testing.T) *gcEnv {
	ownerURL, appURL := testhelpers.RequireIntegrationDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	owner, err := pgxpool.New(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	app, err := pgxpool.New(ctx, appURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	e := &gcEnv{t: t, ctx: ctx, owner: owner, app: app, tenant: uuid.New(), conn: uuid.New(), group: uuid.New(), queue: uuid.New(), conv: uuid.New(), plain: uuid.New()}
	contact := uuid.New()
	e.sys(`INSERT INTO tenants (id, legal_name, status) VALUES ($1,$2,'active')`, e.tenant, "GC "+e.tenant.String())
	e.sys(`INSERT INTO channel_connections (id, tenant_id, channel, provider, provider_kind, external_number_id, status, capabilities) VALUES ($1,$2,'whatsapp','waha','unofficial',$3,'active','["text"]')`,
		e.conn, e.tenant, e.conn.String())
	e.sys(`INSERT INTO wa_groups (id, tenant_id, channel_connection_id, provider_group_id, name, enabled) VALUES ($1,$2,$3,'120363000000000077@g.us','Grupo Operação',true)`, e.group, e.tenant, e.conn)
	e.sys(`INSERT INTO queues (id, tenant_id, name, mode) VALUES ($1,$2,'Suporte','round_robin')`, e.queue, e.tenant)
	e.sys(`INSERT INTO contacts (id, tenant_id, display_name, phone_e164) VALUES ($1,$2,'Cliente','+5511912345678')`, contact, e.tenant)
	e.sys(`INSERT INTO conversations (id, tenant_id, contact_id, channel_connection_id, conversation_kind, queue_id) VALUES ($1,$2,$3,$4,'unclassified',$5)`, e.plain, e.tenant, contact, e.conn, e.queue)
	e.sys(`INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, queue_id) VALUES ($1,$2,$3,$4,'group','Grupo Operação',$5)`,
		e.conv, e.tenant, e.group, e.conn, e.queue)
	return e
}

func (e *gcEnv) inSystem(fn func(ctx context.Context) error) error {
	return platformdb.WithSystemTenantSession(e.ctx, e.app, e.tenant, fn)
}

func (e *gcEnv) asUser(user uuid.UUID, fn func(ctx context.Context) error) error {
	return platformdb.WithTenantSession(e.ctx, e.app, user, false, func(c context.Context) error {
		tc, err := tenancydomain.NewTenantContext(e.tenant, user, tenancydomain.AccessSourceDirect)
		if err != nil {
			return err
		}
		return fn(tenancydomain.WithTenantContext(c, tc))
	})
}

func TestGroupConversationIsLeftAloneByEveryAutomaticPath(t *testing.T) {
	e := newGCEnv(t)
	e.person("tenant_agent") // an available agent of the queue: the distributors WOULD have someone to give it to

	t.Run("routing engine: no decision, no state, no timer", func(t *testing.T) {
		var d engine.Decision
		err := e.inSystem(func(ctx context.Context) error {
			var err error
			d, err = engine.New(e.app, nil).Decide(ctx, engine.Request{ConversationID: e.conv, Trigger: engine.TriggerRoute})
			return err
		})
		if err != nil || d.Kind != engine.NoAction || d.Reason != engine.ReasonGroupConversation {
			t.Fatalf("decision %+v, %v", d, err)
		}
		if n := e.count(`SELECT count(*) FROM routing_engine_state WHERE conversation_id=$1`, e.conv) + e.count(`SELECT count(*) FROM routing_engine_timers WHERE conversation_id=$1`, e.conv); n != 0 {
			t.Fatalf("engine state/timers for a group conversation: %d", n)
		}
	})

	t.Run("legacy round robin does not assign it", func(t *testing.T) {
		var assigned bool
		err := e.inSystem(func(ctx context.Context) error {
			_, ok, err := routingadapters.NewPostgresAssignmentRepository(e.app, nil).AssignRoundRobin(ctx, e.conv, "round_robin")
			assigned = ok
			return err
		})
		if err != nil || assigned || e.count(`SELECT count(*) FROM conversations WHERE id=$1 AND assigned_to_user_id IS NOT NULL`, e.conv) != 0 {
			t.Fatalf("legacy distributor: assigned=%v err=%v", assigned, err)
		}
	})

	t.Run("flow runtime does not see it", func(t *testing.T) {
		err := e.inSystem(func(ctx context.Context) error {
			_, err := flowsadapters.NewPostgresFlowRepository(e.app).LoadConversation(ctx, e.conv)
			return err
		})
		if !errors.Is(err, flowsdomain.ErrNotFound) {
			t.Fatalf("flows LoadConversation: want ErrNotFound, got %v", err)
		}
		if err := e.inSystem(func(ctx context.Context) error {
			_, err := flowsadapters.NewPostgresFlowRepository(e.app).LoadConversation(ctx, e.plain)
			return err
		}); err != nil {
			t.Fatalf("the ordinary conversation still loads: %v", err)
		}
	})

	t.Run("delivery never builds a send for it", func(t *testing.T) {
		// the database refuses an outbound row for a group conversation (trigger); to prove the worker is ALSO fail-safe, plant one the only way
		// left (an inbound row turned outbound, which no code path does) and ask the worker to send it
		msg := uuid.New()
		e.sys(`INSERT INTO messages (id, tenant_id, conversation_id, channel_connection_id, direction, body, status) VALUES ($1,$2,$3,$4,'inbound','oi','received')`, msg, e.tenant, e.conv, e.conn)
		e.sys(`UPDATE messages SET direction='outbound', status='queued' WHERE id=$1`, msg)
		store := delivery.NewPostgresOutboundStore(e.app)
		var job *delivery.OutboundJob
		err := store.RunForMessage(e.ctx, msg, func(ctx context.Context) error {
			var err error
			job, err = store.LockOutbound(ctx, msg)
			return err
		})
		if err != nil || job != nil {
			t.Fatalf("delivery job for a group conversation: %+v, %v", job, err)
		}
		e.sys(`DELETE FROM messages WHERE id=$1`, msg)
	})

	t.Run("external API visibility excludes it", func(t *testing.T) {
		var args externaladapters.Args
		vis := externaladapters.Visibility{TenantID: e.tenant}.Conversation("c", &args)
		var n int
		err := e.inSystem(func(ctx context.Context) error {
			return platformdb.QuerierFromContext(ctx, e.app).QueryRow(ctx, `SELECT count(*) FROM conversations c WHERE `+vis+` AND c.id IN (`+args.Add(e.conv)+`,`+args.Add(e.plain)+`)`, args.Values()...).Scan(&n)
		})
		if err != nil || n != 1 {
			t.Fatalf("external visibility: %d visible of (group, ordinary), want 1: %v", n, err)
		}
		if e.count(`SELECT count(*) FROM conversations WHERE id=$1 AND external_conversation_visible(tenant_id, id)`, e.conv) != 0 {
			t.Fatal("external_conversation_visible accepts a group conversation")
		}
	})

	if n := e.count(`SELECT count(*) FROM messages WHERE conversation_id=$1`, e.conv); n != 0 {
		t.Fatalf("messages on the group conversation: %d", n)
	}
	if n := e.count(`SELECT count(*) FROM conversations WHERE id=$1 AND (assigned_to_user_id IS NOT NULL OR automation_mode <> 'none')`, e.conv); n != 0 {
		t.Fatal("the group conversation was assigned or automated")
	}
}

func TestPeopleAssignAGroupConversationOnlyToWhoMayReadGroups(t *testing.T) {
	e := newGCEnv(t)
	supervisor := e.person("tenant_supervisor")
	colleague := e.person("tenant_supervisor")
	agent := e.personWithoutGroups()
	plainAgent := e.person("tenant_agent") // group.read since 000211 (ADR-0061 "Agentes")
	assigner := routingapplication.NewAssigner(routingadapters.NewPostgresConversationAssigner(e.app),
		routingadapters.NewAuditRecorder(auditadapters.NewPostgresAuditEventRepository(e.app)))
	assign := func(actor, target uuid.UUID) error {
		return e.asUser(actor, func(ctx context.Context) error {
			_, err := assigner.Assign(ctx, e.conv, target)
			return err
		})
	}
	if err := assign(supervisor, agent); !errors.Is(err, routingapplication.ErrInvalidAssignee) {
		t.Fatalf("to an agent without group.read: want ErrInvalidAssignee, got %v", err)
	}
	if err := assign(agent, uuid.Nil); !errors.Is(err, routingapplication.ErrNotFound) {
		t.Fatalf("an agent without group.read claiming it: want ErrNotFound (RLS hides it), got %v", err)
	}
	// the plain agent may be given the group conversation and claim it, like a private one of their queue
	if err := assign(supervisor, plainAgent); err != nil {
		t.Fatalf("to the plain agent (group.read): %v", err)
	}
	if n := e.count(`SELECT count(*) FROM conversations WHERE id=$1 AND assigned_to_user_id=$2`, e.conv, plainAgent); n != 1 {
		t.Fatal("not assigned to the plain agent")
	}
	if err := assign(supervisor, colleague); err != nil {
		t.Fatalf("to a colleague who may read groups: %v", err)
	}
	if n := e.count(`SELECT count(*) FROM conversations WHERE id=$1 AND assigned_to_user_id=$2 AND control_kind='tenant_user'`, e.conv, colleague); n != 1 {
		t.Fatal("not assigned")
	}
	if n := e.count(`SELECT count(*) FROM assignment_events WHERE conversation_id=$1 AND to_user_id=$2`, e.conv, colleague); n != 1 {
		t.Fatalf("assignment history: %d", n)
	}
	// a transfer to another queue releases the holder and queues the routing job; the engine then leaves it unassigned
	other := uuid.New()
	e.sys(`INSERT INTO queues (id, tenant_id, name, mode) VALUES ($1,$2,'Outra','round_robin')`, other, e.tenant)
	if err := e.asUser(supervisor, func(ctx context.Context) error {
		_, _, err := routingadapters.NewPostgresConversationAssigner(e.app).MoveToQueue(ctx, e.conv, other, supervisor)
		return err
	}); err != nil {
		t.Fatalf("transfer: %v", err)
	}
	if n := e.count(`SELECT count(*) FROM conversations WHERE id=$1 AND queue_id=$2 AND assigned_to_user_id IS NULL`, e.conv, other); n != 1 {
		t.Fatal("transfer did not move it")
	}
}

func TestInboxShowsGroupConversationsOnlyWithTheFlag(t *testing.T) {
	e := newGCEnv(t)
	supervisor := e.person("tenant_supervisor")
	agent := e.personWithoutGroups()
	plainAgent := e.person("tenant_agent") // group.read since 000211
	list := func(user uuid.UUID, flag bool, query string) (int, map[string]bool, map[string]any) {
		t.Helper()
		rec := httptest.NewRecorder()
		if err := e.asUser(user, func(ctx context.Context) error {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/tenants/x/inbox/conversations"+query, nil).WithContext(ctx)
			inboxadapters.NewInboxAPIHandler(e.app).WithGroupConversations(flag).ListConversations(rec, req)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		var page struct {
			Items []map[string]any `json:"items"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &page)
		ids := map[string]bool{}
		var group map[string]any
		for _, it := range page.Items {
			ids[it["id"].(string)] = true
			if it["id"] == e.conv.String() {
				group = it
			}
		}
		return rec.Code, ids, group
	}
	get := func(user uuid.UUID, flag bool) int {
		rec := httptest.NewRecorder()
		_ = e.asUser(user, func(ctx context.Context) error {
			req := httptest.NewRequest(http.MethodGet, "/x", nil).WithContext(ctx)
			req.SetPathValue("conversation_id", e.conv.String())
			inboxadapters.NewInboxAPIHandler(e.app).WithGroupConversations(flag).GetConversation(rec, req)
			return nil
		})
		return rec.Code
	}

	if code, ids, _ := list(supervisor, false, ""); code != http.StatusOK || ids[e.conv.String()] || !ids[e.plain.String()] {
		t.Fatalf("flag off: %d %v", code, ids)
	}
	if code, _, _ := list(supervisor, false, "?conversation_kind=group"); code != http.StatusBadRequest {
		t.Fatalf("flag off, kind=group filter: %d", code)
	}
	if code := get(supervisor, false); code != http.StatusNotFound {
		t.Fatalf("flag off, read: %d", code)
	}
	code, ids, group := list(supervisor, true, "")
	if code != http.StatusOK || !ids[e.conv.String()] || !ids[e.plain.String()] || group["contact_name"] != "Grupo Operação" ||
		group["conversation_kind"] != "group" || group["wa_group_id"] != e.group.String() {
		t.Fatalf("flag on: %d %v %v", code, ids, group)
	}
	if _, ids, _ := list(supervisor, true, "?conversation_kind=group"); len(ids) != 1 || !ids[e.conv.String()] {
		t.Fatalf("flag on, kind=group: %v", ids)
	}
	if code := get(supervisor, true); code != http.StatusOK {
		t.Fatalf("flag on, read: %d", code)
	}
	if _, ids, _ := list(agent, true, ""); ids[e.conv.String()] || !ids[e.plain.String()] {
		t.Fatalf("an agent without group.read never lists it (RLS): %v", ids)
	}
	if code := get(agent, true); code != http.StatusNotFound {
		t.Fatalf("an agent without group.read reads it: %d", code)
	}
	if _, ids, _ := list(plainAgent, true, ""); !ids[e.conv.String()] || !ids[e.plain.String()] {
		t.Fatalf("the plain agent (group.read) lists it like a private one: %v", ids)
	}
	if code := get(plainAgent, true); code != http.StatusOK {
		t.Fatalf("the plain agent reads it: %d", code)
	}
}
