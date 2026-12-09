package gatewaytest_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/omnira/omnira/internal/servicectx/domain"
	"github.com/omnira/omnira/internal/servicectx/gatewaytest"
	"github.com/omnira/omnira/internal/servicectx/ports"
)

func seeded() *gatewaytest.Fake {
	f := gatewaytest.New()
	f.Put(domain.Snapshot{ExternalType: domain.ExternalTypeServiceOrder, ExternalID: "8101", DisplayRef: "OS 8101", ExternalStatus: "Aberta", StatusClass: domain.StatusOpen})
	return f
}

// The read-only suite passes for a faithful adapter ...
func TestTheContractPassesForAFaithfulAdapter(t *testing.T) {
	gatewaytest.RunContract(t, seeded(), domain.ExternalTypeServiceOrder, "8101")
}

// ... and it DISCRIMINATES: each way a reading adapter can mislead the module is reported. A suite that cannot fail proves nothing.
type broken struct {
	ports.ServiceOrderGateway
	system        string
	getNotFoundAs ports.GatewayErrorKind
	rawNotFound   bool
	emptyID       bool
	otherID       bool
	ignoreCtx     bool
	endedAs       ports.GatewayErrorKind
}

func (b broken) System() string {
	if b.system != "" {
		return b.system
	}
	return b.ServiceOrderGateway.System()
}

func (b broken) Get(ctx context.Context, t, id string) (*domain.Snapshot, error) {
	if ctx.Err() != nil && b.endedAs != "" {
		return nil, &ports.GatewayError{Kind: b.endedAs, Class: "canceled"}
	}
	if b.ignoreCtx {
		ctx = context.Background()
	}
	s, err := b.ServiceOrderGateway.Get(ctx, t, id)
	if err != nil && b.getNotFoundAs != "" {
		return nil, &ports.GatewayError{Kind: b.getNotFoundAs, Class: "not_found"}
	}
	if err != nil && b.rawNotFound {
		return nil, fmt.Errorf("404 from the provider")
	}
	if err != nil {
		return nil, err
	}
	c := *s
	if b.emptyID {
		c.ExternalID = ""
	}
	if b.otherID {
		c.ExternalID = "other-" + c.ExternalID
	}
	return &c, nil
}

func TestTheContractReportsEachWayAReadingAdapterCanMislead(t *testing.T) {
	cases := map[string]struct {
		adapter broken
		want    string
	}{
		"a system name that is not a token":             {broken{system: "Meu ERP!"}, "System()"},
		"a not-found reported as a rejection":           {broken{getNotFoundAs: ports.GatewayRejected}, "kind"},
		"a not-found that is an unclassified raw error": {broken{rawNotFound: true}, "classified GatewayError"},
		"a record with no id":                           {broken{emptyID: true}, "usable snapshot"},
		"another record than the one asked":             {broken{otherID: true}, "asked"},
		"an ended context that still answers":           {broken{ignoreCtx: true}, "instead of failing"},
		"an ended context reported as a rejection":      {broken{endedAs: ports.GatewayRejected}, "only UNKNOWN"},
	}
	for name, c := range cases {
		name, c := name, c
		t.Run(name, func(t *testing.T) {
			c.adapter.ServiceOrderGateway = seeded()
			problems := gatewaytest.Check(c.adapter, domain.ExternalTypeServiceOrder, "8101")
			if len(problems) == 0 {
				t.Fatalf("the contract accepted an adapter with %s", name)
			}
			if joined := strings.Join(problems, " | "); !strings.Contains(joined, c.want) {
				t.Fatalf("the contract failed it, but not for the right reason: %s", joined)
			}
		})
	}
}
