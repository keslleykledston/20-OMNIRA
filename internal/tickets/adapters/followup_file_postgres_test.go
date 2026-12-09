package adapters

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/tickets/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
)

// Real PostgreSQL: the per-file state of a follow-up (migration 000235). FIXTURE CRM-free: only the store and the table rules.

const fileSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func (f *attemptFixture) message(t *testing.T) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := f.seed.Exec(context.Background(), `INSERT INTO messages(id, tenant_id, conversation_id, direction, message_type, body, status) VALUES ($1,$2,$3,'inbound','image','',  'received')`,
		id, f.tenantID, f.conversationID); err != nil {
		t.Fatalf("seed message: %v", err)
	}
	return id
}

func newFile(pos int, msg uuid.UUID) ports.NewFollowupFile {
	return ports.NewFollowupFile{Position: pos, SourceMessageID: msg, SourceMediaID: uuid.New(), Name: "imagem-20261209-143012-" + string(rune('0'+pos)) + ".png", MIME: "image/png", SizeBytes: 1000, SHA256: fileSHA}
}

func TestFollowupFileStoreStatesAndDecisions(t *testing.T) {
	f := requireStatusAttemptStack(t)
	attempts, files := NewNoteAttemptStore(f.app), NewFollowupFileStore(f.app)
	m1, m2, m3 := f.message(t), f.message(t), f.message(t)
	err := f.withSystemSession(t, func(ctx context.Context) error {
		cmd := noteCmd(f, "fu-s-1-"+uuid.NewString(), fileSHA)
		cmd.AttachmentCount, cmd.MessageCount = 3, 2
		a, out, err := attempts.Acquire(ctx, cmd)
		if err != nil || out != ports.AcquireAcquired || a.AttachmentCount != 3 || a.MessageCount != 2 {
			t.Fatalf("acquire: %+v %q %v", a, out, err)
		}
		if err := files.Add(ctx, a.ID, f.conversationID, []ports.NewFollowupFile{newFile(1, m1), newFile(2, m2), newFile(3, m3)}); err != nil {
			t.Fatal(err)
		}
		// one message cannot be attached twice to the same follow-up, nor can a name or a position repeat
		if err := files.Add(ctx, a.ID, f.conversationID, []ports.NewFollowupFile{newFile(4, m1)}); err == nil {
			t.Fatal("the same message was recorded twice for one follow-up")
		}
		return nil
	})
	if err == nil {
		t.Fatal("the failed insert must abort the transaction")
	}

	var attemptID uuid.UUID
	err = f.withSystemSession(t, func(ctx context.Context) error {
		cmd := noteCmd(f, "fu-s-2-"+uuid.NewString(), "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789")
		cmd.AttachmentCount = 3
		a, _, err := attempts.Acquire(ctx, cmd)
		if err != nil {
			t.Fatal(err)
		}
		attemptID = a.ID
		if err := files.Add(ctx, a.ID, f.conversationID, []ports.NewFollowupFile{newFile(1, m1), newFile(2, m2), newFile(3, m3)}); err != nil {
			t.Fatal(err)
		}
		list, _ := files.List(ctx, a.ID)
		if len(list) != 3 || list[0].State != domain.FilePending || list[0].Position != 1 || list[0].SendCount != 0 {
			t.Fatalf("list = %+v", list)
		}
		ids := []uuid.UUID{list[0].ID, list[1].ID, list[2].ID}
		moved, err := files.BeginSend(ctx, a.ID, ids, []domain.FileState{domain.FilePending})
		if err != nil || len(moved) != 3 || moved[0].SendCount != 1 {
			t.Fatalf("begin: %+v %v", moved, err)
		}
		// a file only settles from pending
		if err := files.Settle(ctx, ids[0], domain.FileConfirmed, "", "att-1"); err != nil {
			t.Fatal(err)
		}
		if err := files.Settle(ctx, ids[0], domain.FileRejected, "X", ""); err != ErrNoteAttemptInvalidTransition {
			t.Fatalf("a confirmed file moved again: %v", err)
		}
		if err := files.Settle(ctx, ids[1], domain.FileRejected, "REQUEST_REFUSED", ""); err != nil {
			t.Fatal(err)
		}
		if err := files.Settle(ctx, ids[2], domain.FileUncertain, "TRANSPORT_ERROR", ""); err != nil {
			t.Fatal(err)
		}
		// BeginSend never moves a confirmed or an uncertain file
		moved, err = files.BeginSend(ctx, a.ID, ids, []domain.FileState{domain.FileRejected, domain.FileNotAssociated})
		if err != nil || len(moved) != 1 || moved[0].ID != ids[1] || moved[0].SendCount != 2 || moved[0].FailureCode != nil {
			t.Fatalf("retry begin: %+v %v", moved, err)
		}
		if err := files.SettleAll(ctx, a.ID, domain.FileRejected, "NOT_SENT"); err != nil {
			t.Fatal(err)
		}
		// a person's decision only applies to uncertain files
		n, err := files.ResolveFiles(ctx, a.ID, f.actorUserID, ids, domain.ResolutionMissing)
		if err != nil || n != 1 {
			t.Fatalf("resolve: %d %v", n, err)
		}
		list, _ = files.List(ctx, a.ID)
		if list[2].State != domain.FileRejected || list[2].FailureCode == nil || *list[2].FailureCode != "MANUAL_NOT_FOUND" || list[2].ManualResolution == nil || list[2].ResolvedAt == nil {
			t.Fatalf("resolved file = %+v", list[2])
		}
		if list[0].State != domain.FileConfirmed || list[0].ExternalAttachmentID == nil || *list[0].ExternalAttachmentID != "att-1" {
			t.Fatalf("confirmed file = %+v", list[0])
		}
		// the follow-up decision: only for an outcome_unknown attempt without an id, once
		if _, err := files.ResolveFollowup(ctx, a.ID, f.actorUserID, domain.ResolutionExists); err != ErrFollowupResolutionNotApplicable {
			t.Fatalf("in_flight attempt resolved: %v", err)
		}
		if _, err := attempts.MarkOutcomeUnknown(ctx, a.ID, "WRITE_OUTCOME_UNKNOWN"); err != nil {
			t.Fatal(err)
		}
		r, err := files.ResolveFollowup(ctx, a.ID, f.actorUserID, domain.ResolutionMissing)
		if err != nil || r.ManualResolution == nil || *r.ManualResolution != domain.ResolutionMissing || r.ResolvedByUserID == nil || r.State != domain.AttemptOutcomeUnknown {
			t.Fatalf("resolve followup: %+v %v", r, err)
		}
		if _, err := files.ResolveFollowup(ctx, a.ID, f.actorUserID, domain.ResolutionExists); err != ErrFollowupResolutionNotApplicable {
			t.Fatalf("decided twice: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// table rules, asked of the database itself (owner connection, so only the constraints speak)
	ctx := context.Background()
	if _, err := f.seed.Exec(ctx, `UPDATE ticket_external_followup_files SET state = 'confirmed', external_attachment_id = NULL, manual_resolution = NULL, resolved_at = NULL WHERE attempt_id = $1 AND position = 2`, attemptID); err == nil || !strings.Contains(err.Error(), "check") {
		t.Fatalf("a confirmed file without the CRM's id or a person's decision was accepted: %v", err)
	}
	if _, err := f.seed.Exec(ctx, `UPDATE ticket_external_followup_files SET file_name = '../x' WHERE attempt_id = $1 AND position = 2`, attemptID); err == nil {
		t.Fatal("a file name with a path was accepted")
	}
	if _, err := f.seed.Exec(ctx, `UPDATE ticket_external_followup_files SET size_bytes = 26214401 WHERE attempt_id = $1 AND position = 2`, attemptID); err == nil {
		t.Fatal("a file over 25 MiB was accepted")
	}
	// the application role cannot delete the history
	if _, err := f.app.Exec(ctx, `DELETE FROM ticket_external_followup_files`); err == nil {
		t.Fatal("the application role can DELETE files")
	}
}

func TestFollowupFilesOfAnotherTenantAreNotSeen(t *testing.T) {
	a := requireStatusAttemptStack(t)
	b := newAttemptFixture(t, a.seed, a.app)
	attempts, files := NewNoteAttemptStore(a.app), NewFollowupFileStore(a.app)
	m := a.message(t)
	var attemptID uuid.UUID
	if err := a.withSystemSession(t, func(ctx context.Context) error {
		cmd := noteCmd(a, "fu-x-1-"+uuid.NewString(), fileSHA)
		cmd.AttachmentCount = 1
		at, _, err := attempts.Acquire(ctx, cmd)
		if err != nil {
			return err
		}
		attemptID = at.ID
		return files.Add(ctx, at.ID, a.conversationID, []ports.NewFollowupFile{newFile(1, m)})
	}); err != nil {
		t.Fatal(err)
	}
	// tenant B's session: the rows of A do not exist, and it cannot move them
	if err := b.withSystemSession(t, func(ctx context.Context) error {
		list, err := files.List(ctx, attemptID)
		if err != nil || len(list) != 0 {
			t.Fatalf("B sees A's files: %+v %v", list, err)
		}
		if n, _ := files.ResolveFiles(ctx, attemptID, b.actorUserID, []uuid.UUID{uuid.New()}, domain.ResolutionExists); n != 0 {
			t.Fatal("B moved files")
		}
		if got, _ := attempts.Find(ctx, attemptID); got != nil {
			t.Fatalf("B sees A's attempt")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Real PostgreSQL: what READING the CRM may record (a verdict and a candidate; only a held id proves a file) and what a PERSON may confirm (the recorded candidate). FIXTURE CRM-free: only the store rules.
func TestFollowupReadReconcileStoreRules(t *testing.T) {
	f := requireStatusAttemptStack(t)
	b := newAttemptFixture(t, f.seed, f.app)
	attempts, files := NewNoteAttemptStore(f.app), NewFollowupFileStore(f.app)
	m1, m2 := f.message(t), f.message(t)
	hash := func(c string) string { return strings.Repeat(c, 64) }

	var lost, other, uncertainFiles uuid.UUID
	var fileIDs []uuid.UUID
	if err := f.withSystemSession(t, func(ctx context.Context) error {
		a, _, err := attempts.Acquire(ctx, noteCmd(f, "fu-r-1-"+uuid.NewString(), hash("a")))
		if err != nil {
			return err
		}
		lost = a.ID
		// another attempt of the SAME external ticket already holds the id fu-held
		o, _, err := attempts.Acquire(ctx, noteCmd(f, "fu-r-2-"+uuid.NewString(), hash("b")))
		if err != nil {
			return err
		}
		other = o.ID
		if _, err := attempts.MarkConfirmedSuccess(ctx, o.ID, "fu-held"); err != nil {
			return err
		}
		if _, err := attempts.MarkOutcomeUnknown(ctx, lost, "WRITE_OUTCOME_UNKNOWN"); err != nil {
			return err
		}
		// an attempt with two files whose upload answer was lost
		c := noteCmd(f, "fu-r-3-"+uuid.NewString(), hash("c"))
		c.AttachmentCount = 2
		u, _, err := attempts.Acquire(ctx, c)
		if err != nil {
			return err
		}
		uncertainFiles = u.ID
		if _, err := attempts.MarkConfirmedSuccess(ctx, u.ID, "fu-files"); err != nil {
			return err
		}
		if err := files.Add(ctx, u.ID, f.conversationID, []ports.NewFollowupFile{newFile(1, m1), newFile(2, m2)}); err != nil {
			return err
		}
		list, _ := files.List(ctx, u.ID)
		for _, x := range list {
			fileIDs = append(fileIDs, x.ID)
		}
		if _, err := files.BeginSend(ctx, u.ID, fileIDs, []domain.FileState{domain.FilePending}); err != nil {
			return err
		}
		for _, id := range fileIDs {
			if err := files.Settle(ctx, id, domain.FileUncertain, "TRANSPORT_ERROR", ""); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := f.withSystemSession(t, func(ctx context.Context) error {
		known, err := files.KnownFollowupIDs(ctx, "k3g", "28182")
		if err != nil || len(known) != 2 {
			t.Fatalf("known ids = %v %v", known, err)
		}
		if got, _ := files.KnownFollowupIDs(ctx, "k3g", "other-ticket"); len(got) != 0 {
			t.Fatalf("another ticket's ids: %v", got)
		}
		probable := func(file uuid.UUID, cand string) ports.NewFollowupRead {
			return ports.NewFollowupRead{FileID: file, Verdict: domain.ReadProbableMatch, Reason: "X", CandidateID: cand}
		}
		// a candidate the reading never recorded cannot be confirmed (no id is taken from the screen)
		if _, err := files.ConfirmFollowupCandidate(ctx, lost, f.actorUserID, "fu-unseen"); err != ports.ErrFollowupIDNotAdoptable {
			t.Fatalf("confirmed a candidate that was never recorded: %v", err)
		}
		// an id held by another attempt of the same ticket is never confirmed, even if it was the candidate
		if err := files.RecordReads(ctx, lost, f.actorUserID, []ports.NewFollowupRead{probable(uuid.Nil, "fu-held")}); err != nil {
			t.Fatal(err)
		}
		if _, err := files.ConfirmFollowupCandidate(ctx, lost, f.actorUserID, "fu-held"); err != ports.ErrFollowupIDNotAdoptable {
			t.Fatalf("confirmed an id another attempt holds: %v", err)
		}
		// only an uncertain attempt without an id confirms: not the confirmed ones
		if err := files.RecordReads(ctx, other, f.actorUserID, []ports.NewFollowupRead{probable(uuid.Nil, "fu-new")}); err != nil {
			t.Fatal(err)
		}
		if _, err := files.ConfirmFollowupCandidate(ctx, other, f.actorUserID, "fu-new"); err != ports.ErrFollowupIDNotAdoptable {
			t.Fatalf("a confirmed attempt took an id: %v", err)
		}
		// a newer reading REPLACES the candidate (one row per follow-up): the old one cannot be confirmed any more
		if err := files.RecordReads(ctx, lost, f.actorUserID, []ports.NewFollowupRead{probable(uuid.Nil, "fu-found")}); err != nil {
			t.Fatal(err)
		}
		if reads, _ := files.ListReads(ctx, lost); len(reads) != 1 || reads[0].CandidateID != "fu-found" || reads[0].FileID != nil || reads[0].ConfirmedAt != nil {
			t.Fatalf("reads = %+v", reads)
		}
		if _, err := files.ConfirmFollowupCandidate(ctx, lost, f.actorUserID, "fu-held"); err != ports.ErrFollowupIDNotAdoptable {
			t.Fatalf("confirmed a candidate that was replaced: %v", err)
		}
		a, err := files.ConfirmFollowupCandidate(ctx, lost, f.actorUserID, "fu-found")
		if err != nil || a.State != domain.AttemptConfirmedSuccess || a.FollowupID == nil || *a.FollowupID != "fu-found" || a.FailureCode == nil || *a.FailureCode != "MANUAL_CANDIDATE" ||
			a.ManualResolution == nil || *a.ManualResolution != domain.ResolutionExists || a.ResolvedByUserID == nil || *a.ResolvedByUserID != f.actorUserID || a.ResolvedAt == nil {
			t.Fatalf("confirm: %+v %v", a, err)
		}
		if reads, _ := files.ListReads(ctx, lost); len(reads) != 1 || reads[0].ConfirmedBy == nil || *reads[0].ConfirmedBy != f.actorUserID || reads[0].ConfirmedAt == nil {
			t.Fatalf("the confirmation (who, when) is not on the read row: %+v", reads)
		}
		if _, err := files.ConfirmFollowupCandidate(ctx, lost, f.actorUserID, "fu-found"); err != ports.ErrFollowupIDNotAdoptable {
			t.Fatalf("confirmed twice: %v", err)
		}

		// files: a file with NO held id cannot be proven by a read, and the read never rejects
		if _, err := files.ReconcileFiles(ctx, uncertainFiles, []ports.FileReadResult{{FileID: fileIDs[0], To: domain.FileConfirmed}}); err == nil {
			t.Fatal("a file was confirmed with no attachment id")
		}
		for _, to := range []domain.FileState{domain.FileNotAssociated, domain.FileRejected} {
			if _, err := files.ReconcileFiles(ctx, uncertainFiles, []ports.FileReadResult{{FileID: fileIDs[0], To: to, ExternalAttachmentID: "att-9"}}); err == nil {
				t.Fatalf("a read set a state (%s) it cannot prove", to)
			}
		}
		if n, err := files.ReconcileFiles(ctx, uncertainFiles, []ports.FileReadResult{{FileID: fileIDs[0], To: domain.FileConfirmed, ExternalAttachmentID: "att-9"}}); err != nil || n != 0 {
			t.Fatalf("an id the file never held proved it: %d %v", n, err)
		}
		// file 0 holds the CRM's id (kept from an answer); the CRM listing THAT id is proof, any other id is not
		if _, err := files.BeginSend(ctx, uncertainFiles, fileIDs[:1], []domain.FileState{domain.FileUncertain}); err != nil {
			t.Fatal(err)
		}
		if err := files.Settle(ctx, fileIDs[0], domain.FileUncertain, "TRANSPORT_ERROR", "att-held"); err != nil {
			t.Fatal(err)
		}
		if n, _ := files.ReconcileFiles(ctx, uncertainFiles, []ports.FileReadResult{{FileID: fileIDs[0], To: domain.FileConfirmed, ExternalAttachmentID: "att-other"}}); n != 0 {
			t.Fatal("another id proved the file")
		}
		if n, err := files.ReconcileFiles(ctx, uncertainFiles, []ports.FileReadResult{{FileID: fileIDs[0], To: domain.FileConfirmed, ExternalAttachmentID: "att-held"}}); err != nil || n != 1 {
			t.Fatalf("reconcile: %d %v", n, err)
		}
		list, _ := files.List(ctx, uncertainFiles)
		if list[0].State != domain.FileConfirmed || list[0].ExternalAttachmentID == nil || *list[0].ExternalAttachmentID != "att-held" || list[0].ManualResolution != nil || list[1].State != domain.FileUncertain {
			t.Fatalf("files = %+v", list)
		}
		// only an uncertain file moves: a second read moves nothing
		if n, err := files.ReconcileFiles(ctx, uncertainFiles, []ports.FileReadResult{{FileID: fileIDs[0], To: domain.FileConfirmed, ExternalAttachmentID: "att-held"}}); err != nil || n != 0 {
			t.Fatalf("a settled file moved again: %d %v", n, err)
		}

		// file 1: a person confirms the candidate the reading recorded, and only that one
		if n, _ := files.ConfirmFileCandidates(ctx, uncertainFiles, f.actorUserID, map[uuid.UUID]string{fileIDs[1]: "att-9"}); n != 0 {
			t.Fatal("a candidate that was never recorded was confirmed")
		}
		if err := files.RecordReads(ctx, uncertainFiles, f.actorUserID, []ports.NewFollowupRead{probable(fileIDs[1], "att-9")}); err != nil {
			t.Fatal(err)
		}
		if n, _ := files.ConfirmFileCandidates(ctx, uncertainFiles, f.actorUserID, map[uuid.UUID]string{fileIDs[1]: "att-other"}); n != 0 {
			t.Fatal("another candidate was confirmed")
		}
		if n, err := files.ConfirmFileCandidates(ctx, uncertainFiles, f.actorUserID, map[uuid.UUID]string{fileIDs[1]: "att-9"}); err != nil || n != 1 {
			t.Fatalf("confirm file: %d %v", n, err)
		}
		list, _ = files.List(ctx, uncertainFiles)
		if x := list[1]; x.State != domain.FileConfirmed || x.ExternalAttachmentID == nil || *x.ExternalAttachmentID != "att-9" || x.ManualResolution == nil || *x.ManualResolution != domain.ResolutionExists ||
			x.ResolvedByUserID == nil || *x.ResolvedByUserID != f.actorUserID || x.ResolvedAt == nil {
			t.Fatalf("file = %+v", x)
		}
		if n, _ := files.ConfirmFileCandidates(ctx, uncertainFiles, f.actorUserID, map[uuid.UUID]string{fileIDs[1]: "att-9"}); n != 0 {
			t.Fatal("a confirmed file moved again")
		}
		reads, _ := files.ListReads(ctx, uncertainFiles)
		if len(reads) != 1 || reads[0].FileID == nil || *reads[0].FileID != fileIDs[1] || reads[0].ConfirmedBy == nil || *reads[0].ConfirmedBy != f.actorUserID {
			t.Fatalf("reads = %+v", reads)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// a candidate only goes with a probable match (or a proven one): the data layer says so too
	if err := f.withSystemSession(t, func(ctx context.Context) error {
		return files.RecordReads(ctx, uncertainFiles, f.actorUserID, []ports.NewFollowupRead{{FileID: fileIDs[0], Verdict: domain.ReadNotFound, Reason: "X", CandidateID: "att-1"}})
	}); err == nil {
		t.Fatal("a not_found reading carried a candidate")
	}

	// tenant B: sees no ids of A and cannot adopt or settle anything of A's
	if err := b.withSystemSession(t, func(ctx context.Context) error {
		if got, _ := files.KnownFollowupIDs(ctx, "k3g", "28182"); len(got) != 0 {
			t.Fatalf("B sees A's follow-up ids: %v", got)
		}
		if _, err := files.ConfirmFollowupCandidate(ctx, lost, b.actorUserID, "fu-found"); err != ports.ErrFollowupIDNotAdoptable {
			t.Fatalf("B confirmed into A's attempt: %v", err)
		}
		if n, _ := files.ConfirmFileCandidates(ctx, uncertainFiles, b.actorUserID, map[uuid.UUID]string{fileIDs[1]: "att-9"}); n != 0 {
			t.Fatal("B moved A's files")
		}
		if reads, _ := files.ListReads(ctx, uncertainFiles); len(reads) != 0 {
			t.Fatalf("B sees A's readings: %+v", reads)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
