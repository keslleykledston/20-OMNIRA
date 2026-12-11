package application

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	ticketsdomain "github.com/omnira/omnira/internal/tickets/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
	"github.com/omnira/omnira/internal/tool/connectors"
)

// FIXTURE: fakes only. The rules of the follow-up-with-files use case: scenarios A-E and rules (a)-(f) of the brief.

// ---- the connector fake: a noter that is also an uploader ----

type fakeFollowupConn struct {
	*fakeNoter
	upCalls   int
	upTicket  string
	upFollow  string
	upNames   [][]string
	upResults func(files []connectors.TicketFile) (*connectors.TicketAttachmentsResult, error)
	opened    int
}

func (f *fakeFollowupConn) AddTicketAttachments(ctx context.Context, ticket, followup string, files []connectors.TicketFile) (*connectors.TicketAttachmentsResult, error) {
	f.upCalls++
	f.upTicket, f.upFollow = ticket, followup
	var names []string
	for _, x := range files {
		names = append(names, x.Name)
		rc, err := x.Open() // the use case's own source: proves the bytes come from the media seam
		if err == nil {
			f.opened++
			_ = rc.Close()
		}
	}
	f.upNames = append(f.upNames, names)
	return f.upResults(files)
}

func allOutcome(o connectors.TicketFileOutcome, code string) func([]connectors.TicketFile) (*connectors.TicketAttachmentsResult, error) {
	return func(files []connectors.TicketFile) (*connectors.TicketAttachmentsResult, error) {
		r := &connectors.TicketAttachmentsResult{}
		for _, f := range files {
			fr := connectors.TicketFileResult{Name: f.Name, Outcome: o, FailureCode: code}
			if o == connectors.TicketFileConfirmed {
				fr.ExternalAttachmentID = "att-" + f.Name
			}
			r.Files = append(r.Files, fr)
		}
		return r, nil
	}
}

// ---- the file store fake (mirrors the SQL rules) ----

type fakeFileStore struct {
	mu      sync.Mutex
	files   map[uuid.UUID]*ticketsdomain.FollowupFile
	order   []uuid.UUID
	locks   int
	attempt *fakeNoteAttempts
	reads   []*ticketsdomain.FollowupRead
}

func newFakeFileStore(a *fakeNoteAttempts) *fakeFileStore {
	return &fakeFileStore{files: map[uuid.UUID]*ticketsdomain.FollowupFile{}, attempt: a}
}

func (f *fakeFileStore) Add(ctx context.Context, attemptID, conv uuid.UUID, in []ports.NewFollowupFile) error {
	for _, n := range in {
		id := uuid.New()
		f.files[id] = &ticketsdomain.FollowupFile{ID: id, AttemptID: attemptID, ConversationID: conv, Position: n.Position, SourceMessageID: n.SourceMessageID, SourceMediaID: n.SourceMediaID,
			Name: n.Name, MIME: n.MIME, SizeBytes: n.SizeBytes, SHA256: n.SHA256, State: ticketsdomain.FilePending}
		f.order = append(f.order, id)
	}
	return nil
}
func (f *fakeFileStore) List(ctx context.Context, attemptID uuid.UUID) ([]ticketsdomain.FollowupFile, error) {
	var out []ticketsdomain.FollowupFile
	for _, id := range f.order {
		if x := f.files[id]; x.AttemptID == attemptID {
			out = append(out, *x)
		}
	}
	return out, nil
}
func (f *fakeFileStore) BeginSend(ctx context.Context, attemptID uuid.UUID, ids []uuid.UUID, from []ticketsdomain.FileState) ([]ticketsdomain.FollowupFile, error) {
	var out []ticketsdomain.FollowupFile
	for _, id := range ids {
		x := f.files[id]
		if x == nil || x.AttemptID != attemptID {
			continue
		}
		for _, st := range from {
			if x.State == st {
				x.State, x.FailureCode, x.SendCount = ticketsdomain.FilePending, nil, x.SendCount+1
				out = append(out, *x)
			}
		}
	}
	return out, nil
}
func (f *fakeFileStore) Settle(ctx context.Context, id uuid.UUID, to ticketsdomain.FileState, code, ext string) error {
	x := f.files[id]
	if x == nil || x.State != ticketsdomain.FilePending {
		return errors.New("not pending")
	}
	x.State = to
	x.FailureCode, x.ExternalAttachmentID = nil, nil
	if code != "" {
		x.FailureCode = &code
	}
	if ext != "" {
		x.ExternalAttachmentID = &ext
	}
	return nil
}
func (f *fakeFileStore) ReleaseNeverBegun(ctx context.Context, fileID uuid.UUID, to ticketsdomain.FileState, code string) (bool, error) {
	if x := f.files[fileID]; x != nil && x.State == ticketsdomain.FilePending && x.SendCount == 0 {
		x.State, x.FailureCode = to, &code
		return true, nil
	}
	return false, nil
}
func (f *fakeFileStore) SettleAll(ctx context.Context, attemptID uuid.UUID, to ticketsdomain.FileState, code string) error {
	for _, x := range f.files {
		if x.AttemptID == attemptID && x.State == ticketsdomain.FilePending {
			x.State, x.FailureCode = to, &code
		}
	}
	return nil
}
func (f *fakeFileStore) ResolveFiles(ctx context.Context, attemptID, actor uuid.UUID, ids []uuid.UUID, d ticketsdomain.ManualResolution) (int, error) {
	n := 0
	for _, id := range ids {
		x := f.files[id]
		if x == nil || x.AttemptID != attemptID || x.State != ticketsdomain.FileUncertain {
			continue
		}
		x.ManualResolution = &d
		if d == ticketsdomain.ResolutionExists {
			x.State = ticketsdomain.FileConfirmed
		} else {
			c := "MANUAL_NOT_FOUND"
			x.State, x.FailureCode = ticketsdomain.FileRejected, &c
		}
		n++
	}
	return n, nil
}
func (f *fakeFileStore) ResolveFollowup(ctx context.Context, attemptID, actor uuid.UUID, d ticketsdomain.ManualResolution) (*ticketsdomain.ExternalNoteAttempt, error) {
	a := f.attempt.rows[attemptID]
	if a == nil || a.State != ticketsdomain.AttemptOutcomeUnknown || a.FollowupID != nil || a.ManualResolution != nil {
		return nil, errors.New("not applicable")
	}
	a.ManualResolution = &d
	return a, nil
}
func (f *fakeFileStore) Lock(ctx context.Context, attemptID uuid.UUID) error { f.locks++; return nil }

// ---- the media fake ----

type fakeMedia struct {
	msgs    map[uuid.UUID]bool // messages of the conversation
	infos   map[uuid.UUID]*ports.MediaInfo
	openErr error
	opens   int
}

func (m *fakeMedia) MessagesInConversation(ctx context.Context, conv uuid.UUID, ids []uuid.UUID) (bool, error) {
	for _, id := range ids {
		if !m.msgs[id] {
			return false, nil
		}
	}
	return true, nil
}
func (m *fakeMedia) Describe(ctx context.Context, conv, id uuid.UUID) (*ports.MediaInfo, error) {
	if !m.msgs[id] {
		return nil, ports.ErrMessageOutsideConversation
	}
	i, ok := m.infos[id]
	if !ok {
		return nil, ports.ErrNoMedia
	}
	c := *i
	return &c, nil
}
func (m *fakeMedia) Open(ctx context.Context, conv, id, mediaID uuid.UUID, sha string) (io.ReadCloser, error) {
	m.opens++
	if m.openErr != nil {
		return nil, m.openErr
	}
	return io.NopCloser(strings.NewReader("bytes")), nil
}

func (m *fakeMedia) addFile(status, mime string, size int64) uuid.UUID {
	id := uuid.New()
	m.msgs[id] = true
	m.infos[id] = &ports.MediaInfo{MessageID: id, MediaID: uuid.New(), Status: status, MIME: mime, SizeBytes: size, SHA256: strings.Repeat("ab", 32), CreatedAt: time.Date(2026, 12, 9, 14, 30, 12, 0, time.UTC)}
	return id
}

// ---- harness ----

type followupHarness struct {
	*noteHarness
	conn   *fakeFollowupConn
	files  *fakeFileStore
	media  *fakeMedia
	svc    *AddExternalTicketFollowupService
	resolv *fakeRuntimeResolver
}

func newFollowupHarness() *followupHarness {
	n := newNoteHarness()
	conn := &fakeFollowupConn{fakeNoter: n.noter, upResults: allOutcome(connectors.TicketFileConfirmed, "")}
	h := &followupHarness{noteHarness: n, conn: conn, files: newFakeFileStore(n.attempts),
		media: &fakeMedia{msgs: map[uuid.UUID]bool{}, infos: map[uuid.UUID]*ports.MediaInfo{}}}
	h.resolv = &fakeRuntimeResolver{ticketing: conn}
	h.svc = NewAddExternalTicketFollowupService(n.perms, n.conv, n.attempts, h.files, h.media, n.local, h.resolv, n.audit)
	return h
}

func (h *followupHarness) add(text, key string, msgs, atts []uuid.UUID) (*FollowupResult, error) {
	return h.svc.AddExternalTicketFollowup(withTenantContext(h.tenant, h.actor), AddFollowupCommand{TenantID: h.tenant, ConversationID: h.convID, ActorUserID: h.actor,
		Content: text, Private: true, MessageIDs: msgs, AttachmentIDs: atts, IdempotencyKey: key})
}
func (h *followupHarness) retry(attempt uuid.UUID, files ...uuid.UUID) (*FollowupResult, error) {
	return h.svc.RetryFollowupFiles(withTenantContext(h.tenant, h.actor), RetryFollowupFilesCommand{TenantID: h.tenant, ConversationID: h.convID, ActorUserID: h.actor, AttemptID: attempt, FileIDs: files})
}
func (h *followupHarness) reconcile(attempt uuid.UUID, scope ResolveScope, d ticketsdomain.ManualResolution, files ...uuid.UUID) (*FollowupResult, error) {
	return h.svc.ReconcileFollowup(withTenantContext(h.tenant, h.actor), ReconcileFollowupCommand{TenantID: h.tenant, ConversationID: h.convID, ActorUserID: h.actor, AttemptID: attempt, Scope: scope, FileIDs: files, Decision: d})
}

func (h *followupHarness) cleanFiles(n int) []uuid.UUID {
	var ids []uuid.UUID
	for i := 0; i < n; i++ {
		ids = append(ids, h.media.addFile("clean", "image/png", 100+int64(i)))
	}
	return ids
}

func stateOf(r *FollowupResult) []ticketsdomain.FileState {
	var s []ticketsdomain.FileState
	for _, f := range r.Files {
		s = append(s, f.State)
	}
	return s
}

// ---- tests ----

func TestFollowupSendsTextOnceThenFilesToThatFollowup(t *testing.T) {
	h := newFollowupHarness()
	atts := h.cleanFiles(2)
	r, err := h.add("Cliente enviou as fotos do rack.", "key-0000001", nil, atts)
	if err != nil || r.Outcome != NoteSent || r.FollowupID != "fu-1" || len(r.Files) != 2 {
		t.Fatalf("r=%+v err=%v", r, err)
	}
	if h.noter.calls != 1 || h.conn.upCalls != 1 || h.conn.upFollow != "fu-1" || h.conn.upTicket != "28180" {
		t.Fatalf("noter=%d uploads=%d follow=%q ticket=%q", h.noter.calls, h.conn.upCalls, h.conn.upFollow, h.conn.upTicket)
	}
	if want := []string{"imagem-20261209-143012-1.png", "imagem-20261209-143012-2.png"}; strings.Join(h.conn.upNames[0], ",") != strings.Join(want, ",") {
		t.Fatalf("names = %v", h.conn.upNames[0])
	}
	if h.conn.opened != 2 || h.media.opens != 2 {
		t.Fatalf("the bytes must come from the media seam: opened=%d seam=%d", h.conn.opened, h.media.opens)
	}
	for _, f := range r.Files {
		if f.State != ticketsdomain.FileConfirmed || f.ExternalAttachmentID != "att-"+f.Name {
			t.Fatalf("file = %+v", f)
		}
	}
	// the audit is written before, and never carries the text nor a file's bytes
	if len(h.audit.events) != 1 {
		t.Fatalf("audit events = %d", len(h.audit.events))
	}
	b, _ := json.Marshal(h.audit.events[0])
	if strings.Contains(string(b), "fotos do rack") || !strings.Contains(string(b), "attachment_count") || !strings.Contains(string(b), strings.Repeat("ab", 32)) {
		t.Fatalf("audit = %s", b)
	}
}

func TestFollowupWithoutFilesIsANote(t *testing.T) {
	h := newFollowupHarness()
	r, err := h.add("só texto", "key-0000001", nil, nil)
	if err != nil || r.Outcome != NoteSent || len(r.Files) != 0 || h.conn.upCalls != 0 {
		t.Fatalf("r=%+v err=%v uploads=%d", r, err, h.conn.upCalls)
	}
}

// A: the follow-up was created and the upload failed -> the id is kept, retry uses it and never creates another follow-up (rules a, c)
func TestScenarioA_FollowupCreatedUploadFailed_RetryUsesTheSameFollowup(t *testing.T) {
	h := newFollowupHarness()
	atts := h.cleanFiles(2)
	h.conn.upResults = allOutcome(connectors.TicketFileRejected, "REQUEST_REFUSED")
	r, err := h.add("texto", "key-0000001", nil, atts)
	if err != nil || r.Outcome != NoteSent || r.FollowupID != "fu-1" {
		t.Fatalf("r=%+v err=%v", r, err)
	}
	if got := stateOf(r); got[0] != ticketsdomain.FileRejected || got[1] != ticketsdomain.FileRejected {
		t.Fatalf("states = %v", got)
	}
	h.conn.upResults = allOutcome(connectors.TicketFileConfirmed, "")
	r2, err := h.retry(r.AttemptID, r.Files[0].ID, r.Files[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	if h.noter.calls != 1 {
		t.Fatalf("the follow-up must be created ONCE, noter calls = %d", h.noter.calls)
	}
	if h.conn.upCalls != 2 || h.conn.upFollow != "fu-1" {
		t.Fatalf("uploads=%d follow=%q", h.conn.upCalls, h.conn.upFollow)
	}
	for _, f := range r2.Files {
		if f.State != ticketsdomain.FileConfirmed || f.SendCount != 2 {
			t.Fatalf("file = %+v", f)
		}
	}
	// two audit rows more than the submit: the retry is audited before it is sent
	if len(h.audit.events) != 2 {
		t.Fatalf("audit = %d", len(h.audit.events))
	}
}

func TestScenarioA_UploadRefusedBeforeAnythingLeftIsRejectedNotSent(t *testing.T) {
	h := newFollowupHarness()
	atts := h.cleanFiles(1)
	h.conn.upResults = func([]connectors.TicketFile) (*connectors.TicketAttachmentsResult, error) {
		return nil, &connectors.TicketingError{Code: connectors.TicketingValidationError, Message: "x"}
	}
	r, err := h.add("texto", "key-0000001", nil, atts)
	if err != nil || r.Files[0].State != ticketsdomain.FileRejected || r.Files[0].FailureCode != "NOT_SENT" {
		t.Fatalf("r=%+v err=%v", r, err)
	}
}

// B + rule (b): confirmed files are never sent again; only rejected / not_associated, by explicit request
func TestScenarioB_PartialAcceptance_OnlyTheRefusedAreSentAgain(t *testing.T) {
	h := newFollowupHarness()
	atts := h.cleanFiles(3)
	h.conn.upResults = func(files []connectors.TicketFile) (*connectors.TicketAttachmentsResult, error) {
		return &connectors.TicketAttachmentsResult{Files: []connectors.TicketFileResult{
			{Name: files[0].Name, Outcome: connectors.TicketFileConfirmed, ExternalAttachmentID: "a1"},
			{Name: files[1].Name, Outcome: connectors.TicketFileRejected, FailureCode: "ATTACHMENT_FAILED"},
			{Name: files[2].Name, Outcome: connectors.TicketFileNotAssociated, FailureCode: "EVENT_ID_NULL"},
		}}, nil
	}
	r, err := h.add("texto", "key-0000001", nil, atts)
	if err != nil {
		t.Fatal(err)
	}
	want := []ticketsdomain.FileState{ticketsdomain.FileConfirmed, ticketsdomain.FileRejected, ticketsdomain.FileNotAssociated}
	for i, st := range stateOf(r) {
		if st != want[i] {
			t.Fatalf("states = %v", stateOf(r))
		}
	}
	// asking to send the CONFIRMED one again is refused, and nothing is sent
	if _, err := h.retry(r.AttemptID, r.Files[0].ID); !errors.Is(err, ErrFileNotRetryable) {
		t.Fatalf("err = %v", err)
	}
	if h.conn.upCalls != 1 {
		t.Fatalf("a confirmed file was sent again: uploads=%d", h.conn.upCalls)
	}
	h.conn.upResults = allOutcome(connectors.TicketFileConfirmed, "")
	r2, err := h.retry(r.AttemptID, r.Files[1].ID, r.Files[2].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.conn.upNames[1]) != 2 || h.conn.upNames[1][0] != r.Files[1].Name {
		t.Fatalf("second upload names = %v", h.conn.upNames[1])
	}
	for _, f := range r2.Files {
		if f.State != ticketsdomain.FileConfirmed {
			t.Fatalf("states = %v", stateOf(r2))
		}
	}
	// everything is confirmed now: nothing left to send
	if _, err := h.retry(r.AttemptID, r.Files[1].ID); !errors.Is(err, ErrFileNotRetryable) {
		t.Fatalf("err = %v", err)
	}
}

// C: timeout on the follow-up -> uncertain, no id, no upload, nothing repeated; a person decides
func TestScenarioC_FollowupTimeout_UncertainNoRepeat(t *testing.T) {
	h := newFollowupHarness()
	atts := h.cleanFiles(2)
	h.noter.res, h.noter.err = nil, &connectors.TicketingError{Code: connectors.TicketingWriteOutcomeUnknown, Message: "timeout"}
	r, err := h.add("texto", "key-0000001", nil, atts)
	if err != nil || r.Outcome != NoteUncertain || r.FollowupID != "" {
		t.Fatalf("r=%+v err=%v", r, err)
	}
	if h.conn.upCalls != 0 {
		t.Fatalf("files were uploaded without a follow-up id")
	}
	for _, f := range r.Files {
		if f.State != ticketsdomain.FileRejected || f.FailureCode != "NOT_SENT" {
			t.Fatalf("file = %+v", f)
		}
	}
	// the same key again answers the record, it does not send
	r2, err := h.add("texto", "key-0000001", nil, atts)
	if err != nil || r2.Outcome != NoteUncertain || h.noter.calls != 1 {
		t.Fatalf("replay r=%+v err=%v noter=%d", r2, err, h.noter.calls)
	}
	// there is no follow-up to attach files to
	if _, err := h.retry(r.AttemptID, r.Files[0].ID); !errors.Is(err, ErrFollowupNotConfirmed) {
		t.Fatalf("err = %v", err)
	}
	// the person checked the CRM: it is not there. Recorded, nothing sent; only a NEW key (a decision) sends again
	rr, err := h.reconcile(r.AttemptID, ResolveFollowup, ticketsdomain.ResolutionMissing)
	if err != nil || rr.ManualResolution != "missing" || h.noter.calls != 1 {
		t.Fatalf("rr=%+v err=%v noter=%d", rr, err, h.noter.calls)
	}
	if _, err := h.reconcile(r.AttemptID, ResolveFollowup, ticketsdomain.ResolutionExists); !errors.Is(err, ErrNothingToResolve) {
		t.Fatalf("a decision is made once: err = %v", err)
	}
	h.noter.res, h.noter.err = &connectors.TicketNoteResult{ExternalTicketID: "28180", FollowupID: "fu-2"}, nil
	r3, err := h.add("texto", "key-0000002", nil, atts)
	if err != nil || r3.Outcome != NoteSent || r3.FollowupID != "fu-2" || h.noter.calls != 2 || r3.AttemptID == r.AttemptID {
		t.Fatalf("new key r=%+v err=%v noter=%d", r3, err, h.noter.calls)
	}
	if h.conn.upFollow != "fu-2" {
		t.Fatalf("the new attempt uses its own follow-up: %q", h.conn.upFollow)
	}
}

func TestScenarioC_FollowupRefusedDefinitively(t *testing.T) {
	h := newFollowupHarness()
	atts := h.cleanFiles(1)
	h.noter.res, h.noter.err = nil, &connectors.TicketingError{Code: connectors.TicketingValidationError, Message: "no"}
	r, err := h.add("texto", "key-0000001", nil, atts)
	if err != nil || r.Outcome != NoteRejected || h.conn.upCalls != 0 || r.Files[0].State != ticketsdomain.FileRejected {
		t.Fatalf("r=%+v err=%v", r, err)
	}
}

// D: the upload went through but the answer did not arrive -> uncertain files, never sent again by the application
func TestScenarioD_UploadAnswerLost_UncertainAndDecidedByAPerson(t *testing.T) {
	h := newFollowupHarness()
	atts := h.cleanFiles(2)
	h.conn.upResults = allOutcome(connectors.TicketFileUncertain, "TRANSPORT_ERROR")
	r, err := h.add("texto", "key-0000001", nil, atts)
	if err != nil || r.Outcome != NoteSent || stateOf(r)[0] != ticketsdomain.FileUncertain {
		t.Fatalf("r=%+v err=%v", r, err)
	}
	// asking again does NOT send an uncertain file
	if _, err := h.retry(r.AttemptID, r.Files[0].ID); !errors.Is(err, ErrFileNotRetryable) {
		t.Fatalf("err = %v", err)
	}
	if _, err := h.add("texto", "key-0000001", nil, atts); err != nil || h.conn.upCalls != 1 || h.noter.calls != 1 {
		t.Fatalf("replay sent something: err=%v uploads=%d noter=%d", err, h.conn.upCalls, h.noter.calls)
	}
	// file 1 is in the CRM, file 2 is not
	if _, err := h.reconcile(r.AttemptID, ResolveFiles, ticketsdomain.ResolutionExists, r.Files[0].ID); err != nil {
		t.Fatal(err)
	}
	r2, err := h.reconcile(r.AttemptID, ResolveFiles, ticketsdomain.ResolutionMissing)
	if err != nil {
		t.Fatal(err)
	}
	if got := stateOf(r2); got[0] != ticketsdomain.FileConfirmed || got[1] != ticketsdomain.FileRejected || r2.Files[1].FailureCode != "MANUAL_NOT_FOUND" || r2.Files[0].ManualResolution != "exists" {
		t.Fatalf("states = %v %+v", got, r2.Files)
	}
	if h.conn.upCalls != 1 {
		t.Fatalf("deciding is not sending: uploads=%d", h.conn.upCalls)
	}
	// now the missing one may be sent again, to the same follow-up
	h.conn.upResults = allOutcome(connectors.TicketFileConfirmed, "")
	if _, err := h.retry(r.AttemptID, r.Files[1].ID); err != nil || h.conn.upFollow != "fu-1" || h.noter.calls != 1 {
		t.Fatalf("err=%v follow=%q noter=%d", err, h.conn.upFollow, h.noter.calls)
	}
	// nothing is waiting for a decision any more
	if _, err := h.reconcile(r.AttemptID, ResolveFiles, ticketsdomain.ResolutionMissing); !errors.Is(err, ErrNothingToResolve) {
		t.Fatalf("err = %v", err)
	}
}

// E: the same key answers the record; another content under the same key is refused; a second click right away is a duplicate
func TestScenarioE_SameKeyReturnsTheRecordAndNeverSendsAgain(t *testing.T) {
	h := newFollowupHarness()
	atts := h.cleanFiles(1)
	r, err := h.add("texto", "key-0000001", nil, atts)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := h.add("texto", "key-0000001", nil, atts)
	if err != nil || r2.Outcome != NoteReplaySent || r2.AttemptID != r.AttemptID || len(r2.Files) != 1 || r2.Files[0].State != ticketsdomain.FileConfirmed {
		t.Fatalf("replay r=%+v err=%v", r2, err)
	}
	if h.noter.calls != 1 || h.conn.upCalls != 1 {
		t.Fatalf("a replay sent: noter=%d uploads=%d", h.noter.calls, h.conn.upCalls)
	}
	if _, err := h.add("outro texto", "key-0000001", nil, atts); !errors.Is(err, ErrNoteIdempotencyMismatch) {
		t.Fatalf("other text: %v", err)
	}
	other := h.cleanFiles(1)
	if _, err := h.add("texto", "key-0000001", nil, other); !errors.Is(err, ErrNoteIdempotencyMismatch) {
		t.Fatalf("other files: %v", err)
	}
	// the same selection in another order is the same follow-up (same hash)
	two := h.cleanFiles(2)
	if _, err := h.add("dois", "key-0000002", nil, two); err != nil {
		t.Fatal(err)
	}
	if r3, err := h.add("dois", "key-0000002", nil, []uuid.UUID{two[1], two[0]}); err != nil || r3.Outcome != NoteReplaySent {
		t.Fatalf("reordered replay r=%+v err=%v", r3, err)
	}
}

// (f) a follow-up id is never used on another ticket, and an attempt of another conversation does not exist for this one
func TestFollowupIdNeverCrossesTickets(t *testing.T) {
	h := newFollowupHarness()
	atts := h.cleanFiles(1)
	h.conn.upResults = allOutcome(connectors.TicketFileRejected, "REQUEST_REFUSED")
	r, err := h.add("texto", "key-0000001", nil, atts)
	if err != nil {
		t.Fatal(err)
	}
	// the conversation is now linked to ANOTHER external ticket
	other := "99999"
	h.local.candidate.ExternalTicketID = &other
	h.conn.upResults = allOutcome(connectors.TicketFileConfirmed, "")
	if _, err := h.retry(r.AttemptID, r.Files[0].ID); !errors.Is(err, ErrAttemptOtherTicket) || h.conn.upCalls != 1 {
		t.Fatalf("err=%v uploads=%d", err, h.conn.upCalls)
	}
	// or to another local ticket
	h.local.candidate.ExternalTicketID = h.attemptsExternal(r)
	h.local.candidate.ID = uuid.New()
	if _, err := h.retry(r.AttemptID, r.Files[0].ID); !errors.Is(err, ErrAttemptOtherTicket) || h.conn.upCalls != 1 {
		t.Fatalf("err=%v uploads=%d", err, h.conn.upCalls)
	}
	// an attempt of another conversation
	h2 := &followupHarness{noteHarness: h.noteHarness, conn: h.conn, files: h.files, media: h.media, svc: h.svc}
	h2.convID = uuid.New()
	h2.conv.found = true
	if _, err := h2.retry(r.AttemptID, r.Files[0].ID); !errors.Is(err, ErrAttemptNotFound) {
		t.Fatalf("err = %v", err)
	}
	if _, err := h2.reconcile(r.AttemptID, ResolveFiles, ticketsdomain.ResolutionExists); !errors.Is(err, ErrAttemptNotFound) {
		t.Fatalf("err = %v", err)
	}
	if _, err := h2.svc.GetFollowup(withTenantContext(h.tenant, h.actor), GetFollowupQuery{TenantID: h.tenant, ConversationID: h2.convID, ActorUserID: h.actor, AttemptID: r.AttemptID}); !errors.Is(err, ErrAttemptNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func (h *followupHarness) attemptsExternal(r *FollowupResult) *string {
	s := r.ExternalTicketID
	return &s
}

func TestFollowupRefusesTheSelectionBeforeAnythingDurableOrProviderFacing(t *testing.T) {
	type tc struct {
		name   string
		setup  func(h *followupHarness) (msgs, atts []uuid.UUID)
		wantIs error
		reason string
	}
	cases := []tc{
		{"attachment of another conversation", func(h *followupHarness) ([]uuid.UUID, []uuid.UUID) {
			id := h.media.addFile("clean", "image/png", 10)
			delete(h.media.msgs, id)
			return nil, []uuid.UUID{id}
		}, ErrSelectionOutsideConversation, ""},
		{"message of another conversation", func(h *followupHarness) ([]uuid.UUID, []uuid.UUID) {
			return []uuid.UUID{uuid.New()}, nil
		}, ErrSelectionOutsideConversation, ""},
		{"message without file", func(h *followupHarness) ([]uuid.UUID, []uuid.UUID) {
			id := uuid.New()
			h.media.msgs[id] = true
			return nil, []uuid.UUID{id}
		}, nil, AttachmentNoFile},
		{"quarantined", func(h *followupHarness) ([]uuid.UUID, []uuid.UUID) {
			return nil, []uuid.UUID{h.media.addFile("quarantined", "image/png", 10)}
		}, nil, AttachmentBeingChecked},
		{"pending", func(h *followupHarness) ([]uuid.UUID, []uuid.UUID) {
			return nil, []uuid.UUID{h.media.addFile("pending", "image/png", 10)}
		}, nil, AttachmentBeingChecked},
		{"infected", func(h *followupHarness) ([]uuid.UUID, []uuid.UUID) {
			return nil, []uuid.UUID{h.media.addFile("infected", "image/png", 10)}
		}, nil, AttachmentBlocked},
		{"rejected", func(h *followupHarness) ([]uuid.UUID, []uuid.UUID) {
			return nil, []uuid.UUID{h.media.addFile("rejected", "image/png", 10)}
		}, nil, AttachmentBlocked},
		{"source gone", func(h *followupHarness) ([]uuid.UUID, []uuid.UUID) {
			return nil, []uuid.UUID{h.media.addFile("source_gone", "image/png", 10)}
		}, nil, AttachmentUnavailable},
		{"purged", func(h *followupHarness) ([]uuid.UUID, []uuid.UUID) {
			return nil, []uuid.UUID{h.media.addFile("purged", "image/png", 10)}
		}, nil, AttachmentUnavailable},
		{"type not allowed", func(h *followupHarness) ([]uuid.UUID, []uuid.UUID) {
			return nil, []uuid.UUID{h.media.addFile("clean", "image/svg+xml", 10)}
		}, nil, AttachmentTypeNotOK},
		{"too large", func(h *followupHarness) ([]uuid.UUID, []uuid.UUID) {
			return nil, []uuid.UUID{h.media.addFile("clean", "application/pdf", 26<<20)}
		}, nil, AttachmentTooLarge},
		{"more than ten", func(h *followupHarness) ([]uuid.UUID, []uuid.UUID) { return nil, h.cleanFiles(11) }, ErrTooManyAttachments, ""},
		{"duplicate attachment", func(h *followupHarness) ([]uuid.UUID, []uuid.UUID) {
			a := h.cleanFiles(1)
			return nil, []uuid.UUID{a[0], a[0]}
		}, ErrFollowupInvalid, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newFollowupHarness()
			msgs, atts := c.setup(h)
			_, err := h.add("texto", "key-0000001", msgs, atts)
			if c.wantIs != nil && !errors.Is(err, c.wantIs) {
				t.Fatalf("err = %v, want %v", err, c.wantIs)
			}
			if c.reason != "" {
				var ar *AttachmentRefusedError
				if !errors.As(err, &ar) || ar.Reason != c.reason {
					t.Fatalf("err = %v, want reason %s", err, c.reason)
				}
			}
			if err == nil {
				t.Fatal("accepted")
			}
			if h.noter.calls != 0 || h.conn.upCalls != 0 || h.attempts.acquireCall != 0 || len(h.audit.events) != 0 || len(h.files.files) != 0 {
				t.Fatalf("touched something: noter=%d up=%d acquire=%d audit=%d files=%d", h.noter.calls, h.conn.upCalls, h.attempts.acquireCall, len(h.audit.events), len(h.files.files))
			}
		})
	}
}

func TestFollowupUsesTheNoteDoor(t *testing.T) {
	cases := map[string]func(h *followupHarness){
		"no ticket.update": func(h *followupHarness) { h.perms.granted[PermissionTicketUpdate] = false },
		"not the holder":   func(h *followupHarness) { o := uuid.New(); h.conv.assignedTo = &o },
		"unassigned":       func(h *followupHarness) { h.conv.assignedTo = nil },
		"no active ticket": func(h *followupHarness) { h.local.candidate = nil },
		"ticket not linked": func(h *followupHarness) {
			h.local.candidate.Provider, h.local.candidate.ExternalTicketID = nil, nil
		},
		"provider mismatch": func(h *followupHarness) { p := "other"; h.local.candidate.Provider = &p },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			h := newFollowupHarness()
			atts := h.cleanFiles(1)
			mutate(h)
			if r, err := h.add("texto", "key-0000001", nil, atts); err == nil {
				t.Fatalf("accepted: %+v", r)
			}
			// retry, reconcile and read use the same door
			if _, err := h.retry(uuid.New(), uuid.New()); err == nil {
				t.Fatal("retry accepted")
			}
			if name != "no active ticket" && name != "ticket not linked" && name != "provider mismatch" {
				if _, err := h.reconcile(uuid.New(), ResolveFiles, ticketsdomain.ResolutionExists); err == nil || errors.Is(err, ErrAttemptNotFound) {
					t.Fatalf("reconcile err = %v", err)
				}
			}
			if h.noter.calls != 0 || h.conn.upCalls != 0 || h.attempts.acquireCall != 0 || len(h.audit.events) != 0 {
				t.Fatalf("touched something")
			}
		})
	}
	t.Run("a Hub agent without the key", func(t *testing.T) {
		h := newFollowupHarness()
		atts := h.cleanFiles(1)
		h.perms.granted[PermissionTicketUpdate] = false // the delegated context's key set is what HasPermission answers
		if _, err := h.add("texto", "key-0000001", nil, atts); !errors.Is(err, ErrForbidden) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestFollowupProviderWithoutAttachmentsIsRefusedBeforeAnything(t *testing.T) {
	h := newFollowupHarness()
	h.resolv.ticketing = h.noter // a noter that is not an uploader
	atts := h.cleanFiles(1)
	if _, err := h.add("texto", "key-0000001", nil, atts); !errors.Is(err, ErrAttachmentsNotSupported) {
		t.Fatalf("err = %v", err)
	}
	if h.noter.calls != 0 || h.attempts.acquireCall != 0 {
		t.Fatal("touched something")
	}
	// but text alone still works with it
	if r, err := h.add("texto", "key-0000002", nil, nil); err != nil || r.Outcome != NoteSent {
		t.Fatalf("r=%+v err=%v", r, err)
	}
}

func TestFollowupRetryReChecksTheFile(t *testing.T) {
	h := newFollowupHarness()
	atts := h.cleanFiles(1)
	h.conn.upResults = allOutcome(connectors.TicketFileRejected, "REQUEST_REFUSED")
	r, _ := h.add("texto", "key-0000001", nil, atts)
	// the file was swept in the meantime
	h.media.infos[atts[0]].Status = "source_gone"
	if _, err := h.retry(r.AttemptID, r.Files[0].ID); err == nil || h.conn.upCalls != 1 {
		t.Fatalf("err=%v uploads=%d", err, h.conn.upCalls)
	}
	h.media.infos[atts[0]].Status = "clean"
	h.media.infos[atts[0]].SHA256 = strings.Repeat("cd", 32) // another content behind the same message
	if _, err := h.retry(r.AttemptID, r.Files[0].ID); err == nil || h.conn.upCalls != 1 {
		t.Fatalf("err=%v uploads=%d", err, h.conn.upCalls)
	}
}

func TestFollowupSourceFailureAtSendIsReportedByTheConnectorAsAResult(t *testing.T) {
	h := newFollowupHarness()
	atts := h.cleanFiles(1)
	h.media.openErr = errors.New("gone")
	h.conn.upResults = allOutcome(connectors.TicketFileRejected, "SOURCE_UNAVAILABLE")
	r, err := h.add("texto", "key-0000001", nil, atts)
	if err != nil || r.Files[0].State != ticketsdomain.FileRejected || r.Files[0].FailureCode != "SOURCE_UNAVAILABLE" {
		t.Fatalf("r=%+v err=%v", r, err)
	}
}

func TestFollowupMessageCountIsRecordedNotTheText(t *testing.T) {
	h := newFollowupHarness()
	m1, m2 := uuid.New(), uuid.New()
	h.media.msgs[m1], h.media.msgs[m2] = true, true
	r, err := h.add("Resumo revisado", "key-0000001", []uuid.UUID{m1, m2}, nil)
	if err != nil || r.MessageCount != 2 {
		t.Fatalf("r=%+v err=%v", r, err)
	}
	b, _ := json.Marshal(h.audit.events[0])
	if !strings.Contains(string(b), "message_count") || strings.Contains(string(b), "Resumo revisado") {
		t.Fatalf("audit = %s", b)
	}
	if _, err := h.add("x", "key-0000002", []uuid.UUID{m1, m1}, nil); !errors.Is(err, ErrFollowupInvalid) {
		t.Fatalf("duplicate message ids: %v", err)
	}
}
