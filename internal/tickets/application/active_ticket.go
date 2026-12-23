package application

import (
	"context"
	"errors"

	"github.com/google/uuid"

	ticketsdomain "github.com/omnira/omnira/internal/tickets/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
)

// activeTicket is the ticket a write acts on. Without a demand it is the conversation's active ticket, as always. With one (serviceCaseID) it is THAT demand's
// ticket, which the store proves to belong to the conversation: the caller names the demand, never a ticket. It never falls back from one to the other.
func activeTicket(ctx context.Context, store ports.LocalTicketStore, conversationID uuid.UUID, serviceCaseID *uuid.UUID) (*ticketsdomain.Ticket, error) {
	if serviceCaseID == nil {
		return store.FindActiveByConversation(ctx, conversationID)
	}
	finder, ok := store.(ports.CaseTicketFinder)
	if !ok {
		return nil, errors.New("tickets: this store cannot find the ticket of a demand")
	}
	return finder.FindActiveByCase(ctx, conversationID, *serviceCaseID)
}
