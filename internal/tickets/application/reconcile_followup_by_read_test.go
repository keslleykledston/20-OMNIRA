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

func (f *fakeFileStore) AdoptFollowupID(ctx context.Context, attemptID uuid.UUID, id string) (*ticketsdomain.ExternalNoteAttempt, error) {
	a := f.attempt.rows[attemptID]
	if a == nil || a.State != ticketsdomain.AttemptOutcomeUnknown || a.FollowupID != nil || a.ManualResolution != nil {
		return nil, ports.ErrFollowupIDNotAdoptable
	}
	for _, o := range f.attempt.rows {
		if o.Provider == a.Provider && o.ExternalTicketID == a.ExternalTicketID && o.FollowupID != nil && *o.FollowupID == id {
			return nil, ports.ErrFollowupIDNotAdoptable
		}
	}
	code := "RECONCILED_BY_READ"
	a.State, a.FailureCode, a.FollowupID = ticketsdomain.AttemptConfirmedSuccess, &code, &id
	return a, nil
}

func (f *fakeFileStore) ReconcileFiles(ctx context.Context, attemptID uuid.UUID, ups []ports.FileReadResult) (int, error) {
	n := 0
	for _, u := range ups {
		x := f.files[u.FileID]
		if x == nil || x.AttemptID != attemptID || x.State != ticketsdomain.FileUncertain {
			continue
		}
		x.State, x.FailureCode, x.ExternalAttachmentID = u.To, nil, nil
		if u.FailureCode != "" {
			c := u.FailureCode
			x.FailureCode = &c
		}
		if u.ExternalAttachmentID != "" {
			e := u.ExternalAttachmentID
			x.ExternalAttachmentID = &e
		}
		n++
	}
	return n, nil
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

func TestReadC_FollowupCreatedAnswerLost_OneEntryFits_AdoptsItsIDAndSendsNothing(t *testing.T) {
	h := newFollowupHarness()
	r, _ := h.lostFollowup("Texto do registro perdido")
	rc := h.withReader(timelineOf(entry("ev-1", "outro registro", true), entry("crm-77", "  Texto do registro perdido \n", true)), nil)

	out, err := h.readCheck(r.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if out.Read == nil || out.Read.Result != ReadConfirmed || out.Read.Scope != ResolveFollowup || out.Read.Candidates != 1 {
		t.Fatalf("read = %+v", out.Read)
	}
	if out.Outcome != NoteSent || out.FollowupID != "crm-77" {
		t.Fatalf("attempt must now be confirmed with the CRM's id: %+v", out.NoteResult)
	}
	if rc.reads != 1 || rc.gotID != "28180" {
		t.Fatalf("reads=%d ticket=%q", rc.reads, rc.gotID)
	}
	if h.noter.calls != 1 || h.conn.upCalls != 0 {
		t.Fatalf("a reconciliation never sends: noter=%d uploads=%d", h.noter.calls, h.conn.upCalls)
	}
	// the files were never sent (no id then): they are rejected NOT_SENT and may now be sent by an explicit request, to THAT follow-up
	for _, f := range out.Files {
		if f.State != ticketsdomain.FileRejected || f.FailureCode != "NOT_SENT" {
			t.Fatalf("file = %+v", f)
		}
	}
	h.conn.upResults = allOutcome(connectors.TicketFileConfirmed, "")
	if _, err := h.retry(r.AttemptID, out.Files[0].ID); err != nil || h.conn.upFollow != "crm-77" || h.noter.calls != 1 {
		t.Fatalf("explicit retry: err=%v follow=%q noter=%d", err, h.conn.upFollow, h.noter.calls)
	}
}

func TestReadC_PlainNoteFingerprintFits(t *testing.T) {
	h := newFollowupHarness()
	h.noter.res, h.noter.err = nil, &connectors.TicketingError{Code: connectors.TicketingWriteOutcomeUnknown, Message: "timeout"}
	nr, err := h.noteHarness.svc.AddExternalTicketNote(withTenantContext(h.tenant, h.actor), AddExternalTicketNoteCommand{TenantID: h.tenant, ConversationID: h.convID, ActorUserID: h.actor, Content: "nota simples", Private: false, IdempotencyKey: "key-note-001"})
	if err != nil || nr.Outcome != NoteUncertain {
		t.Fatalf("nr=%+v err=%v", nr, err)
	}
	h.withReader(timelineOf(entry("n-5", "nota simples", false)), nil)
	out, err := h.readCheck(nr.AttemptID)
	if err != nil || out.Read.Result != ReadConfirmed || out.FollowupID != "n-5" {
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
	if err != nil || out.Read.Result != ReadConfirmed || out.FollowupID != "new" {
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

func TestReadD_UploadDoneAnswerLost_FilesInTheEntryAreConfirmedWithoutSendingAgain(t *testing.T) {
	h := newFollowupHarness()
	r, names := h.uploadedAnswerLost()
	h.withReader(timelineOf(entry("fu-1", "texto", true,
		connectors.TimelineAttachment{ID: "att-1", Name: names[0]}, connectors.TimelineAttachment{ID: "att-2", Name: names[1]})), nil)
	out, err := h.readCheck(r.AttemptID)
	if err != nil || out.Read.Result != ReadConfirmed || out.Read.Scope != ResolveFiles {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	for i, f := range out.Files {
		if f.State != ticketsdomain.FileConfirmed || f.ExternalAttachmentID != []string{"att-1", "att-2"}[i] || f.ManualResolution != "" {
			t.Fatalf("file = %+v", f)
		}
	}
	for _, fr := range out.Read.Files {
		if fr.Result != "confirmed" || fr.Match != "name" {
			t.Fatalf("a match by name is labelled as such: %+v", fr)
		}
	}
	if h.conn.upCalls != 1 || h.noter.calls != 1 {
		t.Fatalf("a reconciliation never sends: uploads=%d noter=%d", h.conn.upCalls, h.noter.calls)
	}
	if _, err := h.readCheck(r.AttemptID); !errors.Is(err, ErrNothingToResolve) {
		t.Fatalf("nothing is uncertain any more: err=%v", err)
	}
}

func TestReadD_AFileAbsentFromAnEntryThatListsItsFilesIsNotFound_AndMayBeSentAgainOnRequest(t *testing.T) {
	h := newFollowupHarness()
	r, names := h.uploadedAnswerLost()
	h.withReader(timelineOf(entry("fu-1", "texto", true, connectors.TimelineAttachment{ID: "att-1", Name: names[0]})), nil)
	out, err := h.readCheck(r.AttemptID)
	if err != nil || out.Read.Result != ReadPartial {
		t.Fatalf("out=%+v err=%v", out.Read, err)
	}
	if got := stateOf(out); got[0] != ticketsdomain.FileConfirmed || got[1] != ticketsdomain.FileRejected || out.Files[1].FailureCode != FileNotFoundInCRM {
		t.Fatalf("states = %v %+v", got, out.Files)
	}
	if h.conn.upCalls != 1 {
		t.Fatalf("not sent again by itself: uploads=%d", h.conn.upCalls)
	}
	// the agent chooses to send THAT file again, to the same follow-up: only that file
	h.conn.upResults = allOutcome(connectors.TicketFileConfirmed, "")
	if _, err := h.retry(r.AttemptID, out.Files[1].ID); err != nil || h.conn.upCalls != 2 || h.conn.upFollow != "fu-1" || len(h.conn.upNames[1]) != 1 || h.conn.upNames[1][0] != names[1] || h.noter.calls != 1 {
		t.Fatalf("err=%v uploads=%d follow=%q names=%v noter=%d", err, h.conn.upCalls, h.conn.upFollow, h.conn.upNames, h.noter.calls)
	}
}

func TestReadD_NoFileIsThere_NotFound(t *testing.T) {
	h := newFollowupHarness()
	r, _ := h.uploadedAnswerLost()
	h.withReader(timelineOf(entry("fu-1", "texto", true)), nil)
	out, err := h.readCheck(r.AttemptID)
	if err != nil || out.Read.Result != ReadNotFound || stateOf(out)[0] != ticketsdomain.FileRejected || stateOf(out)[1] != ticketsdomain.FileRejected {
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
		"cut list: an absence is not proven": {&connectors.TicketTimeline{Items: []connectors.TimelineItem{entry("fu-1", "texto", true)}, Truncated: true}, ReadAmbiguous, ReasonTruncated, ticketsdomain.FileUncertain},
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
	if out.Read.Files[0].Result != "probable" || out.Read.Files[0].Match != "name" || out.Read.Files[1].Result != "ambiguous" {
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
			return withTenantContext(h.tenant, h.actor), ReconcileByReadCommand{h.tenant, h.convID, h.actor, a}, ErrForbidden
		},
		"not the holder": func(h *followupHarness, a uuid.UUID) (context.Context, ReconcileByReadCommand, error) {
			other := uuid.New()
			h.conv.assignedTo = &other
			return withTenantContext(h.tenant, h.actor), ReconcileByReadCommand{h.tenant, h.convID, h.actor, a}, ErrNotAssignedToYou
		},
		"tenant B (another tenant's context)": func(h *followupHarness, a uuid.UUID) (context.Context, ReconcileByReadCommand, error) {
			b := uuid.New()
			return withTenantContext(b, h.actor), ReconcileByReadCommand{h.tenant, h.convID, h.actor, a}, ErrForbidden
		},
		"another conversation's attempt": func(h *followupHarness, a uuid.UUID) (context.Context, ReconcileByReadCommand, error) {
			return withTenantContext(h.tenant, h.actor), ReconcileByReadCommand{h.tenant, uuid.New(), h.actor, a}, ErrAttemptNotFound
		},
		"unknown attempt": func(h *followupHarness, a uuid.UUID) (context.Context, ReconcileByReadCommand, error) {
			return withTenantContext(h.tenant, h.actor), ReconcileByReadCommand{h.tenant, h.convID, h.actor, uuid.New()}, ErrAttemptNotFound
		},
		"the ticket of the attempt is not the conversation's any more": func(h *followupHarness, a uuid.UUID) (context.Context, ReconcileByReadCommand, error) {
			e := "99999"
			h.local.candidate.ExternalTicketID = &e
			return withTenantContext(h.tenant, h.actor), ReconcileByReadCommand{h.tenant, h.convID, h.actor, a}, ErrAttemptOtherTicket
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
	for _, banned := range []string{"SEGREDO-DO-TEXTO", names[0], names[1], "att-1"} {
		if strings.Contains(j, banned) {
			t.Fatalf("audit leaks %q: %s", banned, j)
		}
	}
	for _, want := range []string{"result", "partial", "scope", "files"} {
		if !strings.Contains(j, want) {
			t.Fatalf("audit lacks %q: %s", want, j)
		}
	}
}
