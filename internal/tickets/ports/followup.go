package ports

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/google/uuid"
	ticketsdomain "github.com/omnira/omnira/internal/tickets/domain"
)

// NewFollowupFile is a file recorded for an attempt: a reference to the message that carries it, plus what the use case checked about it.
type NewFollowupFile struct {
	Position        int
	SourceMessageID uuid.UUID
	SourceMediaID   uuid.UUID
	Name            string
	MIME            string
	SizeBytes       int64
	SHA256          string
}

// FollowupFileStore keeps the per-file state of a follow-up (ticket_external_followup_files) and the person's decisions. Everything runs in the caller's tenant
// session (RLS); the follow-up row itself is the NoteAttemptStore's.
type FollowupFileStore interface {
	// Add records the files of an attempt as pending. Called once, right after Acquire, in the same transaction.
	Add(ctx context.Context, attemptID, conversationID uuid.UUID, files []NewFollowupFile) error
	List(ctx context.Context, attemptID uuid.UUID) ([]ticketsdomain.FollowupFile, error)
	// BeginSend moves the given files to pending and counts the send, only from the states in `from` (so a confirmed file cannot be moved and a repeated click
	// moves nothing). It returns the files that were moved: only those may be sent.
	BeginSend(ctx context.Context, attemptID uuid.UUID, fileIDs []uuid.UUID, from []ticketsdomain.FileState) ([]ticketsdomain.FollowupFile, error)
	// Settle records what the CRM said about one file; it only applies to a file that is pending.
	Settle(ctx context.Context, fileID uuid.UUID, to ticketsdomain.FileState, failureCode string, externalAttachmentID string) error
	// ReleaseNeverBegun settles as `to` a file that is STILL pending with send_count 0 (never marked as being sent), in ONE conditional UPDATE: it reports false (and touches
	// nothing) when another request marked it as being sent first. It is the only way the recovery of a stuck file may move it: Settle (state only) would take a file that is
	// being uploaded.
	ReleaseNeverBegun(ctx context.Context, fileID uuid.UUID, to ticketsdomain.FileState, failureCode string) (bool, error)
	// SettleAll moves every still-pending file of the attempt to `to` (the follow-up was refused, or the files could not even be offered to the provider).
	SettleAll(ctx context.Context, attemptID uuid.UUID, to ticketsdomain.FileState, failureCode string) error
	// ResolveFiles records the decision of a person about files that are uncertain: exists = confirmed (by hand), missing = rejected (MANUAL_NOT_FOUND). It returns how many it moved.
	ResolveFiles(ctx context.Context, attemptID, actor uuid.UUID, fileIDs []uuid.UUID, decision ticketsdomain.ManualResolution) (int, error)
	// ResolveFollowup records the decision of a person about a follow-up whose outcome is unknown (outcome_unknown, no id). It only applies once.
	ResolveFollowup(ctx context.Context, attemptID, actor uuid.UUID, decision ticketsdomain.ManualResolution) (*ticketsdomain.ExternalNoteAttempt, error)
	// KnownFollowupIDs: the follow-up ids already kept for this external ticket by ANY attempt of the tenant. An id that belongs to another attempt is never a candidate.
	KnownFollowupIDs(ctx context.Context, provider, externalTicketID string) ([]string, error)
	// ConfirmFollowupCandidate records the EXPLICIT decision of a person that the CRM item they were shown (a probable match, never proven by the system) is their
	// follow-up: only an attempt that is outcome_unknown, has no id and no manual decision becomes confirmed_success with that id (manual_resolution exists, who and
	// when), and only when no other attempt of the ticket already holds that id (ErrFollowupIDNotAdoptable otherwise). It also stamps who confirmed on the read row.
	ConfirmFollowupCandidate(ctx context.Context, attemptID, actor uuid.UUID, candidateID string) (*ticketsdomain.ExternalNoteAttempt, error)
	// ConfirmFileCandidates is the same for files that are uncertain: each file becomes confirmed with the attachment id the person was shown (by hand: manual_resolution
	// exists, who and when). It only moves files that are still uncertain and returns how many.
	ConfirmFileCandidates(ctx context.Context, attemptID, actor uuid.UUID, candidates map[uuid.UUID]string) (int, error)
	// ReconcileFiles records what READING the CRM PROVED about uncertain files: confirmed with the attachment id OMNIRA already held and the CRM listed again. It is never
	// used for a probable match, and it never rejects a file (a file not found stays uncertain until a person decides). It only moves files that are still
	// uncertain and returns how many.
	ReconcileFiles(ctx context.Context, attemptID uuid.UUID, updates []FileReadResult) (int, error)
	// RecordReads keeps the last verdict of a reading (upsert per follow-up / file); it replaces an older one, including its candidate.
	RecordReads(ctx context.Context, attemptID, actor uuid.UUID, reads []NewFollowupRead) error
	// ListReads returns the recorded readings of an attempt (the follow-up's and its files').
	ListReads(ctx context.Context, attemptID uuid.UUID) ([]ticketsdomain.FollowupRead, error)
	// Lock serializes the operations on ONE attempt until the transaction ends (two clicks, two tabs, two agents).
	Lock(ctx context.Context, attemptID uuid.UUID) error
}

// FileReadResult is what reading the CRM PROVED about ONE uncertain file: To is always confirmed, with the attachment id (required) the CRM listed again.
type FileReadResult struct {
	FileID               uuid.UUID
	To                   ticketsdomain.FileState
	ExternalAttachmentID string
}

// NewFollowupRead is one verdict to keep. FileID uuid.Nil is the follow-up's own. Candidate* are set for a probable match only.
type NewFollowupRead struct {
	FileID         uuid.UUID
	Verdict        ticketsdomain.ReadVerdict
	Reason         string
	CandidateID    string
	CandidateAt    *time.Time
	CandidateChars *int
}

var (
	// ErrFollowupIDNotAdoptable: the attempt is not waiting for an id any more (it has one, was decided, or is not uncertain) or another attempt holds that id.
	ErrFollowupIDNotAdoptable = errors.New("tickets: the follow-up id cannot be adopted by this attempt")
	// ErrMessageOutsideConversation: a message is not one of this conversation (or is not visible to the caller, or is an internal note).
	ErrMessageOutsideConversation = errors.New("tickets: a selected message does not belong to the conversation")
	// ErrNoMedia: the message carries no file.
	ErrNoMedia = errors.New("tickets: the message has no file")
)

// MediaInfo describes the file of one message as the media pipeline holds it. Status is the pipeline's (message_media.status).
type MediaInfo struct {
	MessageID uuid.UUID
	MediaID   uuid.UUID
	Status    string
	MIME      string
	SizeBytes int64
	SHA256    string
	CreatedAt time.Time
}

// FollowupMedia is the seam onto the media pipeline: the SAME reader that serves a file to the agent (tenant session + RLS, Hub media domain), only the clean
// area ever opened. Nothing here returns a URL.
type FollowupMedia interface {
	// MessagesInConversation reports whether every id is a (non-internal) message of the conversation, visible to the caller.
	MessagesInConversation(ctx context.Context, conversationID uuid.UUID, messageIDs []uuid.UUID) (bool, error)
	// Describe returns the file of a message of the conversation: ErrMessageOutsideConversation or ErrNoMedia when it cannot be offered. A file that is not
	// clean is returned WITH its status (the caller refuses it with the reason).
	Describe(ctx context.Context, conversationID, messageID uuid.UUID) (*MediaInfo, error)
	// Open streams the file, only if it is still the same one (media id and sha256) and clean. The caller closes it.
	Open(ctx context.Context, conversationID, messageID, mediaID uuid.UUID, sha256 string) (io.ReadCloser, error)
}
