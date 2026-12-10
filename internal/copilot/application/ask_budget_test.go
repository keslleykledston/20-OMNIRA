package application

import (
	"context"
	"errors"
	"testing"
	"time"

	aiports "github.com/omnira/omnira/internal/ai/ports"
)

// hungChat never answers until its context ends: the model (or a tool) that hangs.
type hungChat struct{ calls int }

func (c *hungChat) Chat(ctx context.Context, _ aiports.ChatRequest) (aiports.ChatResponse, error) {
	c.calls++
	<-ctx.Done()
	return aiports.ChatResponse{}, ctx.Err()
}

// CP.08 item 11: one answer has a ceiling (askBudget), so the chain browser -> proxy (150 s) -> API (write deadline 4 min) never meets an answer that runs longer than
// every timeout in front of it. When the model hangs the agent gets "unavailable" (503 ai_unavailable, can retry), nothing is stored, and the person is not left busy.
func TestAnAnswerThatExceedsItsBudgetIsUnavailableStoresNothingAndFreesThePerson(t *testing.T) {
	old := askBudget
	askBudget = 80 * time.Millisecond
	defer func() { askBudget = old }()
	st := newFakeStore()
	chat := &hungChat{}
	s := NewService(st, &fakeBackend{}, chat, true, 0)
	e := env()

	started := time.Now()
	_, err := ask(t, s, e, "qual o estado do chamado?")
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a hung model must end as unavailable, got %v", err)
	}
	if time.Since(started) > 2*time.Second {
		t.Fatalf("the ceiling did not cut the answer: %s", time.Since(started))
	}
	if len(st.msgs) != 0 {
		t.Fatalf("an answer that was cut stores nothing, found %d messages", len(st.msgs))
	}
	// the person is free again: a second question runs (and is cut the same way, not refused as busy)
	if _, err := ask(t, s, e, "tente de novo"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("the second question must run (and be cut), got %v", err)
	}
	if chat.calls != 2 {
		t.Fatalf("expected one model call per question, got %d", chat.calls)
	}
}

func TestSetAskBudgetRefusesValuesOutsideTheProxyEnvelope(t *testing.T) {
	old := askBudget
	defer func() { askBudget = old }()
	for _, d := range []time.Duration{0, 9 * time.Second, 141 * time.Second, 10 * time.Minute} {
		if SetAskBudget(d) == nil {
			t.Fatalf("%s must be refused", d)
		}
		if askBudget != old {
			t.Fatalf("a refused value must not change the ceiling")
		}
	}
	if err := SetAskBudget(90 * time.Second); err != nil || askBudget != 90*time.Second {
		t.Fatalf("90 s must be accepted: %v", err)
	}
}
