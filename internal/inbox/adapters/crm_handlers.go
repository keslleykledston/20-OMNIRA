package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	crmevidenceports "github.com/omnira/omnira/internal/crmevidence/ports"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
	ticketsports "github.com/omnira/omnira/internal/tickets/ports"
	"github.com/omnira/omnira/internal/tool/connectors"
)

// CRMTicketRequest — payload para criar/atualizar ticket
type CRMTicketRequest struct {
	Subject string `json:"subject"`
	Status  string `json:"status,omitempty"`
}

// CRMTicketResponse — resposta de ticket
type CRMTicketResponse struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	Subject   string `json:"subject"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

// CRMHandlers — handlers para CRM
type CRMHandlers struct {
	dbPool *pgxpool.Pool
	crm    connectors.CRMConnector
	// companyDirectoryResolver is the tenant-scoped K3G runtime resolver
	// (PRODUCT.7B1A). Reuses PRODUCT.6-L's ticketsports.TicketingRuntimeResolver
	// exactly as-is. Used ONLY by ListCompanies today: CreateActivity does
	// NOT use it (PRODUCT.7B1B security correction — see CreateActivity's
	// containment comment: CompanyDirectory membership is not sufficient
	// authorization for an external write). Replaces the confirmed
	// PRODUCT.7B P0: a single globally-bootstrapped k3gClient shared by
	// every tenant — fully retired, no remaining usage in this file.
	companyDirectoryResolver ticketsports.TicketingRuntimeResolver
	// activityConversations loads the canonical, tenant-scoped conversation
	// facts CreateActivity needs (PRODUCT.7B1B): who it is assigned to
	// (authorization) and its persisted crm_contact_id. CreateActivity is
	// currently CONTAINED (never calls a provider) — see its doc comment —
	// but authorization and the crm_contact_id precondition are still real,
	// enforced checks, never req.ContactID (which no longer exists in the
	// request contract).
	activityConversations activityConversationReader
	// activityPermissions checks conversation.manage for CreateActivity's
	// "assignee or conversation.manage" authorization (PRODUCT.7B1B) — the
	// same primitive CreateExternalTicket/Send already use. This route
	// previously had NO authorization beyond "authenticated".
	activityPermissions ticketsports.PermissionChecker
	// externalTicketService is the real, tenant-scoped external ticket
	// creation path (PRODUCT.6-M). Nil until server.go wires it — the
	// canonical runtime composition root, never a handler-built service
	// graph.
	externalTicketService externalTicketCreator
	// openNotice, when wired, tells the customer in the conversation that the ticket was opened and under which number.
	// Nil is a valid state (feature off): the ticket flow is then exactly what it was.
	openNotice ticketOpenNotifier
	// delegatedOpenNotice is the same notice for a Hub agent attending the instance: it goes out through the Hub's own write path, never the member sender.
	delegatedOpenNotice ticketOpenNotifier
	// readTicketService is the real, conversation-scoped, LOCAL-ONLY
	// ticket read path (PRODUCT.6-O1). Nil until server.go wires it.
	readTicketService conversationTicketReader
	// refreshTicketService is the real, conversation-scoped, EXPLICIT
	// provider projection refresh path (PRODUCT.6-O1R). Nil until
	// server.go wires it.
	refreshTicketService ticketProjectionRefresher
	// updateExternalTicketStatusService is the real, conversation-scoped,
	// EXTERNAL STATUS MUTATION path (PRODUCT.6-O2B3). Nil until server.go
	// wires it.
	updateExternalTicketStatusService externalTicketStatusMutator
	// addTicketNoteService registers a note on the conversation's CRM ticket (crm_handlers_ticket_note.go). Nil until wired.
	addTicketNoteService externalTicketNoter
	// addTicketFollowupService is the follow-up WITH FILES (crm_handlers_ticket_followup.go). Nil until wired.
	addTicketFollowupService externalTicketFollowup
	// conversationContacts derives contact_id from a conversation, server-
	// side, for the PRODUCT.7B2B post-success evidence hook. Nil is a
	// valid runtime state: the hook simply skips (best-effort, never fails
	// the ticket response) when unwired.
	conversationContacts conversationContactReader
	// evidenceStore persists durable Contact<->Company evidence
	// (PRODUCT.7B2B) after a successful CreateExternalTicket call. Never
	// consulted for authorization; never able to influence the ticket
	// Result/HTTP response — see CreateTicket's best-effort hook.
	evidenceStore crmevidenceports.EvidenceStore
	crmContext    crmContextReader
	crmBrowse     crmBrowser
}

// NewCRMHandlers — cria novo CRM handler.
//
// PRODUCT.6-B: no ticketing connector is installed here. There is no
// tenant-scoped ERP ticket-provider resolution/configuration model yet
// (IXCConnector implements the real interface but is intentionally left
// unwired — see docs/adr/... future ERP ticket projection ADR). Until a
// real per-tenant connector exists, every ticket CRUD request must fail
// explicitly rather than silently succeed against an in-memory fake —
// see ticketingUnavailable / errTicketingNotConfigured below.
func NewCRMHandlers(dbPool *pgxpool.Pool) *CRMHandlers {
	return &CRMHandlers{dbPool: dbPool}
}

// SetCRMConnector — test-only injection point. Canonical runtime
// composition (server.go) must never call this: a mock/fake ticketing
// connector must not become product runtime authority (PRODUCT.6-B).
func (h *CRMHandlers) SetCRMConnector(crm connectors.CRMConnector) {
	h.crm = crm
}

// SetCompanyDirectoryResolver wires the tenant-scoped K3G runtime resolver
// ListCompanies uses (PRODUCT.7B1A). CreateActivity does NOT use this —
// see its containment comment (PRODUCT.7B1B). Canonical runtime
// composition (server.go/main.go) passes the SAME
// *ticketsadapters.K3GTicketingRuntimeResolver instance already
// constructed for ticketing (REUSE, not a second resolver/credential);
// tests may inject a fake satisfying ticketsports.TicketingRuntimeResolver.
func (h *CRMHandlers) SetCompanyDirectoryResolver(resolver ticketsports.TicketingRuntimeResolver) {
	h.companyDirectoryResolver = resolver
}

// SetActivityConversationReader wires the canonical, tenant-scoped
// conversation reader CreateActivity uses to derive crm_contact_id and
// check assignment (PRODUCT.7B1B). Canonical runtime composition
// (server.go/main.go) passes a *PostgresActivityConversations; tests may
// inject a fake satisfying activityConversationReader.
func (h *CRMHandlers) SetActivityConversationReader(reader activityConversationReader) {
	h.activityConversations = reader
}

// SetActivityPermissionChecker wires CreateActivity's conversation.manage
// check (PRODUCT.7B1B). Canonical runtime composition (server.go/main.go)
// passes the SAME channeladapters.PostgresPermissionChecker instance
// already used by ticketing/messaging (REUSE, not a new permission
// primitive); tests may inject a fake satisfying
// ticketsports.PermissionChecker.
func (h *CRMHandlers) SetActivityPermissionChecker(checker ticketsports.PermissionChecker) {
	h.activityPermissions = checker
}

// SetConversationContactReader wires the server-side contact_id derivation
// CreateTicket's post-success evidence hook uses (PRODUCT.7B2B). Canonical
// runtime composition (server.go/main.go) passes a
// *PostgresConversationContacts; tests may inject a fake satisfying
// conversationContactReader.
func (h *CRMHandlers) SetConversationContactReader(reader conversationContactReader) {
	h.conversationContacts = reader
}

// SetEvidenceStore wires the durable Contact<->Company evidence writer
// CreateTicket's post-success hook uses (PRODUCT.7B2B). Canonical runtime
// composition (server.go/main.go) passes a
// *crmevidenceadapters.PostgresEvidenceStore; tests may inject a fake
// satisfying crmevidenceports.EvidenceStore. Nil is a valid runtime state
// (the hook simply skips, best-effort).
func (h *CRMHandlers) SetEvidenceStore(store crmevidenceports.EvidenceStore) {
	h.evidenceStore = store
}

// SetExternalTicketService wires the real CreateExternalTicket application
// service (PRODUCT.6-M). Canonical runtime composition (server.go/main.go)
// calls this with a Postgres/K3G-backed *ticketsapplication.Service; tests
// may inject a fake satisfying externalTicketCreator.
func (h *CRMHandlers) SetExternalTicketService(svc externalTicketCreator) {
	h.externalTicketService = svc
}

// ticketOpenNotifier queues the "your ticket was opened" message for the customer. It must be safe to call twice for the
// same ticket (the key is derived from localTicketID) and must never be able to change the ticket's own outcome.
type ticketOpenNotifier interface {
	NotifyTicketOpened(ctx context.Context, conversationID, localTicketID uuid.UUID, ticketNumber string) error
}

// SetTicketOpenNotifier wires the customer notice sent after an external ticket is opened. Nil turns it off.
func (h *CRMHandlers) SetTicketOpenNotifier(n ticketOpenNotifier) {
	h.openNotice = n
}

// SetDelegatedTicketOpenNotifier wires the notice for a Hub agent attending the instance (ADR-0040 phase 04b). Nil: the agent's tickets send no notice.
func (h *CRMHandlers) SetDelegatedTicketOpenNotifier(n ticketOpenNotifier) {
	h.delegatedOpenNotice = n
}

// SetReadTicketService wires the real, conversation-scoped ticket read
// path (PRODUCT.6-O1). Canonical runtime composition (server.go/main.go)
// calls this with a Postgres-backed
// *ticketsapplication.ReadConversationTicketService; tests may inject a
// fake satisfying conversationTicketReader.
func (h *CRMHandlers) SetReadTicketService(svc conversationTicketReader) {
	h.readTicketService = svc
}

// SetRefreshTicketService wires the real, conversation-scoped provider
// projection refresh path (PRODUCT.6-O1R). Canonical runtime composition
// (server.go/main.go) calls this with a Postgres/K3G-backed
// *ticketsapplication.RefreshTicketProjectionService; tests may inject a
// fake satisfying ticketProjectionRefresher.
func (h *CRMHandlers) SetRefreshTicketService(svc ticketProjectionRefresher) {
	h.refreshTicketService = svc
}

// updateExternalTicketStatusService wires the real UpdateExternalTicketStatus application
// service (PRODUCT.6-O2B3). Canonical runtime composition (server.go/main.go)
// calls this with a Postgres/K3G-backed *ticketsapplication.UpdateExternalTicketStatusService;
// tests may inject a fake.
func (h *CRMHandlers) SetUpdateExternalTicketStatusService(svc externalTicketStatusMutator) {
	h.updateExternalTicketStatusService = svc
}

// externalTicketStatusMutator is the seam PRODUCT.6-O2B3's UpdateTicketStatus
// calls through — narrow on purpose so HTTP tests can inject a fake
// without a real Postgres-backed application service.
// *ticketsapplication.UpdateExternalTicketStatusService satisfies this.
type externalTicketStatusMutator interface {
	UpdateExternalTicketStatus(ctx context.Context, cmd ticketsapplication.UpdateExternalTicketStatusCommand) (*ticketsapplication.StatusResult, error)
}

// ticketingUnavailable writes the canonical response for "no real ERP
// ticketing connector is configured for this tenant" — 503, matching the
// exact convention already used by the frontend for the same class of
// problem (web/src/lib/integrations.ts: "Integração indisponível: o
// servidor não está configurado para este provedor."). Never a fake
// 200/201, never a fallback to local-only storage.
func ticketingUnavailable(w http.ResponseWriter) {
	http.Error(w, "ticketing integration not configured for this tenant", http.StatusServiceUnavailable)
}

// conversationTicketReader is the seam PRODUCT.6-O1's GetCurrentTicket
// calls through — narrow on purpose so HTTP tests can inject a fake
// without a real Postgres-backed application service.
// *ticketsapplication.ReadConversationTicketService satisfies this without
// any adapter.
type conversationTicketReader interface {
	ReadConversationTicket(ctx context.Context, cmd ticketsapplication.ReadConversationTicketCommand) (*ticketsapplication.TicketReadResult, error)
}

// conversationTicketResponse is the provider-neutral read shape
// (PRODUCT.6-O1 section 5) — no raw K3G payload, no credential/Bearer
// identity, no K3G-specific field names. Nullable fields are simply
// omitted (empty string / absent) when Linked is false.
type conversationTicketResponse struct {
	LocalTicketID       uuid.UUID  `json:"local_ticket_id"`
	Linked              bool       `json:"linked"`
	Provider            string     `json:"provider,omitempty"`
	ExternalTicketID    string     `json:"external_ticket_id,omitempty"`
	ExternalStatus      string     `json:"external_status,omitempty"`
	ExternalStatusLabel string     `json:"external_status_label,omitempty"`
	SyncStatus          string     `json:"sync_status,omitempty"`
	LastSyncedAt        *time.Time `json:"last_synced_at,omitempty"`
}

// GetCurrentTicket — PRODUCT.6-O1: the real, conversation-scoped, LOCAL-ONLY
// ticket read. Authorized by conversation ownership (assignee or
// conversation.manage — the same primitive CreateExternalTicket uses),
// NEVER by tenant-wide ticket.read (PRODUCT.6-F: that permission stays
// reserved for the tenant-wide list/export surface, internal/tickets/
// adapters.Handler). Never calls the provider — a K3G outage or missing
// tenant configuration has no effect on this route (PRODUCT.6-O0 section 2:
// READ STRATEGY = LOCAL + EXPLICIT REFRESH; refresh is PRODUCT.6-O1R).
// Gated on h.readTicketService, never the legacy h.crm connector (which
// still gates the separately-contained GET-by-ticket-id/UPDATE/CLOSE
// routes below).
// GET /api/v1/tenants/{tenantId}/conversations/{conversationId}/ticket
func (h *CRMHandlers) GetCurrentTicket(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := authn.FromContext(ctx); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h.readTicketService == nil {
		ticketingUnavailable(w)
		return
	}

	tenantID, convID := r.PathValue("tenant_id"), r.PathValue("conversation_id")
	if tenantID == "" || convID == "" {
		http.Error(w, "missing tenant or conversation ID", http.StatusBadRequest)
		return
	}
	tid, err := uuid.Parse(tenantID)
	if err != nil {
		http.Error(w, "invalid tenant ID", http.StatusBadRequest)
		return
	}
	cid, err := uuid.Parse(convID)
	if err != nil {
		http.Error(w, "invalid conversation ID", http.StatusBadRequest)
		return
	}
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.ActorID == uuid.Nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	result, err := h.readTicketService.ReadConversationTicket(ctx, ticketsapplication.ReadConversationTicketCommand{
		TenantID: tid, ConversationID: cid, ActorUserID: tc.ActorID,
	})
	if err != nil {
		failReadConversationTicket(w, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(conversationTicketResponse{
		LocalTicketID: result.LocalTicketID, Linked: result.Linked, Provider: result.Provider,
		ExternalTicketID: result.ExternalTicketID, ExternalStatus: result.ExternalStatus,
		ExternalStatusLabel: result.ExternalStatusLabel, SyncStatus: result.SyncStatus, LastSyncedAt: result.LastSyncedAt,
	})
}

// failReadConversationTicket maps ReadConversationTicket's application
// errors to HTTP — reusing the exact same authorization error identifiers
// CreateExternalTicket already defines (ErrForbidden, ErrConversationNotFound,
// ErrUnassigned, ErrNotAssignedToYou), since conversation-scoped
// authorization is one concept shared by both routes.
func failReadConversationTicket(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ticketsapplication.ErrForbidden), errors.Is(err, ticketsapplication.ErrUnassigned), errors.Is(err, ticketsapplication.ErrNotAssignedToYou):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, ticketsapplication.ErrConversationNotFound), errors.Is(err, ticketsapplication.ErrNoActiveTicket):
		http.Error(w, "no active ticket for this conversation", http.StatusNotFound)
	case errors.Is(err, ticketsapplication.ErrInconsistentExternalLink):
		http.Error(w, "ticket has inconsistent external linkage and requires reconciliation", http.StatusConflict)
	default:
		log.Printf("tickets read conversation ticket: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// ticketProjectionRefresher is the seam PRODUCT.6-O1R's RefreshTicket route
// calls through — narrow on purpose so HTTP tests can inject a fake without
// a real Postgres/K3G-backed application service.
// *ticketsapplication.RefreshTicketProjectionService satisfies this without
// any adapter.
type ticketProjectionRefresher interface {
	RefreshTicketProjection(ctx context.Context, cmd ticketsapplication.RefreshTicketProjectionCommand) (*ticketsapplication.TicketReadResult, error)
}

// ticketProjectionRefresherShort is the refresh service's variant that touches the database only in short sessions (CP.09 R9).
type ticketProjectionRefresherShort interface {
	RefreshTicketProjectionShort(ctx context.Context, run ticketsapplication.SessionRunner, cmd ticketsapplication.RefreshTicketProjectionCommand) (*ticketsapplication.TicketReadResult, error)
}

// RefreshTicket — PRODUCT.6-O1R: the real, conversation-scoped, EXPLICIT
// provider projection refresh. Authorized identically to CreateTicket
// (ticket.create + conversation ownership) — never tenant-wide ticket.read.
// Makes exactly one outbound TicketingConnector.GetTicket call and writes
// only provider-owned projection metadata; never creates, updates, or
// closes an external ticket, and never establishes a new link. A command,
// not a read — POST, never GET.
// POST /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/ticket/refresh
func (h *CRMHandlers) RefreshTicket(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := authn.FromContext(ctx); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h.refreshTicketService == nil {
		ticketingUnavailable(w)
		return
	}

	tenantID, convID := r.PathValue("tenant_id"), r.PathValue("conversation_id")
	if tenantID == "" || convID == "" {
		http.Error(w, "missing tenant or conversation ID", http.StatusBadRequest)
		return
	}
	tid, err := uuid.Parse(tenantID)
	if err != nil {
		http.Error(w, "invalid tenant ID", http.StatusBadRequest)
		return
	}
	cid, err := uuid.Parse(convID)
	if err != nil {
		http.Error(w, "invalid conversation ID", http.StatusBadRequest)
		return
	}
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.ActorID == uuid.Nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	cmd := ticketsapplication.RefreshTicketProjectionCommand{TenantID: tid, ConversationID: cid, ActorUserID: tc.ActorID}
	var result *ticketsapplication.TicketReadResult
	if short, isShort := h.refreshTicketService.(ticketProjectionRefresherShort); isShort {
		// CP.09 R9: authorize + load in one short session, the CRM with NO connection held, then a new short session re-authorizes and writes the projection;
		// the answer below is written only after that session committed
		run, ok := h.releaseToShortSessions(w, r)
		if !ok {
			return
		}
		result, err = short.RefreshTicketProjectionShort(ctx, run, cmd)
	} else {
		result, err = h.refreshTicketService.RefreshTicketProjection(ctx, cmd)
	}
	if err != nil {
		failRefreshTicketProjection(w, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(conversationTicketResponse{
		LocalTicketID: result.LocalTicketID, Linked: result.Linked, Provider: result.Provider,
		ExternalTicketID: result.ExternalTicketID, ExternalStatus: result.ExternalStatus,
		ExternalStatusLabel: result.ExternalStatusLabel, SyncStatus: result.SyncStatus, LastSyncedAt: result.LastSyncedAt,
	})
}

// failRefreshTicketProjection maps RefreshTicketProjection's application
// errors to HTTP. No branch here ever implies CREATE is a valid recovery —
// every error either fails closed (409/403/404/503) or is an ordinary
// input problem (400).
func failRefreshTicketProjection(w http.ResponseWriter, err error) {
	var resErr *ticketsports.ResolutionError
	switch {
	case errors.As(err, &resErr):
		// PRODUCT.6-L: no/ambiguous/invalid tenant ticketing configuration.
		ticketingUnavailable(w)
	case errors.Is(err, tenancyadapters.ErrServeDenied):
		// a Hub grant revoked while the CRM answered: nothing was written, nothing is returned
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, ticketsapplication.ErrActiveTicketChanged):
		http.Error(w, "the active ticket changed while it was being refreshed", http.StatusConflict)
	case errors.Is(err, ticketsapplication.ErrForbidden), errors.Is(err, ticketsapplication.ErrNotAssignedToYou):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, ticketsapplication.ErrConversationNotFound), errors.Is(err, ticketsapplication.ErrNoActiveTicket):
		http.Error(w, "no active ticket for this conversation", http.StatusNotFound)
	case errors.Is(err, ticketsapplication.ErrUnassigned):
		http.Error(w, "conversation must be assigned before its ticket can be refreshed", http.StatusConflict)
	case errors.Is(err, ticketsapplication.ErrTicketNotLinked):
		// Active local ticket exists but has no external link yet — refresh
		// is a freshness operation on an EXISTING link, never a path to
		// CREATE one.
		http.Error(w, "active ticket is not linked to an external ticket", http.StatusConflict)
	case errors.Is(err, ticketsapplication.ErrInconsistentExternalLink), errors.Is(err, ticketsapplication.ErrProviderMismatch),
		errors.Is(err, ticketsapplication.ErrExternalTicketNotFound), errors.Is(err, ticketsapplication.ErrExternalIDMismatch):
		http.Error(w, "ticket requires reconciliation before it can be refreshed", http.StatusConflict)
	case errors.Is(err, ticketsapplication.ErrProviderUnavailable):
		http.Error(w, "ticketing provider unavailable", http.StatusServiceUnavailable)
	default:
		log.Printf("tickets refresh projection: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// externalTicketStatusShort is the optional second door of the status service (CP.09 R9): the same change with no transaction held while the CRM answers.
// *ticketsapplication.UpdateExternalTicketStatusService satisfies it; a fake that does not keeps the old, in-transaction call.
type externalTicketStatusShort interface {
	UpdateExternalTicketStatusShort(ctx context.Context, act ticketsapplication.SessionRunner, settle ticketsapplication.SettleRunner, cmd ticketsapplication.UpdateExternalTicketStatusCommand) (*ticketsapplication.StatusResult, error)
}

// externalTicketCreatorShort is the same for the create service (two external calls: the company list and CreateTicket).
type externalTicketCreatorShort interface {
	CreateExternalTicketShort(ctx context.Context, act ticketsapplication.SessionRunner, settle ticketsapplication.SettleRunner, cmd ticketsapplication.CreateExternalTicketCommand, after func(ctx context.Context, res *ticketsapplication.Result)) (*ticketsapplication.Result, error)
}

// updateTicketStatusRequest — PRODUCT.6-O2B3 external status mutation body
type updateTicketStatusRequest struct {
	TargetStatus string `json:"target_status"`
	// ServiceCaseID (optional): the demand whose ticket is meant; without it, the conversation's active ticket.
	ServiceCaseID *uuid.UUID `json:"service_case_id"`
}

// updateTicketStatusResponse — PRODUCT.6-O2B3 external status mutation response
type updateTicketStatusResponse struct {
	LocalTicketID       uuid.UUID  `json:"local_ticket_id"`
	Provider            string     `json:"provider"`
	ExternalTicketID    string     `json:"external_ticket_id"`
	ExternalStatus      string     `json:"external_status"`
	ExternalStatusLabel string     `json:"external_status_label"`
	SyncStatus          string     `json:"sync_status"`
	LastSyncedAt        *time.Time `json:"last_synced_at,omitempty"`
	Replayed            bool       `json:"replayed"`
	Reconciled          bool       `json:"reconciled"`
}

// UpdateTicketStatus — PRODUCT.6-O2B3: external ticket status mutation
// POST /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/ticket/status
func (h *CRMHandlers) UpdateTicketStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := authn.FromContext(ctx); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h.updateExternalTicketStatusService == nil {
		ticketingUnavailable(w)
		return
	}

	// Require Idempotency-Key header
	idempotencyKey := r.Header.Get("Idempotency-Key")
	if idempotencyKey == "" {
		http.Error(w, "missing or empty Idempotency-Key header", http.StatusBadRequest)
		return
	}

	// Parse path parameters
	tenantID, convID := r.PathValue("tenant_id"), r.PathValue("conversation_id")
	if tenantID == "" || convID == "" {
		http.Error(w, "missing tenant or conversation ID", http.StatusBadRequest)
		return
	}
	tid, err := uuid.Parse(tenantID)
	if err != nil {
		http.Error(w, "invalid tenant ID", http.StatusBadRequest)
		return
	}
	cid, err := uuid.Parse(convID)
	if err != nil {
		http.Error(w, "invalid conversation ID", http.StatusBadRequest)
		return
	}

	// Extract authenticated actor
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.ActorID == uuid.Nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// Parse request body
	var req updateTicketStatusRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.TargetStatus == "" {
		http.Error(w, "target_status is required", http.StatusBadRequest)
		return
	}

	// Call application service
	statusCmd := ticketsapplication.UpdateExternalTicketStatusCommand{
		TenantID:       tid,
		ConversationID: cid,
		ActorUserID:    tc.ActorID,
		TargetStatus:   req.TargetStatus,
		IdempotencyKey: idempotencyKey,
		ServiceCaseID:  req.ServiceCaseID,
	}
	var result *ticketsapplication.StatusResult
	if short, ok := h.updateExternalTicketStatusService.(externalTicketStatusShort); ok && h.dbPool != nil {
		// CP.09 R9: the CRM is written with no transaction held (see ticketsapplication/settle.go). The request's own transaction ends here: the authorization the
		// middleware recorded is committed, and the service opens its own short sessions (as the agent to authorize and record the intent, as the system to
		// record the result).
		if rerr := platformdb.ReleaseSession(ctx, w); rerr != nil {
			log.Printf("update ticket status: release session: %v", rerr)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		result, err = short.UpdateExternalTicketStatusShort(ctx, ticketsadapters.NewActRunner(h.dbPool, tc.ActorID), ticketsadapters.NewSettleRunner(h.dbPool), statusCmd)
	} else {
		result, err = h.updateExternalTicketStatusService.UpdateExternalTicketStatus(ctx, statusCmd)
	}
	if err != nil {
		failUpdateTicketStatus(w, err)
		return
	}

	// Map outcome to HTTP status
	switch result.Outcome {
	case ticketsapplication.OutcomeStatusUpdated, ticketsapplication.OutcomeStatusReplaySuccess, ticketsapplication.OutcomeStatusReconciledSuccess:
		w.Header().Set("Content-Type", "application/json")
		if result.Replayed {
			w.Header().Set("Idempotent-Replayed", "true")
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(updateTicketStatusResponse{
			LocalTicketID:       result.LocalTicketID,
			Provider:            result.Provider,
			ExternalTicketID:    result.ExternalTicketID,
			ExternalStatus:      result.ExternalStatus,
			ExternalStatusLabel: result.ExternalStatusLabel,
			SyncStatus:          result.SyncStatus,
			LastSyncedAt:        result.LastSyncedAt,
			Replayed:            result.Replayed,
			Reconciled:          result.Reconciled,
		})
	case ticketsapplication.OutcomeStatusReconciliationRequired:
		if result.InProgress {
			// the same key is still being sent (young in_flight attempt): neither a replay nor a reconciliation yet
			http.Error(w, "ticket status update is still in progress", http.StatusConflict)
			return
		}
		http.Error(w, "ticket status requires reconciliation", http.StatusConflict)
	case ticketsapplication.OutcomeStatusDefinitiveFailure:
		http.Error(w, "ticketing provider rejected the request", http.StatusUnprocessableEntity)
	default:
		log.Printf("unknown outcome: %q", result.Outcome)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// failUpdateTicketStatus maps UpdateExternalTicketStatus application errors to HTTP
func failUpdateTicketStatus(w http.ResponseWriter, err error) {
	var resErr *ticketsports.ResolutionError
	switch {
	case errors.As(err, &resErr):
		ticketingUnavailable(w)
	case errors.Is(err, ticketsapplication.ErrHubStatusDisabled):
		http.Error(w, "changing the ERP status through the Hub is disabled for this company", http.StatusForbidden)
	case errors.Is(err, ticketsapplication.ErrForbidden), errors.Is(err, ticketsapplication.ErrNotAssignedToYou):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, ticketsports.ErrCaseNotInConversation):
		http.Error(w, "the demand does not belong to this conversation", http.StatusNotFound)
	case errors.Is(err, ticketsapplication.ErrConversationNotFound), errors.Is(err, ticketsapplication.ErrNoActiveTicket):
		http.Error(w, "no active ticket for this conversation", http.StatusNotFound)
	case errors.Is(err, ticketsapplication.ErrTicketNotLinked):
		http.Error(w, "active ticket is not linked to an external ticket", http.StatusConflict)
	case errors.Is(err, ticketsapplication.ErrInconsistentExternalLink), errors.Is(err, ticketsapplication.ErrProviderMismatch):
		http.Error(w, "ticket requires reconciliation", http.StatusConflict)
	case errors.Is(err, ticketsapplication.ErrActiveTicketChanged):
		http.Error(w, "the active ticket of the conversation changed", http.StatusConflict)
	case errors.Is(err, tenancyadapters.ErrServeDenied):
		// the Hub grant was revoked while the CRM answered (phase C re-authorizes): the refusal a stranger gets, no data
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, ticketsapplication.ErrStatusIdempotencyMismatch):
		http.Error(w, "idempotency key already used with different request", http.StatusUnprocessableEntity)
	case errors.Is(err, ticketsapplication.ErrProviderUnavailable):
		http.Error(w, "ticketing provider unavailable", http.StatusServiceUnavailable)
	default:
		log.Printf("update ticket status: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// externalTicketCreator is the seam PRODUCT.6-M's CreateTicket route calls
// through — narrow on purpose (not *ticketsapplication.Service directly) so
// HTTP tests can inject a fake without a real Postgres-backed application
// service. *ticketsapplication.Service satisfies this without any adapter.
type externalTicketCreator interface {
	CreateExternalTicket(ctx context.Context, cmd ticketsapplication.CreateExternalTicketCommand) (*ticketsapplication.Result, error)
}

// externalTicketCreateRequest is the PRODUCT.6-M browser-facing request
// shape — deliberately provider-neutral (no companyId/name/content/
// assigneeUserId). ConversationID comes from the route, never the body;
// tenant/actor come from the authenticated TenantContext, never the body.
type externalTicketCreateRequest struct {
	SelectedCustomerExternalID string `json:"selected_customer_external_id"`
	Subject                    string `json:"subject"`
	Description                string `json:"description"`
	// ServiceCaseID (optional) opens the ticket of ONE demand of the conversation (K3G-CRM-INTEGRATION.md): same flow, its own local ticket.
	ServiceCaseID string `json:"service_case_id,omitempty"`
}

// externalTicketCreateResponse is the smallest provider-neutral success
// shape — no K3G Bearer identity, no credential material, no raw provider
// payload.
type externalTicketCreateResponse struct {
	LocalTicketID    uuid.UUID `json:"local_ticket_id"`
	ExternalTicketID string    `json:"external_ticket_id,omitempty"`
	Provider         string    `json:"provider,omitempty"`
	SyncStatus       string    `json:"sync_status"`
	Replayed         bool      `json:"replayed"`
}

// externalTicketProblemResponse is used for outcomes that must NOT be
// confused with an ordinary retryable error (PRODUCT.6-M section 9): a
// stable machine-readable Code, distinct from any generic 5xx text body,
// so a caller can tell "do not automatically retry create" apart from
// "safe to retry later".
type externalTicketProblemResponse struct {
	Error             string `json:"error"`
	Code              string `json:"code"`
	AttemptID         string `json:"attempt_id,omitempty"`
	AttemptState      string `json:"attempt_state,omitempty"`
	LocalTicketID     string `json:"local_ticket_id,omitempty"`
	Provider          string `json:"provider,omitempty"`
	ExternalTicketID  string `json:"external_ticket_id,omitempty"`
	SyncStatus        string `json:"sync_status,omitempty"`
	Severe            bool   `json:"severe,omitempty"`
	ProviderErrorCode string `json:"provider_error_code,omitempty"`
}

// attemptIDOrEmpty omits a zero-value UUID (no real attempt exists, e.g.
// OutcomeAlreadyLinked) rather than rendering it as a fake-looking
// "00000000-0000-0000-0000-000000000000" attempt id.
func attemptIDOrEmpty(id uuid.UUID) string {
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}

// CreateTicket — cria ticket externo real via CreateExternalTicket
// (PRODUCT.6-M). TenantID/ActorUserID vêm exclusivamente do TenantContext
// autenticado (nunca do corpo); SelectedCustomerExternalID chega do
// browser mas é validado server-side pela application service via
// CompanyDirectory (PRODUCT.6-K0/6-K2) — este handler nunca encaminha o
// valor bruto ao K3G.
// POST /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/ticket
func (h *CRMHandlers) CreateTicket(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := authn.FromContext(ctx); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	// PRODUCT.6-M containment: the real create path is gated on
	// externalTicketService, not h.crm (h.crm still gates the
	// PRODUCT.6-B-contained GET/UPDATE/CLOSE routes below, which have no
	// proven real path yet).
	if h.externalTicketService == nil {
		ticketingUnavailable(w)
		return
	}

	tenantID, convID := r.PathValue("tenant_id"), r.PathValue("conversation_id")
	if tenantID == "" || convID == "" {
		http.Error(w, "missing tenant or conversation ID", http.StatusBadRequest)
		return
	}
	tid, err := uuid.Parse(tenantID)
	if err != nil {
		http.Error(w, "invalid tenant ID", http.StatusBadRequest)
		return
	}
	cid, err := uuid.Parse(convID)
	if err != nil {
		http.Error(w, "invalid conversation ID", http.StatusBadRequest)
		return
	}

	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.ActorID == uuid.Nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	var req externalTicketCreateRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<10))
	if err != nil || json.Unmarshal(body, &req) != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	var caseID *uuid.UUID
	if strings.TrimSpace(req.ServiceCaseID) != "" {
		id, perr := uuid.Parse(strings.TrimSpace(req.ServiceCaseID))
		if perr != nil {
			http.Error(w, "invalid service_case_id", http.StatusBadRequest)
			return
		}
		caseID = &id
	}
	createCmd := ticketsapplication.CreateExternalTicketCommand{
		TenantID: tid, ConversationID: cid, ActorUserID: tc.ActorID,
		SelectedCustomerExternalID: req.SelectedCustomerExternalID,
		Subject:                    req.Subject,
		Description:                req.Description,
		IdempotencyKey:             r.Header.Get("Idempotency-Key"),
		ServiceCaseID:              caseID,
	}
	if short, ok := h.externalTicketService.(externalTicketCreatorShort); ok && h.dbPool != nil {
		// CP.09 R9: neither the company list nor CreateTicket waits with a transaction open. The request's transaction ends here (what the middleware recorded
		// is committed); the service opens short sessions: as the agent to authorize and record the intent BEFORE the POST, as the system to record the
		// result, as the agent again to revalidate and run the best-effort hooks (evidence, notice), and the answer leaves only after that last commit.
		if rerr := platformdb.ReleaseSession(ctx, w); rerr != nil {
			log.Printf("tickets create external: release session: %v", rerr)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		result, err := short.CreateExternalTicketShort(ctx, ticketsadapters.NewActRunner(h.dbPool, tc.ActorID), ticketsadapters.NewSettleRunner(h.dbPool), createCmd,
			func(c context.Context, res *ticketsapplication.Result) {
				h.recordTicketSelectionEvidence(c, tid, cid, tc.ActorID, req.SelectedCustomerExternalID, res)
				h.notifyTicketOpened(c, tid, cid, res)
			})
		if err != nil {
			failExternalTicketCreate(w, err)
			return
		}
		writeExternalTicketResult(w, result)
		return
	}
	result, err := h.externalTicketService.CreateExternalTicket(ctx, createCmd)
	if err != nil {
		failExternalTicketCreate(w, err)
		return
	}
	h.recordTicketSelectionEvidence(ctx, tid, cid, tc.ActorID, req.SelectedCustomerExternalID, result)
	h.notifyTicketOpened(ctx, tid, cid, result)
	writeExternalTicketResult(w, result)
}

// notifyTicketOpened tells the customer, in the conversation, that the ticket was opened and its number. Like the evidence
// hook it is strictly best-effort: the external ticket is already a durable success, so a failure here (window closed,
// channel down, no permission to reply) is only logged and NEVER changes the HTTP answer. It runs for a replay too, so a
// notice that failed the first time gets another chance, and the notifier's key (per local ticket) keeps it from being
// sent twice. A savepoint keeps a database failure in the notice from aborting the request transaction that holds the
// ticket itself.
func (h *CRMHandlers) notifyTicketOpened(ctx context.Context, tenantID, conversationID uuid.UUID, result *ticketsapplication.Result) {
	notifier := h.openNotice
	if tc, err := tenancydomain.FromContext(ctx); err == nil && tc.Source == tenancydomain.AccessSourceHubServe {
		notifier = h.delegatedOpenNotice
	}
	if notifier == nil || result == nil || result.ExternalTicketID == "" {
		return
	}
	if result.Outcome != ticketsapplication.OutcomeCreated && result.Outcome != ticketsapplication.OutcomeReplaySuccess {
		return
	}
	err := platformdb.WithSavepoint(ctx, h.dbPool, func(ctx context.Context) error {
		return notifier.NotifyTicketOpened(ctx, conversationID, result.LocalTicketID, result.ExternalTicketID)
	})
	if err != nil {
		// identifiers only: no customer name, no message text
		log.Printf("ticket opened notice not sent (tenant=%s conversation=%s local_ticket=%s): %v", tenantID, conversationID, result.LocalTicketID, err)
	}
}

// recordTicketSelectionEvidence is the PRODUCT.7B2B post-success hook:
// best-effort, additive durable evidence that this Contact was associated
// with this external Company by an authorized operator, through this
// tenant's specific CRM connection — never a CRM contact binding
// (PRODUCT.7B2C), never provider directory metadata.
//
// This is strictly best-effort/fail-closed enrichment (PRODUCT.7B2B
// design section 17): it NEVER alters result, NEVER changes the HTTP
// status/body CreateTicket already decided, and NEVER marks the ticket as
// needing reconciliation because of an evidence failure. The external
// ticket is already a fully durable success at this point — evidence
// absence only means a future CreateActivity/AI consumer stays fail-
// closed for this Contact/Company pair until a later trusted observation
// (another successful ticket selection) repairs it.
func (h *CRMHandlers) recordTicketSelectionEvidence(ctx context.Context, tenantID, conversationID, actorID uuid.UUID, selectedCompanyID string, result *ticketsapplication.Result) {
	if result == nil {
		return
	}
	if result.Outcome != ticketsapplication.OutcomeCreated && result.Outcome != ticketsapplication.OutcomeReplaySuccess {
		return
	}
	// Every branch below is a distinct, logged failure stage — "silently
	// missing" is exactly what PRODUCT.7B2B section 5 forbids, even though
	// none of them may ever change the ticket outcome already decided.
	if h.evidenceStore == nil || h.conversationContacts == nil {
		log.Printf("crm evidence: dependency not wired, skipping (tenant=%s conversation=%s local_ticket=%s): evidenceStore=%v conversationContacts=%v",
			tenantID, conversationID, result.LocalTicketID, h.evidenceStore != nil, h.conversationContacts != nil)
		return
	}
	if result.ConnectionID == uuid.Nil {
		log.Printf("crm evidence: eligible outcome %q has no ConnectionID, skipping (tenant=%s conversation=%s local_ticket=%s)",
			result.Outcome, tenantID, conversationID, result.LocalTicketID)
		return
	}
	contactID, found, err := h.conversationContacts.ContactIDFor(ctx, conversationID)
	if err != nil {
		log.Printf("crm evidence: derive contact_id failed (tenant=%s conversation=%s local_ticket=%s): %v",
			tenantID, conversationID, result.LocalTicketID, err)
		return
	}
	if !found {
		log.Printf("crm evidence: conversation %s not found while recording evidence (tenant=%s local_ticket=%s)",
			conversationID, tenantID, result.LocalTicketID)
		return
	}
	err = h.evidenceStore.RecordTicketSelection(ctx, crmevidenceports.RecordTicketSelectionInput{
		TenantID:             tenantID,
		ContactID:            contactID,
		ConnectionID:         result.ConnectionID,
		ExternalCompanyID:    selectedCompanyID,
		ActorUserID:          actorID,
		OriginTicketID:       result.LocalTicketID,
		OriginConversationID: conversationID,
	})
	if err != nil {
		// Best-effort only — never surfaced to the caller, never retried
		// here. Identifiers only; no credentials, no provider token, no
		// raw provider payload, no request_hash. external_company_id is
		// the same value already accepted by PRODUCT.6-K2's server-side
		// validation for this tenant, not a secret — safe to log for
		// diagnosis.
		log.Printf("crm evidence: record ticket_selection failed (tenant=%s conversation=%s contact=%s local_ticket=%s connection=%s company=%s): %v",
			tenantID, conversationID, contactID, result.LocalTicketID, result.ConnectionID, selectedCompanyID, err)
	}
}

// failExternalTicketCreate maps CreateExternalTicket's application errors
// to HTTP, reusing existing repository conventions rather than inventing
// new ones: ErrUnassigned/ErrIdempotencyMismatch mirror
// internal/messages/adapters.fail's exact status choices (409 and 422
// respectively) for the same application-level concepts.
func failExternalTicketCreate(w http.ResponseWriter, err error) {
	var resErr *ticketsports.ResolutionError
	switch {
	case errors.As(err, &resErr):
		// PRODUCT.6-L: no/ambiguous/invalid tenant ticketing configuration
		// is exactly the class of problem ticketingUnavailable already
		// communicates — same status, same body, no new convention.
		ticketingUnavailable(w)
	case errors.Is(err, ticketsapplication.ErrForbidden), errors.Is(err, ticketsapplication.ErrNotAssignedToYou):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, ticketsapplication.ErrConversationNotFound), errors.Is(err, ticketsapplication.ErrNoLocalTicketToEnrich):
		http.Error(w, "conversation or local ticket not found", http.StatusNotFound)
	case errors.Is(err, ticketsapplication.ErrUnassigned):
		http.Error(w, "conversation must be assigned before an external ticket can be created", http.StatusConflict)
	case errors.Is(err, ticketsapplication.ErrIdempotencyMismatch):
		http.Error(w, "Idempotency-Key was already used with a different request", http.StatusUnprocessableEntity)
	case errors.Is(err, ticketsapplication.ErrInvalidCommand), errors.Is(err, ticketsapplication.ErrInvalidIdempotencyKey), errors.Is(err, ticketsapplication.ErrInvalidCompany):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, ticketsapplication.ErrCompanyNotLinked):
		writeProblem(w, http.StatusUnprocessableEntity, "the selected company is not the company this group is linked to", "COMPANY_NOT_LINKED_TO_GROUP")
	case errors.Is(err, ticketsapplication.ErrCaseNotInConversation):
		writeProblem(w, http.StatusNotFound, "the demand does not belong to this conversation", "CASE_NOT_IN_CONVERSATION")
	case errors.Is(err, ticketsapplication.ErrCaseTicketsUnsupported):
		ticketingUnavailable(w)
	case errors.Is(err, tenancyadapters.ErrServeDenied):
		// the Hub grant was revoked while the CRM answered (phase C re-authorizes): the refusal a stranger gets, no data
		http.Error(w, "not found", http.StatusNotFound)
	default:
		log.Printf("tickets create external: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

func writeProblem(w http.ResponseWriter, status int, msg, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(externalTicketProblemResponse{Error: msg, Code: code})
}

// writeExternalTicketResult maps every non-error Result.Outcome to its HTTP
// representation. OutcomeReconciliationRequired and OutcomeDefinitiveFailure
// deliberately never share a status/body shape with an ordinary retryable
// error (PRODUCT.6-M section 9) — both carry a stable Code field a client
// can branch on without guessing from prose.
func writeExternalTicketResult(w http.ResponseWriter, res *ticketsapplication.Result) {
	w.Header().Set("Content-Type", "application/json")
	switch res.Outcome {
	case ticketsapplication.OutcomeCreated, ticketsapplication.OutcomeReplaySuccess:
		replayed := res.Outcome == ticketsapplication.OutcomeReplaySuccess
		status := http.StatusCreated
		if replayed {
			status = http.StatusOK
			w.Header().Set("Idempotent-Replayed", "true")
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(externalTicketCreateResponse{
			LocalTicketID: res.LocalTicketID, ExternalTicketID: res.ExternalTicketID,
			Provider: res.Provider, SyncStatus: "synced", Replayed: replayed,
		})
	case ticketsapplication.OutcomeDefinitiveFailure:
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(externalTicketProblemResponse{
			Error: "external ticket provider rejected the request", Code: "TICKET_DEFINITIVE_FAILURE",
			AttemptID: res.AttemptID.String(), ProviderErrorCode: string(res.FailureCode),
		})
	case ticketsapplication.OutcomeReconciliationRequired:
		// Covers WRITE_OUTCOME_UNKNOWN, an in-flight replay, a confirmed
		// provider success whose durable record or local projection is not
		// (yet) complete, and a different key blocked by another
		// in-progress attempt on the same local ticket (PRODUCT.6-M5) —
		// never an automatic retry.
		if res.InProgress {
			// the same key is still being sent (a young in_flight attempt, CP.09 R9): not a reconciliation yet, and still never a second POST
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(externalTicketProblemResponse{
				Error: "ticket creation is still in progress", Code: "TICKET_IN_PROGRESS",
				AttemptID: attemptIDOrEmpty(res.AttemptID), AttemptState: string(res.AttemptState),
			})
			return
		}
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(externalTicketProblemResponse{
			Error: "ticket creation outcome requires reconciliation before any retry", Code: "TICKET_RECONCILIATION_REQUIRED",
			AttemptID: attemptIDOrEmpty(res.AttemptID), AttemptState: string(res.AttemptState),
			ExternalTicketID: res.ExternalTicketID, Severe: res.Severe,
		})
	case ticketsapplication.OutcomeAlreadyLinked:
		// PRODUCT.6-M5: the active local ticket already has a consistent
		// external link from a DIFFERENT create intent (different
		// Idempotency-Key) — never treated as this call's own replay
		// (Replayed stays false), never a second provider call.
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(externalTicketProblemResponse{
			Error: "conversation's local ticket is already linked to an external ticket", Code: "TICKET_ALREADY_LINKED",
			LocalTicketID: res.LocalTicketID.String(), Provider: res.Provider, ExternalTicketID: res.ExternalTicketID,
			SyncStatus: "synced",
		})
	default:
		log.Printf("tickets create external: unknown outcome %q", res.Outcome)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// GetTicket — obtém ticket
// GET /api/v1/tenants/{tenantId}/conversations/{conversationId}/ticket/{ticketId}
func (h *CRMHandlers) GetTicket(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := authn.FromContext(ctx); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h.crm == nil {
		ticketingUnavailable(w)
		return
	}

	ticketID := r.PathValue("ticket_id")
	if ticketID == "" {
		http.Error(w, "missing ticket ID", http.StatusBadRequest)
		return
	}

	ticket, err := h.crm.GetTicket(ctx, ticketID)
	if err != nil {
		http.Error(w, "ticket not found", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(CRMTicketResponse{
		ID:        ticket.ID,
		Status:    ticket.Status,
		Subject:   ticket.Subject,
		CreatedAt: ticket.CreatedAt.Format("2006-01-02T15:04:05Z"),
		UpdatedAt: ticket.UpdatedAt.Format("2006-01-02T15:04:05Z"),
	})
}

// UpdateTicket — atualiza ticket
// PATCH /api/v1/tenants/{tenantId}/conversations/{conversationId}/ticket/{ticketId}
func (h *CRMHandlers) UpdateTicket(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := authn.FromContext(ctx); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h.crm == nil {
		ticketingUnavailable(w)
		return
	}

	ticketID := r.PathValue("ticket_id")
	var req CRMTicketRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}

	if req.Status == "" {
		http.Error(w, "status required", http.StatusBadRequest)
		return
	}

	err := h.crm.UpdateTicket(ctx, ticketID, req.Status)
	if err != nil {
		http.Error(w, "ticket update failed", http.StatusInternalServerError)
		return
	}

	ticket, _ := h.crm.GetTicket(ctx, ticketID)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(CRMTicketResponse{
		ID:        ticket.ID,
		Status:    ticket.Status,
		Subject:   ticket.Subject,
		CreatedAt: ticket.CreatedAt.Format("2006-01-02T15:04:05Z"),
		UpdatedAt: ticket.UpdatedAt.Format("2006-01-02T15:04:05Z"),
	})
}

// CloseTicket — fecha ticket
// POST /api/v1/tenants/{tenantId}/conversations/{conversationId}/ticket/{ticketId}/close
func (h *CRMHandlers) CloseTicket(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := authn.FromContext(ctx); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h.crm == nil {
		ticketingUnavailable(w)
		return
	}

	ticketID := r.PathValue("ticket_id")
	err := h.crm.CloseTicket(ctx, ticketID)
	if err != nil {
		http.Error(w, "ticket close failed", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// activityConversation is the canonical, tenant-scoped conversation facts
// CreateActivity needs (PRODUCT.7B1B): who it is assigned to
// (authorization) and its persisted crm_contact_id — the ONLY trusted CRM
// contact identity for the provider write.
type activityConversation struct {
	AssignedToUserID *uuid.UUID
	CRMContactID     *uuid.UUID
}

// activityConversationReader is the seam CreateActivity uses to load
// activityConversation. Narrow on purpose so tests can inject a fake
// without a real Postgres conversation. *PostgresActivityConversations
// satisfies this without any adapter.
type activityConversationReader interface {
	LoadForActivity(ctx context.Context, conversationID uuid.UUID) (*activityConversation, bool, error)
}

// CRMActivityRequest — payload para criar activity (atendimento).
//
// PRODUCT.7B1B: contact_id and company_id were REMOVED from this
// contract. contact_id was previously trusted directly from the browser
// with zero validation; company_id was trusted as soon as it matched
// SOME active company in the tenant's directory — which only proves the
// company exists for the tenant, never that it is the company associated
// with THIS conversation/contact (confirmed P0: an untrusted external-
// write target either way). The server now derives the only trusted
// contact identity from the conversation's own persisted crm_contact_id;
// no authoritative company identity exists today (see CreateActivity's
// containment below), so the field was dropped rather than kept and
// half-trusted. A client that still sends contact_id/company_id has them
// silently ignored by json.Unmarshal (unknown fields) — never read, never
// able to influence server behavior.
type CRMActivityRequest struct {
	Subject string `json:"subject"`
}

// CreateActivity — TEMPORARILY CONTAINED (PRODUCT.7B1B security
// correction).
// POST /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/crm/activity
//
// This route previously (a) trusted req.ContactID/req.CompanyID directly
// — contact_id with zero validation, company_id with only "exists in the
// tenant's CompanyDirectory" — before writing to real K3G, and (b)
// depended on a single globally-bootstrapped h.k3gClient. Both were
// confirmed P0 untrusted-external-write-target/cross-tenant gaps.
//
// PRODUCT.7B1B closed the contact_id and global-client gaps, but a
// security review found CompanyDirectory membership alone is NOT
// sufficient authorization: it proves a company exists and is active for
// the tenant, never that it is the company associated with this
// conversation's CRM contact. No authoritative Contact/Conversation→
// Company relationship exists anywhere in this codebase today, and no
// K3G read contract can prove one from crm_contact_id alone (audited:
// K3GCRMClient has ListCompanies/FindCustomerByPhone/CreateContact/
// CreateActivity — no GetContact(id) or company-membership read).
//
// This route therefore still authenticates, authorizes (assignee or
// conversation.manage), and requires the conversation to have a linked
// CRM contact — then ALWAYS fails closed before any provider
// interaction. It never calls a provider. Restored once PRODUCT.7B2
// establishes a real Contact/Conversation→Company linkage, or K3G
// exposes a contract able to prove it.
func (h *CRMHandlers) CreateActivity(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := authn.FromContext(ctx); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h.activityConversations == nil || h.activityPermissions == nil {
		ticketingUnavailable(w)
		return
	}

	tenantID, convID := r.PathValue("tenant_id"), r.PathValue("conversation_id")
	if tenantID == "" || convID == "" {
		http.Error(w, "missing tenant or conversation ID", http.StatusBadRequest)
		return
	}
	if _, err := uuid.Parse(tenantID); err != nil {
		http.Error(w, "invalid tenant ID", http.StatusBadRequest)
		return
	}
	cid, err := uuid.Parse(convID)
	if err != nil {
		http.Error(w, "invalid conversation ID", http.StatusBadRequest)
		return
	}
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.ActorID == uuid.Nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	var req CRMActivityRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<10))
	if err != nil || json.Unmarshal(body, &req) != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	req.Subject = strings.TrimSpace(req.Subject)
	if req.Subject == "" {
		http.Error(w, "subject required", http.StatusBadRequest)
		return
	}

	// Authorization: assignee or conversation.manage — the same primitive
	// CreateExternalTicket/Send already use for "who may act on this
	// conversation's CRM/messaging surface". This route previously had
	// NO authorization beyond "authenticated". Checked, and enforced,
	// BEFORE the containment response below — an unauthorized actor gets
	// its own 403/409, never a response that would confirm a linkable
	// conversation exists.
	conv, found, err := h.activityConversations.LoadForActivity(ctx, cid)
	if err != nil {
		log.Printf("crm create activity: load conversation: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if !found {
		http.Error(w, "conversation not found", http.StatusNotFound)
		return
	}
	if conv.AssignedToUserID == nil {
		http.Error(w, "conversation must be assigned before an activity can be created", http.StatusConflict)
		return
	}
	if *conv.AssignedToUserID != tc.ActorID {
		canManage, permErr := h.activityPermissions.HasPermission(ctx, tc.ActorID, ticketsapplication.PermissionConversationManage)
		if permErr != nil {
			log.Printf("crm create activity: check permission: %v", permErr)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		if !canManage {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
	}

	// The ONLY trusted CRM contact identity: the conversation's own
	// persisted crm_contact_id. A conversation with none fails closed —
	// automatic CRM-contact creation is the separate, already-audited
	// inbound flow (internal/inbox/application.InboundService.Ingest),
	// never invoked from here.
	if conv.CRMContactID == nil {
		http.Error(w, "conversation has no linked CRM contact", http.StatusConflict)
		return
	}

	// PRODUCT.7B1B containment: even with a linked CRM contact, there is
	// no authoritative source today proving which company that contact
	// belongs to. Accepting "exists in this tenant's CompanyDirectory" as
	// sufficient authorization would still let the browser pick the
	// actual write target — exactly the gap this slice exists to close.
	// Fail closed, never call the provider.
	http.Error(w, "CRM company context for this conversation is not yet authoritative", http.StatusConflict)
}

// CompanyItem — representação de uma empresa
type CompanyItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	CNPJ string `json:"cnpj,omitempty"`
}

// CompanyListResponse — resposta com lista de empresas
type CompanyListResponse struct {
	Items []CompanyItem `json:"items"`
}

// ListCompanies — lista empresas do CRM K3G do tenant autenticado.
// GET /api/v1/tenants/{tenant_id}/crm/companies
//
// PRODUCT.7B1A: this route no longer depends on h.k3gClient (a single
// globally-bootstrapped client shared by every tenant, resolved once at
// boot from a hardcoded "ACME"-matching connection — the confirmed P0
// cross-tenant company-directory leak from PRODUCT.7B). It now resolves
// the SAME per-tenant runtime CreateExternalTicket already uses
// (PRODUCT.6-L): one K3G credential per tenant, decrypted fresh for this
// request, never shared across tenants, never falling back to another
// tenant's or a global client. A tenant with no/ambiguous/invalid K3G
// configuration fails closed (503, ticketingUnavailable) — it never
// receives another tenant's directory.
func (h *CRMHandlers) ListCompanies(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := authn.FromContext(ctx); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h.companyDirectoryResolver == nil {
		ticketingUnavailable(w)
		return
	}

	tenantID := r.PathValue("tenant_id")
	if tenantID == "" {
		http.Error(w, "missing tenant ID", http.StatusBadRequest)
		return
	}
	tid, err := uuid.Parse(tenantID)
	if err != nil {
		http.Error(w, "invalid tenant ID", http.StatusBadRequest)
		return
	}

	// K3GTicketingRuntimeResolver.Resolve itself checks the requested
	// tenantID against the session's own TenantContext (tenantSession
	// already authorized {tenant_id} against this principal's membership)
	// and fails closed on ANY mismatch — the same defense-in-depth
	// CreateExternalTicket relies on, reused here for free.
	rt, err := h.companyDirectoryResolver.Resolve(ctx, tid)
	if err != nil {
		var resErr *ticketsports.ResolutionError
		if errors.As(err, &resErr) {
			// No/ambiguous/invalid tenant K3G configuration is exactly the
			// class of problem ticketingUnavailable already communicates —
			// same status, same body, no new convention (mirrors
			// failExternalTicketCreate/failRefreshTicketProjection).
			ticketingUnavailable(w)
			return
		}
		log.Printf("crm list companies: resolve runtime: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	// The credential read above ran in the request's transaction. The runtime is resolved and the rest is the CRM's answer (up to its 15 s
	// timeout) and a JSON body: commit and give the connection back now, so a slow CRM never leaves a session idle in transaction (CP.09, R9).
	if err := platformdb.ReleaseSession(ctx, w); err != nil {
		log.Printf("crm list companies: release session: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	companies, err := rt.CompanyDirectory.ListCompanies(ctx)
	if err != nil {
		log.Printf("crm list companies: %v", err)
		http.Error(w, "failed to list companies", http.StatusInternalServerError)
		return
	}

	// Only companies the CRM reports as active are offered: an inactive company
	// is not a valid target (CreateExternalTicket already rejects it), so listing
	// it only lets the operator pick something that will be refused.
	items := make([]CompanyItem, 0, len(companies))
	for _, co := range companies {
		if !co.Active {
			continue
		}
		items = append(items, CompanyItem{
			ID:   co.ExternalID,
			Name: co.Name,
			CNPJ: co.CNPJ,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(CompanyListResponse{Items: items})
}

type crmContextReader interface {
	GetCRMContext(ctx context.Context, tenantID, conversationID uuid.UUID) (*ticketsapplication.CRMContext, error)
}

// crmContextShort is the context service's variant that touches the database only in short sessions.
type crmContextShort interface {
	GetCRMContextShort(ctx context.Context, run ticketsapplication.SessionRunner, tenantID, conversationID uuid.UUID) (*ticketsapplication.CRMContext, error)
}

// SetCRMContextService enables GET .../crm/context (K3G-CRM-INTEGRATION.md).
func (h *CRMHandlers) SetCRMContextService(svc crmContextReader) { h.crmContext = svc }

type crmContextCompanyDTO struct {
	ExternalID  string `json:"external_id"`
	Source      string `json:"source"`
	Primary     bool   `json:"primary"`
	Name        string `json:"name,omitempty"`
	CNPJ        string `json:"cnpj,omitempty"`
	Active      bool   `json:"active"`
	InDirectory bool   `json:"in_directory"`
}

type crmContextTicketDTO struct {
	ExternalTicketID string `json:"external_ticket_id"`
	Status           string `json:"status"`
	StatusLabel      string `json:"status_label,omitempty"`
	Title            string `json:"title,omitempty"`
}

type crmLocalTicketDTO struct {
	LocalTicketID    uuid.UUID  `json:"local_ticket_id"`
	ServiceCaseID    *uuid.UUID `json:"service_case_id,omitempty"`
	Status           string     `json:"status"`
	Subject          string     `json:"subject"`
	Provider         string     `json:"provider,omitempty"`
	ExternalTicketID string     `json:"external_ticket_id,omitempty"`
	ExternalStatus   string     `json:"external_status,omitempty"`
	ExternalLabel    string     `json:"external_status_label,omitempty"`
	LastSyncedAt     *string    `json:"last_synced_at,omitempty"`
	OpenedByUserID   *uuid.UUID `json:"opened_by_user_id,omitempty"`
	OpenedByName     string     `json:"opened_by_name,omitempty"`
}

// GetCRMContext — GET /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/crm/context. The customer of the conversation (by OMNIRA's own
// links: a group's company, a contact's companies; never a phone), the company's open tickets in the CRM, and the conversation's tickets. A CRM that
// does not answer yields crm_available=false and the OMNIRA part only: the attendance never depends on it.
func (h *CRMHandlers) GetCRMContext(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := authn.FromContext(ctx); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h.crmContext == nil {
		ticketingUnavailable(w)
		return
	}
	tid, err1 := uuid.Parse(r.PathValue("tenant_id"))
	cid, err2 := uuid.Parse(r.PathValue("conversation_id"))
	if err1 != nil || err2 != nil {
		http.Error(w, "invalid tenant or conversation ID", http.StatusBadRequest)
		return
	}
	var (
		cc  *ticketsapplication.CRMContext
		err error
	)
	if short, isShort := h.crmContext.(crmContextShort); isShort {
		// CP.09 R9: the request transaction ends here; the service authorizes and reads OMNIRA's part in one short session, calls the CRM with no connection
		// held and re-authorizes in a new short session before the answer is delivered
		run, ok := h.releaseToShortSessions(w, r)
		if !ok {
			return
		}
		cc, err = short.GetCRMContextShort(ctx, run, tid, cid)
	} else {
		cc, err = h.crmContext.GetCRMContext(ctx, tid, cid)
	}
	switch {
	case errors.Is(err, tenancyadapters.ErrServeDenied):
		http.Error(w, "not found", http.StatusNotFound)
		return
	case errors.Is(err, ticketsapplication.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	case errors.Is(err, ticketsapplication.ErrConversationNotFound):
		http.Error(w, "conversation not found", http.StatusNotFound)
		return
	case err != nil:
		log.Printf("crm context: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	toCo := func(c ticketsapplication.CRMContextCompany) crmContextCompanyDTO {
		return crmContextCompanyDTO{ExternalID: c.ExternalID, Source: c.Source, Primary: c.Primary, Name: c.Name, CNPJ: c.CNPJ, Active: c.Active, InDirectory: c.InDirectory}
	}
	out := map[string]any{
		"crm_configured": cc.CRMConfigured, "crm_available": cc.CRMAvailable, "identification": cc.Identification,
		"list_supported": cc.ListSupported, "open_total": cc.OpenTotal, "open_truncated": cc.OpenTruncated,
	}
	if cc.CRMErrorCode != "" {
		out["crm_error_code"] = cc.CRMErrorCode
	}
	if cc.Company != nil {
		out["company"] = toCo(*cc.Company)
	}
	cands := make([]crmContextCompanyDTO, 0, len(cc.Candidates))
	for _, c := range cc.Candidates {
		cands = append(cands, toCo(c))
	}
	out["candidates"] = cands
	open := make([]crmContextTicketDTO, 0, len(cc.OpenTickets))
	for _, t := range cc.OpenTickets {
		open = append(open, crmContextTicketDTO{ExternalTicketID: t.ExternalID, Status: t.ExternalStatus, StatusLabel: t.ExternalStatusLabel, Title: t.Title})
	}
	out["open_tickets"] = open
	local := make([]crmLocalTicketDTO, 0, len(cc.LocalTickets))
	deref := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	for _, l := range cc.LocalTickets {
		d := crmLocalTicketDTO{LocalTicketID: l.Ticket.ID, ServiceCaseID: l.ServiceCaseID, Status: string(l.Ticket.Status), Subject: l.Ticket.Subject,
			Provider: deref(l.Ticket.Provider), ExternalTicketID: deref(l.Ticket.ExternalTicketID), ExternalStatus: deref(l.Ticket.ExternalStatus),
			ExternalLabel: deref(l.Ticket.ExternalStatusLabel), OpenedByUserID: l.OpenedBy, OpenedByName: l.OpenedByName}
		if l.Ticket.LastSyncedAt != nil {
			s := l.Ticket.LastSyncedAt.UTC().Format(time.RFC3339)
			d.LastSyncedAt = &s
		}
		local = append(local, d)
	}
	out["local_tickets"] = local
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}
