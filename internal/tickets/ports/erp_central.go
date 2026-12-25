package ports

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	ticketsdomain "github.com/omnira/omnira/internal/tickets/domain"
)

var (
	// ErrCaseHasOtherTicket: the demand already carries another ERP ticket ("one ticket per demand", 000233); nothing changes.
	ErrCaseHasOtherTicket = errors.New("tickets: the demand already has another ERP ticket")
	// ErrTicketLinkedElsewhere: that ERP ticket is already tied to another local ticket of the tenant; nothing changes (and nothing is said about which).
	ErrTicketLinkedElsewhere = errors.New("tickets: the ERP ticket is already linked to another demand")
)

// MessageBrief is what the preview shows about ONE selected message: ids, who wrote it (a class, never a name or number), when, what kind and how big. Never the text.
type MessageBrief struct {
	ID         uuid.UUID
	Direction  string // inbound | outbound
	Kind       string // text | image | audio | ...
	CreatedAt  time.Time
	TextChars  int
	IsEvidence bool // the message is evidence of the demand the preview names
}

// NewWriteIntent is what a preview leaves behind: a hash of the payload and the hash of the random token it answered.
type NewWriteIntent struct {
	ConversationID   uuid.UUID
	ActorUserID      uuid.UUID
	Action           string
	ServiceCaseID    *uuid.UUID
	ExternalTicketID string
	PayloadHash      string
	TokenHash        string
	ExpiresAt        time.Time
}

// EquivalentWriteState says what ANOTHER confirmation of the same operation (same company, conversation, ERP ticket and payload) is doing.
type EquivalentWriteState string

const (
	EquivalentNone          EquivalentWriteState = ""               // nothing blocks
	EquivalentInProgress    EquivalentWriteState = "in_progress"    // consumed (or sending) and not settled yet
	EquivalentUncertain     EquivalentWriteState = "uncertain"      // sent, the ERP's answer was lost: it may already be there
	EquivalentRecentSuccess EquivalentWriteState = "recent_success" // confirmed by the ERP in the last 10 minutes
)

// IntentOutcome says what asking to consume a token found.
type IntentOutcome string

const (
	IntentConsumed   IntentOutcome = "consumed"   // this call consumed it: it may write
	IntentReplay     IntentOutcome = "replay"     // consumed before by the SAME key and payload: the idempotent flow answers what happened
	IntentUnknown    IntentOutcome = "unknown"    // no such intent for this person, conversation and ticket
	IntentExpired    IntentOutcome = "expired"    //
	IntentUsed       IntentOutcome = "used"       // consumed by another key (or without a key to compare)
	IntentMismatched IntentOutcome = "mismatched" // the payload (or the demand/ticket) differs from the one previewed
)

// ERPCentralStore is what the ERP central needs beyond the existing ticket stores (adapters.ERPCentralStore). Everything runs in the caller's session (RLS).
type ERPCentralStore interface {
	// Enabled reads the company's group_erp_central switch (group_ops_flag: member, Hub delegate or Hub reach alike).
	Enabled(ctx context.Context, tenant uuid.UUID) (bool, error)
	// HubStatusAllowed reads the company's hub_ticket_status switch (on unless the company turned it off).
	HubStatusAllowed(ctx context.Context, tenant uuid.UUID) (bool, error)
	// CaseInConversation: the demand exists for the caller and is tied to this conversation (origin or linked session).
	CaseInConversation(ctx context.Context, tenant, conversation, caseID uuid.UUID) (bool, error)
	// CaseEvidenceMessageIDs: the (non-private) messages the demand holds as evidence, oldest first, at most limit+1 (the caller sees whether it went over). Under the caller's RLS.
	CaseEvidenceMessageIDs(ctx context.Context, tenant, caseID uuid.UUID, limit int) ([]uuid.UUID, error)
	// TicketOfCase returns the local ticket of the demand (any status), or nil.
	TicketOfCase(ctx context.Context, tenant, caseID uuid.UUID) (*ticketsdomain.Ticket, error)
	// LinkedExternalIDs: which of these ERP ids are already tied to a local ticket the caller can see.
	LinkedExternalIDs(ctx context.Context, provider string, ids []string) (map[string]bool, error)
	// LinkExisting gives the demand its local ticket (the same row the create flow uses) and ties the ERP ticket to it, in the caller's session: idempotent for the same
	// ERP id (replayed=true); ErrCaseHasOtherTicket / ErrTicketLinkedElsewhere otherwise. It never writes to the ERP.
	LinkExisting(ctx context.Context, conversation, caseID uuid.UUID, subject, provider, externalID, status, statusLabel string) (replayed bool, local *ticketsdomain.Ticket, err error)
	// DescribeMessages returns the briefs of the selected messages of the conversation (never a private note) in the order asked; ok=false when one is not of the conversation.
	DescribeMessages(ctx context.Context, tenant, conversation uuid.UUID, ids []uuid.UUID, caseID *uuid.UUID) (briefs []MessageBrief, ok bool, err error)
	// UnresolvedFollowup: a follow-up of this ticket with THIS request hash whose outcome is unknown (the ERP may have it) and that nobody resolved yet; its id and idempotency key.
	UnresolvedFollowup(ctx context.Context, tenant, localTicket uuid.UUID, requestHash string) (attemptID uuid.UUID, idempotencyKey string, found bool, err error)
	// DisplayName of the person (their own name, never an e-mail), "" when none.
	DisplayName(ctx context.Context, user uuid.UUID) (string, error)
	CreateIntent(ctx context.Context, in NewWriteIntent) (uuid.UUID, error)
	// EquivalentWrite serializes the EQUIVALENT operation (an advisory lock on tenant, conversation, ERP ticket and payload hash, held until the caller's transaction ends) and says
	// whether a confirmation of it made with ANOTHER token and key is in progress, uncertain or recently successful. A definitive failure and a released token never block.
	EquivalentWrite(ctx context.Context, tenant, conversation uuid.UUID, externalTicketID, payloadHash, tokenHash, idempotencyKey string, now time.Time) (EquivalentWriteState, uuid.UUID, error)
	// ConsumeIntent: a conditional UPDATE (one winner). See IntentOutcome.
	ConsumeIntent(ctx context.Context, tenant uuid.UUID, conversation, actor uuid.UUID, tokenHash, payloadHash, externalTicketID string, caseID *uuid.UUID, idempotencyKey string, now time.Time) (IntentOutcome, error)
	// ReleaseIntent gives back a token whose write was refused before anything left (nothing was sent): only the one consumed by this key.
	ReleaseIntent(ctx context.Context, tenant, actor uuid.UUID, tokenHash, idempotencyKey string) error
}
