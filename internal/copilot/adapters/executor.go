package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/omnira/omnira/internal/copilot/application"
	"github.com/omnira/omnira/internal/copilot/domain"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
	ticketsdomain "github.com/omnira/omnira/internal/tickets/domain"
)

// activeTickets is the lookup the note/follow-up/status services use to pick their ticket (the conversation's ACTIVE one).
type activeTickets interface {
	FindActiveByConversation(ctx context.Context, conversationID uuid.UUID) (*ticketsdomain.Ticket, error)
}

type ticketCreator interface {
	CreateExternalTicket(ctx context.Context, cmd ticketsapplication.CreateExternalTicketCommand) (*ticketsapplication.Result, error)
}
type statusMutator interface {
	UpdateExternalTicketStatus(ctx context.Context, cmd ticketsapplication.UpdateExternalTicketStatusCommand) (*ticketsapplication.StatusResult, error)
}
type followuper interface {
	AddExternalTicketFollowup(ctx context.Context, cmd ticketsapplication.AddFollowupCommand) (*ticketsapplication.FollowupResult, error)
}

// The optional second door of each service (CP.09 R9): the same operation with no database transaction held while the CRM answers. The executor uses it when the
// wired service has it; a service (or a test fake) without it keeps the old way, the whole call inside one session.
type ticketCreatorShort interface {
	CreateExternalTicketShort(ctx context.Context, act ticketsapplication.SessionRunner, settle ticketsapplication.SettleRunner, cmd ticketsapplication.CreateExternalTicketCommand, after func(ctx context.Context, res *ticketsapplication.Result)) (*ticketsapplication.Result, error)
}
type statusMutatorShort interface {
	UpdateExternalTicketStatusShort(ctx context.Context, act ticketsapplication.SessionRunner, settle ticketsapplication.SettleRunner, cmd ticketsapplication.UpdateExternalTicketStatusCommand) (*ticketsapplication.StatusResult, error)
}
type followuperShort interface {
	AddExternalTicketFollowupShort(ctx context.Context, act ticketsapplication.SessionRunner, settle ticketsapplication.SettleRunner, cmd ticketsapplication.AddFollowupCommand) (*ticketsapplication.FollowupResult, error)
}

// Executor runs a CONFIRMED proposal through the same services the buttons of the Workspace use; each of them authorizes the person again, keeps its own
// attempt record and idempotency, and never repeats an uncertain write. The idempotency key is derived from the proposal, so a second confirmation of the
// same proposal can only replay, never write twice.
//
// Scope, on purpose: the note/follow-up/status services act on the conversation's ACTIVE ticket, so the executor refuses any other ticket of the company
// (it stays read-only in the panel until a link capability exists); the expected id also travels in the command, checked inside the service. A proposal of an internal note or a link is not executable yet (Supports=false).
type Executor struct {
	pool     *pgxpool.Pool
	tickets  activeTickets
	create   ticketCreator
	status   statusMutator
	followup followuper
	// resolveCompany turns the company the proposal was prepared for (the panel names it by the OMNIRA account) into the CRM's external id the ticket service expects.
	resolveCompany func(ctx context.Context, tenantID, conversationID uuid.UUID, companyID string) (string, error)
}

// WithCompanyResolver wires the company resolution used when a new ticket is opened.
func (x *Executor) WithCompanyResolver(fn func(ctx context.Context, tenantID, conversationID uuid.UUID, companyID string) (string, error)) *Executor {
	x.resolveCompany = fn
	return x
}

func NewExecutor(pool *pgxpool.Pool, tickets activeTickets, create ticketCreator, status statusMutator, followup followuper) *Executor {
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

var errNotActive = &application.ExecError{Msg: "este não é o chamado ativo do atendimento: o Copiloto só altera o chamado ativo", Code: "ticket_not_active"}

// refused turns an error of the ticket services into what the agent may read: their own domain rules are shown, anything else stays in the log.
func refused(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ticketsapplication.ErrActiveTicketChanged) {
		return errNotActive
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return err
	}
	if msg := err.Error(); strings.HasPrefix(msg, "tickets: ") {
		return &application.ExecError{Msg: strings.TrimPrefix(msg, "tickets: "), Code: failureCodeOf(err)}
	}
	return err
}

// failureCodeOf maps the ticket services' own domain errors to the closed set the screen understands (domain.FailureCodes).
func failureCodeOf(err error) string {
	switch {
	case errors.Is(err, ticketsapplication.ErrForbidden), errors.Is(err, ticketsapplication.ErrHubStatusDisabled):
		return "not_permitted"
	case errors.Is(err, ticketsapplication.ErrUnassigned), errors.Is(err, ticketsapplication.ErrNotAssignedToYou):
		return "not_assigned"
	case errors.Is(err, ticketsapplication.ErrActiveTicketChanged):
		return "ticket_not_active"
	case errors.Is(err, ticketsapplication.ErrExternalTicketNotFound), errors.Is(err, ticketsapplication.ErrTicketNotInCompany):
		return "ticket_not_found"
	case errors.Is(err, ticketsapplication.ErrInvalidCompany), errors.Is(err, ticketsapplication.ErrCompanyNotAllowed), errors.Is(err, ticketsapplication.ErrCompanyNotLinked):
		return "company_mismatch"
	case errors.Is(err, ticketsapplication.ErrProviderUnavailable):
		return "crm_unavailable"
	case errors.Is(err, ticketsapplication.ErrNoteInvalid), errors.Is(err, ticketsapplication.ErrInvalidCommand), errors.Is(err, ticketsapplication.ErrInvalidNoteCommand), errors.Is(err, ticketsapplication.ErrInvalidStatusCommand):
		return "invalid"
	}
	return "failed"
}

// isActive reports whether externalID is the ticket the services will act on: the conversation's ACTIVE ticket (same query they use).
func (x *Executor) isActive(ctx context.Context, e application.ExecEnv, externalID string) (bool, error) {
	var ok bool
	err := inSession(ctx, x.pool, e.UserID, func(ctx context.Context) error {
		t, err := x.tickets.FindActiveByConversation(ctx, e.ConversationID)
		if err != nil {
			return err
		}
		ok = t != nil && t.ExternalTicketID != nil && externalID != "" && *t.ExternalTicketID == externalID
		return nil
	})
	return ok, err
}

// recordedAfterError: a Short service returned an error with no result. If the error came from its LAST step (the person lost access, or the permission, while the
// CRM was answering) the write may already have happened: the attempt row it committed first says so. Read in a system session of the proposal's tenant
// (the row is found by tenant + this proposal's key, never by anything the payload says), it turns the error into what really happened, so a write that was
// executed is never reported to the person as "refused" and an uncertain one stays uncertain. ok=false: no attempt exists, the error is the answer.
func (x *Executor) recordedAfterError(ctx context.Context, e application.ExecEnv, table, key string) (json.RawMessage, application.Outcome, bool) {
	var state string
	err := ticketsadapters.NewSettleRunner(x.pool)(ctx, e.TenantID, func(c context.Context) error {
		return platformdb.QuerierFromContext(c, x.pool).QueryRow(c,
			`SELECT state FROM `+table+` WHERE tenant_id = $1 AND idempotency_key = $2`, e.TenantID, key).Scan(&state)
	})
	if err != nil {
		return nil, application.OutcomeFailed, false
	}
	switch ticketsdomain.AttemptState(state) {
	case ticketsdomain.AttemptConfirmedSuccess:
		b, _ := json.Marshal(map[string]any{"outcome": "done_access_lost_meanwhile"})
		return b, application.OutcomeDone, true
	case ticketsdomain.AttemptConfirmedFailure:
		return nil, application.OutcomeFailed, true
	default: // in_flight, outcome_unknown
		return nil, application.OutcomeUncertain, true
	}
}

// recordedErr is the error that goes with a recorded outcome: only a refused write carries one.
func (x *Executor) recordedErr(o application.Outcome) error {
	if o == application.OutcomeFailed {
		return &application.ExecError{Msg: "o CRM recusou o pedido; nada foi alterado", Code: "crm_rejected"}
	}
	return nil
}

func (x *Executor) Execute(ctx context.Context, e application.ExecEnv) (json.RawMessage, application.Outcome, error) {
	var p map[string]any
	if err := json.Unmarshal(e.Proposal.Payload, &p); err != nil {
		return nil, application.OutcomeFailed, &application.ExecError{Msg: "conteúdo da proposta ilegível", Code: "invalid"}
	}
	str := func(k string) string { s, _ := p[k].(string); return s }
	key := "copilot:" + e.Proposal.ID.String()
	// CP.09 R9: with the Short door of a service, the executor opens NO session around the call: the service records its intent in a short session as the
	// person (committed before the request leaves), waits for the CRM holding nothing, records the result in a system session of the attempt's tenant (even if
	// the person lost access meanwhile: the write that happened is recorded and reconcilable) and revalidates the person last. Both runners come from the
	// person of the proposal, never from the payload.
	act := ticketsadapters.NewActRunner(x.pool, e.UserID)
	settle := ticketsadapters.NewSettleRunner(x.pool)
	direct := func(fn func(ctx context.Context) (json.RawMessage, application.Outcome, error)) (json.RawMessage, application.Outcome, error) {
		return fn(ctx)
	}
	run := func(fn func(ctx context.Context) (json.RawMessage, application.Outcome, error)) (json.RawMessage, application.Outcome, error) {
		var (
			res json.RawMessage
			out application.Outcome
			err error
		)
		// the services read through the request's tenant session, as they do behind their own routes
		serr := inSession(ctx, x.pool, e.UserID, func(ctx context.Context) error {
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
		if ok, err := x.isActive(ctx, e, str("external_ticket_id")); err != nil {
			return nil, application.OutcomeFailed, err
		} else if !ok {
			return nil, application.OutcomeFailed, errNotActive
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
		short, isShort := x.followup.(followuperShort)
		runner := run
		if isShort && x.pool != nil {
			runner = direct
		}
		return runner(func(ctx context.Context) (json.RawMessage, application.Outcome, error) {
			cmd := ticketsapplication.AddFollowupCommand{TenantID: e.TenantID, ConversationID: e.ConversationID, ActorUserID: e.UserID,
				Content: str("text"), Private: private, MessageIDs: msgIDs, IdempotencyKey: key, ExpectedExternalTicketID: str("external_ticket_id")}
			var (
				res *ticketsapplication.FollowupResult
				err error
			)
			if isShort && x.pool != nil {
				res, err = short.AddExternalTicketFollowupShort(ctx, act, settle, cmd)
				if res == nil && err != nil {
					if out, o, ok := x.recordedAfterError(ctx, e, "ticket_external_note_attempts", key); ok {
						return out, o, x.recordedErr(o)
					}
				}
			} else {
				res, err = x.followup.AddExternalTicketFollowup(ctx, cmd)
			}
			if res != nil {
				switch res.Outcome {
				case ticketsapplication.NoteSent, ticketsapplication.NoteReplaySent, ticketsapplication.NoteDuplicate:
					return jsonOf(map[string]any{"external_ticket_id": res.ExternalTicketID, "followup_id": res.FollowupID, "outcome": res.Outcome}), application.OutcomeDone, nil
				case ticketsapplication.NoteUncertain, ticketsapplication.NoteInProgress:
					return nil, application.OutcomeUncertain, nil
				case ticketsapplication.NoteRejected:
					return nil, application.OutcomeFailed, &application.ExecError{Msg: fmt.Sprintf("o CRM recusou o registro (%s); nada foi escrito", res.FailureCode), Code: "crm_rejected"}
				}
			}
			return nil, application.OutcomeFailed, refused(err)
		})
	case domain.ProposalTicketStatus:
		if ok, err := x.isActive(ctx, e, str("external_ticket_id")); err != nil {
			return nil, application.OutcomeFailed, err
		} else if !ok {
			return nil, application.OutcomeFailed, errNotActive
		}
		short, isShort := x.status.(statusMutatorShort)
		runner := run
		if isShort && x.pool != nil {
			runner = direct
		}
		return runner(func(ctx context.Context) (json.RawMessage, application.Outcome, error) {
			cmd := ticketsapplication.UpdateExternalTicketStatusCommand{TenantID: e.TenantID, ConversationID: e.ConversationID, ActorUserID: e.UserID,
				TargetStatus: str("status_code"), IdempotencyKey: key, ExpectedExternalTicketID: str("external_ticket_id")}
			var (
				res *ticketsapplication.StatusResult
				err error
			)
			if isShort && x.pool != nil {
				res, err = short.UpdateExternalTicketStatusShort(ctx, act, settle, cmd)
				if res == nil && err != nil {
					if out, o, ok := x.recordedAfterError(ctx, e, "ticket_external_status_attempts", key); ok {
						return out, o, x.recordedErr(o)
					}
				}
			} else {
				res, err = x.status.UpdateExternalTicketStatus(ctx, cmd)
			}
			if res != nil {
				switch res.Outcome {
				case ticketsapplication.OutcomeStatusUpdated, ticketsapplication.OutcomeStatusReplaySuccess, ticketsapplication.OutcomeStatusReconciledSuccess:
					return jsonOf(map[string]any{"external_ticket_id": res.ExternalTicketID, "status": res.ExternalStatus, "status_label": res.ExternalStatusLabel}), application.OutcomeDone, nil
				case ticketsapplication.OutcomeStatusReconciliationRequired:
					return nil, application.OutcomeUncertain, nil
				case ticketsapplication.OutcomeStatusDefinitiveFailure:
					return nil, application.OutcomeFailed, &application.ExecError{Msg: "o CRM recusou a mudança de status; nada foi alterado", Code: "crm_rejected"}
				}
			}
			return nil, application.OutcomeFailed, refused(err)
		})
	case domain.ProposalNewTicket:
		short, isShort := x.create.(ticketCreatorShort)
		runner := run
		if isShort && x.pool != nil {
			runner = direct
		}
		return runner(func(ctx context.Context) (json.RawMessage, application.Outcome, error) {
			company := e.CompanyID
			if x.resolveCompany != nil {
				var resolved string
				var rerr error
				if isShort && x.pool != nil {
					// the resolution reads the database (the conversation's company): its own short session
					rerr = act(ctx, func(c context.Context) (err error) {
						resolved, err = x.resolveCompany(c, e.TenantID, e.ConversationID, company)
						return err
					})
				} else {
					resolved, rerr = x.resolveCompany(ctx, e.TenantID, e.ConversationID, company)
				}
				if rerr != nil {
					return nil, application.OutcomeFailed, &application.ExecError{Msg: "a empresa deste chamado não pertence mais ao atendimento; nada foi criado", Code: "company_mismatch"}
				}
				company = resolved
			}
			cmd := ticketsapplication.CreateExternalTicketCommand{TenantID: e.TenantID, ConversationID: e.ConversationID, ActorUserID: e.UserID,
				SelectedCustomerExternalID: company, Subject: str("subject"), Description: str("description"), IdempotencyKey: key}
			var (
				res *ticketsapplication.Result
				err error
			)
			if isShort && x.pool != nil {
				res, err = short.CreateExternalTicketShort(ctx, act, settle, cmd, nil)
				if res == nil && err != nil {
					if out, o, ok := x.recordedAfterError(ctx, e, "ticket_external_create_attempts", key); ok {
						return out, o, x.recordedErr(o)
					}
				}
			} else {
				res, err = x.create.CreateExternalTicket(ctx, cmd)
			}
			if res != nil {
				switch res.Outcome {
				case ticketsapplication.OutcomeCreated, ticketsapplication.OutcomeReplaySuccess, ticketsapplication.OutcomeAlreadyLinked:
					return jsonOf(map[string]any{"external_ticket_id": res.ExternalTicketID, "provider": res.Provider, "outcome": res.Outcome}), application.OutcomeDone, nil
				case ticketsapplication.OutcomeReconciliationRequired:
					return nil, application.OutcomeUncertain, nil
				case ticketsapplication.OutcomeDefinitiveFailure:
					return nil, application.OutcomeFailed, &application.ExecError{Msg: "o CRM recusou a abertura do chamado; nada foi criado", Code: "crm_rejected"}
				}
			}
			return nil, application.OutcomeFailed, refused(err)
		})
	}
	return nil, application.OutcomeFailed, application.ErrNotEnabled
}
