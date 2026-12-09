package adapters_test

// Migration 000218 on a real PostgreSQL with the application's role: a Hub delegate reads a service_command_receipts row only when the
// resource the receipt points at (session, case, task) is visible to it right now — contract ∩ grant ∩ queues, groups only with group.read.
// The same rule for private and group sessions. Receipts of system-only steps (flow.step, external.update) are never a delegate's.
// Members are untouched.

import (
	"context"
	"testing"

	"github.com/google/uuid"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

type receiptWorld struct {
	*groupConvWorld
	keys map[string]string // label -> idempotency key
}

func newReceiptWorld(t *testing.T) *receiptWorld {
	g := newGroupConvWorld(t)
	r := &receiptWorld{groupConvWorld: g, keys: map[string]string{}}
	a := g.tenant["A"]
	// out of the contract's queue (queue2): a private session on conv["A2"] and a group conversation of another group, with a case and a task each
	group2 := g.waGroup("A", g.conn, "120363000000000093@g.us", "Grupo fora da fila", true)
	conv2 := uuid.New()
	outPlain, outGroup, outCase, outTask, plainCase, plainTask := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	bConv := g.world.conv["B"]
	bSession := uuid.New()
	g.sys(func(ctx context.Context, q platformdb.Querier) {
		for _, st := range []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, queue_id) VALUES ($1,$2,$3,$4,'group','Fora',$5)`,
				[]any{conv2, a, group2, g.conn, g.queue2["A"]}},
			{`INSERT INTO service_sessions (id, tenant_id, protocol, protocol_sequence, conversation_id, queue_id, opened_source) VALUES ($1,$2,'RCO-101',101,$3,$4,'system')`,
				[]any{outPlain, a, g.world.conv["A2"], g.queue2["A"]}},
			{`INSERT INTO service_sessions (id, tenant_id, protocol, protocol_sequence, conversation_id, queue_id, opened_source) VALUES ($1,$2,'RCO-102',102,$3,$4,'system')`,
				[]any{outGroup, a, conv2, g.queue2["A"]}},
			{`INSERT INTO service_cases (id, tenant_id, case_number, case_sequence, title, origin_session_id) VALUES ($1,$2,'RC-1',101,'Fora',$3)`,
				[]any{outCase, a, outGroup}},
			{`INSERT INTO service_tasks (id, tenant_id, title, origin_type, session_id) VALUES ($1,$2,'Fora','human',$3)`, []any{outTask, a, outPlain}},
			{`INSERT INTO service_cases (id, tenant_id, case_number, case_sequence, title, origin_session_id) VALUES ($1,$2,'RC-2',102,'Dentro',$3)`,
				[]any{plainCase, a, g.plainSession}},
			{`INSERT INTO service_tasks (id, tenant_id, title, origin_type, session_id) VALUES ($1,$2,'Dentro','human',$3)`, []any{plainTask, a, g.plainSession}},
			{`INSERT INTO service_sessions (id, tenant_id, protocol, protocol_sequence, conversation_id, queue_id, opened_source) VALUES ($1,$2,'RCB-1',1,$3,$4,'system')`,
				[]any{bSession, g.tenant["B"], bConv, g.queue1["B"]}},
		} {
			if _, err := q.Exec(ctx, st.sql, st.args...); err != nil {
				t.Fatalf("fixture %q: %v", st.sql, err)
			}
		}
	})
	receipt := func(label string, tenant uuid.UUID, scope string, session, cs, task *uuid.UUID) {
		key := "rcpt-" + label + "-" + uuid.NewString()[:8]
		r.keys[label] = key
		g.sys(func(ctx context.Context, q platformdb.Querier) {
			if _, err := q.Exec(ctx, `INSERT INTO service_command_receipts (tenant_id, scope, idempotency_key, request_hash, session_id, case_id, task_id)
			                          VALUES ($1,$2,$3,'h',$4,$5,$6)`, tenant, scope, key, session, cs, task); err != nil {
				t.Fatalf("receipt %s: %v", label, err)
			}
		})
	}
	p := func(u uuid.UUID) *uuid.UUID { return &u }
	receipt("in.private.session", a, "session.open", p(g.plainSession), nil, nil)
	receipt("in.private.case", a, "case.open", nil, p(plainCase), nil)
	receipt("in.private.task", a, "task.create", nil, nil, p(plainTask))
	receipt("in.group.session", a, "session.open", p(g.session), nil, nil)
	receipt("in.group.case", a, "case.open", nil, p(g.caseID), nil)
	receipt("in.group.task", a, "task.create", nil, nil, p(g.task))
	receipt("out.private.session", a, "session.open", p(outPlain), nil, nil)
	receipt("out.private.task", a, "task.create", nil, nil, p(outTask))
	receipt("out.group.session", a, "session.open", p(outGroup), nil, nil)
	receipt("out.group.case", a, "case.open", nil, p(outCase), nil)
	receipt("flow.step", a, "flow.step", p(g.plainSession), nil, nil)
	receipt("flow.step.nothing", a, "flow.step", nil, nil, nil)
	receipt("tenantB.session", g.tenant["B"], "session.open", p(bSession), nil, nil)
	return r
}

// visibleReceipts: the labels whose receipt the user reads (acting for the hub on A when acting). entered=false when the context could not be entered.
func (r *receiptWorld) visibleReceipts(user uuid.UUID, acting bool) (labels map[string]bool, entered bool) {
	r.t.Helper()
	labels = map[string]bool{}
	entered = true
	r.inSession(user, func(ctx context.Context, q platformdb.Querier) {
		if acting && !r.enter(ctx, q, user, "A") {
			entered = false
			return
		}
		for label, key := range r.keys {
			var n int
			r.must(q.QueryRow(ctx, `SELECT count(*) FROM service_command_receipts WHERE idempotency_key = $1`, key).Scan(&n))
			if n > 0 {
				labels[label] = true
			}
		}
	})
	return labels, entered
}

func setOf(labels ...string) map[string]bool {
	m := map[string]bool{}
	for _, l := range labels {
		m[l] = true
	}
	return m
}

func sameSet(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

func TestDelegateReadsOnlyReceiptsOfResourcesItCanSee(t *testing.T) {
	r := newReceiptWorld(t)
	keys := []string{"conversation.read", "group.read", "service.read", "service.create", "service.update"}
	agent := r.hubAgent("receipts-delegate")
	grant := r.grant(agent, "A")
	reset := func() {
		r.queueScope("A", r.queue1["A"])
		r.ceiling("A", keys...)
		r.grantKeys(grant, keys...)
		r.exec(`UPDATE effective_access_grants SET status = 'active', valid_until = NULL WHERE id = $1`, grant)
	}
	inPrivate := []string{"in.private.session", "in.private.case", "in.private.task"}
	inGroup := []string{"in.group.session", "in.group.case", "in.group.task"}

	t.Run("in the contract's queue, with group.read: private and group receipts of that queue only", func(t *testing.T) {
		reset()
		got, ok := r.visibleReceipts(agent, true)
		if !ok {
			t.Fatal("could not enter")
		}
		if want := setOf(append(append([]string{}, inPrivate...), inGroup...)...); !sameSet(got, want) {
			t.Fatalf("visible %v, want %v", got, want)
		}
	})

	t.Run("without group.read: only the private receipts of the queue", func(t *testing.T) {
		reset()
		r.grantKeys(grant, "conversation.read", "service.read", "service.create", "service.update")
		got, ok := r.visibleReceipts(agent, true)
		if !ok {
			t.Fatal("could not enter")
		}
		if want := setOf(inPrivate...); !sameSet(got, want) {
			t.Fatalf("visible %v, want %v", got, want)
		}
	})

	t.Run("the contract's scope moves to queue2: the receipts follow the scope", func(t *testing.T) {
		reset()
		r.queueScope("A", r.queue2["A"])
		got, ok := r.visibleReceipts(agent, true)
		if !ok {
			t.Fatal("could not enter")
		}
		if want := setOf("out.private.session", "out.private.task", "out.group.session", "out.group.case"); !sameSet(got, want) {
			t.Fatalf("visible %v, want %v", got, want)
		}
	})

	t.Run("revoked or expired grant: nothing", func(t *testing.T) {
		for _, change := range []string{
			`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`,
			`UPDATE effective_access_grants SET valid_until = now() - interval '1 minute' WHERE id = $1`,
		} {
			reset()
			r.exec(change, grant)
			if got, _ := r.visibleReceipts(agent, true); len(got) != 0 {
				t.Errorf("%s: visible %v", change, got)
			}
		}
	})

	t.Run("tenant B's receipts never, and nothing on the Hub tab (not acting)", func(t *testing.T) {
		reset()
		got, _ := r.visibleReceipts(agent, true)
		if got["tenantB.session"] {
			t.Error("tenant B's receipt visible while acting for A")
		}
		if got, _ := r.visibleReceipts(agent, false); len(got) != 0 {
			t.Errorf("Hub tab: visible %v", got)
		}
	})

	t.Run("a member of the company with service.read and group.read still reads every receipt of the company", func(t *testing.T) {
		member := r.tenantMember("A", "tenant_supervisor", "active")
		got, _ := r.visibleReceipts(member, false)
		want := setOf(append(append([]string{"out.private.session", "out.private.task", "out.group.session", "out.group.case", "flow.step", "flow.step.nothing"},
			inPrivate...), inGroup...)...)
		if !sameSet(got, want) {
			t.Fatalf("member: visible %v, want %v", got, want)
		}
	})
}
