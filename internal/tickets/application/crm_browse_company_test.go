package application

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/omnira/omnira/internal/tickets/ports"
)

type allowAll struct{}

func (allowAll) HasPermission(context.Context, uuid.UUID, string) (bool, error) { return true, nil }

type heldConversation struct{}

func (heldConversation) LoadAssignment(context.Context, uuid.UUID) (*uuid.UUID, bool, bool, error) {
	return nil, false, true, nil
}

type candidatesStore struct{ cands []ports.CompanyCandidate }

func (s candidatesStore) CompanyCandidates(context.Context, uuid.UUID, uuid.UUID) ([]ports.CompanyCandidate, error) {
	return s.cands, nil
}
func (candidatesStore) ConversationTickets(context.Context, uuid.UUID, int) ([]ports.LinkedTicket, error) {
	return nil, nil
}

type fixedRuntime struct{}

func (fixedRuntime) Resolve(context.Context, uuid.UUID) (*ports.TicketingRuntime, error) {
	return &ports.TicketingRuntime{ConnectionID: uuid.New()}, nil
}

// CP.05 (found by the real-stack browser journeys): the web panel names the conversation's company by the OMNIRA ACCOUNT behind it (the service session's
// customer_id), while the CRM browse worked with the EXTERNAL company id only, so listing tickets or asking the Copilot with the panel's value was refused
// as "company not allowed". Both spellings must resolve to the same external id, and a company that is not one of the conversation's candidates stays refused.
func TestBrowseAcceptsTheCompanyByExternalIDOrByAccountAndRefusesStrangers(t *testing.T) {
	acc := uuid.NewString()
	svc := NewCRMBrowseService(allowAll{}, heldConversation{}, candidatesStore{cands: []ports.CompanyCandidate{{ExternalID: "7001", AccountID: acc, Primary: true, Source: "contact"}}}, fixedRuntime{})
	tenant, conv := uuid.New(), uuid.New()
	ctx := withTenantContext(tenant, uuid.New())
	for _, named := range []string{"7001", acc} {
		got, err := svc.ResolveCompany(ctx, tenant, conv, named)
		if err != nil || got != "7001" {
			t.Fatalf("ResolveCompany(%q) = %q, %v; want the external id 7001", named, got, err)
		}
		if err := svc.CheckCompany(ctx, tenant, conv, named); err != nil {
			t.Fatalf("CheckCompany(%q): %v", named, err)
		}
	}
	for _, stranger := range []string{"7002", uuid.NewString()} {
		if _, err := svc.ResolveCompany(ctx, tenant, conv, stranger); !errors.Is(err, ErrCompanyNotAllowed) {
			t.Fatalf("ResolveCompany(%q) must be refused, got %v", stranger, err)
		}
	}
	if got, err := svc.ResolveCompany(ctx, tenant, conv, ""); err != nil || got != "" {
		t.Fatalf("an empty company stays empty (chosen at the call), got %q %v", got, err)
	}
}

// Codex CP.07 round 2: an external company id that equals ANOTHER candidate's account id must not be resolved by list order; the ambiguous value is refused.
func TestBrowseRefusesAValueThatNamesTwoDifferentCompaniesUnderTheTwoSpellings(t *testing.T) {
	otherAccount := uuid.NewString()
	svc := NewCRMBrowseService(allowAll{}, heldConversation{}, candidatesStore{cands: []ports.CompanyCandidate{
		{ExternalID: otherAccount, AccountID: uuid.NewString(), Source: "contact"}, // an external id that looks like an account id
		{ExternalID: "7001", AccountID: otherAccount, Primary: true, Source: "contact"},
	}}, fixedRuntime{})
	tenant, conv := uuid.New(), uuid.New()
	if _, err := svc.ResolveCompany(withTenantContext(tenant, uuid.New()), tenant, conv, otherAccount); !errors.Is(err, ErrCompanyNotAllowed) {
		t.Fatalf("an ambiguous company must be refused, got %v", err)
	}
}
