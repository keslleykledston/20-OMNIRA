// Package ports declares the seams application.CreateExternalTicket depends
// on (PRODUCT.6-K2). Every dependency is an interface so the application
// service never imports a concrete adapter, a connector wire type, or SQL —
// mirrors internal/messages/ports' separation between application and
// adapters.
package ports

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	ticketsdomain "github.com/omnira/omnira/internal/tickets/domain"
)

// ErrIdempotencyMismatch is the canonical sentinel AttemptStore
// implementations return when an idempotency key is reused with a
// different request_hash. Declared here (not in a concrete adapter) so
// internal/tickets/application can recognize it via errors.Is without
// importing internal/tickets/adapters.
var ErrIdempotencyMismatch = errors.New("tickets: Idempotency-Key was already used with a different request")

// ErrLocalTicketBlocked (PRODUCT.6-M5) is the canonical sentinel
// AttemptStore.Acquire returns when a DIFFERENT idempotency key already
// owns a blocking external-create attempt (in_flight, confirmed_success,
// or outcome_unknown) for the same local ticket. This is NOT an
// idempotency-key mismatch — the keys are both individually valid, the
// conflict is over which one may hold external-CREATE permission for one
// local ticket. When this error is returned, the accompanying
// *ticketsdomain.ExternalCreateAttempt is the BLOCKING attempt (owned by
// the other key), not a new or the caller's own attempt — so the caller
// can classify/report it (e.g. its ExternalTicketID if already known)
// without acquiring anything itself.
var ErrLocalTicketBlocked = errors.New("tickets: another request already owns external ticket creation for this local ticket")

// PermissionChecker resolves role permissions of a user in the
// TenantContext tenant. Structurally identical to (and satisfied without
// change by) internal/channels/adapters.PostgresPermissionChecker and
// internal/messages/ports.PermissionChecker — REUSE, not a new
// implementation.
type PermissionChecker interface {
	HasPermission(ctx context.Context, userID uuid.UUID, permission string) (bool, error)
}

// ConversationAuthorizer answers what the ticket services need about a
// conversation: who, if anyone, it is assigned to, and whether it is a
// WhatsApp group's (nobody has to hold those, ADR-0062). found=false
// means the conversation does not exist (or is not visible under RLS) —
// distinct from found=true with assignedTo=nil (exists, unassigned).
type ConversationAuthorizer interface {
	LoadAssignment(ctx context.Context, conversationID uuid.UUID) (assignedTo *uuid.UUID, group, found bool, err error)
}

// Company is the provider-neutral shape CreateExternalTicket validates a
// SelectedCustomerExternalID against — deliberately minimal (PRODUCT.6-K0):
// only what "does this ID correspond to a real, active tenant company"
// requires. Name/CNPJ (PRODUCT.7B1A) are display-only additions for
// GET /api/v1/tenants/{tenant_id}/crm/companies, which reuses this same
// tenant-scoped directory — CreateExternalTicket's own validation never
// reads them.
type Company struct {
	ExternalID string
	Name       string
	CNPJ       string
	Active     bool
}

// CompanyDirectory is the trusted, server-side company source
// (PRODUCT.6-K0: VALIDATED_USER_SELECTION). Backed by the tenant's real
// CRM/company integration (K3GCRMClient.ListCompanies today) — never the
// browser's own claim about which company is selected.
type CompanyDirectory interface {
	ListCompanies(ctx context.Context) ([]Company, error)
}

// AccountResolver maps a company the tenant's CompanyDirectory just VALIDATED to the OMNIRA customer account that
// represents it (ADR-0018): the account linked to that provider company on that connection, created together with its
// link when it does not exist yet. The company always comes from the directory, never from the browser.
type AccountResolver interface {
	ResolveForCompany(ctx context.Context, tenantID, connectionID uuid.UUID, company Company) (uuid.UUID, error)
}

// CustomerAccountSetter is the optional seam that stores the account a ticket targets. Kept apart from
// LocalTicketStore so a store that does not know accounts keeps working. It is set ONCE: a ticket never switches to a
// different account.
type CustomerAccountSetter interface {
	SetCustomerAccount(ctx context.Context, ticketID, accountID uuid.UUID) error
}

// LocalTicketStore is the smallest seam onto the existing tickets table
// CreateExternalTicket needs: find the conversation's canonical open
// ticket (PRODUCT.6-K2 section 1 — the exact rule already used by
// internal/inbox/adapters.PostgresInboundStore.FindOpenByConversation, not
// invented here) and enrich it with the PRODUCT.6-D projection columns.
// Never creates a ticket — CreateExternalTicket only enriches an existing
// one.
type LocalTicketStore interface {
	// FindActiveByConversation returns the conversation's canonical
	// non-closed/non-resolved ticket, or nil if none exists (PRODUCT.6-O1:
	// the read-oriented name for the same primitive CreateExternalTicket
	// calls FindEnrichmentCandidate).
	FindActiveByConversation(ctx context.Context, conversationID uuid.UUID) (*ticketsdomain.Ticket, error)
	// FindEnrichmentCandidate is the create path's name for
	// FindActiveByConversation — same query, same semantics, kept as a
	// separate interface method only so PRODUCT.6-K2 call sites read
	// naturally as "the ticket I am about to enrich".
	FindEnrichmentCandidate(ctx context.Context, conversationID uuid.UUID) (*ticketsdomain.Ticket, error)
	// OpenedBy is the person whose confirmed external create opened the ticket;
	// nil when it was not opened that way.
	OpenedBy(ctx context.Context, ticketID uuid.UUID) (*uuid.UUID, error)
	// EnrichExternalProjection sets the PRODUCT.6-D projection columns on
	// an existing ticket. Idempotent: repeating it with the same values is
	// a no-op. Must reject (return an error) if the ticket already carries
	// a DIFFERENT external_ticket_id than the one being written — a local
	// ticket is enriched by exactly one external create attempt in V1.
	EnrichExternalProjection(ctx context.Context, ticketID uuid.UUID, provider, externalTicketID, externalStatus, externalStatusLabel string, syncedAt time.Time) error
	// EnrichFromStatusAttempt is EnrichExternalProjection for the projection of a confirmed STATUS attempt (H1). In one session it serializes the projections of the
	// ticket and writes ONLY if no later attempt of the same local ticket was confirmed already (a later change reached the CRM after this one, so its status is
	// the newer one); applied=false means "discarded because superseded" and nothing was written. The caller records the discard.
	EnrichFromStatusAttempt(ctx context.Context, attemptID, ticketID uuid.UUID, provider, externalTicketID, externalStatus, externalStatusLabel string, syncedAt time.Time) (applied bool, err error)
}

// AttemptStore is the durable safety foundation from PRODUCT.6-K1
// (internal/tickets/adapters.AttemptStore satisfies this without
// modification — same method set).
type AttemptStore interface {
	// Acquire also enforces (PRODUCT.6-M5) that at most one blocking
	// attempt (in_flight/confirmed_success/outcome_unknown) may exist per
	// (tenant, localTicketID) — a durable DB invariant, not a process
	// mutex, so it holds across browsers/devices/processes. localTicketID
	// is required and stored on the newly acquired row immediately, before
	// any provider call.
	Acquire(ctx context.Context, conversationID, localTicketID, actorUserID uuid.UUID, idempotencyKey, requestHash string) (*ticketsdomain.ExternalCreateAttempt, bool, error)
	MarkConfirmedSuccess(ctx context.Context, attemptID uuid.UUID, provider, externalTicketID string) (*ticketsdomain.ExternalCreateAttempt, error)
	MarkConfirmedFailure(ctx context.Context, attemptID uuid.UUID) (*ticketsdomain.ExternalCreateAttempt, error)
	MarkOutcomeUnknown(ctx context.Context, attemptID uuid.UUID) (*ticketsdomain.ExternalCreateAttempt, error)
	MarkProjectionSynced(ctx context.Context, attemptID, localTicketID uuid.UUID) (*ticketsdomain.ExternalCreateAttempt, error)
}

// ErrCaseNotInConversation: the demand (service case) named by a create request is not linked to a service session of that conversation, or
// the caller cannot see it. Nothing is created.
var ErrCaseNotInConversation = errors.New("tickets: the demand does not belong to this conversation")

// CaseTicketStore (optional, K3G-CRM-INTEGRATION.md) gives ONE demand of a conversation its own local ticket, so a group with several demands can
// carry one external ticket per demand. The ticket is a topic-scoped row of the same `tickets` table (one per case, unique in the database), and it
// goes through exactly the same create attempt, outcome_unknown and reconciliation as the conversation ticket: there is no second mechanism.
// AttemptKeyLookup (optional on an AttemptStore): the attempt this tenant already recorded under an Idempotency-Key, or nil. The create flow asks it
// BEFORE the "already linked" short cut, so the same key with another payload is always a mismatch (Codex review MEDIUM).
type AttemptKeyLookup interface {
	FindByKey(ctx context.Context, idempotencyKey string) (*ticketsdomain.ExternalCreateAttempt, error)
}

type CaseTicketStore interface {
	// EnsureCaseTicket returns the case's local ticket, creating it (open, topic-scoped) when it does not exist yet. ErrCaseNotInConversation when
	// the case is not linked to a session of the conversation.
	EnsureCaseTicket(ctx context.Context, conversationID, caseID uuid.UUID, subject string) (*ticketsdomain.Ticket, error)
}

// CaseTicketFinder (optional on a LocalTicketStore) finds the ticket ONE demand of a conversation already has. It never creates one: the writes on a ticket
// (note, follow-up, status) name the demand when the conversation has several, as in a group, where "the conversation's active ticket" is any of them.
type CaseTicketFinder interface {
	// FindActiveByCase returns the case's non-closed/non-resolved local ticket, or nil. ErrCaseNotInConversation when the case is not linked to a session of
	// the conversation, or its ticket is another conversation's.
	FindActiveByCase(ctx context.Context, conversationID, caseID uuid.UUID) (*ticketsdomain.Ticket, error)
}

// ConversationCompanyScope (optional) says which provider companies a conversation is TIED to on the tenant's connection. Today only a group
// conversation is tied (wa_groups.account_id and its additional accounts, through account_external_links of that connection): a person in the
// group is never the source of the company. groupHasAccount is true when the group has an OMNIRA company at all, even one with no link to this
// connection (the caller then refuses: it cannot prove the selection matches the group).
type ConversationCompanyScope interface {
	LinkedCompanies(ctx context.Context, conversationID, connectionID uuid.UUID) (externalIDs []string, groupHasAccount bool, err error)
}
