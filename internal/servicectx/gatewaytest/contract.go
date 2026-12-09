package gatewaytest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/omnira/omnira/internal/servicectx/domain"
	"github.com/omnira/omnira/internal/servicectx/ports"
)

// Contract is what a READ adapter of ERP records must satisfy before it is installed (docs/service-context/16). It runs against a SANDBOX of the provider and
// never writes there (creating something in the CRM is the tickets module's flow, K3G-CRM-INTEGRATION.md). It checks the behaviours the module depends on, not the
// provider's wire format: a record the sandbox has comes back as a usable snapshot of the same identity, an unknown id is "not found" (not a failure of the call),
// every error is a classified GatewayError with a closed class, and a call whose context ended is never a success.
//
// Check returns the problems found, empty when the adapter conforms; existingType/existingID name a record the sandbox has.
func Check(g ports.ServiceOrderGateway, existingType, existingID string) (problems []string) {
	bad := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if s := g.System(); !domain.IsToken(s) {
		bad("System() = %q, want a lower-case token", s)
	}
	if got, err := g.Get(ctx, existingType, existingID); err != nil {
		bad("a record the sandbox has cannot be read: %v", err)
	} else if clean, cerr := got.Clean(); cerr != nil {
		bad("the read is not a usable snapshot: %v", cerr)
	} else if clean.ExternalID != existingID || clean.ExternalType != existingType {
		bad("read %s/%s, asked %s/%s", clean.ExternalType, clean.ExternalID, existingType, existingID)
	}

	_, err := g.Get(ctx, existingType, "id-que-nao-existe-"+time.Now().UTC().Format("150405.000000"))
	problems = append(problems, expectKind("an id the ERP does not have", err, ports.GatewayNotFound)...)

	ended, stop := context.WithCancel(context.Background())
	stop()
	if got, err := g.Get(ended, existingType, existingID); err == nil {
		bad("a read with an ended context answered %+v instead of failing", got)
	} else if kind, class := ports.KindOf(err); kind != ports.GatewayUnknown {
		bad("a read with an ended context was reported as %q (class %q): only UNKNOWN is honest, the ERP was not heard", kind, class)
	}
	return problems
}

// RunContract fails t for every problem Check finds.
func RunContract(t *testing.T, g ports.ServiceOrderGateway, existingType, existingID string) {
	t.Helper()
	for _, p := range Check(g, existingType, existingID) {
		t.Error(p)
	}
}

// expectKind: err must be a classified gateway error of the given kind with a closed class token.
func expectKind(what string, err error, want ports.GatewayErrorKind) (problems []string) {
	if err == nil {
		return []string{fmt.Sprintf("%s: want a %q error, got success", what, want)}
	}
	var ge *ports.GatewayError
	if !errors.As(err, &ge) {
		return []string{fmt.Sprintf("%s: want a classified GatewayError of kind %q, got %T: %v (the module treats an unclassified error as UNKNOWN)", what, want, err, err)}
	}
	if ge.Kind != want {
		problems = append(problems, fmt.Sprintf("%s: kind = %q, want %q", what, ge.Kind, want))
	}
	if strings.TrimSpace(ge.Class) == "" || !domain.IsToken(ge.Class) {
		problems = append(problems, fmt.Sprintf("%s: class %q is not a closed lower-case token (a class goes to the history: never provider text)", what, ge.Class))
	}
	return problems
}
