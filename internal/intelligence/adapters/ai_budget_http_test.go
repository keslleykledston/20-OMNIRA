package adapters

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/omnira/omnira/internal/aiusage"
	"github.com/omnira/omnira/internal/intelligence/application"
)

func TestFailAnswers429WhenTheAIBudgetIsExhausted(t *testing.T) {
	rec := httptest.NewRecorder()
	fail(rec, fmt.Errorf("%w: %w", application.ErrCopilotUnavailable, &aiusage.BudgetError{Platform: true, Period: aiusage.PeriodMonth, Reason: aiusage.DenyCost}))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	fail(rec, application.ErrCopilotUnavailable)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("a provider failure stays 503: %d", rec.Code)
	}
}
