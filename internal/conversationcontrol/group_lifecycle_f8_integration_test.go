package conversationcontrol_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	attendanceadapters "github.com/omnira/omnira/internal/attendance/adapters"
	attendanceapp "github.com/omnira/omnira/internal/attendance/application"
	attendancedomain "github.com/omnira/omnira/internal/attendance/domain"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	routingadapters "github.com/omnira/omnira/internal/routing/adapters"
	routingapp "github.com/omnira/omnira/internal/routing/application"
	"github.com/omnira/omnira/internal/routing/engine"
)

// Group-operations F8/B6: the lifecycle guards F1 left out, point by point, with group_lifecycle_policy ON (company A) and OFF (company B = exactly what it was), always on the
// group's conversation only: the SLA clock of the attendance, the automatic distribution, the invitation to co-attend and its acceptance, and the system's finalize.
func TestGroupLifecycleF8TheRemainingDoors(t *testing.T) {
	e := newEnv(t)
	a, b := e.tenant(), e.tenant()
	connA, connB := e.connection(a), e.connection(b)
	qA, qB := e.queue(a, "round_robin"), e.queue(b, "round_robin")
	sup, agent := e.user(a, "tenant_supervisor"), e.user(a, "tenant_agent")
	supB, agentB := e.user(b, "tenant_supervisor"), e.user(b, "tenant_agent")
	for _, u := range []struct{ t, u, q uuid.UUID }{{a, agent, qA}, {b, agentB, qB}} {
		e.member(u.t, u.q, u.u)
	}
	e.lifecycle(a, true)
	e.lifecycle(b, false)
	for _, s := range []struct{ tenant uuid.UUID }{{a}, {b}} {
		e.exec(`INSERT INTO sla_policies (tenant_id, scope_kind, first_response_seconds, risk_percent, counting) VALUES ($1,'tenant',60,80,'wall')`, s.tenant)
	}

	auditRepo := auditadapters.NewPostgresAuditEventRepository(e.app)
	participants := routingapp.NewParticipantService(routingadapters.NewPostgresParticipantRepository(e.app), routingadapters.NewPostgresConversationAssigner(e.app), routingadapters.NewAuditRecorder(auditRepo))
	att := attendanceapp.NewService(attendanceadapters.NewPostgresRepository(e.app), attendanceadapters.NewAuthorizer(e.app), attendanceadapters.NewAuditor(auditRepo))

	gA, gB := e.groupConv(a, connA, &qA), e.groupConv(b, connB, &qB)
	privA := e.conversation(a, &qA, &connA)
	invite := func(tenant, user, conv, target uuid.UUID) error {
		return e.human(tenant, user, func(ctx context.Context) error { _, err := participants.Invite(ctx, conv, target); return err })
	}
	accept := func(tenant, user, conv uuid.UUID) error {
		return e.human(tenant, user, func(ctx context.Context) error { _, err := participants.AcceptInvite(ctx, conv); return err })
	}
	nParticipants := func(conv uuid.UUID) int {
		var n int
		if err := e.seed.QueryRow(e.ctx, `SELECT count(*) FROM conversation_participants WHERE conversation_id=$1`, conv).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	t.Run("invite to co-attend", func(t *testing.T) {
		if err := invite(a, sup, gA, agent); !isGroupRefusal(err) {
			t.Fatalf("invite on a group with the policy ON = %v, want the group refusal", err)
		}
		if nParticipants(gA) != 0 {
			t.Fatal("an invitation was written for a group")
		}
		if err := invite(a, sup, privA, agent); err != nil {
			t.Fatalf("an individual conversation is untouched: %v", err)
		}
		if err := invite(b, supB, gB, agentB); err != nil {
			t.Fatalf("policy OFF: the invitation works as before: %v", err)
		}
	})

	t.Run("accept an invitation that already exists", func(t *testing.T) {
		// an invitation made BEFORE the switch (the legacy state), seeded as the system would have
		legacy := e.groupConv(a, connA, &qA)
		e.exec(`INSERT INTO conversation_participants (tenant_id, conversation_id, user_id, role) VALUES ($1,$2,$3,'INVITED')`, a, legacy, agent)
		if err := accept(a, agent, legacy); !isGroupRefusal(err) {
			t.Fatalf("accept on a group with the policy ON = %v, want the group refusal", err)
		}
		var role string
		if err := e.seed.QueryRow(e.ctx, `SELECT role::text FROM conversation_participants WHERE conversation_id=$1 AND user_id=$2`, legacy, agent).Scan(&role); err != nil || role != "INVITED" {
			t.Fatalf("the refused acceptance changed the invitation: %q %v", role, err)
		}
		// NOTE (pre-existing, out of this item): AcceptInvite persists joined_at without the CO_ATTENDEE role, which check_role_dates of 000032 refuses, so the acceptance itself
		// ends in that database error today. What this test proves is only that the GROUP refusal is not what answers an individual conversation, or a group with the policy OFF.
		if err := accept(a, agent, privA); isGroupRefusal(err) {
			t.Fatalf("an individual conversation's invitation got the group refusal: %v", err)
		}
		e.lifecycle(a, false)
		if err := accept(a, agent, legacy); isGroupRefusal(err) {
			t.Fatalf("policy OFF: the group refusal answered: %v", err)
		}
		e.lifecycle(a, true)
	})

	t.Run("finalize by the system (the flow engine)", func(t *testing.T) {
		sysFinalize := func(tenant, conv uuid.UUID) error {
			return e.sys(tenant, func(ctx context.Context, _ platformdb.Querier) error {
				_, err := att.FinalizeBySystem(ctx, conv, "sweeper")
				return err
			})
		}
		if err := sysFinalize(a, gA); !isGroupRefusal(err) {
			t.Fatalf("system finalize of a group with the policy ON = %v, want the group refusal", err)
		}
		err := sysFinalize(b, gB)
		if err == nil || isGroupRefusal(err) || err.Error() != attendancedomain.ErrNotAContact.Error() {
			t.Fatalf("policy OFF: the same refusal as before (a group has no contact), got %v", err)
		}
		if e.control(gA).Status != "open" || e.control(gB).Status != "open" {
			t.Fatal("a refused system finalize closed a group")
		}
	})

	t.Run("SLA clock and automatic distribution never touch a group", func(t *testing.T) {
		for _, c := range []struct {
			name         string
			tenant, conv uuid.UUID
		}{{"policy ON", a, gA}, {"policy OFF", b, gB}} {
			var d engine.Decision
			err := e.sys(c.tenant, func(ctx context.Context, _ platformdb.Querier) error {
				var err error
				d, err = engine.New(e.app, nil).Decide(ctx, engine.Request{ConversationID: c.conv, Trigger: engine.TriggerRoute})
				return err
			})
			if err != nil || d.Kind != engine.NoAction || d.Reason != engine.ReasonGroupConversation {
				t.Fatalf("%s: decision %+v, %v", c.name, d, err)
			}
			var clocks, timers, states int
			_ = e.seed.QueryRow(e.ctx, `SELECT (SELECT count(*) FROM conversation_sla WHERE conversation_id=$1), (SELECT count(*) FROM routing_engine_timers WHERE conversation_id=$1), (SELECT count(*) FROM routing_engine_state WHERE conversation_id=$1)`, c.conv).Scan(&clocks, &timers, &states)
			if clocks+timers+states != 0 {
				t.Fatalf("%s: clocks=%d timers=%d state=%d for a group conversation", c.name, clocks, timers, states)
			}
			if e.control(c.conv).Assigned != nil {
				t.Fatalf("%s: the distribution assigned a group", c.name)
			}
		}
		// the individual conversation of the same company, same queue, same policy still gets its clock
		var d engine.Decision
		if err := e.sys(a, func(ctx context.Context, _ platformdb.Querier) error {
			var err error
			d, err = engine.New(e.app, nil).Decide(ctx, engine.Request{ConversationID: privA, Trigger: engine.TriggerRoute})
			return err
		}); err != nil || d.Reason == engine.ReasonGroupConversation {
			t.Fatalf("the individual conversation: %+v %v", d, err)
		}
		var clocks int
		_ = e.seed.QueryRow(e.ctx, `SELECT count(*) FROM conversation_sla WHERE conversation_id=$1`, privA).Scan(&clocks)
		if clocks == 0 {
			t.Fatal("the individual conversation lost its SLA clock")
		}
	})
}
