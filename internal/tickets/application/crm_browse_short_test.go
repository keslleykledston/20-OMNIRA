package application

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/omnira/omnira/internal/tickets/ports"
	"github.com/omnira/omnira/internal/tool/connectors"
)

// CP.08 item 4: the Copilot's CRM reads must not hold a database connection while the CRM answers. The browse service opens short sessions through a
// SessionRunner (authorize -> [session closed] -> CRM -> revalidate); these tests prove the CRM is called with no session open and that a permission or
// company link revoked while the CRM was slow refuses the answer instead of delivering it.

// sessionProbe is a SessionRunner that records whether a "connection" is currently held and how many short sessions were opened.
type sessionProbe struct {
	open     atomic.Int32
	sessions atomic.Int32
}

func (p *sessionProbe) run(ctx context.Context, fn func(ctx context.Context) error) error {
	p.open.Add(1)
	p.sessions.Add(1)
	defer p.open.Add(-1)
	return fn(ctx)
}

type probedBrowser struct {
	connectors.TicketingConnector // unused methods stay nil: the browse path only needs the two below
	probe                         *sessionProbe
	heldDuringCall                atomic.Bool
	onCall                        func()
}

func (b *probedBrowser) BrowseTickets(context.Context, connectors.BrowseFilter) (*connectors.BrowsePage, error) {
	if b.probe.open.Load() != 0 {
		b.heldDuringCall.Store(true)
	}
	if b.onCall != nil {
		b.onCall()
	}
	return &connectors.BrowsePage{Items: []connectors.BrowsedTicket{{ExternalID: "9001", Title: "Sem sinal"}}}, nil
}

func (b *probedBrowser) GetTicketDetail(context.Context, string) (*connectors.TicketDetail, error) {
	if b.probe.open.Load() != 0 {
		b.heldDuringCall.Store(true)
	}
	if b.onCall != nil {
		b.onCall()
	}
	return &connectors.TicketDetail{BrowsedTicket: connectors.BrowsedTicket{ExternalID: "9001", Title: "Sem sinal"}, CompanyID: "7001"}, nil
}

type togglePerms struct{ allowed atomic.Bool }

func (p *togglePerms) HasPermission(context.Context, uuid.UUID, string) (bool, error) {
	return p.allowed.Load(), nil
}

type probedRuntime struct{ conn connectors.TicketingConnector }

func (r probedRuntime) Resolve(context.Context, uuid.UUID) (*ports.TicketingRuntime, error) {
	return &ports.TicketingRuntime{ConnectionID: uuid.New(), TicketingConnector: r.conn}, nil
}

func newShortFixture(onCall func(*togglePerms)) (*CRMBrowseService, *sessionProbe, *probedBrowser, *togglePerms) {
	probe := &sessionProbe{}
	perms := &togglePerms{}
	perms.allowed.Store(true)
	br := &probedBrowser{probe: probe}
	if onCall != nil {
		br.onCall = func() { onCall(perms) }
	}
	svc := NewCRMBrowseService(perms, heldConversation{}, candidatesStore{cands: []ports.CompanyCandidate{{ExternalID: "7001", AccountID: uuid.NewString(), Primary: true, Source: "contact"}}}, probedRuntime{conn: br})
	return svc, probe, br, perms
}

func TestShortBrowseCallsTheCRMWithNoSessionHeld(t *testing.T) {
	svc, probe, br, _ := newShortFixture(nil)
	tenant, conv := uuid.New(), uuid.New()
	ctx := withTenantContext(tenant, uuid.New())

	if _, err := svc.ListShort(ctx, probe.run, tenant, conv, BrowseQuery{Scope: BrowseScopeActive, Page: 1, PageSize: 10}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DetailShort(ctx, probe.run, tenant, conv, "", "9001"); err != nil {
		t.Fatal(err)
	}
	if br.heldDuringCall.Load() {
		t.Fatal("a database session was open while the CRM was being called: the connection would be held for the whole CRM latency")
	}
	if got := probe.sessions.Load(); got < 4 { // list: authorize + revalidate; detail: authorize + revalidate (+ active ticket lookup)
		t.Fatalf("expected the authorize and the revalidate sessions of both reads, got %d sessions", got)
	}
	if probe.open.Load() != 0 {
		t.Fatalf("a session leaked: %d still open", probe.open.Load())
	}
}

// the same call through the plain (request-transaction) entry points keeps working with no runner and opens no extra session
func TestPlainBrowseIsUnchanged(t *testing.T) {
	svc, probe, br, _ := newShortFixture(nil)
	tenant, conv := uuid.New(), uuid.New()
	ctx := withTenantContext(tenant, uuid.New())
	res, err := svc.List(ctx, tenant, conv, BrowseQuery{Scope: BrowseScopeActive, Page: 1, PageSize: 10})
	if err != nil || len(res.Items) != 1 || res.State != BrowseStateOK {
		t.Fatalf("List = %+v, %v", res, err)
	}
	if probe.sessions.Load() != 0 || br.heldDuringCall.Load() {
		t.Fatal("the plain path must not open sessions of its own")
	}
}

func TestShortBrowseRefusesTheAnswerWhenThePermissionIsRevokedWhileTheCRMIsSlow(t *testing.T) {
	svc, probe, _, _ := newShortFixture(func(p *togglePerms) { p.allowed.Store(false) }) // revoked during the CRM call
	tenant, conv := uuid.New(), uuid.New()
	ctx := withTenantContext(tenant, uuid.New())

	if res, err := svc.ListShort(ctx, probe.run, tenant, conv, BrowseQuery{Scope: BrowseScopeActive, Page: 1, PageSize: 10}); !errors.Is(err, ErrForbidden) || res != nil {
		t.Fatalf("a revoked permission must refuse the list, got %+v, %v", res, err)
	}
	if res, err := svc.DetailShort(ctx, probe.run, tenant, conv, "", "9001"); !errors.Is(err, ErrForbidden) || res != nil {
		t.Fatalf("a revoked permission must refuse the detail, got %+v, %v", res, err)
	}
}
