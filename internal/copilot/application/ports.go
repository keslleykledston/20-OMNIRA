package application

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/omnira/omnira/internal/copilot/domain"
)

var (
	ErrDisabled      = errors.New("copilot: disabled")
	ErrUnavailable   = errors.New("copilot: the assistant is unavailable")
	ErrNoBudget      = errors.New("copilot: the AI budget does not allow this call")
	ErrBadRequest    = errors.New("copilot: invalid request")
	ErrMediaDisabled = errors.New("copilot: looking at files is not enabled on this server")
	ErrNotFound      = errors.New("copilot: not found")
	// ErrAccessLost: the person lost access to the conversation (or to the assistant) while the answer was being prepared: nothing is delivered, stored or proposed.
	ErrAccessLost     = errors.New("copilot: access to the conversation was lost")
	ErrContextChanged = errors.New("copilot: the context changed")
	ErrProposalState  = errors.New("copilot: the proposal is not in a state that allows this")
	ErrHashMismatch   = errors.New("copilot: the confirmation does not match the proposal's content")
	ErrNotEnabled     = errors.New("copilot: this action is not enabled yet")
	ErrBusy           = errors.New("copilot: another question of this session is being answered")
	ErrCapacity       = errors.New("copilot: too many CRM operations of the assistant are running on this server")
	ErrToolLimit      = errors.New("copilot: tool limit reached")
	errToolUnknown    = errors.New("copilot: unknown tool")
	errToolBadArgs    = errors.New("copilot: invalid tool arguments")
)

// Env is what every tool runs under: fixed by the SERVER from the authenticated request, never by the model.
type Env struct {
	TenantID       uuid.UUID
	UserID         uuid.UUID
	ConversationID uuid.UUID
	CompanyID      string
}

type ConversationInfo struct {
	Kind   string // private | group
	Title  string
	Status string
	Open   bool
}

type MessageView struct {
	ID        uuid.UUID
	Direction string
	At        time.Time
	Text      string
	Private   bool
	Media     string // "" | image | audio | video | document ...
}

type MediaView struct {
	MessageID uuid.UUID
	Kind      string // transcript | description | text
	Status    string
	Engine    string
	Text      string
	Suspect   bool
}

// MediaBlob is one authorized file of the CURRENT conversation, ready to be shown to the model: bytes read from the cleared area, type confirmed from the bytes
// themselves, size and digest verified. It is never stored by the assistant and never leaves the process except inside the one model call that asked for it.
type MediaBlob struct {
	MessageID uuid.UUID
	Kind      string // image | pdf | audio | video
	MIME      string
	Data      []byte
}

// MediaRefusal: why a file was NOT handed to the model. Reason is a closed set (not_found, not_clean, purged, too_large, unsupported_type, type_mismatch, integrity_mismatch, not_available,
// not_permitted, empty): it reaches the model as a fact to report, never as content.
type MediaRefusal struct{ Reason string }

func (e *MediaRefusal) Error() string { return "media refused: " + e.Reason }

type TicketRow struct {
	ID, Title, StatusCode, StatusLabel, Assignee string
	UpdatedAt                                    time.Time
	Linked, Active                               bool
}

type TicketList struct {
	State   string
	Items   []TicketRow
	HasMore bool
	Total   int
}

type TimelineRow struct {
	Author, Type, Text string
	At                 time.Time
	Private            *bool
	Attachments        []string
}

type TicketDetailView struct {
	State                                                 string
	ID, Title, StatusCode, StatusLabel, Assignee, Company string
	Description                                           string
	Timeline                                              []TimelineRow
}

// Backend reads what the assistant may look at, always scoped to Env (tenant, conversation, company) and run as the agent: it is the ONLY way a tool
// touches data, and none of its methods take a tenant, conversation or company from the model.
type Backend interface {
	ConversationInfo(ctx context.Context, env Env) (ConversationInfo, error)
	RecentMessages(ctx context.Context, env Env, limit int) ([]MessageView, error)
	SearchMessages(ctx context.Context, env Env, query string, limit int) ([]MessageView, error)
	MediaAnalysis(ctx context.Context, env Env, messageID uuid.UUID) (*MediaView, error)
	// MediaContent returns the file of a message of THIS conversation, or a *MediaRefusal. maxBytes is the ceiling for this file (already the smaller of the per-kind
	// ceiling and what is left of the answer's budget); the file is refused before it is read when its recorded size is above it, and again after reading.
	MediaContent(ctx context.Context, env Env, messageID uuid.UUID, maxBytes int64) (*MediaBlob, error)
	ListTickets(ctx context.Context, env Env, scope string, page int) (*TicketList, error)
	GetTicket(ctx context.Context, env Env, externalID string) (*TicketDetailView, error)
	// CompanyAllowed: nil when env.CompanyID is one of the conversation's companies (or empty); ErrContextChanged when it is not. A CRM that cannot be asked is not a refusal.
	CompanyAllowed(ctx context.Context, env Env) error
	// StillAuthorized re-checks, in a fresh short session as the person (a delegate: the hub, contract and grant live), that the assistant and the conversation are still theirs:
	// nil, or ErrAccessLost. Asked after every tool round and before the exchange is stored, so a revocation during the question ends it.
	StillAuthorized(ctx context.Context, env Env) error
}

// NewProposal is a proposal as the model asked for it, already validated.
type NewProposal struct {
	Kind       domain.ProposalKind
	CompanyID  string
	Summary    string
	Payload    json.RawMessage
	Visibility string
}

// Store persists the private session. Every method runs in its own short database session as the agent (RLS: author only): none is called while the
// model is thinking.
type Store interface {
	EnsureSession(ctx context.Context, tenantID, userID, conversationID uuid.UUID) (domain.Session, error)
	// History: the last messages of the session for this company (messages of another company are not returned), oldest first.
	History(ctx context.Context, s domain.Session, companyID string, limit int) ([]domain.Message, error)
	// Answered: the stored answer (and its proposals) for a request already served, if any.
	Answered(ctx context.Context, s domain.Session, requestID string) (*domain.Message, []domain.Proposal, error)
	// SaveExchange stores the question, the answer and its proposals in one transaction.
	SaveExchange(ctx context.Context, s domain.Session, requestID, companyID, question string, answer domain.Message, proposals []NewProposal) (domain.Message, []domain.Proposal, error)
	Snapshot(ctx context.Context, s domain.Session, limit int) ([]domain.Message, []domain.Proposal, error)
	Clear(ctx context.Context, s domain.Session) error
	GetProposal(ctx context.Context, s domain.Session, id uuid.UUID) (*domain.Proposal, error)
	// Transition moves a proposal from one state to another atomically (false when it was not in `from`), optionally replacing the payload.
	// BeginExecution moves a proposal proposed→executing ONLY if its content is still the one whose hash was confirmed (an edit in between makes it false).
	BeginExecution(ctx context.Context, s domain.Session, id uuid.UUID, payloadHash string) (bool, error)
	Transition(ctx context.Context, s domain.Session, id uuid.UUID, from, to domain.ProposalState, edit *Edit, result json.RawMessage, errText string) (bool, error)
}

// Edit replaces the content of a proposal (a person edited it): the hash is recomputed by the caller.
type Edit struct {
	Payload     json.RawMessage
	PayloadHash string
	Summary     string
	Visibility  string
}

// ExecEnv is what an executor needs besides the proposal; it re-authorizes everything itself.
type ExecEnv struct {
	Env
	Proposal domain.Proposal
}

// Outcome of an execution.
type Outcome string

const (
	OutcomeDone      Outcome = "done"
	OutcomeUncertain Outcome = "uncertain" // the write may or may not have happened (a timeout on a CRM without idempotency): never retried by itself
	OutcomeFailed    Outcome = "failed"
)

// ExecError is a failure whose text is safe to show the agent (a refusal of a rule, never a driver or network error).
type ExecError struct {
	Msg  string
	Code string // one of domain.FailureCodes; "" = "failed"
}

func (e *ExecError) Error() string { return e.Msg }

// Executor runs a CONFIRMED proposal through the existing services (ticket note/follow-up/status/create, notes, demands). It is the only code that writes
// on behalf of the assistant and it runs only after a person's confirmation bound to the content hash.
type Executor interface {
	Supports(kind domain.ProposalKind) bool
	Execute(ctx context.Context, e ExecEnv) (json.RawMessage, Outcome, error)
}
