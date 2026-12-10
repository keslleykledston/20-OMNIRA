package application

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	aiports "github.com/omnira/omnira/internal/ai/ports"
	"github.com/omnira/omnira/internal/copilot/domain"
)

// CP.06 (measured on a real stack: each CRM-bound operation holds one database connection while the CRM answers; with a pool of 2, two of them made an unrelated request
// wait 22 s). The number of CRM-bound operations of the assistant is bounded per process; a full house is refused as capacity, quickly, and nothing is changed.
func TestConfirmIsRefusedForCapacityWithoutLeavingProposedAndRunsOnceASlotIsFree(t *testing.T) {
	old := crmSlotWait
	crmSlotWait = 50 * time.Millisecond
	defer func() { crmSlotWait = old }()
	st := newFakeStore()
	e := env()
	chat := &scriptedChat{replies: []aiports.ChatResponse{{Calls: []aiports.ToolCall{call("propose_new_ticket", `{"subject":"Link","description":"caiu"}`)}}, {Text: "ok"}}}
	ex := &fakeExec{outcome: OutcomeDone}
	s := NewService(st, &fakeBackend{}, chat, true, 0).WithExecutor(ex).WithCRMConcurrency(1)
	a, _ := ask(t, s, e, "abra um chamado")
	p := a.Proposals[0]

	release, err := s.acquireCRM(context.Background()) // another operation of the assistant is waiting on the CRM
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConfirmProposal(context.Background(), e, p.ID, p.PayloadHash); !errors.Is(err, ErrCapacity) {
		t.Fatalf("a full house must refuse as capacity, got %v", err)
	}
	if ex.runs != 0 {
		t.Fatal("nothing may run when refused")
	}
	if got, _ := st.GetProposal(context.Background(), domain.Session{}, p.ID); got == nil || got.State != domain.ProposalProposed {
		t.Fatalf("a refusal for capacity must leave the proposal confirmable, got %+v", got)
	}
	release()
	if got, err := s.ConfirmProposal(context.Background(), e, p.ID, p.PayloadHash); err != nil || got.State != domain.ProposalDone || ex.runs != 1 {
		t.Fatalf("with a free slot it runs once: %v %+v runs=%d", err, got, ex.runs)
	}
}

func TestCRMReadToolIsAnsweredAsUnavailableWhenNoSlotIsFreeAndTheDraftNeedsNoSlot(t *testing.T) {
	old := crmSlotWait
	crmSlotWait = 50 * time.Millisecond
	defer func() { crmSlotWait = old }()
	e := env()
	be := &fakeBackend{tickets: &TicketList{State: "ok"}}
	chat := &scriptedChat{replies: []aiports.ChatResponse{{Calls: []aiports.ToolCall{call("list_company_tickets", `{"scope":"active"}`), call("get_conversation_info", `{}`)}}, {Text: "ok"}}}
	s := NewService(newFakeStore(), be, chat, true, 0).WithCRMConcurrency(1)
	release, _ := s.acquireCRM(context.Background())
	defer release()
	if _, err := ask(t, s, e, "há chamado?"); err != nil {
		t.Fatal(err)
	}
	var seen string
	for _, tr := range chat.reqs[1].Turns {
		for _, r := range tr.Results {
			seen += string(r.Content)
		}
	}
	if !strings.Contains(seen, "muitas consultas") {
		t.Fatalf("the model must be told the CRM read is unavailable for capacity, got %q", seen)
	}
	for _, c := range be.calls {
		if c == "list_tickets" {
			t.Fatal("the CRM must not be called without a slot")
		}
	}
}
