package application

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	ticketsdomain "github.com/omnira/omnira/internal/tickets/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
	"github.com/omnira/omnira/internal/tool/connectors"
)

// FIXTURE: fakes only. The rules of the note use case (order of the checks, what is recorded before the send, how each provider answer is classified).

type fakeNoter struct {
	*fakeTicketing
	calls   int
	gotID   string
	gotText string
	gotPriv bool
	res     *connectors.TicketNoteResult
	err     error
}

func (f *fakeNoter) AddTicketNote(ctx context.Context, id, content string, private bool) (*connectors.TicketNoteResult, error) {
	f.calls++
	f.gotID, f.gotText, f.gotPriv = id, content, private
	return f.res, f.err
}

type fakeNoteAttempts struct {
	rows        map[uuid.UUID]*ticketsdomain.ExternalNoteAttempt
	byKey       map[string]*ticketsdomain.ExternalNoteAttempt
	acquireOut  ports.AcquireOutcome // forced outcome when not Acquired
	acquireCall int
	failMark    bool
}

func newFakeNoteAttempts() *fakeNoteAttempts {
	return &fakeNoteAttempts{rows: map[uuid.UUID]*ticketsdomain.ExternalNoteAttempt{}, byKey: map[string]*ticketsdomain.ExternalNoteAttempt{}}
}

func (f *fakeNoteAttempts) Acquire(ctx context.Context, c ports.AcquireNoteAttemptCommand) (*ticketsdomain.ExternalNoteAttempt, ports.AcquireOutcome, error) {
	f.acquireCall++
	if ex, ok := f.byKey[c.IdempotencyKey]; ok {
		if ex.RequestHash != c.RequestHash {
			return nil, ports.AcquireIdempotencyMismatch, nil
		}
		return ex, ports.AcquireExistingSameIntent, nil
	}
	if f.acquireOut != "" {
		return &ticketsdomain.ExternalNoteAttempt{ID: uuid.New(), LocalTicketID: c.LocalTicketID, Provider: c.Provider, ExternalTicketID: c.ExternalTicketID, State: ticketsdomain.AttemptConfirmedSuccess}, f.acquireOut, nil
	}
	a := &ticketsdomain.ExternalNoteAttempt{ID: uuid.New(), LocalTicketID: c.LocalTicketID, ConversationID: c.ConversationID, ActorUserID: c.ActorUserID, IdempotencyKey: c.IdempotencyKey,
		RequestHash: c.RequestHash, ContentChars: c.ContentChars, Private: c.Private, Provider: c.Provider, ExternalTicketID: c.ExternalTicketID, State: ticketsdomain.AttemptInFlight,
		MessageCount: c.MessageCount, AttachmentCount: c.AttachmentCount}
	f.rows[a.ID], f.byKey[c.IdempotencyKey] = a, a
	return a, ports.AcquireAcquired, nil
}

func (f *fakeNoteAttempts) mark(id uuid.UUID, st ticketsdomain.AttemptState, code, follow *string) (*ticketsdomain.ExternalNoteAttempt, error) {
	if f.failMark {
		return nil, errors.New("db down")
	}
	a := f.rows[id]
	a.State, a.FailureCode, a.FollowupID = st, code, follow
	return a, nil
}
func (f *fakeNoteAttempts) MarkConfirmedSuccess(ctx context.Context, id uuid.UUID, follow string) (*ticketsdomain.ExternalNoteAttempt, error) {
	return f.mark(id, ticketsdomain.AttemptConfirmedSuccess, nil, &follow)
}
func (f *fakeNoteAttempts) MarkConfirmedFailure(ctx context.Context, id uuid.UUID, code string) (*ticketsdomain.ExternalNoteAttempt, error) {
	return f.mark(id, ticketsdomain.AttemptConfirmedFailure, &code, nil)
}
func (f *fakeNoteAttempts) MarkOutcomeUnknown(ctx context.Context, id uuid.UUID, code string) (*ticketsdomain.ExternalNoteAttempt, error) {
	return f.mark(id, ticketsdomain.AttemptOutcomeUnknown, &code, nil)
}
func (f *fakeNoteAttempts) Find(ctx context.Context, id uuid.UUID) (*ticketsdomain.ExternalNoteAttempt, error) {
	return f.rows[id], nil
}

type fakeAudit struct {
	events []*auditdomain.AuditEvent
	err    error
}

func (f *fakeAudit) Store(ctx context.Context, e *auditdomain.AuditEvent) error {
	if f.err != nil {
		return f.err
	}
	f.events = append(f.events, e)
	return nil
}
func (f *fakeAudit) FindByID(context.Context, uuid.UUID) (*auditdomain.AuditEvent, error) {
	return nil, nil
}
func (f *fakeAudit) FindByTenantAndCorrelation(context.Context, uuid.UUID, uuid.UUID) ([]*auditdomain.AuditEvent, error) {
	return nil, nil
}
func (f *fakeAudit) FindByTenant(context.Context, uuid.UUID, int, int) ([]*auditdomain.AuditEvent, error) {
	return nil, nil
}
func (f *fakeAudit) FindByAction(context.Context, uuid.UUID, auditdomain.AuditAction, int, int) ([]*auditdomain.AuditEvent, error) {
	return nil, nil
}
func (f *fakeAudit) FindByResource(context.Context, uuid.UUID, auditdomain.ResourceType, uuid.UUID, int, int) ([]*auditdomain.AuditEvent, error) {
	return nil, nil
}

type noteHarness struct {
	perms    *fakePerms
	conv     *fakeConversation
	attempts *fakeNoteAttempts
	local    *fakeLocalTicketsForStatus
	noter    *fakeNoter
	audit    *fakeAudit
	svc      *AddExternalTicketNoteService
	tenant   uuid.UUID
	actor    uuid.UUID
	convID   uuid.UUID
}

func newNoteHarness() *noteHarness {
	p, e := "fake", "28180"
	ticket := &ticketsdomain.Ticket{ID: uuid.New(), Provider: &p, ExternalTicketID: &e}
	h := &noteHarness{
		perms: &fakePerms{granted: map[string]bool{PermissionTicketUpdate: true}}, conv: &fakeConversation{found: true},
		attempts: newFakeNoteAttempts(), local: &fakeLocalTicketsForStatus{candidate: ticket},
		noter: &fakeNoter{fakeTicketing: &fakeTicketing{}, res: &connectors.TicketNoteResult{ExternalTicketID: "28180", FollowupID: "fu-1"}},
		audit: &fakeAudit{}, tenant: uuid.New(), actor: uuid.New(), convID: uuid.New(),
	}
	h.conv.assignedTo = &h.actor
	h.svc = NewAddExternalTicketNoteService(h.perms, h.conv, h.attempts, h.local, &fakeRuntimeResolver{ticketing: h.noter}, h.audit)
	return h
}

func (h *noteHarness) do(text string, private bool, key string) (*NoteResult, error) {
	return h.svc.AddExternalTicketNote(withTenantContext(h.tenant, h.actor), AddExternalTicketNoteCommand{TenantID: h.tenant, ConversationID: h.convID, ActorUserID: h.actor, Content: text, Private: private, IdempotencyKey: key})
}

func TestNoteSendsOnceAndKeepsTheFollowupID(t *testing.T) {
	h := newNoteHarness()
	r, err := h.do("  oi  ", true, "key-0000001")
	if err != nil || r.Outcome != NoteSent || r.FollowupID != "fu-1" {
		t.Fatalf("r=%+v err=%v", r, err)
	}
	if h.noter.calls != 1 || h.noter.gotID != "28180" || h.noter.gotText != "oi" || !h.noter.gotPriv {
		t.Fatalf("connector got %d calls %q %q %v", h.noter.calls, h.noter.gotID, h.noter.gotText, h.noter.gotPriv)
	}
	a, _ := h.attempts.Find(context.Background(), r.AttemptID)
	if a.State != ticketsdomain.AttemptConfirmedSuccess || a.FollowupID == nil || *a.FollowupID != "fu-1" {
		t.Fatalf("attempt = %+v", a)
	}
	// replay: no second send
	r2, err := h.do("oi", true, "key-0000001")
	if err != nil || r2.Outcome != NoteReplaySent || h.noter.calls != 1 {
		t.Fatalf("replay r=%+v err=%v calls=%d", r2, err, h.noter.calls)
	}
	// same key, other text
	if _, err := h.do("outro", true, "key-0000001"); !errors.Is(err, ErrNoteIdempotencyMismatch) {
		t.Fatalf("err = %v", err)
	}
}

func TestNoteRefusesBeforeAnythingDurableOrProviderFacing(t *testing.T) {
	cases := map[string]func(h *noteHarness){
		"no ticket.update":    func(h *noteHarness) { h.perms.granted[PermissionTicketUpdate] = false },
		"not the holder":      func(h *noteHarness) { other := uuid.New(); h.conv.assignedTo = &other },
		"unassigned":          func(h *noteHarness) { h.conv.assignedTo = nil },
		"conversation absent": func(h *noteHarness) { h.conv.found = false },
		"no active ticket":    func(h *noteHarness) { h.local.candidate = nil },
		"ticket not linked":   func(h *noteHarness) { h.local.candidate.Provider, h.local.candidate.ExternalTicketID = nil, nil },
		"provider mismatch":   func(h *noteHarness) { p := "other"; h.local.candidate.Provider = &p },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			h := newNoteHarness()
			mutate(h)
			if r, err := h.do("oi", true, "key-0000001"); err == nil {
				t.Fatalf("accepted: %+v", r)
			}
			if h.noter.calls != 0 || h.attempts.acquireCall != 0 || len(h.audit.events) != 0 {
				t.Fatalf("touched something: calls=%d acquire=%d audit=%d", h.noter.calls, h.attempts.acquireCall, len(h.audit.events))
			}
		})
	}
	t.Run("a manager may write to a conversation held by another", func(t *testing.T) {
		h := newNoteHarness()
		other := uuid.New()
		h.conv.assignedTo = &other
		h.perms.granted[PermissionConversationManage] = true
		if r, err := h.do("oi", true, "key-0000001"); err != nil || r.Outcome != NoteSent {
			t.Fatalf("r=%+v err=%v", r, err)
		}
	})
	t.Run("bad content", func(t *testing.T) {
		h := newNoteHarness()
		for _, text := range []string{"   ", "a\x00b"} {
			if _, err := h.do(text, true, "key-0000001"); err == nil {
				t.Errorf("accepted %q", text)
			}
		}
		if h.attempts.acquireCall != 0 || h.noter.calls != 0 {
			t.Fatal("bad content reached the store or the provider")
		}
	})
}

func TestNoteIsNotSentWithoutItsAudit(t *testing.T) {
	h := newNoteHarness()
	h.audit.err = errors.New("audit down")
	if _, err := h.do("oi", true, "key-0000001"); err == nil {
		t.Fatal("sent without an audit")
	}
	if h.noter.calls != 0 {
		t.Fatalf("the provider was called %d times without an audit", h.noter.calls)
	}
}

func TestNoteAuditCarriesIdsAndSizeNeverTheText(t *testing.T) {
	h := newNoteHarness()
	if _, err := h.do("texto privado da nota", false, "key-0000001"); err != nil {
		t.Fatal(err)
	}
	if len(h.audit.events) != 1 {
		t.Fatalf("%d audit events", len(h.audit.events))
	}
	e := h.audit.events[0]
	if e.Action != auditdomain.ActionTicketNoteSubmitted || e.ActorID != h.actor || e.TenantID != h.tenant {
		t.Fatalf("event = %+v", e)
	}
	for k, v := range e.Metadata {
		if s, ok := v.(string); ok && (s == "texto privado da nota") {
			t.Fatalf("metadata %q carries the text", k)
		}
	}
	if e.Metadata["content_chars"] != len("texto privado da nota") || e.Metadata["private"] != false || e.Metadata["external_ticket_id"] != "28180" {
		t.Fatalf("metadata = %v", e.Metadata)
	}
}

func TestNoteProviderAnswersAreClassifiedSafely(t *testing.T) {
	te := func(c connectors.TicketingErrorCode) error { return &connectors.TicketingError{Code: c, Message: "x"} }
	cases := []struct {
		name    string
		err     error
		res     *connectors.TicketNoteResult
		want    NoteOutcome
		wantSt  ticketsdomain.AttemptState
		wantErr bool
	}{
		{"validation", te(connectors.TicketingValidationError), nil, NoteRejected, ticketsdomain.AttemptConfirmedFailure, false},
		{"unauthorized", te(connectors.TicketingUnauthorized), nil, NoteRejected, ticketsdomain.AttemptConfirmedFailure, false},
		{"not found", te(connectors.TicketingNotFound), nil, NoteRejected, ticketsdomain.AttemptConfirmedFailure, false},
		{"write outcome unknown", te(connectors.TicketingWriteOutcomeUnknown), nil, NoteUncertain, ticketsdomain.AttemptOutcomeUnknown, false},
		{"provider unavailable", te(connectors.TicketingProviderUnavailable), nil, NoteUncertain, ticketsdomain.AttemptOutcomeUnknown, false},
		{"unknown (a redirect)", te(connectors.TicketingUnknownProviderError), nil, NoteUncertain, ticketsdomain.AttemptOutcomeUnknown, false},
		{"plain error", errors.New("boom"), nil, NoteUncertain, ticketsdomain.AttemptOutcomeUnknown, false},
		{"success naming another ticket", nil, &connectors.TicketNoteResult{ExternalTicketID: "999", FollowupID: "f"}, NoteUncertain, ticketsdomain.AttemptOutcomeUnknown, false},
		{"success without followup", nil, &connectors.TicketNoteResult{ExternalTicketID: "28180"}, NoteUncertain, ticketsdomain.AttemptOutcomeUnknown, false},
		{"success with nothing", nil, nil, NoteUncertain, ticketsdomain.AttemptOutcomeUnknown, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newNoteHarness()
			h.noter.err, h.noter.res = c.err, c.res
			r, err := h.do("oi", true, "key-0000001")
			if err != nil || r.Outcome != c.want || r.AttemptState != c.wantSt {
				t.Fatalf("r=%+v err=%v", r, err)
			}
			if h.noter.calls != 1 {
				t.Fatalf("provider calls = %d, want exactly 1", h.noter.calls)
			}
			// asking again with the same key never sends again, whatever the state
			if _, err := h.do("oi", true, "key-0000001"); err != nil || h.noter.calls != 1 {
				t.Fatalf("replay err=%v calls=%d", err, h.noter.calls)
			}
		})
	}
}

func TestNoteConfirmedByTheProviderButNotRecordedIsNeverSentAgainAndSaysUncertain(t *testing.T) {
	h := newNoteHarness()
	h.attempts.failMark = true
	r, err := h.do("oi", true, "key-0000001")
	if err == nil || r == nil || r.Outcome != NoteUncertain {
		t.Fatalf("r=%+v err=%v", r, err)
	}
	if h.noter.calls != 1 {
		t.Fatalf("calls = %d", h.noter.calls)
	}
}

func TestNoteDuplicateAndUnsupportedProvider(t *testing.T) {
	h := newNoteHarness()
	h.attempts.acquireOut = ports.AcquireBlockedByUnresolvedOperation
	if r, err := h.do("oi", true, "key-0000001"); err != nil || r.Outcome != NoteDuplicate || h.noter.calls != 0 || len(h.audit.events) != 0 {
		t.Fatalf("r=%+v err=%v calls=%d audit=%d", r, err, h.noter.calls, len(h.audit.events))
	}
	h2 := newNoteHarness()
	h2.svc = NewAddExternalTicketNoteService(h2.perms, h2.conv, h2.attempts, h2.local, &fakeRuntimeResolver{ticketing: &fakeTicketing{}}, h2.audit)
	if _, err := h2.do("oi", true, "key-0000001"); !errors.Is(err, ErrNoteNotSupported) {
		t.Fatalf("err = %v", err)
	}
}
