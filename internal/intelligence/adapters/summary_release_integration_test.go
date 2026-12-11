package adapters

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	aiports "github.com/omnira/omnira/internal/ai/ports"
	"github.com/omnira/omnira/internal/intelligence/application"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	"github.com/omnira/omnira/internal/testhelpers"
)

// slowGen is a model that does not answer until released.
type slowGen struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func newSlowGen() *slowGen {
	return &slowGen{entered: make(chan struct{}, 8), release: make(chan struct{})}
}
func (g *slowGen) free() { g.once.Do(func() { close(g.release) }) }
func (g *slowGen) Generate(ctx context.Context, _ aiports.GenerateRequest) (aiports.GenerateResponse, error) {
	g.entered <- struct{}{}
	select {
	case <-g.release:
	case <-ctx.Done():
		return aiports.GenerateResponse{}, ctx.Err()
	}
	return aiports.GenerateResponse{OutputText: "Assunto: pedido"}, nil
}

type r9Summary struct {
	*env
	pool    *pgxpool.Pool
	appName string
	gen     *slowGen
	h       *TopicHandler
}

func newR9Summary(t *testing.T, maxConns int32) *r9Summary {
	t.Helper()
	e := newEnv(t)
	_, appURL := testhelpers.RequireIntegrationDatabase(t)
	cfg, err := pgxpool.ParseConfig(appURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = maxConns
	name := "r9-summary-" + uuid.NewString()[:8]
	cfg.ConnConfig.RuntimeParams["application_name"] = name
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	gen := newSlowGen()
	t.Cleanup(gen.free) // runs before pool.Close (LIFO)
	summarizer, _ := application.NewAITopicSummarizer(gen, "fake", "fake-model", 300)
	svc := application.NewSummaryService(NewPostgresTopicRepository(pool), NewPostgresSummaryRepository(pool), NewPostgresContextRepository(pool), NewPostgresRoutingRepository(pool), summarizer, application.DefaultFlags())
	repo := NewPostgresTopicRepository(pool)
	h := NewTopicHandler(pool, application.NewTopicService(repo), repo).WithSummaries(svc)
	return &r9Summary{env: e, pool: pool, appName: name, gen: gen, h: h}
}

type r9SummaryReply struct {
	code int
	body string
}

func (s *r9Summary) start(ctx context.Context, tenant, user, topic uuid.UUID) chan r9SummaryReply {
	out := make(chan r9SummaryReply, 1)
	go func() {
		rec := httptest.NewRecorder()
		_ = platformdb.WithTenantSession(ctx, s.pool, user, false, func(sessionCtx context.Context) error {
			tc, err := tenancydomain.NewTenantContext(tenant, user, tenancydomain.AccessSourceDirect)
			if err != nil {
				return err
			}
			req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(nil)).WithContext(tenancydomain.WithTenantContext(sessionCtx, tc))
			req.SetPathValue("topic_id", topic.String())
			s.h.GenerateSummary(rec, req)
			return nil
		})
		out <- r9SummaryReply{rec.Code, rec.Body.String()}
	}()
	return out
}

func (s *r9Summary) entered() {
	s.t.Helper()
	select {
	case <-s.gen.entered:
	case <-time.After(10 * time.Second):
		s.t.Fatal("the handler never reached the model")
	}
}

func (s *r9Summary) wait(ch chan r9SummaryReply) r9SummaryReply {
	s.t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(10 * time.Second):
		s.t.Fatal("the request never finished")
		return r9SummaryReply{}
	}
}

func (s *r9Summary) assertNothingHeld() {
	s.t.Helper()
	var idle int
	if err := s.seed.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity WHERE application_name=$1 AND state LIKE 'idle in transaction%'`, s.appName).Scan(&idle); err != nil {
		s.t.Fatal(err)
	}
	if idle != 0 {
		s.t.Fatalf("%d sessions idle in transaction while the model is silent", idle)
	}
	if n := s.pool.Stat().AcquiredConns(); n != 0 {
		s.t.Fatalf("%d pool connections checked out while the model is silent", n)
	}
}

// CP.09 R9 (regression, class 4). POST .../summary/generate called the model with the request transaction open (and the topic's advisory lock held).
func TestGenerateSummaryHoldsNoTransactionWhileTheModelAnswers(t *testing.T) {
	s := newR9Summary(t, 2)
	a := s.tenant()
	attendant := s.member(a.id, "tenant_agent")
	s.exec(`UPDATE conversations SET assigned_to_user_id=$2 WHERE id=$1`, a.conversation, attendant)
	topic, _ := s.topicWith(a, attendant, "Pedido", "um", "dois")
	res := s.start(context.Background(), a.id, attendant, topic.ID)
	s.entered()
	s.assertNothingHeld()
	s.gen.free()
	r := s.wait(res)
	if r.code != http.StatusCreated {
		t.Fatalf("generate = %d %s", r.code, r.body)
	}
	if s.count(`SELECT count(*) FROM topic_summaries WHERE topic_thread_id=$1`, topic.ID) != 1 {
		t.Fatal("the summary was not stored exactly once")
	}
}

// The attendant loses the conversation (and so the right to change the topic) while the model works: 403, nothing stored.
func TestGenerateSummaryLostAccessDuringTheModelWaitStoresNothing(t *testing.T) {
	s := newR9Summary(t, 2)
	a := s.tenant()
	attendant := s.member(a.id, "tenant_agent")
	s.exec(`UPDATE conversations SET assigned_to_user_id=$2 WHERE id=$1`, a.conversation, attendant)
	topic, _ := s.topicWith(a, attendant, "Pedido", "um", "dois")
	res := s.start(context.Background(), a.id, attendant, topic.ID)
	s.entered()
	s.exec(`UPDATE conversations SET assigned_to_user_id=NULL WHERE id=$1`, a.conversation)
	s.gen.free()
	r := s.wait(res)
	if r.code != http.StatusForbidden {
		t.Fatalf("after losing the conversation = %d %s, want 403", r.code, r.body)
	}
	if s.count(`SELECT count(*) FROM topic_summaries WHERE topic_thread_id=$1`, topic.ID) != 0 {
		t.Fatal("an agent who lost access stored a summary")
	}
}

func TestGenerateSummaryMembershipRevokedDuringTheModelWaitStoresNothing(t *testing.T) {
	s := newR9Summary(t, 2)
	a := s.tenant()
	attendant := s.member(a.id, "tenant_agent")
	s.exec(`UPDATE conversations SET assigned_to_user_id=$2 WHERE id=$1`, a.conversation, attendant)
	topic, _ := s.topicWith(a, attendant, "Pedido", "um", "dois")
	res := s.start(context.Background(), a.id, attendant, topic.ID)
	s.entered()
	s.exec(`UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, a.id, attendant)
	s.gen.free()
	r := s.wait(res)
	if r.code != http.StatusForbidden && r.code != http.StatusNotFound {
		t.Fatalf("after the revocation = %d %s, want 403/404", r.code, r.body)
	}
	if s.count(`SELECT count(*) FROM topic_summaries WHERE topic_thread_id=$1`, topic.ID) != 0 {
		t.Fatal("a revoked agent stored a summary")
	}
}

// Two simultaneous requests for the same state (the lock no longer spans the model call): one summary, the other request gets it back (200).
func TestGenerateSummaryTwoSimultaneousRequestsStoreOneSummary(t *testing.T) {
	s := newR9Summary(t, 4)
	a := s.tenant()
	attendant := s.member(a.id, "tenant_agent")
	s.exec(`UPDATE conversations SET assigned_to_user_id=$2 WHERE id=$1`, a.conversation, attendant)
	topic, _ := s.topicWith(a, attendant, "Pedido", "um", "dois")
	r1 := s.start(context.Background(), a.id, attendant, topic.ID)
	s.entered()
	r2 := s.start(context.Background(), a.id, attendant, topic.ID)
	s.entered()
	s.gen.free()
	a1, a2 := s.wait(r1), s.wait(r2)
	codes := map[int]int{a1.code: 1}
	codes[a2.code]++
	if a1.code == a2.code || (a1.code != http.StatusCreated && a2.code != http.StatusCreated) || (a1.code != http.StatusOK && a2.code != http.StatusOK) {
		t.Fatalf("answers = %d and %d, want one 201 and one 200", a1.code, a2.code)
	}
	if n := s.count(`SELECT count(*) FROM topic_summaries WHERE topic_thread_id=$1`, topic.ID); n != 1 {
		t.Fatalf("%d summaries for the same state, want 1", n)
	}
}

// The client leaves during the model wait: nothing stays checked out.
func TestGenerateSummaryClientCancelDuringTheModelWaitHoldsNothing(t *testing.T) {
	s := newR9Summary(t, 2)
	a := s.tenant()
	attendant := s.member(a.id, "tenant_agent")
	s.exec(`UPDATE conversations SET assigned_to_user_id=$2 WHERE id=$1`, a.conversation, attendant)
	topic, _ := s.topicWith(a, attendant, "Pedido", "um", "dois")
	ctx, cancel := context.WithCancel(context.Background())
	res := s.start(ctx, a.id, attendant, topic.ID)
	s.entered()
	cancel()
	s.wait(res)
	s.assertNothingHeld()
	if s.count(`SELECT count(*) FROM topic_summaries WHERE topic_thread_id=$1`, topic.ID) != 0 {
		t.Fatal("a cancelled request stored a summary")
	}
}
