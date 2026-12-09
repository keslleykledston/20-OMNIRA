package adapters

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/omnira/omnira/internal/aiusage"
	"github.com/omnira/omnira/internal/attendance/domain"
)

func TestClosingDraftAnswers429WhenTheAIBudgetIsExhausted(t *testing.T) {
	rec := httptest.NewRecorder()
	fail(rec, fmt.Errorf("%w: %w", domain.ErrSuggestionUnavailable, &aiusage.BudgetError{Period: aiusage.PeriodDay, Reason: aiusage.DenyTokens}))
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "ai_budget_exceeded") {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	fail(rec, domain.ErrSuggestionUnavailable)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("a provider failure stays 503: %d", rec.Code)
	}
}
