package application

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	auditports "github.com/omnira/omnira/internal/audit/ports"
	mediadomain "github.com/omnira/omnira/internal/media/domain"
	mediaports "github.com/omnira/omnira/internal/media/ports"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	ticketsdomain "github.com/omnira/omnira/internal/tickets/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
	"github.com/omnira/omnira/internal/tool/connectors"
)

// MaxFollowupAttachments: files per action on the screen (the connector splits them in requests of 10 by itself).
const MaxFollowupAttachments = 10

// MaxFollowupMessages: messages a follow-up's text may be built from.
const MaxFollowupMessages = 100

var (
	ErrFollowupInvalid              = errors.New("tickets: the follow-up is empty, too long, not plain text or its selection is malformed")
	ErrTooManyAttachments           = errors.New("tickets: too many attachments in one follow-up")
	ErrSelectionOutsideConversation = errors.New("tickets: a selected message or file does not belong to this conversation")
	ErrAttachmentsNotSupported      = errors.New("tickets: this ticketing provider does not accept attachments")
	ErrAttemptNotFound              = errors.New("tickets: follow-up attempt not found for this conversation")
	ErrAttemptOtherTicket           = errors.New("tickets: the follow-up belongs to a ticket this conversation is not linked to any more")
	ErrFollowupNotConfirmed         = errors.New("tickets: the follow-up was not confirmed by the CRM, there is no follow-up to attach files to")
	ErrFileNotRetryable             = errors.New("tickets: a selected file is not in a state that may be sent again")
	ErrNothingToResolve             = errors.New("tickets: nothing is waiting for a decision")
	// ErrCandidateNotCurrent: the CRM item the person confirmed is not the candidate the last reading recorded (a newer reading changed it, another person decided,
	// or another attempt holds that id). Nothing was recorded; the person reads again and looks at the candidate that is current.
	ErrCandidateNotCurrent    = errors.New("tickets: the confirmed CRM item is not the current candidate of the last reading")
	ErrInvalidFollowupCommand = errors.New("tickets: tenant, conversation, actor and idempotency key are required")
)

// AttachmentRefusedError: a selected file cannot be sent, and why (a stable Reason the screen words).
type AttachmentRefusedError struct {
	MessageID uuid.UUID
	Reason    string
}

func (e *AttachmentRefusedError) Error() string {
	return "tickets: attachment of message " + e.MessageID.String() + " refused: " + e.Reason
}

// Reasons of an AttachmentRefusedError.
const (
	AttachmentNoFile        = "no_file"
	AttachmentBeingChecked  = "being_checked"
	AttachmentBlocked       = "blocked"
	AttachmentUnavailable   = "unavailable"
	AttachmentTypeNotOK     = "type_not_allowed"
	AttachmentTooLarge      = "too_large"
	AttachmentDuplicateInOp = "duplicate"
)

// FollowupFileView is one file of a follow-up as the screen needs it: never the bytes, a URL or the media row.
type FollowupFileView struct {
	ID                   uuid.UUID
	Position             int
	SourceMessageID      uuid.UUID
	Name                 string
	MIME                 string
	SizeBytes            int64
	State                ticketsdomain.FileState
	FailureCode          string
	ExternalAttachmentID string
	ManualResolution     string
	SendCount            int
	// Reconciliation of an UNCERTAIN file (what the last reading of the CRM concluded; "" until it was read): ReadVerdict is a ReadResult, ReadReason a stable
	// code, CandidateID the CRM's attachment id of a probable match. A probable match is NOT confirmed: it waits for the person.
	ReadVerdict string
	ReadReason  string
	CandidateID string
}

// PendingReconciliation: the follow-up (no id) is uncertain and waits for a person ("Pendente de reconciliação"). Verdict is what the last reading concluded
// ("" until it was read). For a probable match, the CRM item that looks like it: its id, date and size of the text (never the text). Nothing is sent again.
type PendingReconciliation struct {
	Verdict        string
	Reason         string
	CandidateID    string
	CandidateAt    *time.Time
	CandidateChars int
	CheckedAt      *time.Time
}

// FollowupResult is what every follow-up operation answers. Outcome speaks about the FOLLOW-UP (the text); each file has its own state in Files.
type FollowupResult struct {
	NoteResult
	MessageCount     int
	AttachmentCount  int
	ManualResolution string
	Files            []FollowupFileView
	// Pending: set while the follow-up itself is uncertain (no id, no decision yet).
	Pending *PendingReconciliation
	// Read: what reading the CRM concluded (ReconcileFollowupByRead only; nil on every other answer).
	Read *ReadReport
}

type AddFollowupCommand struct {
	TenantID       uuid.UUID
	ConversationID uuid.UUID
	ActorUserID    uuid.UUID
	Content        string
	Private        bool
	// MessageIDs: the conversation messages the text was built from (they are checked, counted and audited; the text itself is the person's reviewed text).
	MessageIDs []uuid.UUID
	// AttachmentIDs: the ids of the messages whose file is attached (a message carries at most one file).
	AttachmentIDs  []uuid.UUID
	IdempotencyKey string
	// ExpectedExternalTicketID (optional): the external ticket the caller means to write to; when set and the conversation's active ticket is another one, nothing is sent (ErrActiveTicketChanged).
	ExpectedExternalTicketID string
	// ServiceCaseID (optional): the demand whose ticket is meant (a group has one per demand); nil = the conversation's active ticket.
	ServiceCaseID *uuid.UUID
}

type RetryFollowupFilesCommand struct {
	TenantID       uuid.UUID
	ConversationID uuid.UUID
	ActorUserID    uuid.UUID
	AttemptID      uuid.UUID
	FileIDs        []uuid.UUID
	// ServiceCaseID (optional): the demand whose ticket is meant (a group has one per demand); nil = the conversation's active ticket.
	ServiceCaseID *uuid.UUID
}

type ResolveScope string

const (
	ResolveFollowup ResolveScope = "followup"
	ResolveFiles    ResolveScope = "files"
)

type ReconcileFollowupCommand struct {
	TenantID       uuid.UUID
	ConversationID uuid.UUID
	ActorUserID    uuid.UUID
	AttemptID      uuid.UUID
	Scope          ResolveScope
	FileIDs        []uuid.UUID // scope files: the uncertain files the decision is about (empty = all of them)
	// Decision: exists | missing (the person's own finding in the CRM) | candidate (the person confirms the CRM item the last reading showed as a PROBABLE match).
	Decision ticketsdomain.ManualResolution
	// CandidateID (scope followup, decision candidate): the CRM follow-up id the person was shown; it must be the one the last reading recorded.
	CandidateID string
	// FileCandidates (scope files, decision candidate): per file, the CRM attachment id the person was shown; each must be the one the last reading recorded.
	FileCandidates map[uuid.UUID]string
}

type GetFollowupQuery struct {
	TenantID       uuid.UUID
	ConversationID uuid.UUID
	ActorUserID    uuid.UUID
	AttemptID      uuid.UUID
}

type AddExternalTicketFollowupService struct {
	perms        ports.PermissionChecker
	conversation ports.ConversationAuthorizer
	attempts     ports.NoteAttemptStore
	files        ports.FollowupFileStore
	media        ports.FollowupMedia
	localTickets ports.LocalTicketStore
	runtime      ports.TicketingRuntimeResolver
	audit        auditports.AuditEventRepository
}

func NewAddExternalTicketFollowupService(perms ports.PermissionChecker, conversation ports.ConversationAuthorizer, attempts ports.NoteAttemptStore, files ports.FollowupFileStore, media ports.FollowupMedia, localTickets ports.LocalTicketStore, runtime ports.TicketingRuntimeResolver, audit auditports.AuditEventRepository) *AddExternalTicketFollowupService {
	return &AddExternalTicketFollowupService{perms: perms, conversation: conversation, attempts: attempts, files: files, media: media, localTickets: localTickets, runtime: runtime, audit: audit}
}

// target is the ticket an operation acts on, proven for THIS actor and conversation.
type followupTarget struct {
	ticket   *ticketsdomain.Ticket
	provider string
	external string
	rt       *ports.TicketingRuntime
}

// authorizeActor is the door of the note (and of the status change): the key that changes the ticket, then the conversation's assignee or conversation.manage.
func (s *AddExternalTicketFollowupService) authorizeActor(ctx context.Context, tenantID, conversationID, actorID uuid.UUID) error {
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil || tc.TenantID != tenantID || tc.ActorID != actorID || !servesTickets(tc) {
		return ErrForbidden
	}
	canWrite, err := s.perms.HasPermission(ctx, actorID, PermissionTicketNote)
	if err != nil {
		return err
	}
	if !canWrite {
		return ErrForbidden
	}
	assignedTo, found, err := s.conversation.LoadAssignment(ctx, conversationID)
	if err != nil {
		return err
	}
	if !found {
		return ErrConversationNotFound
	}
	if assignedTo == nil {
		return ErrUnassigned
	}
	if *assignedTo != actorID {
		canManage, err := s.perms.HasPermission(ctx, actorID, PermissionConversationManage)
		if err != nil {
			return err
		}
		if !canManage {
			return ErrNotAssignedToYou
		}
	}
	return nil
}

// resolveTarget: the conversation's own active, linked ticket (or the one of the demand named) and the tenant's runtime for it; never a ticket the caller names.
func (s *AddExternalTicketFollowupService) resolveTarget(ctx context.Context, tenantID, conversationID uuid.UUID, serviceCaseID *uuid.UUID, expected ...string) (*followupTarget, error) {
	ticket, err := activeTicket(ctx, s.localTickets, conversationID, serviceCaseID)
	if err != nil {
		return nil, err
	}
	if ticket == nil {
		return nil, ErrNoActiveTicket
	}
	hasProvider := ticket.Provider != nil && strings.TrimSpace(*ticket.Provider) != ""
	hasExternalID := ticket.ExternalTicketID != nil && strings.TrimSpace(*ticket.ExternalTicketID) != ""
	if hasProvider != hasExternalID {
		return nil, ErrInconsistentExternalLink
	}
	if !hasProvider {
		return nil, ErrTicketNotLinked
	}
	if len(expected) > 0 && expected[0] != "" && expected[0] != *ticket.ExternalTicketID {
		return nil, ErrActiveTicketChanged
	}
	rt, err := s.runtime.Resolve(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if rt.TicketingConnector.Name() != *ticket.Provider {
		return nil, ErrProviderMismatch
	}
	return &followupTarget{ticket: ticket, provider: *ticket.Provider, external: *ticket.ExternalTicketID, rt: rt}, nil
}

// followupRequestHash fingerprints the effective follow-up: the note's own fields plus the files (message id and content hash of each, in a fixed order,
// so selecting the same files in another order is the same follow-up). The actor is not in it, like the other attempt hashes.
func followupRequestHash(tenantID, localTicketID uuid.UUID, provider, externalTicketID string, private bool, content string, files []ports.NewFollowupFile) string {
	parts := make([]string, 0, len(files))
	for _, f := range files {
		parts = append(parts, f.SourceMessageID.String()+":"+f.SHA256)
	}
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join([]string{tenantID.String(), localTicketID.String(), provider, externalTicketID, strconv.FormatBool(private), content, strings.Join(parts, ",")}, "\n")))
	return hex.EncodeToString(sum[:])
}

var mimeExt = map[string]string{
	"image/jpeg": ".jpg", "image/png": ".png", "image/gif": ".gif", "image/webp": ".webp",
	"audio/wav": ".wav", "audio/ogg": ".ogg", "audio/mpeg": ".mp3", "audio/amr": ".amr", "audio/flac": ".flac", "audio/mp4": ".m4a",
	"video/webm": ".webm", "video/mp4": ".mp4", "video/quicktime": ".mov",
	"application/pdf": ".pdf", "text/plain": ".txt",
}

// attachmentFileName is the name the CRM shows: the kind, when the message arrived and the position, with the extension of the REAL type. Never the sender's
// own file name (it is not even kept) and never anything that identifies a participant.
func attachmentFileName(mime string, createdAtUTC string, position int) string {
	kind := "arquivo"
	switch {
	case strings.HasPrefix(mime, "image/"):
		kind = "imagem"
	case strings.HasPrefix(mime, "audio/"):
		kind = "audio"
	case strings.HasPrefix(mime, "video/"):
		kind = "video"
	case mime == "application/pdf" || mime == "text/plain":
		kind = "documento"
	}
	return fmt.Sprintf("%s-%s-%d%s", kind, createdAtUTC, position, mimeExt[mime])
}

// describeAttachments checks every selected file against the media pipeline (the same reader that serves it to the agent) and refuses, with a reason, whatever is not
// clean, allowed and within limits.
func (s *AddExternalTicketFollowupService) describeAttachments(ctx context.Context, conversationID uuid.UUID, ids []uuid.UUID) ([]ports.NewFollowupFile, error) {
	out := make([]ports.NewFollowupFile, 0, len(ids))
	for i, id := range ids {
		info, err := s.media.Describe(ctx, conversationID, id)
		if errors.Is(err, ports.ErrMessageOutsideConversation) {
			return nil, ErrSelectionOutsideConversation
		}
		if errors.Is(err, ports.ErrNoMedia) {
			return nil, &AttachmentRefusedError{MessageID: id, Reason: AttachmentNoFile}
		}
		if err != nil {
			return nil, err
		}
		switch mediaports.Status(info.Status) {
		case mediaports.StatusClean:
		case mediaports.StatusPending, mediaports.StatusQuarantined:
			return nil, &AttachmentRefusedError{MessageID: id, Reason: AttachmentBeingChecked}
		case mediaports.StatusInfected, mediaports.StatusRejected, mediaports.StatusFailed:
			return nil, &AttachmentRefusedError{MessageID: id, Reason: AttachmentBlocked}
		default: // source_gone, purged, anything new
			return nil, &AttachmentRefusedError{MessageID: id, Reason: AttachmentUnavailable}
		}
		if !mediadomain.AllowedMime(info.MIME) {
			return nil, &AttachmentRefusedError{MessageID: id, Reason: AttachmentTypeNotOK}
		}
		if info.SizeBytes <= 0 || info.SizeBytes > mediadomain.MaxBytes || len(info.SHA256) != 64 {
			return nil, &AttachmentRefusedError{MessageID: id, Reason: AttachmentTooLarge}
		}
		pos := i + 1
		out = append(out, ports.NewFollowupFile{
			Position: pos, SourceMessageID: id, SourceMediaID: info.MediaID, MIME: info.MIME, SizeBytes: info.SizeBytes, SHA256: info.SHA256,
			Name: attachmentFileName(info.MIME, info.CreatedAt.UTC().Format("20060102-150405"), pos),
		})
	}
	return out, nil
}

func uniqueIDs(ids []uuid.UUID) bool {
	seen := map[uuid.UUID]bool{}
	for _, id := range ids {
		if id == uuid.Nil || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

// followupCall is what phase A leaves for the call: the attempt this request owns (in_flight), the connector pieces and the files recorded for it.
type followupCall struct {
	target   *followupTarget
	noter    connectors.TicketNoter
	uploader connectors.TicketAttachmentUploader
	content  string
	files    []ports.NewFollowupFile
	attempt  *ticketsdomain.ExternalNoteAttempt
}

// beginFollowup is phase A: validate, authorize, resolve, Acquire the attempt, record the files and the audit of the submission. Everything it writes is in
// the session ctx belongs to; the short variant commits it BEFORE the first request leaves. A non-nil result means "answered without sending".
func (s *AddExternalTicketFollowupService) beginFollowup(ctx context.Context, cmd AddFollowupCommand) (*followupCall, *FollowupResult, error) {
	if cmd.TenantID == uuid.Nil || cmd.ConversationID == uuid.Nil || cmd.ActorUserID == uuid.Nil || strings.TrimSpace(cmd.Content) == "" {
		return nil, nil, ErrInvalidFollowupCommand
	}
	if !idempotencyKeyPattern.MatchString(cmd.IdempotencyKey) {
		return nil, nil, ErrInvalidIdempotencyKey
	}
	if err := s.authorizeActor(ctx, cmd.TenantID, cmd.ConversationID, cmd.ActorUserID); err != nil {
		return nil, nil, err
	}
	if len(cmd.AttachmentIDs) > MaxFollowupAttachments {
		return nil, nil, ErrTooManyAttachments
	}
	if len(cmd.MessageIDs) > MaxFollowupMessages || !uniqueIDs(cmd.MessageIDs) || !uniqueIDs(cmd.AttachmentIDs) {
		return nil, nil, ErrFollowupInvalid
	}
	content, err := connectors.ValidateTicketNote(cmd.Content)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrNoteInvalid, err)
	}
	t, err := s.resolveTarget(ctx, cmd.TenantID, cmd.ConversationID, cmd.ServiceCaseID, cmd.ExpectedExternalTicketID)
	if err != nil {
		return nil, nil, err
	}
	noter, ok := t.rt.TicketingConnector.(connectors.TicketNoter)
	if !ok {
		return nil, nil, ErrNoteNotSupported
	}
	var uploader connectors.TicketAttachmentUploader
	if len(cmd.AttachmentIDs) > 0 {
		if uploader, ok = t.rt.TicketingConnector.(connectors.TicketAttachmentUploader); !ok {
			return nil, nil, ErrAttachmentsNotSupported
		}
	}
	// the selection must be of THIS conversation (and visible to the caller) BEFORE anything durable
	inConv, err := s.media.MessagesInConversation(ctx, cmd.ConversationID, cmd.MessageIDs)
	if err != nil {
		return nil, nil, err
	}
	if !inConv {
		return nil, nil, ErrSelectionOutsideConversation
	}
	newFiles, err := s.describeAttachments(ctx, cmd.ConversationID, cmd.AttachmentIDs)
	if err != nil {
		return nil, nil, err
	}

	chars := utf8.RuneCountInString(content)
	hash := followupRequestHash(cmd.TenantID, t.ticket.ID, t.provider, t.external, cmd.Private, content, newFiles)
	attempt, outcome, err := s.attempts.Acquire(ctx, ports.AcquireNoteAttemptCommand{
		LocalTicketID: t.ticket.ID, ConversationID: cmd.ConversationID, ActorUserID: cmd.ActorUserID, IdempotencyKey: cmd.IdempotencyKey, RequestHash: hash,
		ContentChars: chars, Private: cmd.Private, Provider: t.provider, ExternalTicketID: t.external,
		MessageCount: len(cmd.MessageIDs), AttachmentCount: len(newFiles),
	})
	if err != nil {
		return nil, nil, err
	}
	switch outcome {
	case ports.AcquireIdempotencyMismatch:
		return nil, nil, ErrNoteIdempotencyMismatch
	case ports.AcquireBlockedByUnresolvedOperation:
		res, err := s.view(ctx, NoteDuplicate, attempt)
		return nil, res, err
	case ports.AcquireExistingSameIntent:
		res, err := s.replay(ctx, attempt)
		return nil, res, err
	case ports.AcquireAcquired:
	default:
		return nil, nil, fmt.Errorf("tickets: unknown acquire outcome %q", outcome)
	}

	if err := s.files.Add(ctx, attempt.ID, cmd.ConversationID, newFiles); err != nil {
		return nil, nil, err
	}
	if err := s.auditSubmitted(ctx, cmd, t, attempt, chars, newFiles); err != nil {
		return nil, nil, err
	}
	return &followupCall{target: t, noter: noter, uploader: uploader, content: content, files: newFiles, attempt: attempt}, nil, nil
}

// AddExternalTicketFollowup sends a follow-up (text) to the conversation's CRM ticket and, when files were selected, attaches them to THAT follow-up. It
// is the note's door and the note's rules (one attempt row before anything leaves, the follow-up created ONCE, never repeated by the application, an
// uncertain answer is for a person to check), plus the file rules:
//   - a file is read from the media store by the same reader that serves it to the agent, only when clean, and streamed;
//   - the follow-up id is kept the moment the CRM answers, and the files use THAT id: a retry never creates another follow-up;
//   - what the CRM did with each file is recorded per file; a confirmed file is never sent again; refused files are sent again only by RetryFollowupFiles;
//   - 200 or ok:true is not proof: the connector confirms a file only when the CRM lists it with eventId equal to the follow-up.
func (s *AddExternalTicketFollowupService) AddExternalTicketFollowup(ctx context.Context, cmd AddFollowupCommand) (*FollowupResult, error) {
	fc, early, err := s.beginFollowup(ctx, cmd)
	if err != nil || early != nil {
		return early, err
	}
	noter, uploader, newFiles, attempt, content := fc.noter, fc.uploader, fc.files, fc.attempt, fc.content

	// the follow-up: created ONCE
	res, sendErr := noter.AddTicketNote(ctx, attempt.ExternalTicketID, content, cmd.Private)
	if sendErr != nil {
		code := connectors.TicketingErrorCodeOf(sendErr)
		if isDefinitiveNoteRejection(code) {
			marked, err := s.attempts.MarkConfirmedFailure(ctx, attempt.ID, string(code))
			if err != nil {
				return s.uncertainView(ctx, attempt, "RECORD_FAILED"), fmt.Errorf("tickets: follow-up refused by the provider but the attempt could not be recorded: %w", err)
			}
			if err := s.files.SettleAll(ctx, attempt.ID, ticketsdomain.FileRejected, "NOT_SENT"); err != nil {
				return nil, err
			}
			return s.view(ctx, NoteRejected, marked)
		}
		marked, err := s.attempts.MarkOutcomeUnknown(ctx, attempt.ID, string(code))
		if err != nil {
			return s.uncertainView(ctx, attempt, string(code)), fmt.Errorf("tickets: follow-up outcome unknown and the attempt could not be recorded: %w", err)
		}
		// the files never left, and there is no follow-up id to attach them to: they are refused as not sent
		if err := s.files.SettleAll(ctx, attempt.ID, ticketsdomain.FileRejected, "NOT_SENT"); err != nil {
			return nil, err
		}
		return s.view(ctx, NoteUncertain, marked)
	}
	if res == nil || res.ExternalTicketID != attempt.ExternalTicketID || strings.TrimSpace(res.FollowupID) == "" {
		marked, err := s.attempts.MarkOutcomeUnknown(ctx, attempt.ID, string(connectors.TicketingWriteOutcomeUnknown))
		if err != nil {
			return s.uncertainView(ctx, attempt, "RECORD_FAILED"), fmt.Errorf("tickets: follow-up answer unusable and the attempt could not be recorded: %w", err)
		}
		if err := s.files.SettleAll(ctx, attempt.ID, ticketsdomain.FileRejected, "NOT_SENT"); err != nil {
			return nil, err
		}
		return s.view(ctx, NoteUncertain, marked)
	}
	confirmed, err := s.attempts.MarkConfirmedSuccess(ctx, attempt.ID, res.FollowupID)
	if err != nil {
		// the CRM has the follow-up and OMNIRA could not keep its id: the files are NOT sent (they could not be tied to a recorded follow-up)
		return s.uncertainView(ctx, attempt, "RECORD_FAILED"), fmt.Errorf("tickets: follow-up confirmed by the provider but could not be durably recorded: %w", err)
	}
	if len(newFiles) > 0 {
		recorded, err := s.files.List(ctx, attempt.ID)
		if err != nil {
			return nil, err
		}
		ids := make([]uuid.UUID, len(recorded))
		for i, f := range recorded {
			ids[i] = f.ID
		}
		// the first send of each file is counted like any other
		pending, err := s.files.BeginSend(ctx, attempt.ID, ids, []ticketsdomain.FileState{ticketsdomain.FilePending})
		if err != nil {
			return nil, err
		}
		if err := s.sendFiles(ctx, uploader, cmd.ConversationID, confirmed, pending); err != nil {
			return nil, err
		}
	}
	return s.view(ctx, NoteSent, confirmed)
}

// sendFiles makes the upload of `files` (all pending) to the follow-up id of `attempt`, and records each file's result. It only returns an error for a failure to
// RECORD (the connector's own failures are results).
func (s *AddExternalTicketFollowupService) sendFiles(ctx context.Context, uploader connectors.TicketAttachmentUploader, conversationID uuid.UUID, attempt *ticketsdomain.ExternalNoteAttempt, files []ticketsdomain.FollowupFile) error {
	if attempt.FollowupID == nil || strings.TrimSpace(*attempt.FollowupID) == "" {
		return ErrFollowupNotConfirmed
	}
	tf := make([]connectors.TicketFile, len(files))
	for i := range files {
		f := files[i]
		tf[i] = connectors.TicketFile{Name: f.Name, MIME: f.MIME, Size: f.SizeBytes, Open: func() (io.ReadCloser, error) {
			return s.media.Open(ctx, conversationID, f.SourceMessageID, f.SourceMediaID, f.SHA256)
		}}
	}
	res, err := uploader.AddTicketAttachments(ctx, attempt.ExternalTicketID, *attempt.FollowupID, tf)
	for _, st := range fileSettlements(files, res, err) {
		if err := s.files.Settle(ctx, st.id, st.to, st.code, st.ext); err != nil {
			return err
		}
	}
	return nil
}

// fileSettlement is what to record for one file after its upload request.
type fileSettlement struct {
	id        uuid.UUID
	to        ticketsdomain.FileState
	code, ext string
}

// fileSettlements turns the connector's answer into one settlement per file (the connector's own failures are results, never errors). A refusal before
// anything left (bad input) is safe to send again (rejected); an answer that does not line up with what was sent is not known (uncertain).
func fileSettlements(files []ticketsdomain.FollowupFile, res *connectors.TicketAttachmentsResult, err error) []fileSettlement {
	out := make([]fileSettlement, 0, len(files))
	if err != nil || res == nil || len(res.Files) != len(files) {
		to, code := ticketsdomain.FileRejected, "NOT_SENT"
		if err == nil {
			to, code = ticketsdomain.FileUncertain, "UNEXPECTED_RESULT"
		}
		for _, f := range files {
			out = append(out, fileSettlement{id: f.ID, to: to, code: code})
		}
		return out
	}
	for i, f := range files {
		r := res.Files[i]
		if r.Name != f.Name {
			r = connectors.TicketFileResult{Name: f.Name, Outcome: connectors.TicketFileUncertain, FailureCode: "UNEXPECTED_RESULT"}
		}
		out = append(out, fileSettlement{id: f.ID, to: fileStateOf(r.Outcome), code: r.FailureCode, ext: r.ExternalAttachmentID})
	}
	return out
}

func fileStateOf(o connectors.TicketFileOutcome) ticketsdomain.FileState {
	switch o {
	case connectors.TicketFileConfirmed:
		return ticketsdomain.FileConfirmed
	case connectors.TicketFileRejected:
		return ticketsdomain.FileRejected
	case connectors.TicketFileNotAssociated:
		return ticketsdomain.FileNotAssociated
	default:
		return ticketsdomain.FileUncertain
	}
}

// RetryFollowupFiles sends again, to the SAME follow-up, files the CRM refused (rejected) or stored without tying them to it (not_associated), because the
// person asked. Never a confirmed file; never an uncertain one (a person decides about those first, see ReconcileFollowup); never a new follow-up.
func (s *AddExternalTicketFollowupService) RetryFollowupFiles(ctx context.Context, cmd RetryFollowupFilesCommand) (*FollowupResult, error) {
	if cmd.TenantID == uuid.Nil || cmd.ConversationID == uuid.Nil || cmd.ActorUserID == uuid.Nil || cmd.AttemptID == uuid.Nil || len(cmd.FileIDs) == 0 || !uniqueIDs(cmd.FileIDs) {
		return nil, ErrInvalidFollowupCommand
	}
	rc, err := s.prepareRetry(ctx, cmd)
	if err != nil {
		return nil, err
	}
	attempt, uploader := rc.attempt, rc.uploader
	moved, err := s.files.BeginSend(ctx, attempt.ID, cmd.FileIDs, []ticketsdomain.FileState{ticketsdomain.FileRejected, ticketsdomain.FileNotAssociated})
	if err != nil {
		return nil, err
	}
	if len(moved) != len(cmd.FileIDs) {
		// a race changed some file between the check and the move: what moved is already pending and must be settled, never left hanging
		for _, f := range moved {
			if serr := s.files.Settle(ctx, f.ID, ticketsdomain.FileRejected, "NOT_SENT", ""); serr != nil {
				return nil, serr
			}
		}
		return nil, ErrFileNotRetryable
	}
	if err := s.sendFiles(ctx, uploader, cmd.ConversationID, attempt, moved); err != nil {
		return nil, err
	}
	return s.view(ctx, NoteReplaySent, attempt)
}

// retryCall is what the preparation of a retry leaves for the sends: the proven target, the confirmed attempt and the files that may be sent again.
type retryCall struct {
	target   *followupTarget
	uploader connectors.TicketAttachmentUploader
	attempt  *ticketsdomain.ExternalNoteAttempt
}

// prepareRetry is everything a retry asks before a file is marked or sent: the door, the target, the attempt (locked), the files' states, the media re-check
// and the audit. It is phase A of the short variant.
func (s *AddExternalTicketFollowupService) prepareRetry(ctx context.Context, cmd RetryFollowupFilesCommand) (*retryCall, error) {
	if err := s.authorizeActor(ctx, cmd.TenantID, cmd.ConversationID, cmd.ActorUserID); err != nil {
		return nil, err
	}
	t, err := s.resolveTarget(ctx, cmd.TenantID, cmd.ConversationID, cmd.ServiceCaseID)
	if err != nil {
		return nil, err
	}
	uploader, ok := t.rt.TicketingConnector.(connectors.TicketAttachmentUploader)
	if !ok {
		return nil, ErrAttachmentsNotSupported
	}
	if err := s.files.Lock(ctx, cmd.AttemptID); err != nil {
		return nil, err
	}
	attempt, err := s.attemptOf(ctx, cmd.ConversationID, cmd.AttemptID)
	if err != nil {
		return nil, err
	}
	// a follow-up id is only ever used on the ticket it was created on: the attempt, the conversation and the ticket must still be the same
	if attempt.LocalTicketID != t.ticket.ID || attempt.ExternalTicketID != t.external || attempt.Provider != t.provider {
		return nil, ErrAttemptOtherTicket
	}
	if attempt.State != ticketsdomain.AttemptConfirmedSuccess || attempt.FollowupID == nil {
		return nil, ErrFollowupNotConfirmed
	}
	current, err := s.files.List(ctx, attempt.ID)
	if err != nil {
		return nil, err
	}
	if current, err = s.releaseNeverBegunFiles(ctx, attempt, current); err != nil {
		return nil, err
	}
	byID := map[uuid.UUID]ticketsdomain.FollowupFile{}
	for _, f := range current {
		byID[f.ID] = f
	}
	for _, id := range cmd.FileIDs {
		f, ok := byID[id]
		if !ok {
			return nil, ErrFileNotRetryable
		}
		if f.State != ticketsdomain.FileRejected && f.State != ticketsdomain.FileNotAssociated {
			return nil, ErrFileNotRetryable
		}
	}
	// the file must still be what was selected and clean: re-checked now, before anything is marked or sent
	for _, id := range cmd.FileIDs {
		f := byID[id]
		info, err := s.media.Describe(ctx, cmd.ConversationID, f.SourceMessageID)
		if errors.Is(err, ports.ErrMessageOutsideConversation) {
			return nil, ErrSelectionOutsideConversation
		}
		if errors.Is(err, ports.ErrNoMedia) {
			return nil, &AttachmentRefusedError{MessageID: f.SourceMessageID, Reason: AttachmentNoFile}
		}
		if err != nil {
			return nil, err
		}
		if info.MediaID != f.SourceMediaID || info.SHA256 != f.SHA256 || mediaports.Status(info.Status) != mediaports.StatusClean {
			return nil, &AttachmentRefusedError{MessageID: f.SourceMessageID, Reason: AttachmentUnavailable}
		}
	}
	if err := s.auditRetried(ctx, cmd, t, attempt, len(cmd.FileIDs)); err != nil {
		return nil, err
	}
	return &retryCall{target: t, uploader: uploader, attempt: attempt}, nil
}

// ReconcileFollowup records what a PERSON found in the CRM about something uncertain: the explicit, audited way out when reading the timeline
// (ReconcileFollowupByRead, which is tried first) could not settle it. It NEVER sends anything.
//   - scope followup (the follow-up has no id): exists = the person found it (the files were not sent and there is no id to send them to: attach them in the
//     CRM); missing = it is not there (send again as a new attempt, with a new key);
//   - scope files (the follow-up has an id, some files are uncertain): exists = confirmed by hand; missing = rejected, may be sent again with the same follow-up.
func (s *AddExternalTicketFollowupService) ReconcileFollowup(ctx context.Context, cmd ReconcileFollowupCommand) (*FollowupResult, error) {
	if cmd.TenantID == uuid.Nil || cmd.ConversationID == uuid.Nil || cmd.ActorUserID == uuid.Nil || cmd.AttemptID == uuid.Nil || !uniqueIDsOrEmpty(cmd.FileIDs) ||
		(cmd.Decision != ticketsdomain.ResolutionExists && cmd.Decision != ticketsdomain.ResolutionMissing && cmd.Decision != ticketsdomain.ResolutionCandidate) ||
		(cmd.Scope != ResolveFollowup && cmd.Scope != ResolveFiles) {
		return nil, ErrInvalidFollowupCommand
	}
	if err := s.authorizeActor(ctx, cmd.TenantID, cmd.ConversationID, cmd.ActorUserID); err != nil {
		return nil, err
	}
	if err := s.files.Lock(ctx, cmd.AttemptID); err != nil {
		return nil, err
	}
	attempt, err := s.attemptOf(ctx, cmd.ConversationID, cmd.AttemptID)
	if err != nil {
		return nil, err
	}
	var moved int
	switch {
	case cmd.Decision == ticketsdomain.ResolutionCandidate:
		if attempt, moved, err = s.confirmCandidate(ctx, cmd, attempt); err != nil {
			return nil, err
		}
	case cmd.Scope == ResolveFollowup:
		resolved, err := s.files.ResolveFollowup(ctx, attempt.ID, cmd.ActorUserID, cmd.Decision)
		if err != nil {
			return nil, ErrNothingToResolve
		}
		attempt, moved = resolved, 1
	default:
		current, err := s.files.List(ctx, attempt.ID)
		if err != nil {
			return nil, err
		}
		var ids []uuid.UUID
		for _, f := range current {
			if f.State != ticketsdomain.FileUncertain {
				continue
			}
			if len(cmd.FileIDs) == 0 || containsID(cmd.FileIDs, f.ID) {
				ids = append(ids, f.ID)
			}
		}
		if len(ids) == 0 {
			return nil, ErrNothingToResolve
		}
		if moved, err = s.files.ResolveFiles(ctx, attempt.ID, cmd.ActorUserID, ids, cmd.Decision); err != nil {
			return nil, err
		}
	}
	if err := s.auditResolved(ctx, cmd, attempt, moved); err != nil {
		return nil, err
	}
	return s.view(ctx, outcomeOfAttempt(attempt), attempt)
}

// confirmCandidate: the person says "this CRM item is mine" about a PROBABLE match the last reading recorded (never proven by the system). The candidate they saw
// must still be the recorded one. For a follow-up the id becomes the attempt's (so its files can be sent to it, explicitly); for a file the attachment id is kept.
// Who and when are on the rows and in the audit; nothing is sent.
func (s *AddExternalTicketFollowupService) confirmCandidate(ctx context.Context, cmd ReconcileFollowupCommand, attempt *ticketsdomain.ExternalNoteAttempt) (*ticketsdomain.ExternalNoteAttempt, int, error) {
	reads, err := s.files.ListReads(ctx, attempt.ID)
	if err != nil {
		return nil, 0, err
	}
	if cmd.Scope == ResolveFollowup {
		if cmd.CandidateID == "" || !hasCurrentCandidate(reads, nil, cmd.CandidateID) {
			return nil, 0, ErrCandidateNotCurrent
		}
		confirmed, err := s.files.ConfirmFollowupCandidate(ctx, attempt.ID, cmd.ActorUserID, cmd.CandidateID)
		if errors.Is(err, ports.ErrFollowupIDNotAdoptable) {
			return nil, 0, ErrCandidateNotCurrent
		}
		if err != nil {
			return nil, 0, err
		}
		return confirmed, 1, nil
	}
	if len(cmd.FileCandidates) == 0 {
		return nil, 0, ErrCandidateNotCurrent
	}
	current, err := s.files.List(ctx, attempt.ID)
	if err != nil {
		return nil, 0, err
	}
	uncertain := map[uuid.UUID]bool{}
	for _, f := range current {
		uncertain[f.ID] = f.State == ticketsdomain.FileUncertain
	}
	for fid, cand := range cmd.FileCandidates {
		id := fid
		if cand == "" || !uncertain[fid] || !hasCurrentCandidate(reads, &id, cand) {
			return nil, 0, ErrCandidateNotCurrent
		}
	}
	moved, err := s.files.ConfirmFileCandidates(ctx, attempt.ID, cmd.ActorUserID, cmd.FileCandidates)
	if err != nil {
		return nil, 0, err
	}
	if moved != len(cmd.FileCandidates) {
		return nil, 0, ErrCandidateNotCurrent
	}
	return attempt, moved, nil
}

// hasCurrentCandidate: a recorded, not yet confirmed PROBABLE match of the follow-up (file nil) or of that file, with exactly that id.
func hasCurrentCandidate(reads []ticketsdomain.FollowupRead, file *uuid.UUID, candidate string) bool {
	for _, r := range reads {
		same := (file == nil && r.FileID == nil) || (file != nil && r.FileID != nil && *r.FileID == *file)
		if same && r.Verdict == ticketsdomain.ReadProbableMatch && r.CandidateID == candidate && r.ConfirmedAt == nil {
			return true
		}
	}
	return false
}

// GetFollowup answers the state of an attempt of this conversation (after a reload, a timeout of the screen, another tab).
func (s *AddExternalTicketFollowupService) GetFollowup(ctx context.Context, q GetFollowupQuery) (*FollowupResult, error) {
	if q.TenantID == uuid.Nil || q.ConversationID == uuid.Nil || q.ActorUserID == uuid.Nil || q.AttemptID == uuid.Nil {
		return nil, ErrInvalidFollowupCommand
	}
	if err := s.authorizeActor(ctx, q.TenantID, q.ConversationID, q.ActorUserID); err != nil {
		return nil, err
	}
	attempt, err := s.attemptOf(ctx, q.ConversationID, q.AttemptID)
	if err != nil {
		return nil, err
	}
	return s.view(ctx, outcomeOfAttempt(attempt), attempt)
}

func containsID(ids []uuid.UUID, id uuid.UUID) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

func uniqueIDsOrEmpty(ids []uuid.UUID) bool { return len(ids) == 0 || uniqueIDs(ids) }

// attemptOf: the attempt, if it is one of THIS conversation (an id of another conversation, or of another tenant under RLS, does not exist).
func (s *AddExternalTicketFollowupService) attemptOf(ctx context.Context, conversationID, attemptID uuid.UUID) (*ticketsdomain.ExternalNoteAttempt, error) {
	a, err := s.attempts.Find(ctx, attemptID)
	if err != nil {
		return nil, err
	}
	if a == nil || a.ConversationID != conversationID {
		return nil, ErrAttemptNotFound
	}
	return a, nil
}

func outcomeOfAttempt(a *ticketsdomain.ExternalNoteAttempt) NoteOutcome {
	switch a.State {
	case ticketsdomain.AttemptConfirmedSuccess:
		return NoteSent
	case ticketsdomain.AttemptConfirmedFailure:
		return NoteRejected
	case ticketsdomain.AttemptInFlight:
		return NoteInProgress
	default:
		return NoteUncertain
	}
}

// replay answers what the attempt's own state says; it never sends.
func (s *AddExternalTicketFollowupService) replay(ctx context.Context, a *ticketsdomain.ExternalNoteAttempt) (*FollowupResult, error) {
	o := outcomeOfAttempt(a)
	if o == NoteSent {
		o = NoteReplaySent
	}
	return s.view(ctx, o, a)
}

func (s *AddExternalTicketFollowupService) uncertainView(ctx context.Context, a *ticketsdomain.ExternalNoteAttempt, code string) *FollowupResult {
	r := &FollowupResult{NoteResult: *resultOf(NoteUncertain, a), MessageCount: a.MessageCount, AttachmentCount: a.AttachmentCount}
	r.FailureCode = code
	return r
}

// view builds the answer from the recorded state (follow-up row + file rows).
func (s *AddExternalTicketFollowupService) view(ctx context.Context, o NoteOutcome, a *ticketsdomain.ExternalNoteAttempt) (*FollowupResult, error) {
	r := &FollowupResult{NoteResult: *resultOf(o, a), MessageCount: a.MessageCount, AttachmentCount: a.AttachmentCount}
	if a.ManualResolution != nil {
		r.ManualResolution = string(*a.ManualResolution)
	}
	pending := a.State == ticketsdomain.AttemptOutcomeUnknown && a.FollowupID == nil && a.ManualResolution == nil
	var reads []ticketsdomain.FollowupRead
	if pending || a.AttachmentCount > 0 {
		var err error
		if reads, err = s.files.ListReads(ctx, a.ID); err != nil {
			return nil, err
		}
	}
	if pending {
		r.Pending = &PendingReconciliation{}
		for _, rd := range reads {
			if rd.FileID == nil {
				at := rd.CheckedAt
				r.Pending = &PendingReconciliation{Verdict: string(rd.Verdict), Reason: rd.Reason, CandidateID: rd.CandidateID, CandidateAt: rd.CandidateAt, CheckedAt: &at}
				if rd.CandidateChars != nil {
					r.Pending.CandidateChars = *rd.CandidateChars
				}
			}
		}
	}
	if a.AttachmentCount > 0 {
		files, err := s.files.List(ctx, a.ID)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			v := FollowupFileView{ID: f.ID, Position: f.Position, SourceMessageID: f.SourceMessageID, Name: f.Name, MIME: f.MIME, SizeBytes: f.SizeBytes, State: f.State, SendCount: f.SendCount}
			if f.FailureCode != nil {
				v.FailureCode = *f.FailureCode
			}
			if f.ExternalAttachmentID != nil {
				v.ExternalAttachmentID = *f.ExternalAttachmentID
			}
			if f.ManualResolution != nil {
				v.ManualResolution = string(*f.ManualResolution)
			}
			if f.State == ticketsdomain.FileUncertain { // only an uncertain file waits for reconciliation; a confirmed one is settled
				for _, rd := range reads {
					if rd.FileID != nil && *rd.FileID == f.ID {
						v.ReadVerdict, v.ReadReason, v.CandidateID = string(rd.Verdict), rd.Reason, rd.CandidateID
					}
				}
			}
			r.Files = append(r.Files, v)
		}
	}
	return r, nil
}

func (s *AddExternalTicketFollowupService) store(ctx context.Context, tenantID, actorID uuid.UUID, action auditdomain.AuditAction, attemptID uuid.UUID, set func(ev *auditdomain.AuditEvent)) error {
	ev, err := auditdomain.NewAuditEvent(tenantID, actorID, action, auditdomain.ResourceTicketNoteAttempt, attemptID, auditdomain.OutcomeSuccess, uuid.Nil)
	if err != nil {
		return err
	}
	set(ev)
	if err := s.audit.Store(ctx, ev); err != nil {
		log.Printf("tickets: follow-up audit failed (attempt=%s action=%s): %v", attemptID, action, err)
		return fmt.Errorf("tickets: follow-up audit: %w", err)
	}
	return nil
}

// auditSubmitted: before the first request leaves, in the same transaction. Counts, sizes and hashes, never the text.
func (s *AddExternalTicketFollowupService) auditSubmitted(ctx context.Context, cmd AddFollowupCommand, t *followupTarget, a *ticketsdomain.ExternalNoteAttempt, chars int, files []ports.NewFollowupFile) error {
	return s.store(ctx, cmd.TenantID, cmd.ActorUserID, auditdomain.ActionTicketFollowupSubmitted, a.ID, func(ev *auditdomain.AuditEvent) {
		ev.SetMetadata("local_ticket_id", t.ticket.ID.String())
		ev.SetMetadata("conversation_id", cmd.ConversationID.String())
		ev.SetMetadata("provider", a.Provider)
		ev.SetMetadata("external_ticket_id", a.ExternalTicketID)
		ev.SetMetadata("content_chars", chars)
		ev.SetMetadata("private", cmd.Private)
		ev.SetMetadata("message_count", len(cmd.MessageIDs))
		ev.SetMetadata("attachment_count", len(files))
		list := make([]map[string]any, 0, len(files))
		var total int64
		for _, f := range files {
			total += f.SizeBytes
			list = append(list, map[string]any{"message_id": f.SourceMessageID.String(), "media_id": f.SourceMediaID.String(), "mime": f.MIME, "size_bytes": f.SizeBytes, "sha256": f.SHA256})
		}
		ev.SetMetadata("attachments_total_bytes", total)
		ev.SetMetadata("attachments", list)
	})
}

func (s *AddExternalTicketFollowupService) auditRetried(ctx context.Context, cmd RetryFollowupFilesCommand, t *followupTarget, a *ticketsdomain.ExternalNoteAttempt, n int) error {
	return s.store(ctx, cmd.TenantID, cmd.ActorUserID, auditdomain.ActionTicketFollowupFilesRetried, a.ID, func(ev *auditdomain.AuditEvent) {
		ev.SetMetadata("local_ticket_id", t.ticket.ID.String())
		ev.SetMetadata("conversation_id", cmd.ConversationID.String())
		ev.SetMetadata("external_ticket_id", a.ExternalTicketID)
		ev.SetMetadata("file_count", n)
		ids := make([]string, 0, len(cmd.FileIDs))
		for _, id := range cmd.FileIDs {
			ids = append(ids, id.String())
		}
		ev.SetMetadata("file_ids", ids)
	})
}

func (s *AddExternalTicketFollowupService) auditResolved(ctx context.Context, cmd ReconcileFollowupCommand, a *ticketsdomain.ExternalNoteAttempt, n int) error {
	return s.store(ctx, cmd.TenantID, cmd.ActorUserID, auditdomain.ActionTicketFollowupResolved, a.ID, func(ev *auditdomain.AuditEvent) {
		ev.SetMetadata("conversation_id", cmd.ConversationID.String())
		ev.SetMetadata("external_ticket_id", a.ExternalTicketID)
		ev.SetMetadata("scope", string(cmd.Scope))
		ev.SetMetadata("decision", string(cmd.Decision))
		ev.SetMetadata("count", n)
		if cmd.Decision == ticketsdomain.ResolutionCandidate {
			// the person confirmed a CRM item that was only PROBABLE (the actor of this event is who): the ids they confirmed, never the text or a name
			ev.SetMetadata("by_candidate", true)
			if cmd.Scope == ResolveFollowup {
				ev.SetMetadata("candidate_id", cmd.CandidateID)
			} else {
				ids := make([]string, 0, len(cmd.FileCandidates))
				for fid, c := range cmd.FileCandidates {
					ids = append(ids, fid.String()+"="+c)
				}
				ev.SetMetadata("candidate_attachment_ids", ids)
			}
		}
	})
}
