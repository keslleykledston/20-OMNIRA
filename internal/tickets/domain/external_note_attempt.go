package domain

import (
	"time"

	"github.com/google/uuid"
)

// ExternalNoteAttempt is the durable record of ONE attempt to add a note to an external (CRM) ticket. It reuses AttemptState. The note's text is never kept
// here: RequestHash fingerprints it (with the ticket and the visibility) and ContentChars is its size.
//
// Unlike a status change, a note has no read-back by id that settles an uncertain result (the CRM's ticket read does not carry the timeline). The timeline
// itself can be READ (ReconcileFollowupByRead), but the read only yields a verdict: an entry that merely LOOKS like the note (same fingerprint) is a probable
// match, never adopted by the system. Nothing is ever sent again by the application: what the read cannot prove is for a person to confirm (the candidate) or to
// check in the CRM, and sending again is an explicit new attempt (new key).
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
	// MessageCount / AttachmentCount (migration 000235): how many conversation messages the text was built from and how many files travel with the follow-up.
	// Sizes only, never content. Both 0 for a plain note.
	MessageCount    int
	AttachmentCount int
	// ManualResolution: the person's decision after checking the CRM (after the automatic read of the timeline could not settle it). A record, never a send.
	ManualResolution *ManualResolution
	ResolvedByUserID *uuid.UUID
	ResolvedAt       *time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
}
