package application

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/omnira/omnira/internal/groupai/domain"
	"github.com/omnira/omnira/internal/intelligence/contextwindow"
)

// The ports of the contextual copilot (group-operations F7). Every method opens its own short system session: no transaction is ever held across a model call.

// ErrCopilotAborted: the world changed while the model answered (the company's switch or the group's AI consent went OFF, the group is gone); nothing is written.
var ErrCopilotAborted = errors.New("groupai: the copilot work was cancelled meanwhile")

// CopilotJob is one claimed job: the group conversation to read and what is waiting in it.
type CopilotJob struct {
	ID, TenantID, ConversationID uuid.UUID
	FirstAt, LastAt              time.Time
	LastMessageID                uuid.UUID
	Count                        int // messages merged into the job (Count-1 of them were deduplicated)
	Attempt                      int
}

// CopilotEligibility is what lets a group be read at all: the company's switch AND the group's collection + AI consent.
type CopilotEligibility struct {
	Flag         bool
	IsGroup      bool
	GroupEnabled bool
	AIEnabled    bool
}

func (e CopilotEligibility) Reason() string {
	switch {
	case !e.Flag:
		return "flag_off"
	case !e.IsGroup || !e.GroupEnabled || !e.AIEnabled:
		return "ai_not_enabled"
	}
	return ""
}

// CopilotMessage is a new message of the group as the copilot reads it.
type CopilotMessage struct {
	ID      uuid.UUID
	Author  string
	Inbound bool
	Type    string
	Body    string
	At      time.Time
}

// CopilotSubjectView is the short summary of an OPEN subject the model gets (however old it is).
type CopilotSubjectView struct {
	ID         uuid.UUID
	Title      string
	Status     string
	OpenedAt   time.Time
	Evidences  int
	OriginText string
	Tickets    []string // external ticket ids already tied to the subject
}

// CopilotObligationView is a pending reply, summarised.
type CopilotObligationView struct {
	OriginText string
	OriginAt   time.Time
	CaseID     *uuid.UUID
}

// CopilotInput is the minimum the model gets: the new messages (never the whole history), the open subjects and the open obligations.
type CopilotInput struct {
	Watermark   *CopilotWatermark // where the reading stood when this input was read
	Messages    []CopilotMessage
	Analyzed    []uuid.UUID // the ids of Messages: what this run covers (the overlap set behind the watermark keeps them, so none is analyzed twice)
	LastID      uuid.UUID   // the last message covered (the new watermark when the run commits)
	LastAt      time.Time
	HasMore     bool
	Subjects    []CopilotSubjectView
	Obligations []CopilotObligationView
	// Snapshot is the state of every possible target (the subjects shown and the messages read), read together with the input: it is what the model's suggestions stand on.
	Snapshot domain.StateSnapshot
}

type CopilotWatermark struct {
	MessageID uuid.UUID
	At        time.Time
}

// CopilotToCommit is one validated suggestion with the state hash it stands on (as the model saw it).
type CopilotToCommit struct {
	domain.Suggestion
	StateHash string
}

// CopilotCommit is everything a run writes, in ONE transaction: the suggestions and the watermark.
type CopilotCommit struct {
	Job         CopilotJob
	Watermark   *CopilotWatermark // the one Load saw; the commit is stale when it is not the current one
	Analyzed    []uuid.UUID       // the messages this run read (see CopilotInput.Analyzed)
	LastID      uuid.UUID
	LastAt      time.Time
	Suggestions []CopilotToCommit
	Snapshot    domain.StateSnapshot // the state the model saw (to compare with the state at commit time)
	Provider    string
	Model       string
}

type CopilotCommitResult struct {
	Proposed        int
	SupersededState int
	SupersededStale int
	Duplicates      int
	DroppedEvidence int
	Requeued        bool
	Stale           bool
}

// CopilotStore is the persistence of the copilot's queue and suggestions (adapters.CopilotStore).
type CopilotStore interface {
	// Claim leases up to limit pending jobs the policy says are READY at `now` (debounce silence reached or maximum wait reached), recovering the ones whose lease expired.
	Claim(ctx context.Context, now time.Time, policy contextwindow.Policy, limit int, lease time.Duration) ([]CopilotJob, error)
	Complete(ctx context.Context, j CopilotJob, skipReason string, now time.Time) (bool, error)
	Retry(ctx context.Context, j CopilotJob, errorClass string, now time.Time, delay time.Duration) (bool, error)
	Dead(ctx context.Context, j CopilotJob, errorClass string, now time.Time) (bool, error)
	// Maintain expires the proposed suggestions older than ttl and purges finished jobs older than keep.
	Maintain(ctx context.Context, now time.Time, ttl, keep time.Duration) (expired int, err error)

	Eligibility(ctx context.Context, tenantID, conversationID uuid.UUID) (CopilotEligibility, error)
	Load(ctx context.Context, j CopilotJob, maxMessages int, snippetRunes int) (CopilotInput, error)
	Commit(ctx context.Context, c CopilotCommit) (CopilotCommitResult, error)
}
