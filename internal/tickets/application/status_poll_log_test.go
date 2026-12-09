package application

import (
	"errors"
	"strings"
	"testing"

	"github.com/omnira/omnira/internal/tickets/ports"
	"github.com/omnira/omnira/internal/tool/connectors"
)

// Codex review LOW: a log line about a CRM failure carries the code, never the provider's answer (it can echo what was sent).
func TestErrorCodeNeverCarriesTheProvidersText(t *testing.T) {
	secret := `{"error":"token abc123 invalido para cliente Fulano"}`
	for _, err := range []error{
		&connectors.TicketingError{Code: connectors.TicketingProviderUnavailable, Message: secret},
		&ports.ResolutionError{Code: ports.ResolutionCredentialInvalid, Message: secret},
		errors.New(secret),
	} {
		if got := errorCode(err); strings.Contains(got, "abc123") || strings.Contains(got, "Fulano") {
			t.Errorf("errorCode(%T) = %q leaks the provider's text", err, got)
		}
	}
	if got := errorCode(&connectors.TicketingError{Code: connectors.TicketingProviderUnavailable}); got != string(connectors.TicketingProviderUnavailable) {
		t.Errorf("code: %q", got)
	}
}
