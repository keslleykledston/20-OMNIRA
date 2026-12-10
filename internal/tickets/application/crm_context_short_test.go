package application

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/omnira/omnira/internal/tickets/ports"
)

// CP.09 R9: GET /crm/context touches the database only in short sessions; the CRM's directory is asked with none open and a revocation during the wait refuses
// the answer.
type probedDirectory struct {
	probe  *sessionProbe
	held   atomic.Bool
	onCall func()
}

func (d *probedDirectory) ListCompanies(context.Context) ([]ports.Company, error) {
	if d.probe.open.Load() != 0 {
		d.held.Store(true)
	}
	if d.onCall != nil {
		d.onCall()
	}
	return []ports.Company{{ExternalID: "7001", Name: "Acme", Active: true}}, nil
}

type directoryRuntime struct{ dir ports.CompanyDirectory }

func (r directoryRuntime) Resolve(context.Context, uuid.UUID) (*ports.TicketingRuntime, error) {
	return &ports.TicketingRuntime{ConnectionID: uuid.New(), CompanyDirectory: r.dir}, nil
}

func newContextFixture(onCall func(*togglePerms)) (*CRMContextService, *sessionProbe, *probedDirectory, *togglePerms) {
	probe := &sessionProbe{}
	perms := &togglePerms{}
	perms.allowed.Store(true)
	dir := &probedDirectory{probe: probe}
	if onCall != nil {
		dir.onCall = func() { onCall(perms) }
	}
	svc := NewCRMContextService(perms, heldConversation{}, candidatesStore{cands: []ports.CompanyCandidate{{ExternalID: "7001", Primary: true, Source: "contact"}}}, directoryRuntime{dir: dir})
	return svc, probe, dir, perms
}

func TestShortContextCallsTheCRMWithNoSessionHeld(t *testing.T) {
	svc, probe, dir, _ := newContextFixture(nil)
	tenant, conv := uuid.New(), uuid.New()
	cc, err := svc.GetCRMContextShort(withTenantContext(tenant, uuid.New()), probe.run, tenant, conv)
	if err != nil || !cc.CRMAvailable || cc.Company == nil || cc.Company.Name != "Acme" {
		t.Fatalf("context = %+v, %v", cc, err)
	}
	if dir.held.Load() {
		t.Fatal("a database session was open while the CRM was being called")
	}
	if got := probe.sessions.Load(); got != 2 { // authorize+read, then the revalidation
		t.Fatalf("sessions = %d, want 2", got)
	}
	if probe.open.Load() != 0 {
		t.Fatalf("a session leaked: %d still open", probe.open.Load())
	}
}

func TestShortContextRefusesTheAnswerWhenThePermissionIsRevokedWhileTheCRMIsSlow(t *testing.T) {
	svc, probe, _, _ := newContextFixture(func(p *togglePerms) { p.allowed.Store(false) })
	tenant, conv := uuid.New(), uuid.New()
	if cc, err := svc.GetCRMContextShort(withTenantContext(tenant, uuid.New()), probe.run, tenant, conv); !errors.Is(err, ErrForbidden) || cc != nil {
		t.Fatalf("a revoked permission must refuse the context, got %+v, %v", cc, err)
	}
}

func TestPlainContextIsUnchanged(t *testing.T) {
	svc, probe, _, _ := newContextFixture(nil)
	tenant, conv := uuid.New(), uuid.New()
	cc, err := svc.GetCRMContext(withTenantContext(tenant, uuid.New()), tenant, conv)
	if err != nil || !cc.CRMAvailable || probe.sessions.Load() != 0 {
		t.Fatalf("plain context = %+v, %v, sessions %d", cc, err, probe.sessions.Load())
	}
}
