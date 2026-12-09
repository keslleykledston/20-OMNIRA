package ports

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/flows/domain"
)

// ConversationFacts is what the engine needs to know about a conversation. LoadConversation returns it under a row lock
// held until the surrounding transaction ends, which is what serializes events of one conversation.
type ConversationFacts struct {
	ID, TenantID   uuid.UUID
	Kind           string // conversations.conversation_kind
	Status         string
	AutomationMode domain.AutomationMode
	AssignedTo     *uuid.UUID
	// HeldExternally: an external application holds the conversation (ADR-0048). assigned_to_user_id stays NULL for it, so the bot must be told
	// explicitly: it never speaks over, starts on, or routes a conversation an application holds.
	HeldExternally bool
	QueueID        *uuid.UUID
	ConnectionID   *uuid.UUID
	Provider       string
	// IdentityConflict is true while an identity-resolution conflict is open for the contact (ADR-0018): customer automation
	// is suspended for that person until a human decides. An unclassified contact is NOT a conflict.
	IdentityConflict          bool
	ContactID                 *uuid.UUID
	ContactName, ContactPhone string
	ContactKind               string
	ActiveCustomerAccountID   *uuid.UUID
}

type InboundMessage struct {
	ID   uuid.UUID
	Text string
	At   time.Time
}

type CustomerCandidate struct {
	AccountID uuid.UUID `json:"id"`
	Name      string    `json:"name"`
}

type TicketSummary struct {
	Count        int
	FirstID      string
	FirstSubject string
}

type SendStatus string

const (
	SendQueued       SendStatus = "queued"
	SendReplayed     SendStatus = "replayed"
	SendWindowClosed SendStatus = "window_closed"
	SendNoChannel    SendStatus = "no_channel"
)

// RunRepository persists runs and reads the conversation. Every method runs in the engine's tenant system session.
type RunRepository interface {
	LoadConversation(ctx context.Context, id uuid.UUID) (*ConversationFacts, error)
	LoadInboundMessage(ctx context.Context, conversationID, messageID uuid.UUID) (*InboundMessage, error)
	// RunByEvent finds the run that already consumed this inbound message (as its trigger or as a later answer), so a
	// redelivered event is recognised even after its run has ended.
	RunByEvent(ctx context.Context, eventID string) (*domain.FlowRun, error)
	ActiveRun(ctx context.Context, conversationID uuid.UUID) (*domain.FlowRun, error)
	GetRun(ctx context.Context, id uuid.UUID) (*domain.FlowRun, error)
	CandidateFlows(ctx context.Context) ([]*domain.Flow, error)
	CreateRun(ctx context.Context, run *domain.FlowRun) error
	SaveRun(ctx context.Context, run *domain.FlowRun) error
	AppendExecution(ctx context.Context, e *domain.NodeExecution) error
	SetAutomationMode(ctx context.Context, conversationID uuid.UUID, mode domain.AutomationMode) error
}

// FlowLookup is an optional RunRepository capability: one PUBLISHED flow of the session tenant by id, only of the types a routing destination
// may start (INBOUND, AFTER_HOURS). domain.ErrNotFound when it is absent, unpublished, archived, of another type or of another tenant.
type FlowLookup interface {
	FlowByID(ctx context.Context, id uuid.UUID) (*domain.Flow, error)
}

// VersionReader loads published versions (the FlowRepository satisfies it).
type VersionReader interface {
	GetVersion(ctx context.Context, id uuid.UUID) (*domain.FlowVersion, error)
}

// Effects is everything a node may do to the rest of OMNIRA. Nodes never touch SQL or providers directly: the real
// implementation runs inside the same transaction as the step; the simulator swaps in a recording fake.
type Effects interface {
	CustomerCandidates(ctx context.Context, contactID uuid.UUID) ([]CustomerCandidate, error)
	// ValidateCustomer checks that accountID is an ACTIVE company of this conversation's own contact. It writes nothing: the
	// chosen company is recorded on the run and on the ticket, never on the conversation (ADR-0017/0018).
	ValidateCustomer(ctx context.Context, conversationID, accountID uuid.UUID) error
	OpenTickets(ctx context.Context, f *ConversationFacts) (TicketSummary, error)
	// EnsureTicket makes the conversation's ticket real; customerAccountID (already validated) is stored on the ticket.
	EnsureTicket(ctx context.Context, conversationID uuid.UUID, subject, priority string, customerAccountID *uuid.UUID) (ticketID uuid.UUID, created bool, err error)
	// AssignQueue routes the conversation to queueID, or to the tenant's default queue when nil.
	AssignQueue(ctx context.Context, conversationID uuid.UUID, queueID *uuid.UUID) error
	// Handoff moves the conversation to humans (queue + automation_mode=waiting_human).
	Handoff(ctx context.Context, conversationID uuid.UUID, queueID *uuid.UUID) error
	SendText(ctx context.Context, conversationID uuid.UUID, text, idempotencyKey string) (SendStatus, error)
}

// SectorOption is one active sector of the company, as a menu offers it.
type SectorOption struct {
	ID   uuid.UUID
	Name string
}

// RoutingEffects is an optional Effects capability (ADR-0044): the routing nodes ask the SHARED services about schedules, availability and
// sectors and ask the routing engine to route. A flow never re-implements those rules; an Effects without this capability makes the
// routing nodes take their error port.
//
// Place states: "open" | "closed" | "unavailable" (the queue or sector is gone or inactive) for schedules; "available" | "unavailable" |
// "closed" | "missing" for availability (open, and somebody eligible right now). Overflow outcomes: "assigned" | "queued" |
// "waiting_open" | "manual".
type RoutingEffects interface {
	Schedule(ctx context.Context, kind string, id uuid.UUID) (string, error)     // kind: "queue" | "sector"
	Availability(ctx context.Context, kind string, id uuid.UUID) (string, error) // kind: "queue" | "sector"
	ActiveSectors(ctx context.Context) ([]SectorOption, error)
	// AssignSector routes the conversation to the best queue of the sector ("assigned") or reports "unavailable" (inactive, gone, no usable queue).
	AssignSector(ctx context.Context, conversationID, sectorID uuid.UUID) (string, error)
	// ApplyOverflow also returns who now owns the conversation when the outcome is "assigned" (nil otherwise), so the running flow's picture of the
	// conversation is not left stale for the nodes that follow.
	ApplyOverflow(ctx context.Context, conversationID uuid.UUID) (string, *uuid.UUID, error)
}

// CustomerCloser is an optional Effects capability: close the attendance because the CONTACT asked for it (the system is
// the actor). It must be idempotent, close the local tickets like an agent's finalize and record source "system".
type CustomerCloser interface {
	CloseByCustomer(ctx context.Context, conversationID uuid.UUID, command string) error
}

// ConversationCloser is an optional Effects capability (ADR-0045): the flow itself closes the attendance (the contact stopped answering). The system is the
// actor; the closure is recorded with source "system" and the given reason (an attendance close reason: no_response, resolved, other). Idempotent.
type ConversationCloser interface {
	CloseByFlow(ctx context.Context, conversationID uuid.UUID, reason, note string) error
}

// ServiceFlow is an optional Effects capability (ADR-0049 phase 6): the flow works the attendance's service session. The implementation acts as the SYSTEM, signs
// what it writes "flow", and is idempotent per (run, seq). It may only touch the conversation the run is attending. An environment without the service-context
// module simply does not implement it, and the nodes take their error port.
type ServiceFlow interface {
	ServiceStart(ctx context.Context, conversationID, runID uuid.UUID, seq int) (protocol string, created bool, err error)
	ServiceClassify(ctx context.Context, conversationID, runID uuid.UUID, seq int, categoryCode string) error
	ServiceTask(ctx context.Context, conversationID, runID uuid.UUID, seq int, title, description, priority string) error
	ServiceOpenCase(ctx context.Context, conversationID, runID uuid.UUID, seq int, title, description, priority string) (caseNumber string, err error)
	ServiceClose(ctx context.Context, conversationID, runID uuid.UUID, seq int, resultCode, note string) (closed bool, err error)
}

// ChoiceOption is one tappable option of a menu sent as buttons/list.
type ChoiceOption struct {
	ID    string
	Title string
}

// ChoiceSender is an optional Effects capability: send a menu as buttons/list where the channel supports it (it falls back
// to the numbered text itself otherwise). text is the numbered text menu, question the sentence above the options.
type ChoiceSender interface {
	SendChoice(ctx context.Context, conversationID uuid.UUID, text, question string, options []ChoiceOption, idempotencyKey string) (SendStatus, error)
}

// AIClassification is a SUGGESTION: the executor decides what to do with it (route or fall back).
type AIClassification struct {
	IntentID   string
	Confidence float64
}

// AIGateway is what the AI nodes use. The real implementation sits on the platform's provider-neutral TextGenerator and the
// AI usage ledger; the simulator supplies scenario-defined answers so a simulation never calls a model.
type AIGateway interface {
	Classify(ctx context.Context, conversationID uuid.UUID, text string, intents []domain.AIIntent) (AIClassification, error)
	Extract(ctx context.Context, conversationID uuid.UUID, text string, fields []domain.AIField) (map[string]string, error)
	Summarize(ctx context.Context, conversationID uuid.UUID, maxMessages int) (string, error)
}

// MessageSource gives the summarizer the contact's recent text messages (tenant session, RLS).
type MessageSource interface {
	RecentInboundTexts(ctx context.Context, conversationID uuid.UUID, limit int) ([]string, error)
}

// HTTPCall is one call of the HTTP node (ADR-0019 addendum). It names a destination of the tenant by id; the URL, the host and the
// credential come from that destination, never from the flow.
type HTTPCall struct {
	RunID         uuid.UUID
	NodeID        string
	DestinationID uuid.UUID
	Method        string
	Path          string // already rendered and path-escaped; "" = the destination's base path
	Query         [][2]string
	Headers       [][2]string
	Body          []byte // JSON, or nil
	Timeout       time.Duration
}

// HTTP outcomes. Only "success" (a 2xx answer) carries a body.
const (
	HTTPSuccess     = "success"
	HTTPStatusError = "http_error"   // answered, not 2xx (a 3xx is never followed)
	HTTPTimeout     = "timeout"      // no answer in time
	HTTPBlocked     = "blocked"      // the destination resolves to an address the platform never calls
	HTTPRateLimited = "rate_limited" // the company reached its calls per minute
	HTTPTooLarge    = "too_large"    // the answer exceeds the size limit
	HTTPUnavailable = "unavailable"  // the destination is unknown, inactive or of another company
	HTTPFailed      = "error"        // connection, TLS or any other failure
)

type HTTPResult struct {
	Outcome    string
	Status     int
	Body       []byte
	Host       string
	DurationMs int
}

// HTTPCaller is an optional Effects capability: the real one checks the destination of the SESSION tenant, the limits and the network
// policy, makes the call and records it (host, method, status, duration; never the body nor a secret). An error is an infrastructure
// failure (the step is retried); every outcome of the call itself is a result. Without it the node takes its error port.
type HTTPCaller interface {
	CallHTTP(ctx context.Context, call HTTPCall) (HTTPResult, error)
}
