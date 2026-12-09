package domain

import (
	"time"

	"github.com/google/uuid"
)

// FileState is what is known about ONE file sent to a CRM follow-up (migration 000232).
type FileState string

const (
	// FilePending: recorded, the request has not been answered yet. Never a resting state of a finished operation.
	FilePending FileState = "pending"
	// FileConfirmed: the CRM listed the file with eventId = the follow-up (or a person checked and found it). Never sent again.
	FileConfirmed FileState = "confirmed"
	// FileRejected: the CRM refused the file or it never left. Sending it again to the SAME follow-up is safe, and only by an explicit request.
	FileRejected FileState = "rejected"
	// FileNotAssociated: the CRM stored it but did not tie it to the follow-up (eventId null or another one): it is not on the ticket's timeline.
	FileNotAssociated FileState = "not_associated"
	// FileUncertain: it may or may not be on the ticket. OMNIRA never sends it again by itself: a person checks the CRM and decides.
	FileUncertain FileState = "uncertain"
)

// ManualResolution is the person's decision after looking at the ticket in the CRM: it exists there, or it does not.
type ManualResolution string

const (
	ResolutionExists  ManualResolution = "exists"
	ResolutionMissing ManualResolution = "missing"
)

// FollowupFile is one file of a follow-up attempt. It REFERENCES the message that carries it; the bytes are read from the media store when sent.
type FollowupFile struct {
	ID                   uuid.UUID
	TenantID             uuid.UUID
	AttemptID            uuid.UUID
	ConversationID       uuid.UUID
	Position             int
	SourceMessageID      uuid.UUID
	SourceMediaID        uuid.UUID
	Name                 string
	MIME                 string
	SizeBytes            int64
	SHA256               string
	State                FileState
	FailureCode          *string
	ExternalAttachmentID *string
	SendCount            int
	ManualResolution     *ManualResolution
	ResolvedByUserID     *uuid.UUID
	ResolvedAt           *time.Time
	CreatedAt            time.Time
	UpdatedAt            time.Time
}
