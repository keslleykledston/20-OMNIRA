package application

import (
	"errors"
	"fmt"

	"github.com/omnira/omnira/internal/aiusage"
)

// failReason names a failed model call in the usage ledger and metrics: a call refused by the platform AI budget is not a
// provider failure (nothing was sent).
func failReason(err error) string {
	if errors.Is(err, aiusage.ErrBudgetExceeded) {
		return "budget_exceeded"
	}
	return "provider_error"
}

// unavailable keeps the feature's own "unavailable" error and, when the cause is the AI budget, the typed budget error too, so
// the HTTP layer can answer 429 "limit reached" instead of a generic 503.
func unavailable(feature, cause error) error {
	if errors.Is(cause, aiusage.ErrBudgetExceeded) {
		return fmt.Errorf("%w: %w", feature, cause)
	}
	return feature
}
