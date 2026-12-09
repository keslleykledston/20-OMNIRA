package domain

import (
	"time"

	"github.com/google/uuid"
)

// ExternalNoteAttempt is the durable record of ONE attempt to add a note to an external (CRM) ticket. It reuses AttemptState. The note's text is never kept
// here: RequestHash fingerprints it (with the ticket and the visibility) and ContentChars is its size.
//
// Unlike a status change, a note has no read-back the application could use to settle an uncertain result (the CRM's ticket read does not carry the timeline),
// so AttemptOutcomeUnknown is final for the application: a person checks the ticket in the CRM, and sending again is an explicit new attempt (new key).
type ExternalNoteAttempt struct {
	ID               uuid.UUID
	TenantID         uuid.UUID
	LocalTicketID    uuid.UUID
	ConversationID   uuid.UUID
	ActorUserID      uuid.UUID
	IdempotencyKey   string
	RequestHash      string
	ContentChars     int
	Private          bool
	Provider         string
	ExternalTicketID string
	State            AttemptState
	FailureCode      *string
	FollowupID       *string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}
