package application

import (
	"context"
	"errors"
	"log"

	"github.com/google/uuid"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
	"github.com/omnira/omnira/internal/tool/connectors"
)

// PermissionTicketRead is the key that reads a conversation's tickets (ticket.create also may: whoever opens a ticket sees the context it needs).
const PermissionTicketRead = "ticket.read"

// Identification states of the conversation's customer.
const (
	IdentificationIdentified = "identified" // exactly one company (or the primary one) is tied to the conversation on this connection
	IdentificationAmbiguous  = "ambiguous"  // more than one, none primary: the agent chooses, OMNIRA never guesses
	IdentificationNotLinked  = "not_linked" // nothing tied yet (the agent picks from the directory; a group needs an administrator to link it)
)

// CRMContextCompany is a company as the context shows it: OMNIRA's link plus what the CRM's directory says, when it answered.
type CRMContextCompany struct {
	ExternalID  string
	Source      string
	Primary     bool
	Name        string
	CNPJ        string
	Active      bool
	InDirectory bool // false when the CRM did not answer, or no longer lists the company
}

// CRMContext is what an agent sees about the customer of a conversation. The OMNIRA part (link, local tickets) is always there; the CRM part is
// best effort: CRMAvailable=false means the CRM did not answer and the attendance goes on without it.
type CRMContext struct {
	CRMConfigured  bool
	CRMAvailable   bool
	CRMErrorCode   string
	Identification string
	Company        *CRMContextCompany
	Candidates     []CRMContextCompany
	OpenTickets    []connectors.ExternalTicket // the company's open tickets in the CRM (all of them, not only the ones opened by OMNIRA)
	OpenTotal      int
	OpenTruncated  bool
	ListSupported  bool
	LocalTickets   []ports.LinkedTicket
}

// CRMContextService answers GetCRMContext.
type CRMContextService struct {
	perms        ports.PermissionChecker
	conversation ports.ConversationAuthorizer
	store        ports.CRMContextStore
	runtime      ports.TicketingRuntimeResolver
}

func NewCRMContextService(perms ports.PermissionChecker, conversation ports.ConversationAuthorizer, store ports.CRMContextStore, runtime ports.TicketingRuntimeResolver) *CRMContextService {
	return &CRMContextService{perms: perms, conversation: conversation, store: store, runtime: runtime}
}

// GetCRMContext: who the customer is (by the conversation's OMNIRA links, never by a phone), the company's open tickets in the CRM, and the
// conversation's own tickets (conversation ticket and one per demand) with their projected status.
func (s *CRMContextService) GetCRMContext(ctx context.Context, tenantID, conversationID uuid.UUID) (*CRMContext, error) {
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.TenantID != tenantID || tc.ActorID == uuid.Nil || !servesTickets(tc) {
		return nil, ErrForbidden
	}
	ok := false
	for _, key := range []string{PermissionTicketRead, PermissionTicketCreate} {
		has, err := s.perms.HasPermission(ctx, tc.ActorID, key)
		if err != nil {
			return nil, err
		}
		ok = ok || has
	}
	if !ok {
		return nil, ErrForbidden
	}
	if _, found, err := s.conversation.LoadAssignment(ctx, conversationID); err != nil {
		return nil, err
	} else if !found {
		return nil, ErrConversationNotFound
	}

	out := &CRMContext{Identification: IdentificationNotLinked}
	if out.LocalTickets, err = s.store.ConversationTickets(ctx, conversationID, 50); err != nil {
		return nil, err
	}

	rt, err := s.runtime.Resolve(ctx, tenantID)
	if err != nil {
		var re *ports.ResolutionError
		if errors.As(err, &re) {
			// no CRM (or a broken configuration): OMNIRA works without it
			if re.Code != ports.ResolutionNoConfiguration {
				out.CRMConfigured, out.CRMErrorCode = true, string(re.Code)
			}
			return out, nil
		}
		return nil, err
	}
	out.CRMConfigured = true

	cands, err := s.store.CompanyCandidates(ctx, conversationID, rt.ConnectionID)
	if err != nil {
		return nil, err
	}
	for _, c := range cands {
		out.Candidates = append(out.Candidates, CRMContextCompany{ExternalID: c.ExternalID, Source: c.Source, Primary: c.Primary})
	}
	switch {
	case len(out.Candidates) == 1:
		out.Identification, out.Company = IdentificationIdentified, &out.Candidates[0]
	case len(out.Candidates) > 1:
		out.Identification = IdentificationAmbiguous
		for i := range out.Candidates {
			if out.Candidates[i].Primary {
				out.Identification, out.Company = IdentificationIdentified, &out.Candidates[i]
				break
			}
		}
	}

	companies, err := rt.CompanyDirectory.ListCompanies(ctx)
	if err != nil {
		out.CRMErrorCode = string(connectors.TicketingErrorCodeOf(err))
		log.Printf("crm context: directory unavailable (tenant=%s conversation=%s): %s", tenantID, conversationID, errorCode(err))
		return out, nil
	}
	out.CRMAvailable = true
	byID := map[string]ports.Company{}
	for _, co := range companies {
		byID[co.ExternalID] = co
	}
	for i := range out.Candidates {
		if co, ok := byID[out.Candidates[i].ExternalID]; ok {
			out.Candidates[i].Name, out.Candidates[i].CNPJ, out.Candidates[i].Active, out.Candidates[i].InDirectory = co.Name, co.CNPJ, co.Active, true
		}
	}

	lister, ok := rt.TicketingConnector.(connectors.TicketLister)
	out.ListSupported = ok
	if !ok || out.Company == nil || !out.Company.InDirectory {
		return out, nil
	}
	page, err := lister.ListTickets(ctx, connectors.TicketListFilter{CustomerExternalID: out.Company.ExternalID, OpenOnly: true})
	if err != nil {
		out.CRMAvailable, out.CRMErrorCode = false, string(connectors.TicketingErrorCodeOf(err))
		log.Printf("crm context: ticket list unavailable (tenant=%s conversation=%s): %s", tenantID, conversationID, errorCode(err))
		return out, nil
	}
	out.OpenTickets, out.OpenTotal, out.OpenTruncated = page.Tickets, page.Total, page.Truncated
	return out, nil
}
