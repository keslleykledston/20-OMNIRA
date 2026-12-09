package application

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/omnira/omnira/internal/aiusage"
)

type budgetSpent struct{}

func (budgetSpent) Reserve(context.Context, aiusage.ReserveRequest) (aiusage.Reservation, error) {
	return aiusage.Reservation{}, &aiusage.BudgetError{Period: aiusage.PeriodDay, Reason: aiusage.DenyTokens}
}
func (budgetSpent) Settle(context.Context, uuid.UUID, int, int, error) ([]aiusage.Crossing, error) {
	return nil, nil
}

// The closing draft with the AI budget exhausted: the feature's own "unavailable" error AND the typed budget error, so the
// HTTP layer answers "limit reached"; the provider is never called; the call is accounted as budget_exceeded.
func TestClosingSuggestWithBudgetExhaustedIsTypedAndNeverCallsTheProvider(t *testing.T) {
	g := &countingGenerator{}
	guarded := aiusage.NewGuard(budgetSpent{}, nil).Wrap(g, "gemini", "m", time.Second)
	_, err := newTestSuggester(&recordingReader{}, guarded).Suggest(testContext(), uuid.New())
	if !errors.Is(err, ErrClosingUnavailable) || !errors.Is(err, aiusage.ErrBudgetExceeded) {
		t.Fatalf("err = %v", err)
	}
	if g.calls != 0 {
		t.Fatalf("provider called %d times", g.calls)
	}
	if failReason(err) != "budget_exceeded" || failReason(errors.New("x")) != "provider_error" {
		t.Fatal("failReason")
	}
	// a provider failure keeps the plain feature error (no budget wording)
	if e := unavailable(ErrClosingUnavailable, errors.New("timeout")); errors.Is(e, aiusage.ErrBudgetExceeded) || !errors.Is(e, ErrClosingUnavailable) {
		t.Fatalf("unavailable = %v", e)
	}
}
