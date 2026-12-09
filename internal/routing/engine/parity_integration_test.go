package engine_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/routing/engine"
)

// Parity of the routing engine with the legacy round-robin it replaced (ADR-0044, retirement of the legacy path). Each test is one behaviour the
// legacy distributor guaranteed and the engine must keep; the engine-only behaviours (calendars, chain, SLA, notices) have their own tests.

// The legacy walk had no ceiling: it paged through every member of the queue. The engine evaluates at most a bounded number of candidates per
// decision; the window must follow the rotation (least recently assigned first, people who cannot take a conversation at all last), or the members
// past the window would never receive a conversation.
func TestParityABigQueueRotatesThroughEveryMember(t *testing.T) {
	defer engine.SetCandidateLimitForTest(3)()
	e := newEnv(t, nil)
	a := e.tenant(t)
	q := e.queue(t, a, "RR", "round_robin")
	members := map[uuid.UUID]int{}
	for i := 0; i < 5; i++ {
		u, _ := e.attendant(t, a, &q, 0) // 0 = no limit: only the rotation decides
		members[u] = 0
	}
	// two people who can never take a conversation, and who would sort first by id or by "never assigned": they must not occupy the window
	for i := 0; i < 2; i++ {
		u, _ := e.attendant(t, a, &q, 0)
		e.exec(t, `UPDATE queue_members SET available=false WHERE tenant_id=$1 AND user_id=$2`, a, u)
	}
	for i := 0; i < 10; i++ {
		c := e.conversation(t, a, &q)
		d, err := e.decide(t, a, c, "")
		if err != nil || d.Kind != engine.AssignAgent {
			t.Fatalf("conversation %d: %+v %v", i, d, err)
		}
		if _, ok := members[d.AssignedUser]; !ok {
			t.Fatalf("conversation %d went to %s, who is not an available member", i, d.AssignedUser)
		}
		members[d.AssignedUser]++
		time.Sleep(5 * time.Millisecond) // last_assigned_at must differ between steps
	}
	for u, n := range members {
		if n != 2 {
			t.Fatalf("10 conversations over 5 members must give 2 each; %s got %d (%v)", u, n, members)
		}
	}
}

// What only a person may change takes a member out of the automatic distribution at once, and gives them back as soon as it is restored:
// a revoked membership, a disabled attendant profile, "unavailable" or "inactive" in the queue (the legacy query's joins, one by one).
func TestParityMembershipProfileAndQueueFlagsGateTheAutomaticAssignment(t *testing.T) {
	e := newEnv(t, nil)
	a := e.tenant(t)
	q := e.queue(t, a, "RR", "round_robin")
	u, _ := e.attendant(t, a, &q, 0) // no limit: each case leaves one more conversation with them
	cases := []struct{ name, block, restore string }{
		{"membership revoked", `UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, `UPDATE memberships SET status='active' WHERE tenant_id=$1 AND user_id=$2`},
		{"profile disabled", `UPDATE agent_profiles SET status='disabled' WHERE tenant_id=$1 AND membership_id=(SELECT id FROM memberships WHERE tenant_id=$1 AND user_id=$2)`,
			`UPDATE agent_profiles SET status='active' WHERE tenant_id=$1 AND membership_id=(SELECT id FROM memberships WHERE tenant_id=$1 AND user_id=$2)`},
		{"unavailable in the queue", `UPDATE queue_members SET available=false WHERE tenant_id=$1 AND user_id=$2`, `UPDATE queue_members SET available=true WHERE tenant_id=$1 AND user_id=$2`},
		{"inactive in the queue", `UPDATE queue_members SET active=false WHERE tenant_id=$1 AND user_id=$2`, `UPDATE queue_members SET active=true WHERE tenant_id=$1 AND user_id=$2`},
	}
	for _, tc := range cases {
		c := e.conversation(t, a, &q)
		e.exec(t, tc.block, a, u)
		if d, err := e.decide(t, a, c, ""); err != nil || d.Kind != engine.Enqueue || d.Reason != engine.ReasonNoEligibleAgent || e.owner(t, c) != nil {
			t.Fatalf("%s: must not be assigned: %+v %v", tc.name, d, err)
		}
		e.exec(t, tc.restore, a, u)
		if d, err := e.decide(t, a, c, ""); err != nil || d.Kind != engine.AssignAgent || d.AssignedUser != u {
			t.Fatalf("%s restored: %+v %v", tc.name, d, err)
		}
	}
}

// Capacity counts the open conversations the person holds IN THAT QUEUE (as the legacy query did), and 0 means no limit.
func TestParityCapacityIsPerQueueAndZeroMeansNoLimit(t *testing.T) {
	e := newEnv(t, nil)
	a := e.tenant(t)
	q := e.queue(t, a, "RR", "round_robin")
	other := e.queue(t, a, "Outra", "manual")
	u, _ := e.attendant(t, a, &q, 0)
	for i := 0; i < 6; i++ {
		c := e.conversation(t, a, &q)
		if d, err := e.decide(t, a, c, ""); err != nil || d.Kind != engine.AssignAgent || d.AssignedUser != u {
			t.Fatalf("no limit, conversation %d: %+v %v", i, d, err)
		}
	}
	// a limit of 7: 6 open in this queue, plus any number in another queue, still leaves one slot here
	e.exec(t, `UPDATE queue_members SET capacity=7 WHERE tenant_id=$1 AND queue_id=$2 AND user_id=$3`, a, q, u)
	for i := 0; i < 3; i++ {
		c := e.conversation(t, a, &other)
		e.exec(t, `UPDATE conversations SET assigned_to_user_id=$2, assigned_at=now() WHERE id=$1`, c, u)
	}
	c7 := e.conversation(t, a, &q)
	if d, err := e.decide(t, a, c7, ""); err != nil || d.Kind != engine.AssignAgent || d.AssignedUser != u {
		t.Fatalf("7th of this queue: %+v %v", d, err)
	}
	c8 := e.conversation(t, a, &q)
	if d, err := e.decide(t, a, c8, ""); err != nil || d.Kind != engine.Enqueue || d.Reason != engine.ReasonCapacityExhausted || e.owner(t, c8) != nil {
		t.Fatalf("full: %+v %v", d, err)
	}
	// a conversation that closes frees the slot
	e.exec(t, `UPDATE conversations SET status='closed', closed_at=now() WHERE id=$1`, c7)
	if d, err := e.decide(t, a, c8, ""); err != nil || d.Kind != engine.AssignAgent || d.AssignedUser != u {
		t.Fatalf("after a close: %+v %v", d, err)
	}
}

// The job carries only the conversation reference; a redelivery (or the safety sweep) answers the owner it already has and writes no second
// history row; the assignment is recorded as the system's, never as a person's.
func TestParityRedeliveryIsIdempotentAndTheHistoryIsTheSystems(t *testing.T) {
	e := newEnv(t, nil)
	a := e.tenant(t)
	q := e.queue(t, a, "RR", "round_robin")
	u, _ := e.attendant(t, a, &q, 2)
	busy, _ := e.attendant(t, a, &q, 2)
	e.exec(t, `UPDATE queue_members SET available=false, last_assigned_at=NULL WHERE tenant_id=$1 AND user_id=$2`, a, busy)
	c := e.conversation(t, a, &q)
	repo := engine.NewRepository(e.app, nil)
	assign := func() (uuid.UUID, bool, error) {
		var got uuid.UUID
		var ok bool
		err := platformdb.WithSystemTenantSession(e.ctx, e.app, a, func(sc context.Context) error {
			var err error
			got, ok, err = repo.AssignRoundRobin(sc, c, "round_robin")
			return err
		})
		return got, ok, err
	}
	got, ok, err := assign()
	if err != nil || !ok || got != u {
		t.Fatalf("first delivery: %s %v %v", got, ok, err)
	}
	again, ok, err := assign()
	if err != nil || !ok || again != u {
		t.Fatalf("redelivery: %s %v %v", again, ok, err)
	}
	if n := e.count(t, `SELECT count(*) FROM assignment_events WHERE conversation_id=$1 AND reason='round_robin' AND actor_source='system' AND changed_by IS NULL`, c); n != 1 {
		t.Fatalf("one system history row, got %d", n)
	}
	// a conversation of another company is not found from this company's session, and nothing is written for it
	b := e.tenant(t)
	qb := e.queue(t, b, "RR", "round_robin")
	e.attendant(t, b, &qb, 2)
	cb := e.conversation(t, b, &qb)
	err = platformdb.WithSystemTenantSession(e.ctx, e.app, a, func(sc context.Context) error {
		u, ok, err := repo.AssignRoundRobin(sc, cb, "round_robin")
		if err != nil || ok || u != uuid.Nil {
			return errors.New("a foreign conversation must look absent")
		}
		return nil
	})
	if err != nil || e.owner(t, cb) != nil || e.count(t, `SELECT count(*) FROM routing_engine_state WHERE conversation_id=$1`, cb) != 0 {
		t.Fatalf("cross-company: %v", err)
	}
}

// Conversations opened while the legacy path ran (no routing state, no routing_retry_at in a manual queue) are assumed by the engine on their next
// routing event: an owned one keeps its owner (no new history), a free one in a manual queue stays free for a person, a free one in an automatic
// queue is distributed. Nothing they had is lost.
func TestParityLegacyEraConversationsAreAssumedOnTheirNextEventWithoutLosingAnything(t *testing.T) {
	e := newEnv(t, nil)
	a := e.tenant(t)
	manual := e.queue(t, a, "Manual", "manual")
	rr := e.queue(t, a, "RR", "round_robin")
	u, _ := e.attendant(t, a, &rr, 5)
	old := func(q uuid.UUID) uuid.UUID {
		c := e.conversation(t, a, &q)
		e.exec(t, `UPDATE conversations SET created_at=now() - interval '30 days', routing_retry_at=NULL WHERE id=$1`, c)
		return c
	}
	owned := old(manual)
	e.exec(t, `UPDATE conversations SET assigned_to_user_id=$2, assigned_at=now() - interval '29 days' WHERE id=$1`, owned, u)
	freeManual, freeRR := old(manual), old(rr)

	if d, err := e.decide(t, a, owned, ""); err != nil || d.Reason != engine.ReasonAlreadyAssigned || e.owner(t, owned) == nil || *e.owner(t, owned) != u {
		t.Fatalf("owned: %+v %v", d, err)
	}
	if e.count(t, `SELECT count(*) FROM assignment_events WHERE conversation_id=$1`, owned) != 0 {
		t.Fatal("an owner kept from the legacy era must not produce history")
	}
	if d, err := e.decide(t, a, freeManual, ""); err != nil || d.Kind != engine.Enqueue || d.Reason != engine.ReasonManualQueue || e.owner(t, freeManual) != nil {
		t.Fatalf("free in a manual queue: %+v %v", d, err)
	}
	if d, err := e.decide(t, a, freeRR, ""); err != nil || d.Kind != engine.AssignAgent || d.AssignedUser != u {
		t.Fatalf("free in an automatic queue: %+v %v", d, err)
	}
}
