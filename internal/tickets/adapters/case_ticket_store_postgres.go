package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/tickets/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
)

var (
	_ ports.CaseTicketStore          = (*LocalTicketStore)(nil)
	_ ports.CaseTicketFinder         = (*LocalTicketStore)(nil)
	_ ports.ConversationCompanyScope = (*LocalTicketStore)(nil)
)

const caseTicketColumns = `id, tenant_id, conversation_id, status, priority, subject, assigned_to, created_at, updated_at,
		       resolved_at, closed_at, provider, external_ticket_id, external_status, external_status_label,
		       sync_status, last_synced_at`

func scanLocalTicket(row pgx.Row) (*domain.Ticket, error) {
	t := &domain.Ticket{}
	err := row.Scan(&t.ID, &t.TenantID, &t.ConversationID, &t.Status, &t.Priority, &t.Subject, &t.AssignedTo, &t.CreatedAt, &t.UpdatedAt,
		&t.ResolvedAt, &t.ClosedAt, &t.Provider, &t.ExternalTicketID, &t.ExternalStatus, &t.ExternalStatusLabel, &t.SyncStatus, &t.LastSyncedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return t, err
}

// caseLinked: the case belongs to a session of this conversation (case_in_conversation, 000233), evaluated with the caller's own RLS.
func caseLinked(ctx context.Context, q platformdb.Querier, tenantID, caseID, conversationID uuid.UUID) error {
	var linked bool
	if err := q.QueryRow(ctx, `SELECT case_in_conversation($1, $2, $3)`, tenantID, caseID, conversationID).Scan(&linked); err != nil {
		return fmt.Errorf("tickets: check case of conversation: %w", err)
	}
	if !linked {
		return ports.ErrCaseNotInConversation
	}
	return nil
}

// FindActiveByCase implements ports.CaseTicketFinder: a read, with the same proof of the link as EnsureCaseTicket.
func (s *LocalTicketStore) FindActiveByCase(ctx context.Context, conversationID, caseID uuid.UUID) (*domain.Ticket, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return nil, err
	}
	q := platformdb.QuerierFromContext(ctx, s.pool)
	if err := caseLinked(ctx, q, tenantID, caseID, conversationID); err != nil {
		return nil, err
	}
	t, err := scanLocalTicket(q.QueryRow(ctx, `SELECT `+caseTicketColumns+` FROM tickets
		WHERE tenant_id = $1 AND service_case_id = $2 AND status IN ('open', 'in_progress', 'waiting')`, tenantID, caseID))
	if err != nil {
		return nil, fmt.Errorf("tickets: ticket of the case: %w", err)
	}
	if t != nil && t.ConversationID != conversationID {
		return nil, ports.ErrCaseNotInConversation
	}
	return t, nil
}

// EnsureCaseTicket implements ports.CaseTicketStore. The case must be linked to a session of this conversation (case_in_conversation, 000233,
// evaluated with the caller's own RLS); the insert is idempotent on the per-case unique index, so two concurrent calls end on the same row.
// A Hub delegate inserts through the narrow tickets_insert_case_delegated policy, which re-checks the same link in the database.
func (s *LocalTicketStore) EnsureCaseTicket(ctx context.Context, conversationID, caseID uuid.UUID, subject string) (*domain.Ticket, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return nil, err
	}
	q := platformdb.QuerierFromContext(ctx, s.pool)
	if err := caseLinked(ctx, q, tenantID, caseID, conversationID); err != nil {
		return nil, err
	}
	find := func() (*domain.Ticket, error) {
		return scanLocalTicket(q.QueryRow(ctx, `SELECT `+caseTicketColumns+` FROM tickets WHERE tenant_id = $1 AND service_case_id = $2`, tenantID, caseID))
	}
	t, err := find()
	if err != nil || t != nil {
		if t != nil && t.ConversationID != conversationID {
			return nil, ports.ErrCaseNotInConversation
		}
		return t, err
	}
	if len([]rune(subject)) > 200 {
		subject = string([]rune(subject)[:200])
	}
	if _, err := q.Exec(ctx, `
		INSERT INTO tickets (id, tenant_id, conversation_id, status, priority, subject, topic_scoped, service_case_id)
		VALUES ($1, $2, $3, 'open', 'medium', $4, true, $5)
		ON CONFLICT (tenant_id, service_case_id) WHERE service_case_id IS NOT NULL DO NOTHING`,
		uuid.New(), tenantID, conversationID, subject, caseID); err != nil {
		return nil, fmt.Errorf("tickets: create the demand's ticket: %w", err)
	}
	t, err = find()
	if err == nil && t == nil {
		return nil, errors.New("tickets: the demand's ticket is not visible after creating it")
	}
	if t != nil && t.ConversationID != conversationID {
		return nil, ports.ErrCaseNotInConversation
	}
	return t, err
}

// LinkedCompanies implements ports.ConversationCompanyScope for a GROUP conversation: the provider ids, on this connection, of the group's company
// and its additional companies (ADR-0059). A private conversation is not tied here (nil, false): its company is chosen and validated as before.
// What the caller cannot read under RLS (a delegate does not see additional accounts) is simply absent, which can only narrow the set.
func (s *LocalTicketStore) LinkedCompanies(ctx context.Context, conversationID, connectionID uuid.UUID) ([]string, bool, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return nil, false, err
	}
	q := platformdb.QuerierFromContext(ctx, s.pool)
	rows, err := q.Query(ctx, `
		WITH g AS (
		  SELECT w.tenant_id, w.id, w.account_id FROM conversations c
		  JOIN wa_groups w ON w.tenant_id = c.tenant_id AND w.id = c.wa_group_id
		  WHERE c.tenant_id = $1 AND c.id = $2 AND c.conversation_kind = 'group'),
		acc AS (
		  SELECT g.tenant_id, g.account_id FROM g WHERE g.account_id IS NOT NULL
		  UNION
		  SELECT a.tenant_id, a.account_id FROM g JOIN wa_group_additional_accounts a ON a.tenant_id = g.tenant_id AND a.group_id = g.id)
		SELECT NULL::text FROM acc
		UNION ALL
		SELECT l.external_company_id FROM acc
		JOIN account_external_links l ON l.tenant_id = acc.tenant_id AND l.account_id = acc.account_id
		WHERE l.connection_id = $3 AND l.status = 'active'`, tenantID, conversationID, connectionID)
	if err != nil {
		return nil, false, fmt.Errorf("tickets: companies of the group: %w", err)
	}
	defer rows.Close()
	var out []string
	has := false
	for rows.Next() {
		var id *string
		if err := rows.Scan(&id); err != nil {
			return nil, false, err
		}
		has = true
		if id != nil {
			out = append(out, *id)
		}
	}
	return out, has, rows.Err()
}
