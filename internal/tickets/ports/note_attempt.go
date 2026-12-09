package ports

import (
	"context"

	"github.com/google/uuid"
	ticketsdomain "github.com/omnira/omnira/internal/tickets/domain"
)

// AcquireNoteAttemptCommand: TenantID is not here, it comes from the caller's TenantContext (like every attempt store).
type AcquireNoteAttemptCommand struct {
	LocalTicketID    uuid.UUID
	ConversationID   uuid.UUID
	ActorUserID      uuid.UUID
	IdempotencyKey   string
	RequestHash      string
	ContentChars     int
	Private          bool
	Provider         string
	ExternalTicketID string
	// MessageCount / AttachmentCount: 0 for a plain note (follow-up with files: ports.FollowupFileStore).
	MessageCount    int
	AttachmentCount int
}

// NoteAttemptStore is the durable record of the notes sent to external tickets. The note is NOT idempotent at the provider, so Acquire is what keeps one click
// from becoming two requests: AcquireAcquired is the only outcome that may send. AcquireExistingSameIntent returns the row as it is (the caller replays it, never
// sends); AcquireIdempotencyMismatch: the key was used for another note; AcquireBlockedByUnresolvedOperation: the same text to the same ticket is in flight, or was
// confirmed seconds ago, under another key (a duplicate).
type NoteAttemptStore interface {
	Acquire(ctx context.Context, cmd AcquireNoteAttemptCommand) (*ticketsdomain.ExternalNoteAttempt, AcquireOutcome, error)
	MarkConfirmedSuccess(ctx context.Context, attemptID uuid.UUID, followupID string) (*ticketsdomain.ExternalNoteAttempt, error)
	MarkConfirmedFailure(ctx context.Context, attemptID uuid.UUID, failureCode string) (*ticketsdomain.ExternalNoteAttempt, error)
	// Find reads one attempt of the caller's tenant (nil when there is none). The follow-up id a confirmed attempt keeps is what a later step on the same
	// follow-up (the attachments slice) must reuse instead of creating another one: an uncertain attempt has no id and is never "completed" by guessing.
	Find(ctx context.Context, attemptID uuid.UUID) (*ticketsdomain.ExternalNoteAttempt, error)
	MarkOutcomeUnknown(ctx context.Context, attemptID uuid.UUID, failureCode string) (*ticketsdomain.ExternalNoteAttempt, error)
}
