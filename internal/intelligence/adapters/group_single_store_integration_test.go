package adapters

// ADR-0062 G3b (migration 000222): a group message that lives in its group conversation (`messages`, no capture row) is still a GROUP message
// for the intelligence pipeline: its event is kind group, its job references it by message_id, the claimed job says KindGroup, the router reads
// it through group_message_log, links it in group_message_topic_links (message_id) and to the group, and a job left on a capture row that was
// promoted since is processed as its copy. Another tenant never reaches it.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/omnira/omnira/internal/intelligence/application"
	"github.com/omnira/omnira/internal/intelligence/domain"
	"github.com/omnira/omnira/internal/intelligence/ports"
)

// groupConversation opens the group's conversation (ADR-0062 G1 shape).
func (e *env) groupConversation(tenant uuid.UUID, g groupFixture) uuid.UUID {
	id := uuid.New()
	e.exec(`INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, status, automation_mode)
	        VALUES ($1,$2,$3,$4,'group','Grupo','open','none')`, id, tenant, g.group, g.conn)
	e.t.Cleanup(func() { _, _ = e.seed.Exec(context.Background(), `DELETE FROM conversations WHERE id=$1`, id) })
	return id
}

// conversationGroupMessage stores a group message the G3b way: only in the conversation.
func (e *env) conversationGroupMessage(tenant uuid.UUID, g groupFixture, conv, author uuid.UUID, pmid, body string) uuid.UUID {
	id := uuid.New()
	e.exec(`INSERT INTO messages (id, tenant_id, conversation_id, channel_connection_id, direction, body, provider_message_id, status, sender_channel_participant_id)
	        VALUES ($1,$2,$3,$4,'inbound',$5,$6,'received',$7)`, id, tenant, conv, g.conn, body, pmid, author)
	return id
}

func TestG3bAGroupMessageStoredInItsConversationIsRoutedAsAGroupMessage(t *testing.T) {
	e := newEnv(t)
	a, b := e.tenant(), e.tenant()
	g := e.group(a.id)
	conv := e.groupConversation(a.id, g)
	joao := e.participant(a.id, g, "111@lid", "João")
	m1 := e.conversationGroupMessage(a.id, g, conv, joao, "g3b-1", "pedido 837 não chegou")
	m2 := e.conversationGroupMessage(a.id, g, conv, joao, "g3b-2", "já passou quatro dias")

	// the event: kind group, the group as container; never the 1:1 kind
	if n := e.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id IN ($1::text,$2::text) AND payload->>'kind'='group' AND payload->>'container_id'=$3::text`, m1, m2, g.group); n != 2 {
		t.Fatalf("group events: %d, want 2", n)
	}
	if n := e.count(`SELECT count(*) FROM outbox_events WHERE aggregate_id IN ($1::text,$2::text) AND payload->>'kind'<>'group'`, m1, m2); n != 0 {
		t.Fatalf("1:1 events for group messages: %d", n)
	}

	store := NewPostgresJobStore(e.app)
	flags := application.DefaultFlags()
	flags.TopicAutoRoutingEnabled = true
	routing := application.NewRoutingService(NewPostgresRoutingRepository(e.app), NewPostgresTopicRepository(e.app), flags, domain.DefaultRoutingConfig(), nil)
	var kinds []ports.MessageKind
	pipeline := pipelineFunc(func(ctx context.Context, job ports.Job) error {
		kinds = append(kinds, job.Ref.Kind)
		return application.RoutingPipeline{Routing: routing}.Process(ctx, job)
	})
	runner := application.NewJobRunner(store, pipeline, e.session2(a.id), fastConfig(), nil)
	for _, m := range []uuid.UUID{m1, m2} { // one at a time: m2 finds m1's topic through the participant
		for i := 0; i < 2; i++ {
			created, err := store.EnsureFromEvent(e.ctx, grp(m), application.PipelineVersion)
			if err != nil || created != (i == 0) {
				t.Fatalf("EnsureFromEvent %d: %v %v", i, created, err)
			}
		}
		if n, err := runner.ProcessOnce(e.ctx); err != nil || n != 1 {
			t.Fatalf("process: %d %v", n, err)
		}
	}
	if n := e.count(`SELECT count(*) FROM intelligence_jobs WHERE tenant_id=$1 AND message_id IN ($2,$3) AND group_message_id IS NULL`, a.id, m1, m2); n != 2 {
		t.Fatalf("jobs by message_id: %d, want 2", n)
	}
	for _, k := range kinds {
		if k != ports.KindGroup {
			t.Fatalf("claimed kinds: %v, want group", kinds)
		}
	}
	if n := e.count(`SELECT count(*) FROM intelligence_jobs WHERE tenant_id=$1 AND state='completed'`, a.id); n != 2 {
		t.Fatalf("completed jobs: %d", n)
	}
	var t1, t2 uuid.UUID
	_ = e.seed.QueryRow(e.ctx, `SELECT topic_thread_id FROM group_message_topic_links WHERE tenant_id=$1 AND message_id=$2 AND group_message_id IS NULL`, a.id, m1).Scan(&t1)
	_ = e.seed.QueryRow(e.ctx, `SELECT topic_thread_id FROM group_message_topic_links WHERE tenant_id=$1 AND message_id=$2 AND group_message_id IS NULL`, a.id, m2).Scan(&t2)
	if t1 == uuid.Nil || t1 != t2 {
		var st, sig string
		_ = e.seed.QueryRow(e.ctx, `SELECT status, signals::text FROM routing_decisions WHERE message_id=$1`, m2).Scan(&st, &sig)
		t.Fatalf("both messages in one group topic by message_id: %v %v (m2: %s %s)", t1, t2, st, sig)
	}
	if n := e.count(`SELECT count(*) FROM topic_group_links WHERE tenant_id=$1 AND group_id=$2 AND topic_thread_id=$3`, a.id, g.group, t1); n != 1 {
		t.Fatal("the topic must be linked to the group, not to the conversation")
	}
	if n := e.count(`SELECT count(*) FROM topic_conversation_links WHERE tenant_id=$1 AND conversation_id=$2`, a.id, conv); n != 0 {
		t.Fatalf("a group message was routed as a 1:1 conversation message: %d links", n)
	}
	if n := e.count(`SELECT count(*) FROM routing_decisions WHERE tenant_id=$1 AND message_id IN ($2,$3) AND applied`, a.id, m1, m2); n != 2 {
		t.Fatalf("decisions by message_id: %d", n)
	}
	if n := e.count(`SELECT count(*) FROM message_topic_links WHERE tenant_id=$1`, a.id); n != 0 {
		t.Fatalf("1:1 topic links for group messages: %d", n)
	}

	// the topic context reads them as group messages
	admA := e.member(a.id, "tenant_admin")
	e.session(a.id, admA, func(ctx context.Context) {
		rows, err := NewPostgresContextRepository(e.app).RecentTopicMessages(ctx, a.id, t1, 10)
		if err != nil || len(rows) != 2 || rows[0].Kind != ports.KindGroup {
			t.Fatalf("topic context: %+v %v", rows, err)
		}
	})

	// tenant B: the router cannot reach A's message
	admB := e.member(b.id, "tenant_admin")
	e.session(b.id, admB, func(ctx context.Context) {
		if _, err := routing.Route(ctx, grp(m1), application.RouteOptions{}); !errors.Is(err, domain.ErrReferenceNotFound) {
			t.Fatalf("tenant B routing A's group message: %v", err)
		}
	})
}

// A job left on a capture row that was promoted since (a person's session cannot move intelligence_jobs) is claimed as its copy.
func TestG3bAJobOnAPromotedCaptureRowIsClaimedAsItsCopy(t *testing.T) {
	e := newEnv(t)
	a := e.tenant()
	g := e.group(a.id)
	joao := e.participant(a.id, g, "111@lid", "João")
	capture := e.groupMessage(a.id, g, joao, "histórico", nil)
	var pmid string
	if err := e.seed.QueryRow(e.ctx, `SELECT provider_message_id FROM wa_group_messages WHERE id=$1`, capture).Scan(&pmid); err != nil {
		t.Fatal(err)
	}
	conv := e.groupConversation(a.id, g)
	copyID := e.conversationGroupMessage(a.id, g, conv, joao, pmid, "histórico")
	e.exec(`UPDATE wa_group_messages SET message_id=$2 WHERE id=$1`, capture, copyID) // promoted; the job below stayed on the capture
	e.exec(`INSERT INTO intelligence_jobs (tenant_id, group_message_id, pipeline_version) VALUES ($1,$2,'g3b')`, a.id, capture)
	jobs, err := NewPostgresJobStore(e.app).Claim(e.ctx, 10, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var got *ports.Job
	for i := range jobs {
		if jobs[i].TenantID == a.id && jobs[i].PipelineVersion == "g3b" {
			got = &jobs[i]
		}
	}
	if got == nil || got.Ref.Kind != ports.KindGroup || got.Ref.ID != copyID {
		t.Fatalf("claimed: %+v, want the copy %s as a group message", got, copyID)
	}
	// and an event for the promoted capture id still finds its message (no duplicate job, no "not found")
	if _, err := NewPostgresJobStore(e.app).EnsureFromEvent(e.ctx, grp(capture), "g3b-2"); err != nil {
		t.Fatalf("event for a promoted capture id: %v", err)
	}
	if n := e.count(`SELECT count(*) FROM intelligence_jobs WHERE tenant_id=$1 AND pipeline_version='g3b-2' AND message_id=$2`, a.id, copyID); n != 1 {
		t.Fatalf("job of the promoted capture's event on its copy: %d", n)
	}
}
