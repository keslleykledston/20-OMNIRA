package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/omnira/omnira/internal/copilot/application"
	"github.com/omnira/omnira/internal/copilot/domain"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
	ticketsports "github.com/omnira/omnira/internal/tickets/ports"
)

type ticketCreator interface {
	CreateExternalTicket(ctx context.Context, cmd ticketsapplication.CreateExternalTicketCommand) (*ticketsapplication.Result, error)
}
type statusMutator interface {
	UpdateExternalTicketStatus(ctx context.Context, cmd ticketsapplication.UpdateExternalTicketStatusCommand) (*ticketsapplication.StatusResult, error)
}
type followuper interface {
	AddExternalTicketFollowup(ctx context.Context, cmd ticketsapplication.AddFollowupCommand) (*ticketsapplication.FollowupResult, error)
}

// Executor runs a CONFIRMED proposal through the same services the buttons of the Workspace use; each of them authorizes the person again, keeps its own
// attempt record and idempotency, and never repeats an uncertain write. The idempotency key is derived from the proposal, so a second confirmation of the
// same proposal can only replay, never write twice.
//
// Scope, on purpose: the note/follow-up/status services act on the ticket LINKED to the attendance, so the executor refuses any other ticket of the company
// (it stays read-only in the panel until a link capability exists). A proposal of an internal note or a link is not executable yet (Supports=false).
type Executor struct {
	pool     *pgxpool.Pool
	tickets  ticketsports.CRMContextStore
	create   ticketCreator
	status   statusMutator
	followup followuper
}

func NewExecutor(pool *pgxpool.Pool, tickets ticketsports.CRMContextStore, create ticketCreator, status statusMutator, followup followuper) *Executor {
	return &Executor{pool: pool, tickets: tickets, create: create, status: status, followup: followup}
}

var _ application.Executor = (*Executor)(nil)

func (x *Executor) Supports(kind domain.ProposalKind) bool {
	switch kind {
	case domain.ProposalNewTicket:
		return x.create != nil
	case domain.ProposalTicketStatus:
		return x.status != nil
	case domain.ProposalTicketFollowup:
		return x.followup != nil
	}
	return false
}

var errNotLinked = errors.New("o chamado não está vinculado a este atendimento: o Copiloto só altera o chamado do atendimento")

// linked reports whether externalID is the conversation-level ticket of this attendance (the one the services act on).
func (x *Executor) linked(ctx context.Context, e application.ExecEnv, externalID string) (bool, error) {
	var ok bool
	err := platformdb.WithTenantSession(ctx, x.pool, e.UserID, false, func(ctx context.Context) error {
		rows, err := x.tickets.ConversationTickets(ctx, e.ConversationID, 50)
		if err != nil {
			return err
		}
		for _, lt := range rows {
			if lt.ServiceCaseID == nil && lt.Ticket.ExternalTicketID != nil && *lt.Ticket.ExternalTicketID == externalID {
				ok = true
			}
		}
		return nil
	})
	return ok, err
}

func (x *Executor) Execute(ctx context.Context, e application.ExecEnv) (json.RawMessage, application.Outcome, error) {
	var p map[string]any
	if err := json.Unmarshal(e.Proposal.Payload, &p); err != nil {
		return nil, application.OutcomeFailed, errors.New("conteúdo da proposta ilegível")
	}
	str := func(k string) string { s, _ := p[k].(string); return s }
	key := "copilot:" + e.Proposal.ID.String()
	run := func(fn func(ctx context.Context) (json.RawMessage, application.Outcome, error)) (json.RawMessage, application.Outcome, error) {
		var (
			res json.RawMessage
			out application.Outcome
			err error
		)
		// the services read through the request's tenant session, as they do behind their own routes
		serr := platformdb.WithTenantSession(ctx, x.pool, e.UserID, false, func(ctx context.Context) error {
			res, out, err = fn(ctx)
			return nil
		})
		if serr != nil {
			return nil, application.OutcomeUncertain, serr
		}
		return res, out, err
	}
	jsonOf := func(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

	switch e.Proposal.Kind {
	case domain.ProposalTicketFollowup:
		if ok, err := x.linked(ctx, e, str("external_ticket_id")); err != nil {
			return nil, application.OutcomeFailed, err
		} else if !ok {
			return nil, application.OutcomeFailed, errNotLinked
		}
		private, _ := p["private"].(bool)
		var msgIDs []uuid.UUID
		if raw, ok := p["message_ids"].([]any); ok {
			for _, v := range raw {
				if s, ok := v.(string); ok {
					if id, err := uuid.Parse(s); err == nil {
						msgIDs = append(msgIDs, id)
					}
				}
			}
		}
		return run(func(ctx context.Context) (json.RawMessage, application.Outcome, error) {
			res, err := x.followup.AddExternalTicketFollowup(ctx, ticketsapplication.AddFollowupCommand{TenantID: e.TenantID, ConversationID: e.ConversationID, ActorUserID: e.UserID,
				Content: str("text"), Private: private, MessageIDs: msgIDs, IdempotencyKey: key})
			if res != nil {
				switch res.Outcome {
				case ticketsapplication.NoteSent, ticketsapplication.NoteReplaySent, ticketsapplication.NoteDuplicate:
					return jsonOf(map[string]any{"external_ticket_id": res.ExternalTicketID, "followup_id": res.FollowupID, "outcome": res.Outcome}), application.OutcomeDone, nil
				case ticketsapplication.NoteUncertain, ticketsapplication.NoteInProgress:
					return nil, application.OutcomeUncertain, nil
				case ticketsapplication.NoteRejected:
					return nil, application.OutcomeFailed, fmt.Errorf("o CRM recusou o registro (%s); nada foi escrito", res.FailureCode)
				}
			}
			return nil, application.OutcomeFailed, err
		})
	case domain.ProposalTicketStatus:
		if ok, err := x.linked(ctx, e, str("external_ticket_id")); err != nil {
			return nil, application.OutcomeFailed, err
		} else if !ok {
			return nil, application.OutcomeFailed, errNotLinked
		}
		return run(func(ctx context.Context) (json.RawMessage, application.Outcome, error) {
			res, err := x.status.UpdateExternalTicketStatus(ctx, ticketsapplication.UpdateExternalTicketStatusCommand{TenantID: e.TenantID, ConversationID: e.ConversationID, ActorUserID: e.UserID,
				TargetStatus: str("status_code"), IdempotencyKey: key})
			if res != nil {
				switch res.Outcome {
				case ticketsapplication.OutcomeStatusUpdated, ticketsapplication.OutcomeStatusReplaySuccess, ticketsapplication.OutcomeStatusReconciledSuccess:
					return jsonOf(map[string]any{"external_ticket_id": res.ExternalTicketID, "status": res.ExternalStatus, "status_label": res.ExternalStatusLabel}), application.OutcomeDone, nil
				case ticketsapplication.OutcomeStatusReconciliationRequired:
					return nil, application.OutcomeUncertain, nil
				case ticketsapplication.OutcomeStatusDefinitiveFailure:
					return nil, application.OutcomeFailed, errors.New("o CRM recusou a mudança de status; nada foi alterado")
				}
			}
			return nil, application.OutcomeFailed, err
		})
	case domain.ProposalNewTicket:
		return run(func(ctx context.Context) (json.RawMessage, application.Outcome, error) {
			res, err := x.create.CreateExternalTicket(ctx, ticketsapplication.CreateExternalTicketCommand{TenantID: e.TenantID, ConversationID: e.ConversationID, ActorUserID: e.UserID,
				SelectedCustomerExternalID: e.CompanyID, Subject: str("subject"), Description: str("description"), IdempotencyKey: key})
			if res != nil {
				switch res.Outcome {
				case ticketsapplication.OutcomeCreated, ticketsapplication.OutcomeReplaySuccess, ticketsapplication.OutcomeAlreadyLinked:
					return jsonOf(map[string]any{"external_ticket_id": res.ExternalTicketID, "provider": res.Provider, "outcome": res.Outcome}), application.OutcomeDone, nil
				case ticketsapplication.OutcomeReconciliationRequired:
					return nil, application.OutcomeUncertain, nil
				case ticketsapplication.OutcomeDefinitiveFailure:
					return nil, application.OutcomeFailed, errors.New("o CRM recusou a abertura do chamado; nada foi criado")
				}
			}
			return nil, application.OutcomeFailed, err
		})
	}
	return nil, application.OutcomeFailed, application.ErrNotEnabled
}
