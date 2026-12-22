package application

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"
	ticketsdomain "github.com/omnira/omnira/internal/tickets/domain"
	"github.com/omnira/omnira/internal/tool/connectors"
)

// CP.09 R9, class 3/4: the follow-up (text + files), the retry of its files and the reading of the CRM ("Conferir no CRM") hold no database transaction while the
// CRM answers. The phases are those of settle.go; what is specific here is that a follow-up is two external requests (the text, then the files in one upload request):
//
//	A (act)    authorize, resolve, Acquire the attempt (in_flight), record the file rows and the audit of the submission, COMMIT. A second request with the same key
//	           finds the row and answers from it; it never sends.
//	B (settle) the text request (one, never repeated), recorded by attempt id in a SYSTEM session of the attempt's tenant (the follow-up id is kept the moment the
//	           CRM answers). Then the files: a short session as the agent marks them as being sent (BeginSend, COMMITTED), the upload runs with no connection (each
//	           file is opened in its own short session, the descriptor outlives it), and each file's result is recorded by id in a system session.
//	C (act)    revalidate as the agent: one that lost access gets 403/404 and no data; everything that was executed stays recorded and reconcilable.
//
// A process that dies between a file's upload and its record leaves the file "pending" with send_count > 0: no other request is making it. After
// pendingFileStaleAfter the next reading of the CRM turns it into "uncertain" (SEND_INTERRUPTED) and from there the existing reconciliation (read the CRM,
// the person's decision) applies. It is never sent again by the application.

// pendingFileStaleAfter: a file that was marked as being sent (send_count > 0) and has not been settled for this long is not being sent by anyone (the upload
// request is bounded to 3 minutes by the connector).
const pendingFileStaleAfter = 10 * time.Minute

// fileUploadCallTimeout bounds one upload once the caller's own cancellation no longer counts (the connector's own bound is 3 minutes).
const fileUploadCallTimeout = 4 * time.Minute

// revalidate is phase C: the door and the ticket again, in a new session. ticketID is the local ticket the attempt was made on.
func (s *AddExternalTicketFollowupService) revalidate(ctx context.Context, tenantID, conversationID, actorID, ticketID uuid.UUID, serviceCaseID *uuid.UUID) error {
	if err := s.authorizeActor(ctx, tenantID, conversationID, actorID); err != nil {
		return err
	}
	t, err := s.resolveTarget(ctx, tenantID, conversationID, serviceCaseID)
	if err != nil {
		return err
	}
	if t.ticket.ID != ticketID {
		return ErrNoActiveTicket
	}
	return nil
}

// followupSent is what phase B concluded: the outcome of the follow-up and the attempt as recorded. uncertain is set when the record failed (the answer is
// then the uncertain view with that code, with err explaining).
type followupSent struct {
	outcome   NoteOutcome
	attempt   *ticketsdomain.ExternalNoteAttempt
	uncertain string
	err       error
}

// AddExternalTicketFollowupShort is AddExternalTicketFollowup with no transaction held while the CRM answers (see the comment of this file). ctx carries the
// caller's TenantContext; the request's own transaction must already be released (platformdb.ReleaseSession).
func (s *AddExternalTicketFollowupService) AddExternalTicketFollowupShort(ctx context.Context, act SessionRunner, settle SettleRunner, cmd AddFollowupCommand) (*FollowupResult, error) {
	if act == nil || settle == nil {
		return nil, ErrShortRunnersRequired
	}
	var (
		fc    *followupCall
		early *FollowupResult
	)
	if err := act(ctx, func(c context.Context) (err error) {
		fc, early, err = s.beginFollowup(c, cmd)
		return err
	}); err != nil {
		return nil, err
	}
	if early != nil {
		return early, nil // answered from the row: nothing was sent, nothing waited for
	}
	sent := s.sendFollowupShort(ctx, act, settle, cmd, fc)

	var res *FollowupResult
	if err := act(ctx, func(c context.Context) error {
		if err := s.revalidate(c, cmd.TenantID, cmd.ConversationID, cmd.ActorUserID, fc.target.ticket.ID, cmd.ServiceCaseID); err != nil {
			return err
		}
		if sent.attempt == nil {
			return nil
		}
		if sent.uncertain != "" {
			res = s.uncertainView(c, sent.attempt, sent.uncertain)
			return nil
		}
		var err error
		res, err = s.view(c, sent.outcome, sent.attempt)
		return err
	}); err != nil {
		return nil, err
	}
	return res, sent.err
}

// sendFollowupShort is phase B of the follow-up: the text, then each file.
func (s *AddExternalTicketFollowupService) sendFollowupShort(ctx context.Context, act SessionRunner, settle SettleRunner, cmd AddFollowupCommand, fc *followupCall) followupSent {
	attempt := fc.attempt
	// one session of the attempt's tenant records the attempt's state and what follows from it for the files
	record := func(mark func(c context.Context) (*ticketsdomain.ExternalNoteAttempt, error), files func(c context.Context) error) (*ticketsdomain.ExternalNoteAttempt, error) {
		var out *ticketsdomain.ExternalNoteAttempt
		err := settle(ctx, attempt.TenantID, func(c context.Context) (e error) {
			if out, e = mark(c); e != nil {
				return e
			}
			if files != nil {
				return files(c)
			}
			return nil
		})
		return out, err
	}
	notSent := func(c context.Context) error {
		// the files never left, and there is no follow-up id to attach them to
		return s.files.SettleAll(c, attempt.ID, ticketsdomain.FileRejected, "NOT_SENT")
	}

	callCtx, stop := detachedExternalCall(ctx)
	res, sendErr := fc.noter.AddTicketNote(callCtx, attempt.ExternalTicketID, fc.content, cmd.Private)
	stop()
	if sendErr != nil {
		code := connectors.TicketingErrorCodeOf(sendErr)
		if isDefinitiveNoteRejection(code) {
			marked, err := record(func(c context.Context) (*ticketsdomain.ExternalNoteAttempt, error) {
				return s.attempts.MarkConfirmedFailure(c, attempt.ID, string(code))
			}, notSent)
			if err != nil {
				return followupSent{attempt: attempt, uncertain: "RECORD_FAILED", err: fmt.Errorf("tickets: follow-up refused by the provider but the attempt could not be recorded: %w", err)}
			}
			return followupSent{outcome: NoteRejected, attempt: marked}
		}
		marked, err := record(func(c context.Context) (*ticketsdomain.ExternalNoteAttempt, error) {
			return s.attempts.MarkOutcomeUnknown(c, attempt.ID, string(code))
		}, notSent)
		if err != nil {
			return followupSent{attempt: attempt, uncertain: string(code), err: fmt.Errorf("tickets: follow-up outcome unknown and the attempt could not be recorded: %w", err)}
		}
		return followupSent{outcome: NoteUncertain, attempt: marked}
	}
	if res == nil || res.ExternalTicketID != attempt.ExternalTicketID || strings.TrimSpace(res.FollowupID) == "" {
		marked, err := record(func(c context.Context) (*ticketsdomain.ExternalNoteAttempt, error) {
			return s.attempts.MarkOutcomeUnknown(c, attempt.ID, string(connectors.TicketingWriteOutcomeUnknown))
		}, notSent)
		if err != nil {
			return followupSent{attempt: attempt, uncertain: "RECORD_FAILED", err: fmt.Errorf("tickets: follow-up answer unusable and the attempt could not be recorded: %w", err)}
		}
		return followupSent{outcome: NoteUncertain, attempt: marked}
	}

	var recorded []ticketsdomain.FollowupFile
	confirmed, err := record(func(c context.Context) (*ticketsdomain.ExternalNoteAttempt, error) {
		return s.attempts.MarkConfirmedSuccess(c, attempt.ID, res.FollowupID)
	}, func(c context.Context) (e error) {
		if len(fc.files) > 0 {
			recorded, e = s.files.List(c, attempt.ID)
		}
		return e
	})
	if err != nil {
		// the CRM has the follow-up and OMNIRA could not keep its id: the files are NOT sent (they could not be tied to a recorded follow-up)
		return followupSent{attempt: attempt, uncertain: "RECORD_FAILED", err: fmt.Errorf("tickets: follow-up confirmed by the provider but could not be durably recorded: %w", err)}
	}
	sent := followupSent{outcome: NoteSent, attempt: confirmed}
	if len(recorded) > 0 {
		sent.err = s.sendFilesShort(ctx, act, settle, cmd.TenantID, cmd.ConversationID, cmd.ActorUserID, fc.uploader, confirmed, recorded,
			[]ticketsdomain.FileState{ticketsdomain.FilePending}, false)
	}
	return sent
}

// sendFilesShort uploads `files` to the follow-up id of `attempt` (see the comment of this file). The connector makes ONE request for up to 10 files and 50 MiB
// (its documented contract, kept as it is), so the unit of recording is the file but the unit of the request is the batch:
//
//	begin   (act, as the agent, re-authorized, COMMITTED) every file is marked as being sent (state pending, send_count + 1);
//	upload  no connection; each file is opened in its own short session as the agent (the descriptor outlives the session);
//	settle  (system session of the attempt's tenant) one result per file, by file id.
//
// It only returns an error for a failure to RECORD or to authorize (the connector's own failures are results). When the agent may no longer send (access lost
// after the follow-up text was accepted) nothing is uploaded and, in a first send, the files are recorded as not sent (rejected, NOT_SENT: safe to send again
// by a person who still has access), never left "pending".
func (s *AddExternalTicketFollowupService) sendFilesShort(ctx context.Context, act SessionRunner, settle SettleRunner, tenantID, conversationID, actorID uuid.UUID, uploader connectors.TicketAttachmentUploader, attempt *ticketsdomain.ExternalNoteAttempt, files []ticketsdomain.FollowupFile, from []ticketsdomain.FileState, retry bool) error {
	if attempt.FollowupID == nil || strings.TrimSpace(*attempt.FollowupID) == "" {
		return ErrFollowupNotConfirmed
	}
	ids := make([]uuid.UUID, len(files))
	for i, f := range files {
		ids[i] = f.ID
	}
	notSent := func(fs []ticketsdomain.FollowupFile) {
		_ = settle(ctx, attempt.TenantID, func(c context.Context) error {
			for _, f := range fs {
				if err := s.files.Settle(c, f.ID, ticketsdomain.FileRejected, "NOT_SENT", ""); err != nil {
					return err
				}
			}
			return nil
		})
	}
	var begun []ticketsdomain.FollowupFile
	if err := act(ctx, func(c context.Context) (err error) {
		if err = s.authorizeActor(c, tenantID, conversationID, actorID); err != nil {
			return err
		}
		begun, err = s.files.BeginSend(c, attempt.ID, ids, from)
		return err
	}); err != nil {
		if !retry {
			// never begun by THIS request; but a retry may have taken a file over meanwhile (pending, send_count > 0): that file is its upload's, not ours to settle
			_ = settle(ctx, attempt.TenantID, func(c context.Context) error {
				for _, f := range files {
					if _, e := s.files.ReleaseNeverBegun(c, f.ID, ticketsdomain.FileRejected, "NOT_SENT"); e != nil {
						return e
					}
				}
				return nil
			})
		}
		return err
	}
	if retry && len(begun) != len(ids) {
		// a race changed some file between the check and the mark: what was marked is settled as not sent, never left hanging
		notSent(begun)
		return ErrFileNotRetryable
	}
	if len(begun) == 0 {
		return nil // another request owns these files now (or they are settled): nothing to send
	}

	callCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), fileUploadCallTimeout)
	tf := make([]connectors.TicketFile, len(begun))
	for i := range begun {
		f := begun[i]
		tf[i] = connectors.TicketFile{Name: f.Name, MIME: f.MIME, Size: f.SizeBytes, Open: func() (io.ReadCloser, error) {
			var rc io.ReadCloser
			err := act(callCtx, func(c context.Context) (e error) {
				rc, e = s.media.Open(c, conversationID, f.SourceMessageID, f.SourceMediaID, f.SHA256)
				return e
			})
			return rc, err
		}}
	}
	res, uerr := uploader.AddTicketAttachments(callCtx, attempt.ExternalTicketID, *attempt.FollowupID, tf)
	stop()
	sts := fileSettlements(begun, res, uerr)
	return settle(ctx, attempt.TenantID, func(c context.Context) error {
		for _, st := range sts {
			if err := s.files.Settle(c, st.id, st.to, st.code, st.ext); err != nil {
				return err
			}
		}
		return nil
	})
}

// RetryFollowupFilesShort is RetryFollowupFiles with no transaction held while the CRM answers. A (act) checks everything and audits, COMMITTED; then the files
// are marked, uploaded and recorded (sendFilesShort); C (act) revalidates and answers.
func (s *AddExternalTicketFollowupService) RetryFollowupFilesShort(ctx context.Context, act SessionRunner, settle SettleRunner, cmd RetryFollowupFilesCommand) (*FollowupResult, error) {
	if act == nil || settle == nil {
		return nil, ErrShortRunnersRequired
	}
	if cmd.TenantID == uuid.Nil || cmd.ConversationID == uuid.Nil || cmd.ActorUserID == uuid.Nil || cmd.AttemptID == uuid.Nil || len(cmd.FileIDs) == 0 || !uniqueIDs(cmd.FileIDs) {
		return nil, ErrInvalidFollowupCommand
	}
	var (
		rc    *retryCall
		files []ticketsdomain.FollowupFile
	)
	if err := act(ctx, func(c context.Context) (err error) {
		if rc, err = s.prepareRetry(c, cmd); err != nil {
			return err
		}
		all, err := s.files.List(c, rc.attempt.ID)
		if err != nil {
			return err
		}
		byID := map[uuid.UUID]ticketsdomain.FollowupFile{}
		for _, f := range all {
			byID[f.ID] = f
		}
		for _, id := range cmd.FileIDs {
			files = append(files, byID[id])
		}
		return nil
	}); err != nil {
		return nil, err
	}
	sendErr := s.sendFilesShort(ctx, act, settle, cmd.TenantID, cmd.ConversationID, cmd.ActorUserID, rc.uploader, rc.attempt, files,
		[]ticketsdomain.FileState{ticketsdomain.FileRejected, ticketsdomain.FileNotAssociated}, true)

	var res *FollowupResult
	if err := act(ctx, func(c context.Context) error {
		if err := s.revalidate(c, cmd.TenantID, cmd.ConversationID, cmd.ActorUserID, rc.target.ticket.ID, cmd.ServiceCaseID); err != nil {
			return err
		}
		var err error
		res, err = s.view(c, NoteReplaySent, rc.attempt)
		return err
	}); err != nil {
		return nil, err
	}
	if sendErr != nil {
		return nil, sendErr
	}
	return res, nil
}

// ReconcileFollowupByReadShort is ReconcileFollowupByRead with no transaction held while the CRM's timeline is read. A (act): the door, the target, the attempt
// under its lock, the files whose send was interrupted turned into "uncertain", what is uncertain; COMMITTED. B: the read (nothing is written, nothing is sent).
// C (act, as the agent): the attempt is locked again and must be what A saw (else nothing is recorded: someone decided meanwhile), then the verdict is
// compared, recorded and audited. A reading is the agent's own action and changes no CRM data: an agent that lost access while the CRM answered gets 403/404
// and the verdict is simply not recorded (read again to get it).
func (s *AddExternalTicketFollowupService) ReconcileFollowupByReadShort(ctx context.Context, act SessionRunner, cmd ReconcileByReadCommand) (*FollowupResult, error) {
	if act == nil {
		return nil, ErrShortRunnersRequired
	}
	var rc *readCall
	if err := act(ctx, func(c context.Context) (err error) {
		if err = s.healInterruptedFiles(c, cmd); err != nil {
			return err
		}
		rc, err = s.prepareRead(c, cmd)
		return err
	}); err != nil {
		return nil, err
	}
	callCtx, stop := detachedExternalCall(ctx)
	tl, why := s.readTimeline(callCtx, rc)
	stop()

	var res *FollowupResult
	if err := act(ctx, func(c context.Context) error {
		again, err := s.prepareRead(c, cmd)
		if err != nil {
			return err
		}
		if again.scope != rc.scope || again.attempt.State != rc.attempt.State || len(again.uncertain) != len(rc.uncertain) ||
			!again.attempt.UpdatedAt.Equal(rc.attempt.UpdatedAt) {
			return ErrNothingToResolve // the attempt moved while the CRM was read: what was read no longer describes it
		}
		res, err = s.applyRead(c, cmd, again, tl, why)
		return err
	}); err != nil {
		return nil, err
	}
	return res, nil
}

// healInterruptedFiles turns a file that was marked as being sent a long time ago and never settled (the process died between the upload and its record) into
// "uncertain": the upload may or may not have reached the CRM, which is exactly what the reading of the CRM and the person's decision are for.
func (s *AddExternalTicketFollowupService) healInterruptedFiles(ctx context.Context, cmd ReconcileByReadCommand) error {
	if cmd.AttemptID == uuid.Nil {
		return nil
	}
	if err := s.authorizeActor(ctx, cmd.TenantID, cmd.ConversationID, cmd.ActorUserID); err != nil {
		return err
	}
	if err := s.files.Lock(ctx, cmd.AttemptID); err != nil {
		return err
	}
	a, err := s.attemptOf(ctx, cmd.ConversationID, cmd.AttemptID)
	if err != nil {
		return err
	}
	if a.State != ticketsdomain.AttemptConfirmedSuccess {
		return nil
	}
	files, err := s.files.List(ctx, a.ID)
	if err != nil {
		return err
	}
	for _, f := range files {
		if f.State == ticketsdomain.FilePending && f.SendCount > 0 && time.Since(f.UpdatedAt) > pendingFileStaleAfter {
			if err := s.files.Settle(ctx, f.ID, ticketsdomain.FileUncertain, "SEND_INTERRUPTED", ""); err != nil {
				return err
			}
		}
	}
	return nil
}

// releaseNeverBegunFiles recovers the files of a follow-up whose process died AFTER the text was confirmed (committed) and BEFORE BeginSend: they are "pending" with
// send_count 0 on a confirmed_success attempt, nothing of them ever left, and no step of the flow would move them. Once the attempt is older than InFlightFreshFor
// (a legitimate send is only ever between those two commits for an instant) they are settled as "rejected" NOT_SENT: exactly what a first send that could not begin
// does, and what the retry already accepts. The caller holds the attempt's lock, is authorized, and BeginSend (atomic on state and send_count) is still the one
// that lets a single request send. A file with send_count > 0 is never touched here: that one may have reached the CRM and belongs to the reconciliation.
// Returns the files as they are after.
func (s *AddExternalTicketFollowupService) releaseNeverBegunFiles(ctx context.Context, attempt *ticketsdomain.ExternalNoteAttempt, files []ticketsdomain.FollowupFile) ([]ticketsdomain.FollowupFile, error) {
	if attempt.State != ticketsdomain.AttemptConfirmedSuccess || attempt.UpdatedAt.IsZero() || time.Since(attempt.UpdatedAt) < InFlightFreshFor {
		return files, nil
	}
	out := make([]ticketsdomain.FollowupFile, len(files))
	copy(out, files)
	for i, f := range out {
		if f.State == ticketsdomain.FilePending && f.SendCount == 0 {
			// one UPDATE conditional on send_count = 0: the original send may have committed its BeginSend after this List. Losing that race leaves the file as the
			// original's (it is uploading): it stays pending (and send_count 1), so the caller refuses it as not retryable instead of sending it a second time.
			released, err := s.files.ReleaseNeverBegun(ctx, f.ID, ticketsdomain.FileRejected, "NOT_SENT")
			if err != nil {
				return nil, err
			}
			if !released {
				out[i].SendCount = 1
				continue
			}
			code := "NOT_SENT"
			out[i].State, out[i].FailureCode = ticketsdomain.FileRejected, &code
		}
	}
	return out, nil
}
