package application

import (
	"context"
	"errors"
	ticketsdomain "github.com/omnira/omnira/internal/tickets/domain"
	"log"
	"strings"
	"time"

	"github.com/google/uuid"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
	"github.com/omnira/omnira/internal/tool/connectors"
)

// Scopes of the agent's ticket list (Copilot "Chamados" tab). K3G vocabulary: 1-4 open, 5 resolved, 6 closed.
const (
	BrowseScopeActive  = "active"
	BrowseScopeHistory = "history"
	BrowseScopeAll     = "all"
)

// Browse states, what the tab shows when the CRM part cannot be served. The attendance never depends on it.
const (
	BrowseStateOK              = "ok"
	BrowseStateNotConfigured   = "not_configured"
	BrowseStateUnavailable     = "crm_unavailable"
	BrowseStateCredentialError = "credential_invalid"
	BrowseStateUnauthorized    = "unauthorized"
	BrowseStateNoCompany       = "no_company"
)

var (
	// ErrCompanyNotAllowed: the company asked for is not one of the conversation's companies (never an authorization by itself).
	ErrCompanyNotAllowed = errors.New("company is not one of this conversation's companies")
	// ErrBrowseUnsupported: the provider cannot browse (a connector without TicketBrowser).
	// ErrInvalidBrowseScope: the scope asked is not active, history or all.
	ErrInvalidBrowseScope = errors.New("invalid scope")
	ErrBrowseUnsupported  = errors.New("ticketing provider cannot browse tickets")
	// ErrTicketNotInCompany: the ticket exists but belongs to another company than the one selected: shown as not found.
	ErrTicketNotInCompany = errors.New("ticket does not belong to the selected company")
)

// CheckCompany: nil when companyID is one of the conversation's companies. Only the membership is asked (no CRM call); a CRM that is not configured or unreachable is not a refusal.
func (s *CRMBrowseService) CheckCompany(ctx context.Context, tenantID, conversationID uuid.UUID, companyID string) error {
	_, _, _, _, err := s.begin(ctx, tenantID, conversationID, companyID)
	if errors.Is(err, ErrCompanyNotAllowed) {
		return err
	}
	return nil
}

// ResolveCompany turns what a caller names as the company (external id or account id) into the external id, or ErrCompanyNotAllowed when it is not one of the
// conversation's own candidates. "" stays "" (the conversation's single/primary company is chosen at the call).
func (s *CRMBrowseService) ResolveCompany(ctx context.Context, tenantID, conversationID uuid.UUID, companyID string) (string, error) {
	if strings.TrimSpace(companyID) == "" {
		return "", nil
	}
	_, chosen, _, _, err := s.begin(ctx, tenantID, conversationID, companyID)
	if err != nil {
		return "", err
	}
	return chosen, nil
}

// BrowseQuery is one list request.
type BrowseQuery struct {
	CompanyID string // "" = the conversation's company
	Scope     string
	Page      int
	PageSize  int
	Text      string // matched against number and title WITHIN the page read (the CRM has no text search)
}

// BrowseRow is a list row with the link to the conversation.
type BrowseRow struct {
	connectors.BrowsedTicket
	Linked bool
	Active bool
}

// BrowseResult is a list answer. State != ok means Items is empty and the reason is in State.
type BrowseResult struct {
	State     string
	Company   *CRMContextCompany
	Items     []BrowseRow
	Page      int
	PageSize  int
	HasMore   bool
	Total     int
	FetchedAt time.Time
}

// DetailResult is one ticket for display, with the CRM company check already done.
type DetailResult struct {
	State  string
	Detail *connectors.TicketDetail
	Linked bool
	// Acts: this is the ticket the note/follow-up/status services act on (the conversation's ACTIVE one), so the panel may offer writes on it.
	Acts      bool
	FetchedAt time.Time
	// CRMURL is the provider's own page of the ticket, only when the connector can build it from the tenant's configuration ("" otherwise: no link is offered).
	CRMURL string
}

// CRMBrowseService lists and reads a company's tickets in the CRM for the agent working a conversation. READ-ONLY: writes stay in the existing
// note/follow-up/status services. The company is authorized by the conversation (its candidates), never by the request.
type CRMBrowseService struct {
	perms        ports.PermissionChecker
	conversation ports.ConversationAuthorizer
	store        ports.CRMContextStore
	runtime      ports.TicketingRuntimeResolver
}

func NewCRMBrowseService(perms ports.PermissionChecker, conversation ports.ConversationAuthorizer, store ports.CRMContextStore, runtime ports.TicketingRuntimeResolver) *CRMBrowseService {
	return &CRMBrowseService{perms: perms, conversation: conversation, store: store, runtime: runtime}
}

func statusCodesFor(scope string) ([]string, bool) {
	switch scope {
	case "", BrowseScopeActive:
		return []string{"1", "2", "3", "4"}, true
	case BrowseScopeHistory:
		return []string{"5", "6"}, true
	case BrowseScopeAll:
		return nil, true
	}
	return nil, false
}

func isActiveStatus(code string) bool {
	switch code {
	case "1", "2", "3", "4":
		return true
	}
	return false
}

// begin: the caller is a member serving tickets with ticket.read (or create), the conversation exists, the CRM is configured and the company is one of
// the conversation's. A non-ok state (not an error) says why the CRM part cannot be served.
func (s *CRMBrowseService) begin(ctx context.Context, tenantID, conversationID uuid.UUID, companyID string) (*ports.TicketingRuntime, string, []ports.LinkedTicket, string, error) {
	var zero *ports.TicketingRuntime
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.TenantID != tenantID || tc.ActorID == uuid.Nil || !servesTickets(tc) {
		return zero, "", nil, "", ErrForbidden
	}
	ok := false
	for _, key := range []string{PermissionTicketRead, PermissionTicketCreate} {
		has, err := s.perms.HasPermission(ctx, tc.ActorID, key)
		if err != nil {
			return zero, "", nil, "", err
		}
		ok = ok || has
	}
	if !ok {
		return zero, "", nil, "", ErrForbidden
	}
	if _, _, found, err := s.conversation.LoadAssignment(ctx, conversationID); err != nil {
		return zero, "", nil, "", err
	} else if !found {
		return zero, "", nil, "", ErrConversationNotFound
	}
	linked, err := s.store.ConversationTickets(ctx, conversationID, 100)
	if err != nil {
		return zero, "", nil, "", err
	}
	rt, err := s.runtime.Resolve(ctx, tenantID)
	if err != nil {
		var re *ports.ResolutionError
		if errors.As(err, &re) {
			if re.Code == ports.ResolutionNoConfiguration {
				return zero, "", linked, BrowseStateNotConfigured, nil
			}
			return zero, "", linked, BrowseStateCredentialError, nil
		}
		return zero, "", nil, "", err
	}
	cands, err := s.store.CompanyCandidates(ctx, conversationID, rt.ConnectionID)
	if err != nil {
		return zero, "", nil, "", err
	}
	chosen := strings.TrimSpace(companyID)
	if chosen == "" {
		for _, c := range cands {
			if c.Primary || len(cands) == 1 {
				chosen = c.ExternalID
				break
			}
		}
		if chosen == "" {
			return rt, "", linked, BrowseStateNoCompany, nil
		}
	} else {
		// the caller may name the company by its external (CRM) id or by the OMNIRA account behind it (the web panel sends the service session's customer_id):
		// either way it must be one of THIS conversation's candidates, and everything below works with the external id. A value that matches DIFFERENT candidates
		// under the two spellings (an external id that equals another candidate's account id) is ambiguous and refused: never pick one by list order.
		matches := map[string]bool{}
		for _, c := range cands {
			if c.ExternalID == chosen || (c.AccountID != "" && c.AccountID == chosen) {
				matches[c.ExternalID] = true
			}
		}
		if len(matches) != 1 {
			return zero, "", nil, "", ErrCompanyNotAllowed
		}
		for ext := range matches {
			chosen = ext
		}
	}
	return rt, chosen, linked, BrowseStateOK, nil
}

func stateOfError(err error) string {
	switch connectors.TicketingErrorCodeOf(err) {
	case connectors.TicketingUnauthorized:
		return BrowseStateCredentialError
	default:
		return BrowseStateUnavailable
	}
}

func linkedSet(linked []ports.LinkedTicket) map[string]bool {
	m := map[string]bool{}
	for _, l := range linked {
		if l.Ticket.ExternalTicketID != nil && *l.Ticket.ExternalTicketID != "" {
			m[*l.Ticket.ExternalTicketID] = true
		}
	}
	return m
}

// SessionRunner runs fn inside a SHORT database session that carries the caller's tenant context and gives the connection back when fn returns. The Copilot uses
// it so that no connection is held while the CRM answers (the pool is shared with every other request); the HTTP browse routes pass nil and keep working inside
// the request's own transaction.
type SessionRunner func(ctx context.Context, fn func(ctx context.Context) error) error

func within(ctx context.Context, run SessionRunner, fn func(ctx context.Context) error) error {
	if run == nil {
		return fn(ctx)
	}
	return run(ctx, fn)
}

// revalidate runs after the CRM answered, in a new short session, only when the CRM call ran OUTSIDE a session: the answer is delivered only if the caller may
// still read this conversation's tickets and the company is still one of its candidates (a permission or link revoked while the CRM was slow must not leak the
// answer). It is a read: nothing external is repeated.
func (s *CRMBrowseService) revalidate(ctx context.Context, tenantID, conversationID uuid.UUID, company string) error {
	_, again, _, state, err := s.begin(ctx, tenantID, conversationID, company)
	if err != nil {
		return err
	}
	if state != BrowseStateOK || again != company {
		return ErrCompanyNotAllowed
	}
	return nil
}

// List returns one page of the company's tickets.
func (s *CRMBrowseService) List(ctx context.Context, tenantID, conversationID uuid.UUID, q BrowseQuery) (*BrowseResult, error) {
	return s.list(ctx, nil, tenantID, conversationID, q)
}

// ListShort is List with the database touched only in short sessions (see SessionRunner): the CRM is called with no connection held.
func (s *CRMBrowseService) ListShort(ctx context.Context, run SessionRunner, tenantID, conversationID uuid.UUID, q BrowseQuery) (*BrowseResult, error) {
	return s.list(ctx, run, tenantID, conversationID, q)
}

func (s *CRMBrowseService) list(ctx context.Context, run SessionRunner, tenantID, conversationID uuid.UUID, q BrowseQuery) (*BrowseResult, error) {
	codes, okScope := statusCodesFor(q.Scope)
	if !okScope {
		return nil, ErrInvalidBrowseScope
	}
	var (
		rt      *ports.TicketingRuntime
		company string
		linked  []ports.LinkedTicket
		state   string
	)
	if err := within(ctx, run, func(c context.Context) (err error) {
		rt, company, linked, state, err = s.begin(c, tenantID, conversationID, q.CompanyID)
		return err
	}); err != nil {
		return nil, err
	}
	out := &BrowseResult{State: state, Page: q.Page, PageSize: q.PageSize, Items: []BrowseRow{}}
	if state != BrowseStateOK {
		return out, nil
	}
	browser, ok := rt.TicketingConnector.(connectors.TicketBrowser)
	if !ok {
		return nil, ErrBrowseUnsupported
	}
	page, err := browser.BrowseTickets(ctx, connectors.BrowseFilter{CompanyID: company, StatusCodes: codes, Page: q.Page, PageSize: q.PageSize})
	if err != nil {
		out.State = stateOfError(err)
		log.Printf("crm browse: list unavailable (tenant=%s conversation=%s): %s", tenantID, conversationID, errorCode(err))
		return out, nil
	}
	if run != nil {
		if err := run(ctx, func(c context.Context) error { return s.revalidate(c, tenantID, conversationID, company) }); err != nil {
			return nil, err
		}
	}
	out.FetchedAt = time.Now().UTC()
	out.HasMore, out.Total = page.HasMore, page.Total
	out.Company = &CRMContextCompany{ExternalID: company, Source: "conversation"}
	mine := linkedSet(linked)
	needle := strings.ToLower(strings.TrimSpace(q.Text))
	for _, t := range page.Items {
		if needle != "" && !strings.Contains(strings.ToLower(t.Title), needle) && !strings.Contains(t.ExternalID, needle) {
			continue
		}
		out.Items = append(out.Items, BrowseRow{BrowsedTicket: t, Linked: mine[t.ExternalID], Active: isActiveStatus(t.StatusCode)})
	}
	return out, nil
}

// Detail returns one ticket and its timeline, only when it belongs to the selected company (otherwise ErrTicketNotInCompany: shown as not found).
func (s *CRMBrowseService) Detail(ctx context.Context, tenantID, conversationID uuid.UUID, companyID, externalTicketID string) (*DetailResult, error) {
	return s.detail(ctx, nil, tenantID, conversationID, companyID, externalTicketID)
}

// DetailShort is Detail with the database touched only in short sessions (see SessionRunner).
func (s *CRMBrowseService) DetailShort(ctx context.Context, run SessionRunner, tenantID, conversationID uuid.UUID, companyID, externalTicketID string) (*DetailResult, error) {
	return s.detail(ctx, run, tenantID, conversationID, companyID, externalTicketID)
}

func (s *CRMBrowseService) detail(ctx context.Context, run SessionRunner, tenantID, conversationID uuid.UUID, companyID, externalTicketID string) (*DetailResult, error) {
	var (
		rt      *ports.TicketingRuntime
		company string
		linked  []ports.LinkedTicket
		state   string
	)
	if err := within(ctx, run, func(c context.Context) (err error) {
		rt, company, linked, state, err = s.begin(c, tenantID, conversationID, companyID)
		return err
	}); err != nil {
		return nil, err
	}
	out := &DetailResult{State: state}
	if state != BrowseStateOK {
		return out, nil
	}
	browser, ok := rt.TicketingConnector.(connectors.TicketBrowser)
	if !ok {
		return nil, ErrBrowseUnsupported
	}
	d, err := browser.GetTicketDetail(ctx, externalTicketID)
	if err != nil {
		if connectors.TicketingErrorCodeOf(err) == connectors.TicketingNotFound {
			return nil, ErrTicketNotInCompany
		}
		out.State = stateOfError(err)
		log.Printf("crm browse: detail unavailable (tenant=%s conversation=%s): %s", tenantID, conversationID, errorCode(err))
		return out, nil
	}
	if d.CompanyID != company {
		return nil, ErrTicketNotInCompany
	}
	if run != nil {
		if err := run(ctx, func(c context.Context) error { return s.revalidate(c, tenantID, conversationID, company) }); err != nil {
			return nil, err
		}
	}
	out.Detail, out.FetchedAt = d, time.Now().UTC()
	out.CRMURL = ticketPageURL(rt.TicketingConnector, d.ExternalID)
	out.Linked = linkedSet(linked)[d.ExternalID]
	if f, ok := s.store.(interface {
		FindActiveByConversation(ctx context.Context, conversationID uuid.UUID) (*ticketsdomain.Ticket, error)
	}); ok {
		_ = within(ctx, run, func(c context.Context) error {
			if active, err := f.FindActiveByConversation(c, conversationID); err == nil && active != nil && active.ExternalTicketID != nil {
				out.Acts = *active.ExternalTicketID == d.ExternalID
			}
			return nil
		})
	}
	return out, nil
}

// ticketPageURL: the provider's page of the ticket when its connector can build one from configuration the tenant already holds; "" otherwise.
func ticketPageURL(c connectors.TicketingConnector, externalID string) string {
	if b, ok := c.(connectors.TicketURLBuilder); ok {
		if u, ok := b.TicketURL(externalID); ok {
			return u
		}
	}
	return ""
}
