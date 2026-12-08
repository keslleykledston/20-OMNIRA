package adapters

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/omnira/omnira/internal/flows/ports"
	messagesapplication "github.com/omnira/omnira/internal/messages/application"
	messagesports "github.com/omnira/omnira/internal/messages/ports"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	ticketdomain "github.com/omnira/omnira/internal/tickets/domain"
)

// SystemSender is the bot's way to talk to the contact (messages.SystemSender satisfies it).
type SystemSender interface {
	Send(ctx context.Context, conversationID uuid.UUID, text, idempotencyKey string) (messagesapplication.SystemSendStatus, error)
}

// PostgresEffects performs the data/action side of nodes inside the engine's transaction. It owns the SQL so nodes never
// do; every statement filters by the session tenant and relies on RLS.
type PostgresEffects struct {
	pool    *pgxpool.Pool
	sender  SystemSender
	closer  AttendanceCloser
	service ports.ServiceFlow
	// engineRouting: the central routing engine is on, so a conversation a flow puts in a MANUAL queue also gets its routing job (the engine
	// never assigns inside a manual queue; it applies the closed-hours notice, the SLA clocks and the overflow chain).
	engineRouting bool
	http          ports.HTTPCaller
}

// WithEngineRouting says the central routing engine is enabled (OMNIRA_ROUTING_ENGINE_ENABLED).
func (e *PostgresEffects) WithEngineRouting(enabled bool) *PostgresEffects {
	e.engineRouting = enabled
	return e
}

var _ ports.Effects = (*PostgresEffects)(nil)

// AttendanceCloser closes an attendance on the contact's behalf (attendance.Service.FinalizeBySystem satisfies it).
type AttendanceCloser interface {
	CloseForCustomer(ctx context.Context, conversationID uuid.UUID, note string) error
}

// WithCloser enables the contact's "end the attendance" command.
func (e *PostgresEffects) WithCloser(c AttendanceCloser) *PostgresEffects {
	e.closer = c
	return e
}

var _ ports.CustomerCloser = (*PostgresEffects)(nil)

func (e *PostgresEffects) CloseByCustomer(ctx context.Context, conversationID uuid.UUID, command string) error {
	if e.closer == nil {
		return errors.New("flows: no attendance closer configured")
	}
	return e.closer.CloseForCustomer(ctx, conversationID, "Encerrado pelo cliente por comando ("+command+").")
}

var _ ports.ConversationCloser = (*PostgresEffects)(nil)

// CloseByFlow closes the attendance because the flow decided to (ADR-0045). The attendance service does the closing (same effects as an agent's
// finalize, recorded with source "system" and the reason).
func (e *PostgresEffects) CloseByFlow(ctx context.Context, conversationID uuid.UUID, reason, note string) error {
	c, ok := e.closer.(interface {
		CloseForFlow(ctx context.Context, conversationID uuid.UUID, reason, note string) error
	})
	if !ok {
		return errors.New("flows: no attendance closer configured")
	}
	return c.CloseForFlow(ctx, conversationID, reason, note)
}

var _ ports.ServiceFlow = (*PostgresEffects)(nil)

// WithService enables the service-session nodes (ADR-0049 phase 6). Without it every one of them fails with "not available" and takes its error port.
func (e *PostgresEffects) WithService(s ports.ServiceFlow) *PostgresEffects {
	e.service = s
	return e
}

// WithHTTP enables the HTTP node (ADR-0019 addendum).
func (e *PostgresEffects) WithHTTP(h ports.HTTPCaller) *PostgresEffects {
	e.http = h
	return e
}

var _ ports.HTTPCaller = (*PostgresEffects)(nil)

// CallHTTP: without a configured gateway the call is not made and the node takes its error port.
func (e *PostgresEffects) CallHTTP(ctx context.Context, c ports.HTTPCall) (ports.HTTPResult, error) {
	if e.http == nil {
		return ports.HTTPResult{Outcome: ports.HTTPUnavailable}, nil
	}
	return e.http.CallHTTP(ctx, c)
}

var errNoService = errors.New("flows: the service context is not available in this environment")

func (e *PostgresEffects) ServiceStart(ctx context.Context, conversationID, runID uuid.UUID, seq int) (string, bool, error) {
	if e.service == nil {
		return "", false, errNoService
	}
	return e.service.ServiceStart(ctx, conversationID, runID, seq)
}

func (e *PostgresEffects) ServiceClassify(ctx context.Context, conversationID, runID uuid.UUID, seq int, categoryCode string) error {
	if e.service == nil {
		return errNoService
	}
	return e.service.ServiceClassify(ctx, conversationID, runID, seq, categoryCode)
}

func (e *PostgresEffects) ServiceTask(ctx context.Context, conversationID, runID uuid.UUID, seq int, title, description, priority string) error {
	if e.service == nil {
		return errNoService
	}
	return e.service.ServiceTask(ctx, conversationID, runID, seq, title, description, priority)
}

func (e *PostgresEffects) ServiceOpenCase(ctx context.Context, conversationID, runID uuid.UUID, seq int, title, description, priority string) (string, error) {
	if e.service == nil {
		return "", errNoService
	}
	return e.service.ServiceOpenCase(ctx, conversationID, runID, seq, title, description, priority)
}

func (e *PostgresEffects) ServiceClose(ctx context.Context, conversationID, runID uuid.UUID, seq int, resultCode, note string) (bool, error) {
	if e.service == nil {
		return false, errNoService
	}
	return e.service.ServiceClose(ctx, conversationID, runID, seq, resultCode, note)
}

func NewPostgresEffects(pool *pgxpool.Pool, sender SystemSender) *PostgresEffects {
	return &PostgresEffects{pool: pool, sender: sender}
}

func (e *PostgresEffects) q(ctx context.Context) platformdb.Querier {
	return platformdb.QuerierFromContext(ctx, e.pool)
}

func (e *PostgresEffects) SendText(ctx context.Context, conversationID uuid.UUID, text, key string) (ports.SendStatus, error) {
	if e.sender == nil {
		return "", errors.New("flows: no system sender configured")
	}
	st, err := e.sender.Send(ctx, conversationID, text, key)
	if err != nil {
		return "", err
	}
	switch st {
	case messagesapplication.SystemQueued:
		return ports.SendQueued, nil
	case messagesapplication.SystemReplayed:
		return ports.SendReplayed, nil
	case messagesapplication.SystemWindowClosed:
		return ports.SendWindowClosed, nil
	}
	return ports.SendNoChannel, nil
}

var _ ports.ChoiceSender = (*PostgresEffects)(nil)

// SendChoice sends a menu as buttons/list when the system sender can, else as the numbered text (same statuses).
func (e *PostgresEffects) SendChoice(ctx context.Context, conversationID uuid.UUID, text, question string, options []ports.ChoiceOption, key string) (ports.SendStatus, error) {
	cs, ok := e.sender.(interface {
		SendChoice(ctx context.Context, conversationID uuid.UUID, text, question string, options []messagesports.InteractiveOption, key string) (messagesapplication.SystemSendStatus, error)
	})
	if !ok {
		return e.SendText(ctx, conversationID, text, key)
	}
	opts := make([]messagesports.InteractiveOption, len(options))
	for i, o := range options {
		opts[i] = messagesports.InteractiveOption{ID: o.ID, Title: o.Title}
	}
	st, err := cs.SendChoice(ctx, conversationID, text, question, opts, key)
	if err != nil {
		return "", err
	}
	switch st {
	case messagesapplication.SystemQueued:
		return ports.SendQueued, nil
	case messagesapplication.SystemReplayed:
		return ports.SendReplayed, nil
	case messagesapplication.SystemWindowClosed:
		return ports.SendWindowClosed, nil
	}
	return ports.SendNoChannel, nil
}

func (e *PostgresEffects) CustomerCandidates(ctx context.Context, contactID uuid.UUID) ([]ports.CustomerCandidate, error) {
	tenantID, err := tenantOf(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := e.q(ctx).Query(ctx, `
		SELECT a.id, a.name
		FROM contact_account_links l
		JOIN customer_accounts a ON a.tenant_id = l.tenant_id AND a.id = l.account_id
		WHERE l.tenant_id = $1 AND l.contact_id = $2 AND l.status = 'active' AND a.status = 'active'
		ORDER BY l.is_primary DESC, lower(a.name), a.id`, tenantID, contactID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ports.CustomerCandidate
	for rows.Next() {
		var c ports.CustomerCandidate
		if err := rows.Scan(&c.AccountID, &c.Name); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ValidateCustomer succeeds only when the conversation's own contact has an ACTIVE link to that active account: a forged or
// stale id (another contact's company, another tenant's) matches nothing. It writes nothing; the engine records the choice on
// the run and the ticket carries it (a conversation has no company column: ADR-0017/0018).
func (e *PostgresEffects) ValidateCustomer(ctx context.Context, conversationID, accountID uuid.UUID) error {
	tenantID, err := tenantOf(ctx)
	if err != nil {
		return err
	}
	var ok bool
	err = e.q(ctx).QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM conversations c
		  JOIN contact_account_links l ON l.tenant_id = c.tenant_id AND l.contact_id = c.contact_id AND l.account_id = $3 AND l.status = 'active'
		  JOIN customer_accounts a ON a.tenant_id = l.tenant_id AND a.id = l.account_id AND a.status = 'active'
		  WHERE c.tenant_id = $1 AND c.id = $2)`, tenantID, conversationID, accountID).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("account %s is not an active company of this conversation's contact", accountID)
	}
	return nil
}

func (e *PostgresEffects) OpenTickets(ctx context.Context, f *ports.ConversationFacts) (ports.TicketSummary, error) {
	tenantID, err := tenantOf(ctx)
	if err != nil {
		return ports.TicketSummary{}, err
	}
	var sum ports.TicketSummary
	if f.ContactID == nil {
		return sum, nil
	}
	var first, subject, external *string
	err = e.q(ctx).QueryRow(ctx, `
		SELECT count(*), (array_agg(t.id::text ORDER BY t.created_at DESC))[1], (array_agg(t.subject ORDER BY t.created_at DESC))[1],
		       (array_agg(t.external_ticket_id ORDER BY t.created_at DESC))[1]
		FROM tickets t JOIN conversations c ON c.tenant_id = t.tenant_id AND c.id = t.conversation_id
		WHERE t.tenant_id = $1 AND c.contact_id = $2 AND t.status IN ('open','in_progress','waiting')
		  AND `+ticketdomain.RealTicketSQL("t")+`
		  AND ($3::uuid IS NULL OR t.customer_account_id = $3)`, tenantID, *f.ContactID, f.ActiveCustomerAccountID).Scan(&sum.Count, &first, &subject, &external)
	if err != nil {
		return sum, err
	}
	if first != nil {
		sum.FirstID = *first
	}
	sum.FirstSubject = ticketLabel(subject, external)
	return sum, nil
}

// ticketLabel is how a flow names a ticket to the customer and to the attendant. A ticket opened in the ERP/CRM from the inbox is
// real because it carries the ERP number, but its local subject can be empty; saying `"" ` to a customer is worse than the number.
func ticketLabel(subject, external *string) string {
	if subject != nil && strings.TrimSpace(*subject) != "" {
		return strings.TrimSpace(*subject)
	}
	if external != nil && strings.TrimSpace(*external) != "" {
		return "nº " + strings.TrimSpace(*external)
	}
	return "sem assunto registrado"
}

// EnsureTicket makes the conversation's ticket real. It is idempotent: the conversation has at most one active ticket
// (tickets_active_conversation_uq); a placeholder is adopted (subject/priority/company set), a ticket that is already real
// is left exactly as it is (a flow never overwrites an operator's or the ERP's ticket), and a missing one is created.
func (e *PostgresEffects) EnsureTicket(ctx context.Context, conversationID uuid.UUID, subject, priority string, customerAccountID *uuid.UUID) (uuid.UUID, bool, error) {
	tenantID, err := tenantOf(ctx)
	if err != nil {
		return uuid.Nil, false, err
	}
	q := e.q(ctx)
	var id uuid.UUID
	var cur string
	var external *string
	err = q.QueryRow(ctx, `SELECT id, subject, external_ticket_id FROM tickets
		WHERE tenant_id=$1 AND conversation_id=$2 AND status IN ('open','in_progress','waiting') AND NOT topic_scoped FOR UPDATE`, tenantID, conversationID).Scan(&id, &cur, &external)
	switch {
	case err == nil:
		if external != nil || strings.TrimSpace(cur) != "" {
			return id, false, nil
		}
		_, err = q.Exec(ctx, `UPDATE tickets SET subject=$3, priority=$4, updated_at=now(), customer_account_id = COALESCE(customer_account_id, $5)
			WHERE tenant_id=$1 AND id=$2`, tenantID, id, subject, priority, customerAccountID)
		return id, err == nil, err
	case !errors.Is(err, pgx.ErrNoRows):
		return uuid.Nil, false, err
	}
	id = uuid.New()
	_, err = q.Exec(ctx, `INSERT INTO tickets (id, tenant_id, conversation_id, subject, priority, customer_account_id)
		SELECT $1, c.tenant_id, c.id, $3, $4, $6 FROM conversations c WHERE c.tenant_id=$2 AND c.id=$5`,
		id, tenantID, subject, priority, conversationID, customerAccountID)
	if err != nil {
		return uuid.Nil, false, err
	}
	return id, true, nil
}

// assignQueueSQL mirrors the ingest's RouteNew (same columns, same round-robin job) but accepts an explicit queue. A NULL
// $3 means "the tenant's default queue, only when the conversation has none yet" so a handoff never reverts an earlier choice.
const assignQueueSQL = `
	WITH q AS (
	  SELECT id, mode FROM queues
	  WHERE tenant_id = $1 AND (($3::uuid IS NULL AND is_default) OR id = $3)
	  ORDER BY id LIMIT 1
	), routed AS (
	  UPDATE conversations c SET queue_id = q.id, updated_at = now(),
	    routing_retry_at = CASE WHEN q.mode IN ('round_robin','least_loaded') OR $6::boolean THEN now() + interval '90 seconds' ELSE NULL END
	  FROM q
	  WHERE c.tenant_id = $1 AND c.id = $2 AND ($3::uuid IS NOT NULL OR c.queue_id IS NULL)
	    AND c.internal_user_id IS NULL
	    AND c.control_kind IS NULL -- an external application's hold is not requeued by a flow (ADR-0048)
	  RETURNING c.id, q.mode
	), job AS (
	  INSERT INTO outbox_events (id, tenant_id, event_type, aggregate_type, aggregate_id, correlation_id, payload)
	  SELECT $4, $1, 'job.routing.assign.v1', 'conversation', id::text, $5, '{}'::jsonb FROM routed WHERE mode IN ('round_robin','least_loaded') OR $6::boolean
	  RETURNING id
	)
	SELECT count(*) FROM routed`

func (e *PostgresEffects) AssignQueue(ctx context.Context, conversationID uuid.UUID, queueID *uuid.UUID) error {
	tenantID, err := tenantOf(ctx)
	if err != nil {
		return err
	}
	var n int
	if err := e.q(ctx).QueryRow(ctx, assignQueueSQL, tenantID, conversationID, queueID, uuid.New(), uuid.New(), e.engineRouting).Scan(&n); err != nil {
		return err
	}
	if n == 0 && queueID != nil {
		var exists bool
		if err := e.q(ctx).QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM queues WHERE tenant_id = $1 AND id = $2)`, tenantID, *queueID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("queue %s does not exist in this tenant", *queueID)
		}
		return nil // the queue exists: the conversation is held by an external application, which a flow does not requeue
	}
	return nil // no default queue configured / queue already set: nothing to route, exactly like RouteNew
}

func (e *PostgresEffects) Handoff(ctx context.Context, conversationID uuid.UUID, queueID *uuid.UUID) error {
	if err := e.AssignQueue(ctx, conversationID, queueID); err != nil {
		return err
	}
	tenantID, err := tenantOf(ctx)
	if err != nil {
		return err
	}
	_, err = e.q(ctx).Exec(ctx, `UPDATE conversations SET automation_mode='waiting_human', updated_at=now() WHERE tenant_id=$1 AND id=$2 AND control_kind IS NULL`, tenantID, conversationID)
	return err
}
