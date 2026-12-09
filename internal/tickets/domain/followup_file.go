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
	// ResolutionCandidate is only a COMMAND decision, never stored in manual_resolution (which stays "exists"): the person confirms the CRM item that a reading showed
	// as a probable match (who, when and which item are on the read row and in the audit).
	ResolutionCandidate ManualResolution = "candidate"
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

// ReadVerdict is what ONE reading of the CRM timeline concluded about something uncertain (migration 000233). Only ReadProven changes a state to confirmed, and
// only when an external identifier OMNIRA already holds (the follow-up id or the attachment id the CRM itself returned) reappears in the timeline. A match by
// name, or by content fingerprint + visibility + time window, is ReadProbableMatch: a candidate for a PERSON to confirm, never confirmed by the system.
type ReadVerdict string

const (
	ReadProven        ReadVerdict = "proven"
	ReadProbableMatch ReadVerdict = "probable_match"
	ReadNotFound      ReadVerdict = "not_found"
	ReadAmbiguous     ReadVerdict = "ambiguous"
	ReadUnreadable    ReadVerdict = "unreadable"
)

// FollowupRead is the last reading of one uncertain follow-up (FileID nil) or file. The candidate is what the CRM listed (an id, a date and a size, never the text
// or a name); ConfirmedBy/ConfirmedAt are the person who explicitly said "this item is mine".
type FollowupRead struct {
	ID             uuid.UUID
	TenantID       uuid.UUID
	AttemptID      uuid.UUID
	FileID         *uuid.UUID
	Verdict        ReadVerdict
	Reason         string
	CandidateID    string
	CandidateAt    *time.Time
	CandidateChars *int
	CheckedBy      uuid.UUID
	CheckedAt      time.Time
	ConfirmedBy    *uuid.UUID
	ConfirmedAt    *time.Time
}
