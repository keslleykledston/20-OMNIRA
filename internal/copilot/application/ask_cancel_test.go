package application

// HML.04: a question that the client cancels (the screen dropped it because the access changed) stops on our side, stores nothing and proposes nothing; the
// confirmation/execution of a proposal is never cut by the client going away. (The provider's own processing is not confirmed to stop: only OUR calls are cancelled.)

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	aiports "github.com/omnira/omnira/internal/ai/ports"
	"github.com/omnira/omnira/internal/copilot/domain"
)

// ctxChat blocks until the context ends (a model call that honours cancellation).
type ctxChat struct {
	started chan struct{}
	saw     atomic.Bool
	calls   atomic.Int32
}

func (c *ctxChat) Chat(ctx context.Context, _ aiports.ChatRequest) (aiports.ChatResponse, error) {
	if c.calls.Add(1) > 1 {
		return aiports.ChatResponse{Text: "ok"}, nil // only the first question blocks
	}
	c.started <- struct{}{}
	<-ctx.Done()
	c.saw.Store(true)
	return aiports.ChatResponse{}, ctx.Err()
}

func askAsync(s *Service, ctx context.Context, e Env, rid string) chan error {
	done := make(chan error, 1)
	go func() {
		_, err := s.Ask(ctx, AskInput{Env: e, Text: "pergunta", RequestID: rid})
		done <- err
	}()
	return done
}

func waitErr(t *testing.T, done chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(3 * time.Second):
		t.Fatal("the cancelled question did not stop")
		return nil
	}
}

func TestCancelledQuestionStopsWhileTheModelIsBlockedAndStoresNothing(t *testing.T) {
	st := newFakeStore()
	cc := &ctxChat{started: make(chan struct{}, 1)}
	s := NewService(st, &fakeBackend{}, cc, true, 0)
	e := env()
	ctx, cancel := context.WithCancel(context.Background())
	done := askAsync(s, ctx, e, "req-cancel-01")
	<-cc.started
	cancel()
	if err := waitErr(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if !cc.saw.Load() || st.saves != 0 {
		t.Fatalf("the model call saw the cancellation=%v, saves=%d (want true, 0)", cc.saw.Load(), st.saves)
	}
	// the person's slot is free again: the next question is not "busy"
	if _, err := s.Ask(context.Background(), AskInput{Env: e, Text: "de novo", RequestID: "req-cancel-03"}); err != nil {
		t.Fatalf("after the cancellation: %v", err)
	}
}

// blockedCRM waits for the context (a CRM that is slow or down).
type blockedCRM struct {
	*fakeBackend
	started chan struct{}
}

func (b *blockedCRM) ListTickets(ctx context.Context, _ Env, _ string, _ int) (*TicketList, error) {
	b.started <- struct{}{}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestCancelledQuestionStopsWhileTheCRMIsBlockedAndProposesNothing(t *testing.T) {
	st := newFakeStore()
	crm := &blockedCRM{fakeBackend: &fakeBackend{}, started: make(chan struct{}, 1)}
	chat := &scriptedChat{replies: []aiports.ChatResponse{
		{Calls: []aiports.ToolCall{call("list_company_tickets", `{"scope":"all"}`), call("propose_ticket_followup", `{"external_ticket_id":"28677","text":"em análise","private":true}`)}},
		{Text: "Preparado."},
	}}
	s := NewService(st, crm, chat, true, 0)
	ctx, cancel := context.WithCancel(context.Background())
	done := askAsync(s, ctx, env(), "req-crm-0001")
	<-crm.started
	cancel()
	if err := waitErr(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if st.saves != 0 || len(st.props) != 0 {
		t.Fatalf("a cancelled question stored saves=%d proposals=%d", st.saves, len(st.props))
	}
	if len(chat.reqs) != 1 {
		t.Fatalf("the model was asked again after the cancellation (%d rounds)", len(chat.reqs))
	}
}

// lateChat ignores the context entirely and answers after the cancellation.
type lateChat struct {
	started chan struct{}
	release chan struct{}
}

func (c *lateChat) Chat(context.Context, aiports.ChatRequest) (aiports.ChatResponse, error) {
	c.started <- struct{}{}
	<-c.release
	return aiports.ChatResponse{Text: "RESPOSTA TARDIA"}, nil
}

func TestAnAnswerThatArrivesAfterTheCancellationIsNotStored(t *testing.T) {
	st := newFakeStore()
	lc := &lateChat{started: make(chan struct{}, 1), release: make(chan struct{})}
	s := NewService(st, &fakeBackend{}, lc, true, 0)
	ctx, cancel := context.WithCancel(context.Background())
	done := askAsync(s, ctx, env(), "req-late-0001")
	<-lc.started
	cancel()
	close(lc.release)
	if err := waitErr(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled (a late answer must not be returned)", err)
	}
	if st.saves != 0 {
		t.Fatalf("a late answer was stored (%d saves)", st.saves)
	}
}

// cancellingExec cancels the caller's context while the write is being made and reports whether the write's own context was cut.
type cancellingExec struct {
	cancel context.CancelFunc
	cut    bool
	runs   int
}

func (c *cancellingExec) Supports(domain.ProposalKind) bool { return true }
func (c *cancellingExec) Execute(ctx context.Context, _ ExecEnv) (json.RawMessage, Outcome, error) {
	c.runs++
	c.cancel() // the browser goes away in the middle of the external write
	c.cut = ctx.Err() != nil
	return json.RawMessage(`{}`), OutcomeDone, nil
}

func TestTheClientGoingAwayNeverCutsAConfirmedWrite(t *testing.T) {
	st := newFakeStore()
	e := env()
	chat := &scriptedChat{replies: []aiports.ChatResponse{{Calls: []aiports.ToolCall{call("propose_ticket_followup", `{"external_ticket_id":"28677","text":"em análise","private":true}`)}}, {Text: "Preparado."}}}
	ctx, cancel := context.WithCancel(context.Background())
	ex := &cancellingExec{cancel: cancel}
	s := NewService(st, &fakeBackend{}, chat, true, 0).WithExecutor(ex)
	a, err := ask(t, s, e, "prepare")
	if err != nil || len(a.Proposals) != 1 {
		t.Fatalf("%v %+v", err, a)
	}
	p := a.Proposals[0]
	got, err := s.ConfirmProposal(ctx, e, p.ID, p.PayloadHash)
	if err != nil || ex.runs != 1 || ex.cut {
		t.Fatalf("confirm: err=%v runs=%d writeContextCut=%v", err, ex.runs, ex.cut)
	}
	if got.State != domain.ProposalDone {
		t.Fatalf("the outcome of the write is recorded even though the client left: %s", got.State)
	}
}
