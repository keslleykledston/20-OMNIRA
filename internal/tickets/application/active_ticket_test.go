package application

import (
	"context"
	"testing"

	"github.com/google/uuid"

	ticketsdomain "github.com/omnira/omnira/internal/tickets/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
)

type caseTicketStore struct {
	ports.LocalTicketStore
	ofConversation *ticketsdomain.Ticket
	ofCase         map[uuid.UUID]*ticketsdomain.Ticket
}

func (s caseTicketStore) FindActiveByConversation(context.Context, uuid.UUID) (*ticketsdomain.Ticket, error) {
	return s.ofConversation, nil
}

func (s caseTicketStore) FindActiveByCase(_ context.Context, _, caseID uuid.UUID) (*ticketsdomain.Ticket, error) {
	return s.ofCase[caseID], nil
}

// Naming a demand never answers with the conversation's ticket, and the other way round.
func TestActiveTicketNeverFallsBack(t *testing.T) {
	kase, bare := uuid.New(), uuid.New()
	own, demand := &ticketsdomain.Ticket{ID: uuid.New()}, &ticketsdomain.Ticket{ID: uuid.New()}
	store := caseTicketStore{ofConversation: own, ofCase: map[uuid.UUID]*ticketsdomain.Ticket{kase: demand}}
	for name, c := range map[string]struct {
		caseID *uuid.UUID
		want   *ticketsdomain.Ticket
	}{"no demand": {nil, own}, "demand": {&kase, demand}, "demand without a ticket": {&bare, nil}} {
		if got, err := activeTicket(context.Background(), store, uuid.New(), c.caseID); err != nil || got != c.want {
			t.Errorf("%s: got %v, %v", name, got, err)
		}
	}
	// a store that cannot look a demand up is an error, never the conversation's ticket
	if got, err := activeTicket(context.Background(), struct{ ports.LocalTicketStore }{store}, uuid.New(), &kase); err == nil || got != nil {
		t.Errorf("store without demands: got %v, %v", got, err)
	}
}
