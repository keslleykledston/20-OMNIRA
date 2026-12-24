package domain

// The suggestions of the contextual copilot of a group (group-operations F7, P08). A suggestion is NEVER an action: it is a row a person accepts or rejects. Accepting it runs the
// existing commands (tie evidence to a subject, mark a reply obligation, open an occurrence) with the permissions of the person who accepted; the drafts only return their text.

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

// Suggestion kinds (closed list; the same as groupai/domain.SuggestionKind).
const (
	SuggAssignMessage    = "assign_message"
	SuggNewSubject       = "new_subject"
	SuggReplyObligation  = "reply_obligation"
	SuggSubjectSummary   = "subject_summary"
	SuggReplyDraft       = "reply_draft"
	SuggCaseCommentDraft = "case_comment_draft"
)

// Suggestion states.
const (
	SuggProposed   = "proposed"
	SuggAccepted   = "accepted"
	SuggRejected   = "rejected"
	SuggSuperseded = "superseded"
	SuggExpired    = "expired"
)

// IsDraftKind says accepting the suggestion writes nothing: it returns text for the composer / the ERP preview of F6.
func IsDraftKind(kind string) bool {
	return kind == SuggSubjectSummary || kind == SuggReplyDraft || kind == SuggCaseCommentDraft
}

// Suggestion is one row of group_copilot_suggestions. Evidence lists message ids (never message text).
type Suggestion struct {
	ID                 uuid.UUID      `json:"id"`
	ConversationID     uuid.UUID      `json:"conversation_id"`
	Kind               string         `json:"kind"`
	Status             string         `json:"status"`
	ServiceCaseID      *uuid.UUID     `json:"service_case_id,omitempty"`
	ExternalTicketID   *string        `json:"external_ticket_id,omitempty"`
	Title              *string        `json:"title,omitempty"`
	Text               *string        `json:"text,omitempty"`
	EvidenceMessageIDs []uuid.UUID    `json:"evidence_message_ids"`
	Confidence         string         `json:"confidence"`
	WatermarkMessageID uuid.UUID      `json:"watermark_message_id"`
	BasedOnStateHash   string         `json:"based_on_state_hash"`
	PromptVersion      *string        `json:"prompt_version,omitempty"`
	SupersededReason   *string        `json:"superseded_reason,omitempty"`
	DecidedByUserID    *uuid.UUID     `json:"decided_by_user_id,omitempty"`
	DecidedAt          *time.Time     `json:"decided_at,omitempty"`
	DecisionReason     *string        `json:"decision_reason,omitempty"`
	AcceptedRef        map[string]any `json:"accepted_ref,omitempty"`
	Version            int            `json:"version"`
	CreatedAt          time.Time      `json:"created_at"`
	UpdatedAt          time.Time      `json:"updated_at"`
}

// Typed refusals of the copilot's commands (errors.Is).
var (
	ErrCopilotDisabled = errors.New("the group copilot is not enabled for this company")
	// ErrSuperseded: the state the suggestion stood on changed (a person decided meanwhile): the suggestion is now `superseded` and was NOT applied.
	ErrSuperseded = errors.New("the suggestion no longer matches the current state and was superseded")
	// ErrNeedsSession: a new subject is an occurrence born from a service session, and the group has none to hang it on.
	ErrNeedsSession = errors.New("the group has no service session to open the subject from")
)
