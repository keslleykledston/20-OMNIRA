package application

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	ticketsdomain "github.com/omnira/omnira/internal/tickets/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
	"github.com/omnira/omnira/internal/tool/connectors"
)

// FIXTURE: fakes only. Reconciliation by READING the CRM timeline: scenarios C (follow-up created, answer lost) and D (upload done, answer lost) are settled
// without sending anything again. The shape of the real GET timeline answer is NOT VERIFIED (see docs/ops/K3G-CRM-HOMOLOGATION.md).

// ---- the store fake gains the three methods of the read reconciliation (mirrors the SQL) ----

func (f *fakeFileStore) KnownFollowupIDs(ctx context.Context, provider, ext string) ([]string, error) {
	var out []string
	for _, a := range f.attempt.rows {
		if a.Provider == provider && a.ExternalTicketID == ext && a.FollowupID != nil {
			out = append(out, *a.FollowupID)
		}
	}
	return out, nil
}

func (f *fakeFileStore) ConfirmFollowupCandidate(ctx context.Context, attemptID, actor uuid.UUID, id string) (*ticketsdomain.ExternalNoteAttempt, error) {
	a := f.attempt.rows[attemptID]
	if a == nil || a.State != ticketsdomain.AttemptOutcomeUnknown || a.FollowupID != nil || a.ManualResolution != nil {
		return nil, ports.ErrFollowupIDNotAdoptable
	}
	var rd *ticketsdomain.FollowupRead
	for _, r := range f.reads {
		if r.AttemptID == attemptID && r.FileID == nil && r.Verdict == ticketsdomain.ReadProbableMatch && r.CandidateID == id {
			rd = r
		}
	}
	if rd == nil {
		return nil, ports.ErrFollowupIDNotAdoptable
	}
	for _, o := range f.attempt.rows {
		if o.Provider == a.Provider && o.ExternalTicketID == a.ExternalTicketID && o.FollowupID != nil && *o.FollowupID == id {
			return nil, ports.ErrFollowupIDNotAdoptable
		}
	}
	code, exists, now := "MANUAL_CANDIDATE", ticketsdomain.ResolutionExists, time.Now()
	a.State, a.FailureCode, a.FollowupID, a.ManualResolution, a.ResolvedByUserID, a.ResolvedAt = ticketsdomain.AttemptConfirmedSuccess, &code, &id, &exists, &actor, &now
	rd.ConfirmedBy, rd.ConfirmedAt = &actor, &now
	return a, nil
}

func (f *fakeFileStore) ConfirmFileCandidates(ctx context.Context, attemptID, actor uuid.UUID, cands map[uuid.UUID]string) (int, error) {
	n := 0
	for fid, id := range cands {
		x := f.files[fid]
		if x == nil || x.AttemptID != attemptID || x.State != ticketsdomain.FileUncertain {
			continue
		}
		for _, r := range f.reads {
			if r.FileID != nil && *r.FileID == fid && r.Verdict == ticketsdomain.ReadProbableMatch && r.CandidateID == id {
				exists, now, ext := ticketsdomain.ResolutionExists, time.Now(), id
				x.State, x.FailureCode, x.ExternalAttachmentID, x.ManualResolution, x.ResolvedByUserID, x.ResolvedAt = ticketsdomain.FileConfirmed, nil, &ext, &exists, &actor, &now
				r.ConfirmedBy, r.ConfirmedAt = &actor, &now
				n++
			}
		}
	}
	return n, nil
}

// ReconcileFiles mirrors the SQL: it only confirms, and only with the id the file already held.
func (f *fakeFileStore) ReconcileFiles(ctx context.Context, attemptID uuid.UUID, ups []ports.FileReadResult) (int, error) {
	n := 0
	for _, u := range ups {
		x := f.files[u.FileID]
		if u.To != ticketsdomain.FileConfirmed || x == nil || x.AttemptID != attemptID || x.State != ticketsdomain.FileUncertain || x.ExternalAttachmentID == nil || *x.ExternalAttachmentID != u.ExternalAttachmentID {
			continue
		}
		x.State, x.FailureCode = ticketsdomain.FileConfirmed, nil
		n++
	}
	return n, nil
}

func (f *fakeFileStore) RecordReads(ctx context.Context, attemptID, actor uuid.UUID, in []ports.NewFollowupRead) error {
	for _, n := range in {
		var fid *uuid.UUID
		if n.FileID != uuid.Nil {
			id := n.FileID
			fid = &id
		}
		var rd *ticketsdomain.FollowupRead
		for _, r := range f.reads {
			if r.AttemptID == attemptID && ((fid == nil && r.FileID == nil) || (fid != nil && r.FileID != nil && *r.FileID == *fid)) {
				rd = r
			}
		}
		if rd == nil {
			rd = &ticketsdomain.FollowupRead{AttemptID: attemptID, FileID: fid}
			f.reads = append(f.reads, rd)
		}
		rd.Verdict, rd.Reason, rd.CandidateID, rd.CandidateAt, rd.CandidateChars = n.Verdict, n.Reason, n.CandidateID, n.CandidateAt, n.CandidateChars
		rd.CheckedBy, rd.CheckedAt, rd.ConfirmedBy, rd.ConfirmedAt = actor, time.Now(), nil, nil
	}
	return nil
}

func (f *fakeFileStore) ListReads(ctx context.Context, attemptID uuid.UUID) ([]ticketsdomain.FollowupRead, error) {
	var out []ticketsdomain.FollowupRead
	for _, r := range f.reads {
		if r.AttemptID == attemptID {
			out = append(out, *r)
		}
	}
	return out, nil
}

// ---- a connector that can also read the timeline ----

type fakeReadConn struct {
	*fakeFollowupConn
	tl    *connectors.TicketTimeline
	err   error
	reads int
	gotID string
}

func (f *fakeReadConn) GetTicketTimeline(ctx context.Context, id string) (*connectors.TicketTimeline, error) {
	f.reads++
	f.gotID = id
	return f.tl, f.err
}

func (h *followupHarness) withReader(tl *connectors.TicketTimeline, err error) *fakeReadConn {
	rc := &fakeReadConn{fakeFollowupConn: h.conn, tl: tl, err: err}
	h.resolv.ticketing = rc
	return rc
}

func (h *followupHarness) readCheck(attempt uuid.UUID) (*FollowupResult, error) {
	return h.svc.ReconcileFollowupByRead(withTenantContext(h.tenant, h.actor), ReconcileByReadCommand{TenantID: h.tenant, ConversationID: h.convID, ActorUserID: h.actor, AttemptID: attempt})
}

func boolp(b bool) *bool { return &b }

func (h *followupHarness) confirmFollowupCandidate(attempt uuid.UUID, candidate string) (*FollowupResult, error) {
	return h.svc.ReconcileFollowup(withTenantContext(h.tenant, h.actor), ReconcileFollowupCommand{TenantID: h.tenant, ConversationID: h.convID, ActorUserID: h.actor, AttemptID: attempt,
		Scope: ResolveFollowup, Decision: ticketsdomain.ResolutionCandidate, CandidateID: candidate})
}

func (h *followupHarness) confirmFileCandidates(attempt uuid.UUID, c map[uuid.UUID]string) (*FollowupResult, error) {
	return h.svc.ReconcileFollowup(withTenantContext(h.tenant, h.actor), ReconcileFollowupCommand{TenantID: h.tenant, ConversationID: h.convID, ActorUserID: h.actor, AttemptID: attempt,
		Scope: ResolveFiles, Decision: ticketsdomain.ResolutionCandidate, FileCandidates: c})
}

func entry(id, content string, private bool, atts ...connectors.TimelineAttachment) connectors.TimelineItem {
	return connectors.TimelineItem{ID: id, EventID: id, Content: content, HasContent: true, Private: boolp(private), AttachmentsListed: true, Attachments: atts}
}

func timelineOf(items ...connectors.TimelineItem) *connectors.TicketTimeline {
	return &connectors.TicketTimeline{Items: items}
}

// scenario C set-up: the follow-up (with 2 files) was created in the CRM and the answer never arrived.
func (h *followupHarness) lostFollowup(text string) (*FollowupResult, []uuid.UUID) {
	atts := h.cleanFiles(2)
	h.noter.res, h.noter.err = nil, &connectors.TicketingError{Code: connectors.TicketingWriteOutcomeUnknown, Message: "timeout"}
	r, err := h.add(text, "key-0000001", nil, atts)
	if err != nil || r.Outcome != NoteUncertain || r.FollowupID != "" {
		panic("set-up failed")
	}
	return r, atts
}

func (h *followupHarness) lastAuditJSON() string {
	b, _ := json.Marshal(h.audit.events[len(h.audit.events)-1])
	return string(b)
}

// ---- scenario C ----

func TestReadC_OneEntryFits_IsOnlyProbable_NothingIsAdoptedNorSent(t *testing.T) {
	h := newFollowupHarness()
	r, _ := h.lostFollowup("Texto do registro perdido")
	rc := h.withReader(timelineOf(entry("ev-1", "outro registro", true), entry("crm-77", "  Texto do registro perdido \n", true)), nil)

	out, err := h.readCheck(r.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if out.Read == nil || out.Read.Result != ReadProbableMatch || out.Read.Reason != ReasonContentMatch || out.Read.Scope != ResolveFollowup || out.Read.Candidates != 1 ||
		out.Read.Candidate == nil || out.Read.Candidate.ID != "crm-77" || out.Read.Candidate.Chars != len("Texto do registro perdido") {
		t.Fatalf("read = %+v", out.Read)
	}
	// the resemblance is NOT proof: the attempt keeps no id and stays uncertain ("pendente de reconciliação"), carrying the candidate for a person
	if out.Outcome != NoteUncertain || out.FollowupID != "" || out.ManualResolution != "" || h.attempts.rows[r.AttemptID].FollowupID != nil {
		t.Fatalf("a probable match must not adopt an id: %+v", out.NoteResult)
	}
	if out.Pending == nil || out.Pending.Verdict != "probable_match" || out.Pending.CandidateID != "crm-77" || out.Pending.CandidateChars != len("Texto do registro perdido") {
		t.Fatalf("pending = %+v", out.Pending)
	}
	if rc.reads != 1 || rc.gotID != "28180" {
		t.Fatalf("reads=%d ticket=%q", rc.reads, rc.gotID)
	}
	if h.noter.calls != 1 || h.conn.upCalls != 0 {
		t.Fatalf("a reconciliation never sends: noter=%d uploads=%d", h.noter.calls, h.conn.upCalls)
	}
	// it is still pending after a reload (GetFollowup answers from what was recorded)
	again, err := h.svc.GetFollowup(withTenantContext(h.tenant, h.actor), GetFollowupQuery{TenantID: h.tenant, ConversationID: h.convID, ActorUserID: h.actor, AttemptID: r.AttemptID})
	if err != nil || again.Pending == nil || again.Pending.CandidateID != "crm-77" || again.Outcome != NoteUncertain {
		t.Fatalf("again=%+v err=%v", again, err)
	}

	// the person confirms ANOTHER item than the one the reading recorded: refused, nothing recorded
	if _, err := h.confirmFollowupCandidate(r.AttemptID, "ev-1"); !errors.Is(err, ErrCandidateNotCurrent) {
		t.Fatalf("err = %v", err)
	}
	if _, err := h.confirmFollowupCandidate(r.AttemptID, ""); !errors.Is(err, ErrCandidateNotCurrent) {
		t.Fatalf("err = %v", err)
	}
	if h.attempts.rows[r.AttemptID].FollowupID != nil {
		t.Fatal("nothing may be recorded by a wrong candidate")
	}

	// the explicit decision of a person ("Confirmo que é este"): audited with who, and the id becomes the attempt's
	confirmed, err := h.confirmFollowupCandidate(r.AttemptID, "crm-77")
	if err != nil || confirmed.Outcome != NoteSent || confirmed.FollowupID != "crm-77" || confirmed.ManualResolution != "exists" {
		t.Fatalf("confirmed=%+v err=%v", confirmed, err)
	}
	a := h.attempts.rows[r.AttemptID]
	if a.ResolvedByUserID == nil || *a.ResolvedByUserID != h.actor || a.ResolvedAt == nil {
		t.Fatalf("who/when of the decision: %+v", a)
	}
	if rd := h.files.reads[0]; rd.ConfirmedBy == nil || *rd.ConfirmedBy != h.actor || rd.ConfirmedAt == nil || rd.CandidateID != "crm-77" {
		t.Fatalf("read row = %+v", rd)
	}
	ev := h.audit.events[len(h.audit.events)-1]
	j := h.lastAuditJSON()
	if ev.Action != auditdomain.ActionTicketFollowupResolved || !strings.Contains(j, `"candidate"`) || !strings.Contains(j, "crm-77") || !strings.Contains(j, "by_candidate") || strings.Contains(j, "Texto do registro") {
		t.Fatalf("audit = %s", j)
	}
	if h.noter.calls != 1 || h.conn.upCalls != 0 {
		t.Fatalf("confirming sends nothing: noter=%d uploads=%d", h.noter.calls, h.conn.upCalls)
	}
	// the files were never sent (no id then): rejected NOT_SENT, and an explicit retry goes to THAT follow-up
	for _, f := range confirmed.Files {
		if f.State != ticketsdomain.FileRejected || f.FailureCode != "NOT_SENT" {
			t.Fatalf("file = %+v", f)
		}
	}
	h.conn.upResults = allOutcome(connectors.TicketFileConfirmed, "")
	if _, err := h.retry(r.AttemptID, confirmed.Files[0].ID); err != nil || h.conn.upFollow != "crm-77" || h.noter.calls != 1 {
		t.Fatalf("explicit retry: err=%v follow=%q noter=%d", err, h.conn.upFollow, h.noter.calls)
	}
	// and it cannot be confirmed twice
	if _, err := h.confirmFollowupCandidate(r.AttemptID, "crm-77"); !errors.Is(err, ErrCandidateNotCurrent) {
		t.Fatalf("err = %v", err)
	}
}

// A later reading replaces the candidate: the person who saw the old one cannot confirm it any more.
func TestReadC_ANewerReadingReplacesTheCandidate(t *testing.T) {
	h := newFollowupHarness()
	r, _ := h.lostFollowup("Texto")
	h.withReader(timelineOf(entry("crm-1", "Texto", true)), nil)
	if out, err := h.readCheck(r.AttemptID); err != nil || out.Read.Candidate == nil || out.Read.Candidate.ID != "crm-1" {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	h.withReader(timelineOf(entry("crm-1", "Texto", true), entry("crm-2", "Texto", true)), nil)
	if out, err := h.readCheck(r.AttemptID); err != nil || out.Read.Result != ReadAmbiguous || out.Pending == nil || out.Pending.CandidateID != "" || out.Pending.Verdict != "ambiguous" {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	if _, err := h.confirmFollowupCandidate(r.AttemptID, "crm-1"); !errors.Is(err, ErrCandidateNotCurrent) {
		t.Fatalf("err = %v", err)
	}
	if h.attempts.rows[r.AttemptID].FollowupID != nil {
		t.Fatal("nothing may be recorded")
	}
}

// Another attempt of the same ticket already holds that id: the person's confirmation is refused.
func TestReadC_ACandidateHeldByAnotherAttemptCannotBeConfirmed(t *testing.T) {
	h := newFollowupHarness()
	r, _ := h.lostFollowup("Texto")
	h.withReader(timelineOf(entry("crm-1", "Texto", true)), nil)
	if _, err := h.readCheck(r.AttemptID); err != nil {
		t.Fatal(err)
	}
	other := "crm-1"
	h.attempts.rows[uuid.New()] = &ticketsdomain.ExternalNoteAttempt{Provider: h.attempts.rows[r.AttemptID].Provider, ExternalTicketID: "28180", FollowupID: &other}
	if _, err := h.confirmFollowupCandidate(r.AttemptID, "crm-1"); !errors.Is(err, ErrCandidateNotCurrent) {
		t.Fatalf("err = %v", err)
	}
}

func TestReadC_PlainNoteFingerprintFitsIsProbableToo(t *testing.T) {
	h := newFollowupHarness()
	h.noter.res, h.noter.err = nil, &connectors.TicketingError{Code: connectors.TicketingWriteOutcomeUnknown, Message: "timeout"}
	nr, err := h.noteHarness.svc.AddExternalTicketNote(withTenantContext(h.tenant, h.actor), AddExternalTicketNoteCommand{TenantID: h.tenant, ConversationID: h.convID, ActorUserID: h.actor, Content: "nota simples", Private: false, IdempotencyKey: "key-note-001"})
	if err != nil || nr.Outcome != NoteUncertain {
		t.Fatalf("nr=%+v err=%v", nr, err)
	}
	h.withReader(timelineOf(entry("n-5", "nota simples", false)), nil)
	out, err := h.readCheck(nr.AttemptID)
	if err != nil || out.Read.Result != ReadProbableMatch || out.Read.Candidate == nil || out.Read.Candidate.ID != "n-5" || out.FollowupID != "" || out.Outcome != NoteUncertain {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

func TestReadC_VisibilityIsPartOfTheFingerprint(t *testing.T) {
	h := newFollowupHarness()
	r, _ := h.lostFollowup("Texto")
	h.withReader(timelineOf(entry("crm-1", "Texto", false)), nil) // same text, PUBLIC: not the private follow-up that was sent
	out, err := h.readCheck(r.AttemptID)
	if err != nil || out.Read.Result != ReadNotFound || out.Outcome != NoteUncertain || out.FollowupID != "" {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

func TestReadC_NoEntryFits_NotFoundIsOnlyAHintAndNothingChanges(t *testing.T) {
	h := newFollowupHarness()
	r, _ := h.lostFollowup("Texto")
	h.withReader(timelineOf(entry("ev-1", "outra coisa", true)), nil)
	out, err := h.readCheck(r.AttemptID)
	if err != nil || out.Read.Result != ReadNotFound || out.Read.Reason != ReasonContentUnverified || out.Read.Candidates != 0 {
		t.Fatalf("out=%+v err=%v", out.Read, err)
	}
	if out.Outcome != NoteUncertain || out.ManualResolution != "" || h.noter.calls != 1 {
		t.Fatalf("nothing is decided by a hint: %+v noter=%d", out, h.noter.calls)
	}
	// the person still decides (the manual door is untouched), and only then a new key sends again
	if rr, err := h.reconcile(r.AttemptID, ResolveFollowup, ticketsdomain.ResolutionMissing); err != nil || rr.ManualResolution != "missing" {
		t.Fatalf("rr=%+v err=%v", rr, err)
	}
}

func TestReadC_EmptyTimelineIsNotFound(t *testing.T) {
	h := newFollowupHarness()
	r, _ := h.lostFollowup("Texto")
	h.withReader(timelineOf(), nil)
	if out, err := h.readCheck(r.AttemptID); err != nil || out.Read.Result != ReadNotFound {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

func TestReadC_TwoEntriesFit_Ambiguous_NothingAdopted(t *testing.T) {
	h := newFollowupHarness()
	r, _ := h.lostFollowup("Texto")
	h.withReader(timelineOf(entry("a", "Texto", true), entry("b", "Texto", true)), nil)
	out, err := h.readCheck(r.AttemptID)
	if err != nil || out.Read.Result != ReadAmbiguous || out.Read.Reason != ReasonSeveralCandidates || out.Read.Candidates != 2 || out.FollowupID != "" || out.Outcome != NoteUncertain {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

func TestReadC_AnEntryOlderThanTheAttemptIsNotACandidate(t *testing.T) {
	h := newFollowupHarness()
	r, _ := h.lostFollowup("Texto")
	h.attempts.rows[r.AttemptID].CreatedAt = time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)
	old := entry("old", "Texto", true)
	old.Date = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC) // hours before: an earlier, identical note
	fresh := entry("new", "Texto", true)
	fresh.Date = time.Date(2026, 12, 9, 15, 0, 2, 0, time.UTC)
	h.withReader(timelineOf(old, fresh), nil)
	out, err := h.readCheck(r.AttemptID)
	if err != nil || out.Read.Result != ReadProbableMatch || out.Read.Candidate == nil || out.Read.Candidate.ID != "new" || out.FollowupID != "" {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

func TestReadC_AnIDAlreadyHeldByAnotherAttemptIsNeverAdopted(t *testing.T) {
	h := newFollowupHarness()
	// an earlier, confirmed follow-up of the same ticket with the same text
	h.noter.res = &connectors.TicketNoteResult{ExternalTicketID: "28180", FollowupID: "held-1"}
	first, err := h.add("Texto", "key-0000009", nil, nil)
	if err != nil || first.FollowupID != "held-1" {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	h.attempts.rows[first.AttemptID].UpdatedAt = time.Now().Add(-time.Hour)
	// now a second one, lost (a new key past the duplicate window of the fake: it has none)
	h.noter.res, h.noter.err = nil, &connectors.TicketingError{Code: connectors.TicketingWriteOutcomeUnknown, Message: "timeout"}
	second, err := h.add("Texto", "key-0000010", nil, nil)
	if err != nil || second.Outcome != NoteUncertain {
		t.Fatalf("second=%+v err=%v", second, err)
	}
	// the CRM shows only the first one: the lost one is NOT in the CRM, and the first one's id must not be taken for it
	h.withReader(timelineOf(entry("held-1", "Texto", true)), nil)
	out, err := h.readCheck(second.AttemptID)
	if err != nil || out.Read.Result != ReadNotFound || out.FollowupID != "" || out.Outcome != NoteUncertain {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

func TestReadC_CutListOrIncomparableEntriesProveNothing(t *testing.T) {
	cases := map[string]struct {
		tl     *connectors.TicketTimeline
		result ReadResult
		reason string
	}{
		"cut list, no fit":        {&connectors.TicketTimeline{Items: []connectors.TimelineItem{entry("a", "x", true)}, Truncated: true}, ReadUnreadable, ReasonTruncated},
		"cut list, one fit":       {&connectors.TicketTimeline{Items: []connectors.TimelineItem{entry("a", "Texto", true)}, Truncated: true}, ReadAmbiguous, ReasonTruncated},
		"entry without isPrivate": {timelineOf(connectors.TimelineItem{ID: "a", Content: "?", HasContent: true}), ReadUnreadable, ReasonInconclusive},
		"entry without content":   {timelineOf(connectors.TimelineItem{ID: "a", Private: boolp(true)}), ReadUnreadable, ReasonInconclusive},
		"entry without id":        {&connectors.TicketTimeline{Skipped: 1}, ReadUnreadable, ReasonInconclusive},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := newFollowupHarness()
			r, _ := h.lostFollowup("Texto")
			h.withReader(c.tl, nil)
			out, err := h.readCheck(r.AttemptID)
			if err != nil || out.Read.Result != c.result || out.Read.Reason != c.reason || out.FollowupID != "" || out.Outcome != NoteUncertain {
				t.Fatalf("out=%+v err=%v", out.Read, err)
			}
		})
	}
}

func TestReadFailureLeavesEverythingForThePerson(t *testing.T) {
	for name, rerr := range map[string]error{
		"5xx / timeout": &connectors.TicketingError{Code: connectors.TicketingProviderUnavailable, Message: "boom"},
		"format":        &connectors.TicketingError{Code: connectors.TicketingUnexpectedFormat, Message: "?"},
		"credential":    &connectors.TicketingError{Code: connectors.TicketingUnauthorized, Message: "no"},
		"not a typed":   errors.New("plain"),
	} {
		t.Run(name, func(t *testing.T) {
			h := newFollowupHarness()
			r, _ := h.lostFollowup("Texto")
			h.withReader(nil, rerr)
			out, err := h.readCheck(r.AttemptID)
			if err != nil || out.Read.Result != ReadUnreadable || out.Read.Reason == "" || out.Outcome != NoteUncertain || out.FollowupID != "" || h.noter.calls != 1 || h.conn.upCalls != 0 {
				t.Fatalf("out=%+v err=%v", out, err)
			}
			if strings.Contains(out.Read.Reason, "boom") || strings.Contains(out.Read.Reason, "plain") {
				t.Fatalf("the provider's words leaked: %q", out.Read.Reason)
			}
			// the manual door is still open
			if _, err := h.reconcile(r.AttemptID, ResolveFollowup, ticketsdomain.ResolutionExists); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReadWithAProviderThatCannotReadIsUnreadable(t *testing.T) {
	h := newFollowupHarness()
	r, _ := h.lostFollowup("Texto")
	out, err := h.readCheck(r.AttemptID) // the plain fake connector has no GetTicketTimeline
	if err != nil || out.Read.Result != ReadUnreadable || out.Read.Reason != ReasonNotSupported {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

// ---- scenario D ----

func (h *followupHarness) uploadedAnswerLost() (*FollowupResult, []string) {
	atts := h.cleanFiles(2)
	h.conn.upResults = allOutcome(connectors.TicketFileUncertain, "TRANSPORT_ERROR")
	r, err := h.add("texto", "key-0000001", nil, atts)
	if err != nil || r.Outcome != NoteSent || stateOf(r)[0] != ticketsdomain.FileUncertain {
		panic("set-up failed")
	}
	return r, []string{r.Files[0].Name, r.Files[1].Name}
}

// A file found only by NAME in the follow-up's entry is a probable match: the CRM lists an id of its own for it, but the name does not prove identity.
func TestReadD_AFileFoundByNameIsNotConfirmed_OnlyProbable(t *testing.T) {
	h := newFollowupHarness()
	r, names := h.uploadedAnswerLost()
	h.withReader(timelineOf(entry("fu-1", "texto", true,
		connectors.TimelineAttachment{ID: "att-1", Name: names[0]}, connectors.TimelineAttachment{ID: "att-2", Name: names[1]})), nil)
	out, err := h.readCheck(r.AttemptID)
	if err != nil || out.Read.Result != ReadProbableMatch || out.Read.Scope != ResolveFiles {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	for i, f := range out.Files {
		if f.State != ticketsdomain.FileUncertain || f.ExternalAttachmentID != "" || f.ManualResolution != "" {
			t.Fatalf("a name does not confirm: %+v", f)
		}
		if f.ReadVerdict != "probable_match" || f.CandidateID != []string{"att-1", "att-2"}[i] {
			t.Fatalf("the screen needs the verdict and the candidate: %+v", f)
		}
	}
	for _, fr := range out.Read.Files {
		if fr.Result != ReadProbableMatch || fr.Match != "name" || fr.Reason != ReasonNameMatch {
			t.Fatalf("a match by name is labelled as such: %+v", fr)
		}
	}
	if h.conn.upCalls != 1 || h.noter.calls != 1 {
		t.Fatalf("a reconciliation never sends: uploads=%d noter=%d", h.noter.calls, h.conn.upCalls)
	}
	// the files are still waiting: reading again is allowed, retry is not (they are uncertain)
	if _, err := h.retry(r.AttemptID, out.Files[0].ID); !errors.Is(err, ErrFileNotRetryable) {
		t.Fatalf("an uncertain file is never sent again by itself: err=%v", err)
	}
	// the person confirms ONE of them (the candidate they were shown); a wrong attachment id is refused
	f0, f1 := out.Files[0].ID, out.Files[1].ID
	if _, err := h.confirmFileCandidates(r.AttemptID, map[uuid.UUID]string{f0: "att-2"}); !errors.Is(err, ErrCandidateNotCurrent) {
		t.Fatalf("err = %v", err)
	}
	done, err := h.confirmFileCandidates(r.AttemptID, map[uuid.UUID]string{f0: "att-1"})
	if err != nil || done.Files[0].State != ticketsdomain.FileConfirmed || done.Files[0].ExternalAttachmentID != "att-1" || done.Files[0].ManualResolution != "exists" || done.Files[1].State != ticketsdomain.FileUncertain {
		t.Fatalf("done=%+v err=%v", done, err)
	}
	x := h.files.files[f0]
	if x.ResolvedByUserID == nil || *x.ResolvedByUserID != h.actor || x.ResolvedAt == nil {
		t.Fatalf("who/when: %+v", x)
	}
	j := h.lastAuditJSON()
	if !strings.Contains(j, "candidate_attachment_ids") || !strings.Contains(j, "att-1") || strings.Contains(j, names[0]) || strings.Contains(j, "texto") {
		t.Fatalf("audit = %s", j)
	}
	// the other one is not in the CRM, says the person: rejected, and only THEN may it be sent again, explicitly
	if _, err := h.reconcile(r.AttemptID, ResolveFiles, ticketsdomain.ResolutionMissing, f1); err != nil {
		t.Fatal(err)
	}
	h.conn.upResults = allOutcome(connectors.TicketFileConfirmed, "")
	if _, err := h.retry(r.AttemptID, f1); err != nil || h.conn.upCalls != 2 || h.conn.upFollow != "fu-1" || h.noter.calls != 1 {
		t.Fatalf("explicit retry: err=%v uploads=%d follow=%q noter=%d", err, h.conn.upCalls, h.conn.upFollow, h.noter.calls)
	}
	if _, err := h.readCheck(r.AttemptID); !errors.Is(err, ErrNothingToResolve) {
		t.Fatalf("nothing is uncertain any more: err=%v", err)
	}
}

// PROVEN: OMNIRA already holds the CRM's attachment id for the file (from a response), and the CRM lists that same id under the follow-up.
func TestReadD_AFileWhoseHeldIDReappearsIsProven_AndOnlyThenConfirmed(t *testing.T) {
	h := newFollowupHarness()
	r, names := h.uploadedAnswerLost()
	held := "att-held"
	h.files.files[r.Files[0].ID].ExternalAttachmentID = &held
	h.withReader(timelineOf(entry("fu-1", "texto", true,
		connectors.TimelineAttachment{ID: "att-held", Name: "renomeado-pelo-crm.png", EventID: "fu-1"}, connectors.TimelineAttachment{ID: "att-2", Name: names[1]})), nil)
	out, err := h.readCheck(r.AttemptID)
	if err != nil || out.Read.Result != ReadProbableMatch { // the second file is only a name match
		t.Fatalf("out=%+v err=%v", out.Read, err)
	}
	if out.Files[0].State != ticketsdomain.FileConfirmed || out.Files[0].ManualResolution != "" || out.Files[1].State != ticketsdomain.FileUncertain {
		t.Fatalf("states = %+v", out.Files)
	}
	if out.Read.Files[0].Result != ReadProven || out.Read.Files[0].Reason != ReasonIDProven || out.Read.Files[1].Result != ReadProbableMatch {
		t.Fatalf("files = %+v", out.Read.Files)
	}
	if h.conn.upCalls != 1 || h.noter.calls != 1 {
		t.Fatalf("a reconciliation never sends: uploads=%d noter=%d", h.conn.upCalls, h.noter.calls)
	}
}

func TestReadD_EveryFileProven_IsProven(t *testing.T) {
	h := newFollowupHarness()
	r, _ := h.uploadedAnswerLost()
	a1, a2 := "att-1", "att-2"
	h.files.files[r.Files[0].ID].ExternalAttachmentID = &a1
	h.files.files[r.Files[1].ID].ExternalAttachmentID = &a2
	h.withReader(timelineOf(entry("fu-1", "texto", true, connectors.TimelineAttachment{ID: "att-1"}, connectors.TimelineAttachment{ID: "att-2"})), nil)
	out, err := h.readCheck(r.AttemptID)
	if err != nil || out.Read.Result != ReadProven || stateOf(out)[0] != ticketsdomain.FileConfirmed || stateOf(out)[1] != ticketsdomain.FileConfirmed {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

// An id the CRM ties to ANOTHER follow-up, or an id other than the held one, proves nothing.
func TestReadD_AHeldIDThatDoesNotReappearIsNotProven(t *testing.T) {
	cases := map[string][]connectors.TimelineAttachment{
		"another id with the same name":      {{ID: "att-other", Name: "x"}},
		"same id but tied to another follow": {{ID: "att-held", Name: "x", EventID: "fu-OTHER"}},
	}
	for name, atts := range cases {
		t.Run(name, func(t *testing.T) {
			h := newFollowupHarness()
			r, names := h.uploadedAnswerLost()
			held := "att-held"
			h.files.files[r.Files[0].ID].ExternalAttachmentID = &held
			for i := range atts {
				atts[i].Name = names[0]
			}
			h.withReader(timelineOf(entry("fu-1", "texto", true, atts...)), nil)
			out, err := h.readCheck(r.AttemptID)
			if err != nil || out.Read.Files[0].Result != ReadNotFound || out.Read.Files[0].Reason != ReasonIDNotListed || out.Files[0].State != ticketsdomain.FileUncertain {
				t.Fatalf("out=%+v err=%v", out.Read, err)
			}
		})
	}
}

// A file absent from an entry that lists its files is only "not found": nothing is rejected by the read (a person decides), nothing is sent.
func TestReadD_AFileAbsentFromTheEntryIsNotFound_NothingIsRejectedBySystem(t *testing.T) {
	h := newFollowupHarness()
	r, names := h.uploadedAnswerLost()
	h.withReader(timelineOf(entry("fu-1", "texto", true, connectors.TimelineAttachment{ID: "att-1", Name: names[0]})), nil)
	out, err := h.readCheck(r.AttemptID)
	if err != nil || out.Read.Result != ReadProbableMatch {
		t.Fatalf("out=%+v err=%v", out.Read, err)
	}
	if got := stateOf(out); got[0] != ticketsdomain.FileUncertain || got[1] != ticketsdomain.FileUncertain {
		t.Fatalf("states = %v", got)
	}
	if out.Read.Files[1].Result != ReadNotFound || out.Files[1].ReadVerdict != "not_found" || out.Files[1].FailureCode != "TRANSPORT_ERROR" {
		t.Fatalf("files = %+v / %+v", out.Read.Files, out.Files[1])
	}
	if h.conn.upCalls != 1 {
		t.Fatalf("not sent again by itself: uploads=%d", h.conn.upCalls)
	}
}

func TestReadD_NoFileIsThere_NotFound_StillUncertain(t *testing.T) {
	h := newFollowupHarness()
	r, _ := h.uploadedAnswerLost()
	h.withReader(timelineOf(entry("fu-1", "texto", true)), nil)
	out, err := h.readCheck(r.AttemptID)
	if err != nil || out.Read.Result != ReadNotFound || stateOf(out)[0] != ticketsdomain.FileUncertain || stateOf(out)[1] != ticketsdomain.FileUncertain || h.conn.upCalls != 1 {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

func TestReadD_WhatCannotBeProvenStaysUncertain(t *testing.T) {
	cases := map[string]struct {
		tl     *connectors.TicketTimeline
		result ReadResult
		reason string
		state  ticketsdomain.FileState
	}{
		"follow-up not in the answer":        {timelineOf(entry("other", "x", true)), ReadUnreadable, ReasonNotInTimeline, ticketsdomain.FileUncertain},
		"entry does not list files":          {timelineOf(connectors.TimelineItem{ID: "fu-1", HasContent: true, Content: "texto"}), ReadUnreadable, ReasonAttachmentsHidden, ticketsdomain.FileUncertain},
		"two entries with the id":            {timelineOf(entry("fu-1", "a", true), connectors.TimelineItem{ID: "z", EventID: "fu-1", AttachmentsListed: true}), ReadAmbiguous, ReasonSeveralCandidates, ticketsdomain.FileUncertain},
		"cut list: an absence is not proven": {&connectors.TicketTimeline{Items: []connectors.TimelineItem{entry("fu-1", "texto", true)}, Truncated: true}, ReadUnreadable, ReasonTruncated, ticketsdomain.FileUncertain},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := newFollowupHarness()
			r, _ := h.uploadedAnswerLost()
			h.withReader(c.tl, nil)
			out, err := h.readCheck(r.AttemptID)
			if err != nil || out.Read.Result != c.result || out.Read.Reason != c.reason {
				t.Fatalf("read=%+v err=%v", out.Read, err)
			}
			for _, f := range out.Files {
				if f.State != c.state {
					t.Fatalf("file = %+v", f)
				}
			}
		})
	}
}

func TestReadD_AFileWithoutTheCRMsOwnIDIsOnlyProbable_SameNameTwiceIsAmbiguous(t *testing.T) {
	h := newFollowupHarness()
	r, names := h.uploadedAnswerLost()
	h.withReader(timelineOf(entry("fu-1", "texto", true,
		connectors.TimelineAttachment{Name: names[0]},
		connectors.TimelineAttachment{ID: "x", Name: names[1]}, connectors.TimelineAttachment{ID: "y", Name: names[1]})), nil)
	out, err := h.readCheck(r.AttemptID)
	if err != nil || out.Read.Result != ReadAmbiguous {
		t.Fatalf("out=%+v err=%v", out.Read, err)
	}
	if out.Read.Files[0].Result != ReadProbableMatch || out.Read.Files[0].Reason != ReasonNameMatchNoID || out.Read.Files[0].Match != "name" || out.Read.Files[1].Result != ReadAmbiguous {
		t.Fatalf("files = %+v", out.Read.Files)
	}
	for _, f := range out.Files {
		if f.State != ticketsdomain.FileUncertain {
			t.Fatalf("a probable match does not settle: %+v", f)
		}
	}
}

func TestReadD_ReadFailureKeepsFilesUncertain(t *testing.T) {
	h := newFollowupHarness()
	r, _ := h.uploadedAnswerLost()
	h.withReader(nil, &connectors.TicketingError{Code: connectors.TicketingProviderUnavailable, Message: "boom"})
	out, err := h.readCheck(r.AttemptID)
	if err != nil || out.Read.Result != ReadUnreadable || stateOf(out)[0] != ticketsdomain.FileUncertain || stateOf(out)[1] != ticketsdomain.FileUncertain {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

// ---- the door, tenancy and the audit ----

func TestReadUsesTheFollowupDoorAndNeverReadsBeforeIt(t *testing.T) {
	cases := map[string]func(h *followupHarness, attempt uuid.UUID) (ctx context.Context, cmd ReconcileByReadCommand, want error){
		"no ticket.update": func(h *followupHarness, a uuid.UUID) (context.Context, ReconcileByReadCommand, error) {
			h.perms.granted[PermissionTicketUpdate] = false
			return withTenantContext(h.tenant, h.actor), ReconcileByReadCommand{TenantID: h.tenant, ConversationID: h.convID, ActorUserID: h.actor, AttemptID: a}, ErrForbidden
		},
		"not the holder": func(h *followupHarness, a uuid.UUID) (context.Context, ReconcileByReadCommand, error) {
			other := uuid.New()
			h.conv.assignedTo = &other
			return withTenantContext(h.tenant, h.actor), ReconcileByReadCommand{TenantID: h.tenant, ConversationID: h.convID, ActorUserID: h.actor, AttemptID: a}, ErrNotAssignedToYou
		},
		"tenant B (another tenant's context)": func(h *followupHarness, a uuid.UUID) (context.Context, ReconcileByReadCommand, error) {
			b := uuid.New()
			return withTenantContext(b, h.actor), ReconcileByReadCommand{TenantID: h.tenant, ConversationID: h.convID, ActorUserID: h.actor, AttemptID: a}, ErrForbidden
		},
		"another conversation's attempt": func(h *followupHarness, a uuid.UUID) (context.Context, ReconcileByReadCommand, error) {
			return withTenantContext(h.tenant, h.actor), ReconcileByReadCommand{TenantID: h.tenant, ConversationID: uuid.New(), ActorUserID: h.actor, AttemptID: a}, ErrAttemptNotFound
		},
		"unknown attempt": func(h *followupHarness, a uuid.UUID) (context.Context, ReconcileByReadCommand, error) {
			return withTenantContext(h.tenant, h.actor), ReconcileByReadCommand{TenantID: h.tenant, ConversationID: h.convID, ActorUserID: h.actor, AttemptID: uuid.New()}, ErrAttemptNotFound
		},
		"the ticket of the attempt is not the conversation's any more": func(h *followupHarness, a uuid.UUID) (context.Context, ReconcileByReadCommand, error) {
			e := "99999"
			h.local.candidate.ExternalTicketID = &e
			return withTenantContext(h.tenant, h.actor), ReconcileByReadCommand{TenantID: h.tenant, ConversationID: h.convID, ActorUserID: h.actor, AttemptID: a}, ErrAttemptOtherTicket
		},
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			h := newFollowupHarness()
			r, _ := h.lostFollowup("Texto")
			rc := h.withReader(timelineOf(entry("crm-1", "Texto", true)), nil)
			ctx, cmd, want := mk(h, r.AttemptID)
			if cmd.ConversationID == h.convID && name == "another conversation's attempt" {
				t.Fatal("bad case")
			}
			if _, err := h.svc.ReconcileFollowupByRead(ctx, cmd); !errors.Is(err, want) {
				t.Fatalf("err = %v, want %v", err, want)
			}
			if rc.reads != 0 {
				t.Fatalf("the CRM was read before the door: reads=%d", rc.reads)
			}
			if a := h.attempts.rows[r.AttemptID]; a.State != ticketsdomain.AttemptOutcomeUnknown || a.FollowupID != nil {
				t.Fatalf("attempt changed: %+v", a)
			}
		})
	}
}

func TestReadNothingToResolve(t *testing.T) {
	h := newFollowupHarness()
	h.withReader(timelineOf(), nil)
	// a confirmed follow-up whose files are all confirmed
	atts := h.cleanFiles(1)
	r, err := h.add("texto", "key-0000001", nil, atts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.readCheck(r.AttemptID); !errors.Is(err, ErrNothingToResolve) {
		t.Fatalf("err = %v", err)
	}
	// an uncertain follow-up that a person already decided
	h2 := newFollowupHarness()
	r2, _ := h2.lostFollowup("Texto")
	h2.withReader(timelineOf(), nil)
	if _, err := h2.reconcile(r2.AttemptID, ResolveFollowup, ticketsdomain.ResolutionMissing); err != nil {
		t.Fatal(err)
	}
	if _, err := h2.readCheck(r2.AttemptID); !errors.Is(err, ErrNothingToResolve) {
		t.Fatalf("err = %v", err)
	}
}

func TestReadAuditHasCountsAndTheVerdictNeverTheTextNorFileNames(t *testing.T) {
	h := newFollowupHarness()
	r, names := h.uploadedAnswerLost()
	h.withReader(timelineOf(entry("fu-1", "SEGREDO-DO-TEXTO", true, connectors.TimelineAttachment{ID: "att-1", Name: names[0]})), nil)
	before := len(h.audit.events)
	if _, err := h.readCheck(r.AttemptID); err != nil {
		t.Fatal(err)
	}
	if len(h.audit.events) != before+1 {
		t.Fatalf("audit events %d -> %d", before, len(h.audit.events))
	}
	ev := h.audit.events[len(h.audit.events)-1]
	if ev.Action != auditdomain.ActionTicketFollowupReadChecked {
		t.Fatalf("action = %v", ev.Action)
	}
	j := h.lastAuditJSON()
	for _, banned := range []string{"SEGREDO-DO-TEXTO", names[0], names[1]} {
		if strings.Contains(j, banned) {
			t.Fatalf("audit leaks %q: %s", banned, j)
		}
	}
	for _, want := range []string{"result", "probable_match", "scope", "files", "candidate_attachment_ids", "att-1"} {
		if !strings.Contains(j, want) {
			t.Fatalf("audit lacks %q: %s", want, j)
		}
	}
}
