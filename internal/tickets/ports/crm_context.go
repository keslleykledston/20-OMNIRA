package ports

import (
	"context"
	"time"

	"github.com/google/uuid"
	ticketsdomain "github.com/omnira/omnira/internal/tickets/domain"
)

// StatusEventRecorder (optional) keeps the provider status a linked ticket was SEEN moving to (000233 ticket_external_status_events): what the
// conversation timeline shows the agent. source is "poll" or "refresh".
type StatusEventRecorder interface {
	RecordExternalStatusChange(ctx context.Context, t *ticketsdomain.Ticket, toStatus, toLabel, source string, at time.Time) error
}

// DueLinkedTicket is a linked, still-open local ticket the poller should look at again.
type DueLinkedTicket struct {
	TenantID uuid.UUID
	TicketID uuid.UUID
}

// StatusPollStore is the poller's view of the tickets table.
type StatusPollStore interface {
	// DueLinkedTickets (platform session, every tenant): linked tickets whose local status is open and whose provider status is not known closed,
	// not synced for at least minAge and not backing off, by next attempt (then oldest sync), at most limit.
	DueLinkedTickets(ctx context.Context, closedCodes []string, minAge time.Duration, limit int) ([]DueLinkedTicket, error)
	// GetLinkedTicket (tenant session) reads one ticket; nil when gone.
	GetLinkedTicket(ctx context.Context, ticketID uuid.UUID) (*ticketsdomain.Ticket, error)
	// TouchSynced marks the ticket read successfully (so the poller rotates) and clears its backoff.
	TouchSynced(ctx context.Context, ticketID uuid.UUID, at time.Time) error
	// MarkPollFailed pushes the ticket's next attempt back (5 min x 2^failures, at most 6 h): failing tickets never take every batch.
	MarkPollFailed(ctx context.Context, ticketID uuid.UUID, at time.Time) error
	// BackOffTickets (platform session) is MarkPollFailed for tickets of a tenant whose own session could not be opened.
	BackOffTickets(ctx context.Context, tenantID uuid.UUID, ticketIDs []uuid.UUID, at time.Time) error
	EnrichExternalProjection(ctx context.Context, ticketID uuid.UUID, provider, externalTicketID, externalStatus, externalStatusLabel string, syncedAt time.Time) error
	StatusEventRecorder
}

// CompanyCandidate is a provider company the conversation is tied to in OMNIRA (never resolved from a participant's phone).
type CompanyCandidate struct {
	ExternalID string
	AccountID  string // the OMNIRA account behind the external company: the web panel names the company by it (the service session's customer_id)
	Primary    bool
	Source     string // "group" (wa_groups) or "contact" (contact_account_links)
}

// LinkedTicket is a local ticket of the conversation with its CRM projection.
type LinkedTicket struct {
	Ticket        ticketsdomain.Ticket
	ServiceCaseID *uuid.UUID
	// who opened it in the CRM; the name is empty when the person has none or is not readable by the caller
	OpenedBy     *uuid.UUID
	OpenedByName string
}

// CRMContextStore reads what OMNIRA itself knows about the conversation's customer and tickets (no provider call).
type CRMContextStore interface {
	CompanyCandidates(ctx context.Context, conversationID, connectionID uuid.UUID) ([]CompanyCandidate, error)
	ConversationTickets(ctx context.Context, conversationID uuid.UUID, limit int) ([]LinkedTicket, error)
}
