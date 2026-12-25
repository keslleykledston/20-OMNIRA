package application

// The ERP/CRM central of a group (group-operations F6, ADR-0062 "Central ERP do grupo", P07). It adds ONLY what the ticket services did not have, and reuses them for every
// write: the effective capabilities of the company's adapter, the scoped list (company, group, subject), linking an EXISTING ERP ticket to a subject, and the preview +
// confirmation of a write (erp_central_write.go). Order of checks, the same in every operation: who is asking (the tenant is ALWAYS the TenantContext's) -> is the company's
// group_erp_central switch on -> is the conversation a group of this company -> the ticket key of the operation -> what the operation names (a demand of THIS conversation) ->
// the company of the group, read on the server (wa_groups.account_id -> its link on the company's connection), never from the request.

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	auditports "github.com/omnira/omnira/internal/audit/ports"
	"github.com/omnira/omnira/internal/platform/opsmetrics"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
	"github.com/omnira/omnira/internal/tool/connectors"
)

// Scopes of the list.
const (
	ERPScopeCompany = "company"
	ERPScopeGroup   = "group"
	ERPScopeSubject = "subject"
)

// Reasons of a capability that is not available (stable, for the screen).
const (
	ERPReasonEntitlementOff    = "entitlement_off"
	ERPReasonNoPermission      = "no_permission"
	ERPReasonNoIntegration     = "no_integration"
	ERPReasonCredentialInvalid = "credential_invalid"
	ERPReasonNoCompany         = "no_company"
	ERPReasonCompanyAmbiguous  = "company_ambiguous"
	ERPReasonNotSupported      = "not_supported_by_adapter"
	ERPReasonNotConfigured     = "not_configured"
	ERPReasonHubStatusDisabled = "hub_status_disabled"
	ERPReasonNotAGroup         = "not_a_group"
	ErrCodeCompanyUnresolved   = "erp_company_unresolved"
)

var (
	// ErrERPCentralDisabled: the company's group_erp_central switch is off.
	ErrERPCentralDisabled = errors.New("tickets: the ERP central is off for this company")
	// ErrNotAGroupConversation: the ERP central serves groups only.
	ErrNotAGroupConversation = errors.New("tickets: the ERP central serves group conversations only")
	// ErrInvalidCursor: the cursor is not one this server issued.
	ErrInvalidCursor = errors.New("tickets: invalid cursor")
	// ErrInvalidERPRequest: a malformed request (scope, ticket id, selection).
	ErrInvalidERPRequest = errors.New("tickets: invalid ERP central request")
	// ErrERPUnavailable: the ERP did not answer; nothing was changed.
	ErrERPUnavailable = errors.New("tickets: the ERP is unavailable")
)

// CompanyUnresolvedError: the group has no company, or more than one, on the company's ERP connection: the ERP stays closed for it (the conversation does not).
type CompanyUnresolvedError struct{ Reason string }

func (e *CompanyUnresolvedError) Error() string {
	return "tickets: the group's ERP company is not unambiguous (" + e.Reason + ")"
}

var erpOps = opsmetrics.NewCounter("omnira_group_erp_central_operations_total", "Group ERP central operations by operation and result", "op_result",
	"capabilities_ok", "list_ok", "list_cached", "list_unresolved", "list_unavailable", "list_refused",
	"link_ok", "link_replay", "link_refused", "link_conflict", "link_unavailable",
	"preview_ok", "preview_refused", "confirm_ok", "confirm_replay", "confirm_refused", "confirm_released")

// ERPOps reads the counter of an operation/result (tests).
func ERPOps(opResult string) uint64 { return erpOps.Value(opResult) }

// Audit actions of the ERP central (ids and counts only, never text).
const (
	ActionERPTicketLinked   auditdomain.AuditAction = "group.erp_ticket_linked"
	ActionERPWriteConfirmed auditdomain.AuditAction = "group.erp_write_confirmed"
)

// ERPCentralService is the ERP central. It borrows the browse service's collaborators (permissions, conversation authorizer, local reads and the tenant's runtime resolver):
// one resolver, one credential, no second way to reach the ERP.
type ERPCentralService struct {
	perms        ports.PermissionChecker
	conversation ports.ConversationAuthorizer
	local        ports.CRMContextStore
	runtime      ports.TicketingRuntimeResolver
	store        ports.ERPCentralStore
	followup     *AddExternalTicketFollowupService // nil: no media pipeline, so no attachments
	audit        auditports.AuditEventRepository
	now          func() time.Time
	cache        *erpListCache
	intentTTL    time.Duration
}

// NewERPCentralService builds the service on the collaborators of the browse service and, for the preview of files, the follow-up service (nil when the media pipeline is not
// wired: the preview then refuses attachments).
func NewERPCentralService(browse *CRMBrowseService, followup *AddExternalTicketFollowupService, store ports.ERPCentralStore, audit auditports.AuditEventRepository) *ERPCentralService {
	return &ERPCentralService{perms: browse.perms, conversation: browse.conversation, local: browse.store, runtime: browse.runtime, store: store, followup: followup, audit: audit,
		now: time.Now, cache: newERPListCache(20*time.Second, 256), intentTTL: 10 * time.Minute}
}

// WithClock injects the clock (tests).
func (s *ERPCentralService) WithClock(now func() time.Time) *ERPCentralService { s.now = now; return s }

// WithListCacheTTL sets the short cache of the company list (0 turns it off).
func (s *ERPCentralService) WithListCacheTTL(ttl time.Duration) *ERPCentralService {
	s.cache = newERPListCache(ttl, 256)
	return s
}

// WithIntentTTL sets how long a preview's confirmation lasts.
func (s *ERPCentralService) WithIntentTTL(ttl time.Duration) *ERPCentralService {
	s.intentTTL = ttl
	return s
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------- common doors

func (s *ERPCentralService) caller(ctx context.Context, tenantID uuid.UUID) (*tenancydomain.TenantContext, error) {
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tenantID == uuid.Nil || tc.TenantID != tenantID || tc.ActorID == uuid.Nil || !servesTickets(tc) {
		return nil, ErrForbidden
	}
	return tc, nil
}

// enter: the caller, the company's switch, the conversation is a group of this company.
func (s *ERPCentralService) enter(ctx context.Context, tenantID, conversationID uuid.UUID) (*tenancydomain.TenantContext, error) {
	tc, err := s.caller(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	on, err := s.store.Enabled(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if !on {
		return nil, ErrERPCentralDisabled
	}
	if err := s.requireGroup(ctx, conversationID); err != nil {
		return nil, err
	}
	return tc, nil
}

func (s *ERPCentralService) requireGroup(ctx context.Context, conversationID uuid.UUID) error {
	_, group, found, err := s.conversation.LoadAssignment(ctx, conversationID)
	if err != nil {
		return err
	}
	if !found {
		return ErrConversationNotFound
	}
	if !group {
		return ErrNotAGroupConversation
	}
	return nil
}

func (s *ERPCentralService) has(ctx context.Context, tc *tenancydomain.TenantContext, keys ...string) (bool, error) {
	for _, k := range keys {
		ok, err := s.perms.HasPermission(ctx, tc.ActorID, k)
		if err != nil {
			return false, err
		}
		if ok {
			return true, nil
		}
	}
	return false, nil
}

func (s *ERPCentralService) require(ctx context.Context, tc *tenancydomain.TenantContext, keys ...string) error {
	ok, err := s.has(ctx, tc, keys...)
	if err != nil {
		return err
	}
	if !ok {
		return ErrForbidden
	}
	return nil
}

// erpTarget is what the server resolved about the group's ERP: the runtime and the ONE company, or why there is none.
type erpTarget struct {
	rt         *ports.TicketingRuntime
	state      string // BrowseState*: ok, not_configured, credential_invalid
	company    string
	unresolved string // "", no_company, company_ambiguous
}

// resolve reads the runtime of the tenant and the company of the group. The company comes from OMNIRA's own link (wa_groups.account_id and its additional accounts, through
// the account's link on THIS connection); more than one is ambiguous and closes the ERP for the group: the agent classifies the group first.
func (s *ERPCentralService) resolve(ctx context.Context, tenantID, conversationID uuid.UUID) (*erpTarget, error) {
	rt, err := s.runtime.Resolve(ctx, tenantID)
	if err != nil {
		var re *ports.ResolutionError
		if errors.As(err, &re) {
			if re.Code == ports.ResolutionNoConfiguration {
				return &erpTarget{state: BrowseStateNotConfigured}, nil
			}
			return &erpTarget{state: BrowseStateCredentialError}, nil
		}
		return nil, err
	}
	cands, err := s.local.CompanyCandidates(ctx, conversationID, rt.ConnectionID)
	if err != nil {
		return nil, err
	}
	t := &erpTarget{rt: rt, state: BrowseStateOK}
	switch len(cands) {
	case 0:
		t.unresolved = ERPReasonNoCompany
	case 1:
		t.company = cands[0].ExternalID
	default:
		t.unresolved = ERPReasonCompanyAmbiguous
	}
	return t, nil
}

// needCompany: the target with one company, or the error that says why the ERP is closed for the group.
func needCompany(t *erpTarget) error {
	if t.unresolved != "" {
		return &CompanyUnresolvedError{Reason: t.unresolved}
	}
	return nil
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------- capabilities

// Capability is one operation and whether it is available to THIS caller for THIS group, with the reason when it is not.
type Capability struct {
	Enabled bool   `json:"enabled"`
	Reason  string `json:"reason,omitempty"`
}

// ERPCapabilities is what the company's adapter and the caller's permissions really allow, operation by operation.
type ERPCapabilities struct {
	List         Capability `json:"list"`
	Detail       Capability `json:"detail"`
	Create       Capability `json:"create"`
	LinkExisting Capability `json:"link_existing"`
	Comment      Capability `json:"comment"`
	Attach       Capability `json:"attach"`
	EditStatus   Capability `json:"edit_status"`
	EditFields   Capability `json:"edit_fields"`
	OpenInERP    Capability `json:"open_in_erp"`
}

// ERPCapabilitiesResult: the capabilities and the state of the group's company (resolved or why not).
type ERPCapabilitiesResult struct {
	Enabled       bool
	CompanyState  string // resolved | unresolved
	CompanyReason string
	Capabilities  ERPCapabilities
	ListScopes    map[string]Capability
	IntegrationOK bool
}

func off(reason string) Capability { return Capability{Reason: reason} }
func on() Capability               { return Capability{Enabled: true} }

func allOff(reason string) ERPCapabilities {
	c := off(reason)
	return ERPCapabilities{List: c, Detail: c, Create: c, LinkExisting: c, Comment: c, Attach: c, EditStatus: c, EditFields: off(ERPReasonNotSupported), OpenInERP: c}
}

// Capabilities derives the effective capabilities from the OPTIONAL interfaces the resolved connector really implements and from the caller's keys. An unavailable operation
// is explicit (enabled=false and why); the call never fails because of the integration (not configured, credential, no company are reasons, not errors). Switch off: everything
// disabled with entitlement_off, and nothing else is read.
func (s *ERPCentralService) Capabilities(ctx context.Context, tenantID, conversationID uuid.UUID) (*ERPCapabilitiesResult, error) {
	tc, err := s.caller(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	on0, err := s.store.Enabled(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if !on0 {
		return &ERPCapabilitiesResult{Enabled: false, CompanyState: "unresolved", CompanyReason: ERPReasonEntitlementOff, Capabilities: allOff(ERPReasonEntitlementOff),
			ListScopes: map[string]Capability{ERPScopeCompany: off(ERPReasonEntitlementOff), ERPScopeGroup: off(ERPReasonEntitlementOff), ERPScopeSubject: off(ERPReasonEntitlementOff)}}, nil
	}
	if err := s.requireGroup(ctx, conversationID); err != nil {
		return nil, err
	}
	canRead, err := s.has(ctx, tc, PermissionTicketRead, PermissionTicketCreate, PermissionTicketUpdate)
	if err != nil {
		return nil, err
	}
	canCreate, err := s.has(ctx, tc, PermissionTicketCreate)
	if err != nil {
		return nil, err
	}
	canUpdate, err := s.has(ctx, tc, PermissionTicketUpdate)
	if err != nil {
		return nil, err
	}
	target, err := s.resolve(ctx, tenantID, conversationID)
	if err != nil {
		return nil, err
	}
	res := &ERPCapabilitiesResult{Enabled: true, CompanyState: "resolved", IntegrationOK: target.state == BrowseStateOK}
	integration := ""
	switch target.state {
	case BrowseStateNotConfigured:
		integration = ERPReasonNoIntegration
	case BrowseStateCredentialError:
		integration = ERPReasonCredentialInvalid
	}
	if target.unresolved != "" {
		res.CompanyState, res.CompanyReason = "unresolved", target.unresolved
	} else if integration != "" {
		res.CompanyState, res.CompanyReason = "unresolved", integration
	}
	// reason gate: the first thing that closes an operation, in a fixed order (permission, integration, company)
	closed := func(permitted bool, needsCompany bool) string {
		switch {
		case !permitted:
			return ERPReasonNoPermission
		case integration != "":
			return integration
		case needsCompany && target.unresolved != "":
			return target.unresolved
		}
		return ""
	}
	var conn connectors.TicketingConnector
	if target.rt != nil {
		conn = target.rt.TicketingConnector
	}
	_, browses := conn.(connectors.TicketBrowser)
	_, notes := conn.(connectors.TicketNoter)
	_, uploads := conn.(connectors.TicketAttachmentUploader)
	gate := func(reason string, supported bool) Capability {
		switch {
		case reason != "":
			return off(reason)
		case !supported:
			return off(ERPReasonNotSupported)
		}
		return on()
	}
	c := &res.Capabilities
	c.Detail = gate(closed(canRead, true), browses)
	c.Create = gate(closed(canCreate, true), conn != nil)
	c.LinkExisting = gate(closed(canCreate, true), browses)
	c.Comment = gate(closed(canUpdate, true), notes)
	c.Attach = gate(closed(canUpdate, true), notes && uploads && s.followup != nil)
	c.EditStatus = gate(closed(canUpdate, true), conn != nil)
	if c.EditStatus.Enabled && tc.Source == tenancydomain.AccessSourceHubServe {
		if allowed, err := s.store.HubStatusAllowed(ctx, tenantID); err != nil {
			return nil, err
		} else if !allowed {
			c.EditStatus = off(ERPReasonHubStatusDisabled)
		}
	}
	c.EditFields = off(ERPReasonNotSupported) // the adapter has no operation that edits ERP fields other than the status: never offered
	switch {
	case integration != "":
		c.OpenInERP = off(integration)
	case !canRead:
		c.OpenInERP = off(ERPReasonNoPermission)
	default:
		if b, ok := conn.(connectors.TicketURLBuilder); !ok {
			c.OpenInERP = off(ERPReasonNotSupported)
		} else if _, built := b.TicketURL("0"); !built {
			c.OpenInERP = off(ERPReasonNotConfigured)
		} else {
			c.OpenInERP = on()
		}
	}
	// the list: the group and the subject scopes are OMNIRA's own data (always available to who may read tickets); the company scope needs the ERP
	company := gate(closed(canRead, true), browses)
	local := off(ERPReasonNoPermission)
	if canRead {
		local = on()
	}
	res.ListScopes = map[string]Capability{ERPScopeCompany: company, ERPScopeGroup: local, ERPScopeSubject: local}
	c.List = local
	if company.Enabled {
		c.List = company
	}
	erpOps.Inc("capabilities_ok")
	return res, nil
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------- list

// ERPListQuery is one list request. Scope and SubjectID name WHAT to list; the company is never a field of it.
type ERPListQuery struct {
	TenantID       uuid.UUID
	ConversationID uuid.UUID
	Scope          string
	SubjectID      *uuid.UUID
	Status         string // open (default) | history | all (company scope)
	Cursor         string
	PageSize       int
}

// ERPListedTicket is one row of the list.
type ERPListedTicket struct {
	ExternalID      string
	Title           string
	StatusCode      string
	StatusLabel     string
	Assignee        string
	UpdatedAt       time.Time
	Linked          bool       // tied to a demand of THIS conversation
	ServiceCaseID   *uuid.UUID // the demand it is tied to here
	LinkedElsewhere bool       // tied to a local ticket that is not this conversation's (the link would be refused); never says which
	OpenedByName    string
	// CRMURL is the ERP's own page of the ticket, only when the connector can build it from configuration the company already holds (the same function the ticket detail uses); "" otherwise.
	// Only the company scope resolves the connector: the group and subject scopes list OMNIRA's own rows and carry none.
	CRMURL string
}

// ERPListResult: State != ok means Items is empty and the reason is in State (the conversation never depends on the ERP).
type ERPListResult struct {
	Scope        string
	State        string
	CompanyID    string
	Items        []ERPListedTicket
	NextCursor   string
	HasMore      bool
	Total        int
	LastSyncedAt time.Time
	Cached       bool
}

func parseCursor(c string, prefix byte) (int, error) {
	if c == "" {
		return 0, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil || len(raw) < 2 || raw[0] != prefix {
		return 0, ErrInvalidCursor
	}
	n, err := strconv.Atoi(string(raw[1:]))
	if err != nil || n < 0 || n > 100000 {
		return 0, ErrInvalidCursor
	}
	return n, nil
}

func makeCursor(prefix byte, n int) string {
	return base64.RawURLEncoding.EncodeToString([]byte(string(prefix) + strconv.Itoa(n)))
}

func browseScopeOf(status string) (string, bool) {
	switch status {
	case "", "open":
		return BrowseScopeActive, true
	case "history":
		return BrowseScopeHistory, true
	case "all":
		return BrowseScopeAll, true
	}
	return "", false
}

// ListTickets lists the tickets in one of the three scopes. run, when not nil, makes every database touch a short session around the ERP call (see SessionRunner).
func (s *ERPCentralService) ListTickets(ctx context.Context, run SessionRunner, q ERPListQuery) (*ERPListResult, error) {
	scope := q.Scope
	if scope == "" {
		scope = ERPScopeCompany
	}
	if scope != ERPScopeCompany && scope != ERPScopeGroup && scope != ERPScopeSubject {
		erpOps.Inc("list_refused")
		return nil, ErrInvalidERPRequest
	}
	if scope == ERPScopeSubject && q.SubjectID == nil {
		erpOps.Inc("list_refused")
		return nil, ErrInvalidERPRequest
	}
	size := q.PageSize
	if size <= 0 {
		size = 20
	}
	if size > 50 {
		size = 50
	}
	if scope != ERPScopeCompany {
		return s.listLocal(ctx, run, q, scope, size)
	}
	return s.listCompany(ctx, run, q, size)
}

func (s *ERPCentralService) readKeys(ctx context.Context, tc *tenancydomain.TenantContext) error {
	return s.require(ctx, tc, PermissionTicketRead, PermissionTicketCreate, PermissionTicketUpdate)
}

func (s *ERPCentralService) listLocal(ctx context.Context, run SessionRunner, q ERPListQuery, scope string, size int) (*ERPListResult, error) {
	offset, err := parseCursor(q.Cursor, 'o')
	if err != nil {
		return nil, err
	}
	out := &ERPListResult{Scope: scope, State: BrowseStateOK, Items: []ERPListedTicket{}}
	err = within(ctx, run, func(c context.Context) error {
		tc, err := s.enter(c, q.TenantID, q.ConversationID)
		if err != nil {
			return err
		}
		if err := s.readKeys(c, tc); err != nil {
			return err
		}
		if scope == ERPScopeSubject {
			ok, err := s.store.CaseInConversation(c, q.TenantID, q.ConversationID, *q.SubjectID)
			if err != nil {
				return err
			}
			if !ok {
				return ports.ErrCaseNotInConversation
			}
		}
		linked, err := s.local.ConversationTickets(c, q.ConversationID, 500)
		if err != nil {
			return err
		}
		var rows []ports.LinkedTicket
		for _, l := range linked {
			if l.Ticket.ExternalTicketID == nil || strings.TrimSpace(*l.Ticket.ExternalTicketID) == "" || l.ServiceCaseID == nil {
				continue // not an ERP ticket of a demand: nothing to list
			}
			if scope == ERPScopeSubject && *l.ServiceCaseID != *q.SubjectID {
				continue
			}
			rows = append(rows, l)
		}
		out.Total = len(rows)
		if offset < len(rows) {
			end := offset + size
			if end < len(rows) {
				out.HasMore, out.NextCursor = true, makeCursor('o', end)
			} else {
				end = len(rows)
			}
			for _, l := range rows[offset:end] {
				t := l.Ticket
				out.Items = append(out.Items, ERPListedTicket{ExternalID: *t.ExternalTicketID, Title: t.Subject, StatusCode: derefOr(t.ExternalStatus, ""), StatusLabel: derefOr(t.ExternalStatusLabel, ""),
					UpdatedAt: t.UpdatedAt, Linked: true, ServiceCaseID: l.ServiceCaseID, OpenedByName: l.OpenedByName})
				if t.LastSyncedAt != nil && t.LastSyncedAt.After(out.LastSyncedAt) {
					out.LastSyncedAt = *t.LastSyncedAt
				}
			}
		}
		return nil
	})
	if err != nil {
		erpOps.Inc("list_refused")
		return nil, err
	}
	erpOps.Inc("list_ok")
	return out, nil
}

func (s *ERPCentralService) listCompany(ctx context.Context, run SessionRunner, q ERPListQuery, size int) (*ERPListResult, error) {
	scopeStatus, okStatus := browseScopeOf(q.Status)
	if !okStatus {
		erpOps.Inc("list_refused")
		return nil, ErrInvalidERPRequest
	}
	codes, _ := statusCodesFor(scopeStatus)
	pageIdx, err := parseCursor(q.Cursor, 'p')
	if err != nil {
		return nil, err
	}
	page := pageIdx + 1
	var (
		target *erpTarget
		tc     *tenancydomain.TenantContext
		linked []ports.LinkedTicket
	)
	if err := within(ctx, run, func(c context.Context) (err error) {
		if tc, err = s.enter(c, q.TenantID, q.ConversationID); err != nil {
			return err
		}
		if err = s.readKeys(c, tc); err != nil {
			return err
		}
		if target, err = s.resolve(c, q.TenantID, q.ConversationID); err != nil {
			return err
		}
		if target.state != BrowseStateOK {
			return nil
		}
		if err = needCompany(target); err != nil {
			return err
		}
		linked, err = s.local.ConversationTickets(c, q.ConversationID, 500)
		return err
	}); err != nil {
		var unresolved *CompanyUnresolvedError
		if errors.As(err, &unresolved) {
			erpOps.Inc("list_unresolved")
		} else {
			erpOps.Inc("list_refused")
		}
		return nil, err
	}
	out := &ERPListResult{Scope: ERPScopeCompany, State: target.state, Items: []ERPListedTicket{}}
	if target.state != BrowseStateOK {
		erpOps.Inc("list_unavailable")
		return out, nil
	}
	browser, ok := target.rt.TicketingConnector.(connectors.TicketBrowser)
	if !ok {
		erpOps.Inc("list_unavailable")
		return nil, ErrBrowseUnsupported
	}
	out.CompanyID = target.company
	// the short cache: the ERP's page of THIS company, scoped by tenant, company, who is asking (member or Hub agent) and what was asked. It never decides access: the doors
	// above ran before it and run again on every request.
	key := strings.Join([]string{q.TenantID.String(), target.company, string(tc.Source), scopeStatus, strconv.Itoa(page), strconv.Itoa(size)}, "|")
	pg, fetched, cached := s.cache.get(key, s.now())
	if !cached {
		got, err := browser.BrowseTickets(ctx, connectors.BrowseFilter{CompanyID: target.company, StatusCodes: codes, Page: page, PageSize: size})
		if err != nil {
			out.State = stateOfError(err)
			log.Printf("erp central: list unavailable (tenant=%s conversation=%s): %s", q.TenantID, q.ConversationID, errorCode(err))
			erpOps.Inc("list_unavailable")
			return out, nil
		}
		pg, fetched = got, s.now().UTC()
		s.cache.put(key, pg, fetched, s.now())
	}
	// revalidate after the wait: a key, a membership, a Hub grant or the link of the company revoked meanwhile gets nothing
	if run != nil {
		if err := run(ctx, func(c context.Context) error {
			if _, err := s.enter(c, q.TenantID, q.ConversationID); err != nil {
				return err
			}
			if err := s.readKeys(c, tc); err != nil {
				return err
			}
			again, err := s.resolve(c, q.TenantID, q.ConversationID)
			if err != nil {
				return err
			}
			if again.state != BrowseStateOK || again.company != target.company {
				return &CompanyUnresolvedError{Reason: ERPReasonNoCompany}
			}
			return nil
		}); err != nil {
			erpOps.Inc("list_refused")
			return nil, err
		}
	}
	here := map[string]*uuid.UUID{}
	for _, l := range linked {
		if l.Ticket.ExternalTicketID != nil {
			here[*l.Ticket.ExternalTicketID] = l.ServiceCaseID
		}
	}
	var unknown []string
	for _, t := range pg.Items {
		if _, mine := here[t.ExternalID]; !mine {
			unknown = append(unknown, t.ExternalID)
		}
	}
	elsewhere := map[string]bool{}
	if len(unknown) > 0 {
		_ = within(ctx, run, func(c context.Context) error {
			m, err := s.store.LinkedExternalIDs(c, target.rt.TicketingConnector.Name(), unknown)
			if err == nil {
				elsewhere = m
			}
			return nil // best effort: the link route is what refuses
		})
	}
	for _, t := range pg.Items {
		caseID, mine := here[t.ExternalID]
		out.Items = append(out.Items, ERPListedTicket{ExternalID: t.ExternalID, Title: t.Title, StatusCode: t.StatusCode, StatusLabel: t.StatusLabel, Assignee: t.Assignee,
			UpdatedAt: t.UpdatedAt, Linked: mine, ServiceCaseID: caseID, LinkedElsewhere: !mine && elsewhere[t.ExternalID],
			CRMURL: ticketPageURL(target.rt.TicketingConnector, t.ExternalID)})
	}
	out.HasMore, out.Total, out.LastSyncedAt, out.Cached = pg.HasMore, pg.Total, fetched, cached
	if pg.HasMore {
		out.NextCursor = makeCursor('p', page)
	}
	if cached {
		erpOps.Inc("list_cached")
	} else {
		erpOps.Inc("list_ok")
	}
	return out, nil
}

// erpListCache is a small in-process TTL cache of ERP list pages. It is a convenience (the ERP is the source of the data, OMNIRA's tables of the links): empty after a
// restart, bounded, and never consulted before the authorization of the request.
type erpListCache struct {
	mu   sync.Mutex
	ttl  time.Duration
	max  int
	data map[string]erpCacheEntry
}

type erpCacheEntry struct {
	page    *connectors.BrowsePage
	fetched time.Time
	expires time.Time
}

func newERPListCache(ttl time.Duration, max int) *erpListCache {
	return &erpListCache{ttl: ttl, max: max, data: map[string]erpCacheEntry{}}
}

func (c *erpListCache) get(key string, now time.Time) (*connectors.BrowsePage, time.Time, bool) {
	if c == nil || c.ttl <= 0 {
		return nil, time.Time{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.data[key]
	if !ok || !now.Before(e.expires) {
		delete(c.data, key)
		return nil, time.Time{}, false
	}
	return e.page, e.fetched, true
}

func (c *erpListCache) put(key string, page *connectors.BrowsePage, fetched, now time.Time) {
	if c == nil || c.ttl <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.data) >= c.max {
		for k, e := range c.data {
			if !now.Before(e.expires) {
				delete(c.data, k)
			}
		}
		for k := range c.data {
			if len(c.data) < c.max {
				break
			}
			delete(c.data, k)
		}
	}
	c.data[key] = erpCacheEntry{page: page, fetched: fetched, expires: now.Add(c.ttl)}
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------- link an existing ticket

var erpTicketIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

// ERPLinkCommand: the demand and the ERP ticket the person picked. The company is NOT here: the server reads it.
type ERPLinkCommand struct {
	TenantID         uuid.UUID
	ConversationID   uuid.UUID
	CaseID           uuid.UUID
	ExternalTicketID string
}

// ERPLinkResult: the link as recorded.
type ERPLinkResult struct {
	Replayed         bool
	LocalTicketID    uuid.UUID
	ServiceCaseID    uuid.UUID
	Provider         string
	ExternalTicketID string
	StatusCode       string
	StatusLabel      string
}

// LinkExisting ties an EXISTING ERP ticket to a demand of the group, without creating anything in the ERP. The server reads the ticket from the ERP and refuses it unless it
// belongs to the company of the group (the id may have come from the screen: it is only a name); one ticket per demand, one demand per ticket; idempotent; audited.
// A ticket of another company is refused as "not found" without a word about it.
func (s *ERPCentralService) LinkExisting(ctx context.Context, run SessionRunner, cmd ERPLinkCommand) (*ERPLinkResult, error) {
	ext := strings.TrimSpace(cmd.ExternalTicketID)
	if cmd.CaseID == uuid.Nil || !erpTicketIDPattern.MatchString(ext) {
		erpOps.Inc("link_refused")
		return nil, ErrInvalidERPRequest
	}
	var (
		target   *erpTarget
		replay   *ERPLinkResult
		provider string
	)
	phaseA := func(c context.Context) error {
		tc, err := s.enter(c, cmd.TenantID, cmd.ConversationID)
		if err != nil {
			return err
		}
		if err := s.require(c, tc, PermissionTicketCreate); err != nil {
			return err
		}
		if err := authorizeConversationActor(c, s.perms, s.conversation, cmd.ConversationID, tc.ActorID); err != nil {
			return err
		}
		ok, err := s.store.CaseInConversation(c, cmd.TenantID, cmd.ConversationID, cmd.CaseID)
		if err != nil {
			return err
		}
		if !ok {
			return ports.ErrCaseNotInConversation
		}
		if target, err = s.resolve(c, cmd.TenantID, cmd.ConversationID); err != nil {
			return err
		}
		if target.state != BrowseStateOK {
			return nil
		}
		if err := needCompany(target); err != nil {
			return err
		}
		provider = target.rt.TicketingConnector.Name()
		// one ticket per demand: a demand that already carries THIS ticket answers as it stands; another one is a conflict, decided before the ERP is asked
		existing, err := s.store.TicketOfCase(c, cmd.TenantID, cmd.CaseID)
		if err != nil {
			return err
		}
		if existing != nil && existing.ExternalTicketID != nil && strings.TrimSpace(*existing.ExternalTicketID) != "" {
			if *existing.ExternalTicketID != ext || existing.Provider == nil || *existing.Provider != provider {
				return ports.ErrCaseHasOtherTicket
			}
			replay = &ERPLinkResult{Replayed: true, LocalTicketID: existing.ID, ServiceCaseID: cmd.CaseID, Provider: provider, ExternalTicketID: ext,
				StatusCode: derefOr(existing.ExternalStatus, ""), StatusLabel: derefOr(existing.ExternalStatusLabel, "")}
		}
		return nil
	}
	if err := within(ctx, run, phaseA); err != nil {
		erpOps.Inc(linkMetricOf(err))
		return nil, err
	}
	if target.state != BrowseStateOK {
		erpOps.Inc("link_unavailable")
		return nil, &ports.ResolutionError{Code: ports.ResolutionNoConfiguration, Message: "the ERP is not configured for this company"}
	}
	if replay != nil {
		erpOps.Inc("link_replay")
		return replay, nil
	}
	browser, ok := target.rt.TicketingConnector.(connectors.TicketBrowser)
	if !ok {
		erpOps.Inc("link_refused")
		return nil, ErrBrowseUnsupported
	}
	d, err := browser.GetTicketDetail(ctx, ext)
	if err != nil {
		if connectors.TicketingErrorCodeOf(err) == connectors.TicketingNotFound {
			erpOps.Inc("link_refused")
			return nil, ErrTicketNotInCompany
		}
		log.Printf("erp central: link read unavailable (tenant=%s conversation=%s): %s", cmd.TenantID, cmd.ConversationID, errorCode(err))
		erpOps.Inc("link_unavailable")
		return nil, ErrERPUnavailable
	}
	if d == nil || d.ExternalID != ext || d.CompanyID == "" || d.CompanyID != target.company {
		erpOps.Inc("link_refused")
		return nil, ErrTicketNotInCompany // the same answer as a ticket that does not exist: nothing about the other company's ticket leaves
	}
	var result *ERPLinkResult
	phaseC := func(c context.Context) error {
		tc, err := s.enter(c, cmd.TenantID, cmd.ConversationID)
		if err != nil {
			return err
		}
		if err := s.require(c, tc, PermissionTicketCreate); err != nil {
			return err
		}
		again, err := s.resolve(c, cmd.TenantID, cmd.ConversationID)
		if err != nil {
			return err
		}
		if again.state != BrowseStateOK || again.company != target.company {
			return &CompanyUnresolvedError{Reason: ERPReasonNoCompany}
		}
		subject := strings.TrimSpace(d.Title)
		if subject == "" {
			subject = "Chamado " + ext
		}
		replayed, local, err := s.store.LinkExisting(c, cmd.ConversationID, cmd.CaseID, subject, provider, ext, d.StatusCode, d.StatusLabel)
		if err != nil {
			return err
		}
		result = &ERPLinkResult{Replayed: replayed, LocalTicketID: local.ID, ServiceCaseID: cmd.CaseID, Provider: provider, ExternalTicketID: ext, StatusCode: d.StatusCode, StatusLabel: d.StatusLabel}
		s.record(c, tc, ActionERPTicketLinked, cmd.ConversationID, func(ev *auditdomain.AuditEvent) {
			ev.SetMetadata("service_case_id", cmd.CaseID.String())
			ev.SetMetadata("external_ticket_id", ext)
			ev.SetMetadata("replayed", strconv.FormatBool(replayed))
		})
		return nil
	}
	if err := within(ctx, run, phaseC); err != nil {
		erpOps.Inc(linkMetricOf(err))
		return nil, err
	}
	if result.Replayed {
		erpOps.Inc("link_replay")
	} else {
		erpOps.Inc("link_ok")
	}
	return result, nil
}

func linkMetricOf(err error) string {
	if errors.Is(err, ports.ErrCaseHasOtherTicket) || errors.Is(err, ports.ErrTicketLinkedElsewhere) {
		return "link_conflict"
	}
	return "link_refused"
}

// record audits an ERP central action (the real person, ids and counts only; never a text). A failure to audit is logged, never hidden behind a success of the ERP.
func (s *ERPCentralService) record(ctx context.Context, tc *tenancydomain.TenantContext, action auditdomain.AuditAction, conversation uuid.UUID, set func(ev *auditdomain.AuditEvent)) {
	if s.audit == nil {
		return
	}
	ev, err := auditdomain.NewAuditEvent(tc.TenantID, tc.ActorID, action, auditdomain.ResourceConversation, conversation, auditdomain.OutcomeSuccess, uuid.Nil)
	if err != nil {
		log.Printf("erp central: audit event: %v", err)
		return
	}
	if set != nil {
		set(ev)
	}
	if err := s.audit.Store(ctx, ev); err != nil {
		log.Printf("erp central: audit store: %v", err)
	}
}

var _ = fmt.Sprintf
