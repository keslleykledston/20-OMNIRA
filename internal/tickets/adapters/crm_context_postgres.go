package adapters

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/tickets/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
)

var (
	_ ports.StatusPollStore     = (*LocalTicketStore)(nil)
	_ ports.CRMContextStore     = (*LocalTicketStore)(nil)
	_ ports.StatusEventRecorder = (*LocalTicketStore)(nil)
)

// pollLease is how long a claimed ticket is kept away from other poller instances. A claim that is never finished (the instance died) is due again
// when the lease runs out; a finished read clears it (TouchSynced) and a failed one replaces it with the backoff (MarkPollFailed / BackOffTickets).
const pollLease = 10 * time.Minute

// DueLinkedTickets runs in a PLATFORM session (it lists every tenant): ids only, nothing else leaves this query. It also CLAIMS what it returns:
// the rows are chosen FOR UPDATE SKIP LOCKED and their next attempt is pushed pollLease ahead in the same statement, so two instances of the poller
// (two workers, an overlapping restart) never get the same ticket: each ticket is read once and records one status event.
func (s *LocalTicketStore) DueLinkedTickets(ctx context.Context, closedCodes []string, minAge time.Duration, limit int) ([]ports.DueLinkedTicket, error) {
	rows, err := platformdb.QuerierFromContext(ctx, s.pool).Query(ctx, `
		WITH due AS (
		  SELECT id FROM tickets
		  WHERE external_ticket_id IS NOT NULL AND provider IS NOT NULL
		    AND status IN ('open', 'in_progress', 'waiting')
		    AND NOT (COALESCE(external_status, '') = ANY($1))
		    AND (last_synced_at IS NULL OR last_synced_at < now() - make_interval(secs => $2))
		    AND (external_poll_next_at IS NULL OR external_poll_next_at <= now())
		  ORDER BY COALESCE(external_poll_next_at, last_synced_at) NULLS FIRST, id LIMIT $3
		  FOR UPDATE SKIP LOCKED)
		UPDATE tickets t SET external_poll_next_at = now() + make_interval(secs => $4)
		FROM due WHERE t.id = due.id
		RETURNING t.tenant_id, t.id`, closedCodes, minAge.Seconds(), limit, pollLease.Seconds())
	if err != nil {
		return nil, fmt.Errorf("tickets: due linked tickets: %w", err)
	}
	defer rows.Close()
	var out []ports.DueLinkedTicket
	for rows.Next() {
		var d ports.DueLinkedTicket
		if err := rows.Scan(&d.TenantID, &d.TicketID); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *LocalTicketStore) GetLinkedTicket(ctx context.Context, ticketID uuid.UUID) (*domain.Ticket, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return nil, err
	}
	return scanLocalTicket(platformdb.QuerierFromContext(ctx, s.pool).QueryRow(ctx,
		`SELECT `+caseTicketColumns+` FROM tickets WHERE tenant_id = $1 AND id = $2`, tenantID, ticketID))
}

func (s *LocalTicketStore) TouchSynced(ctx context.Context, ticketID uuid.UUID, at time.Time) error {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return err
	}
	_, err = platformdb.QuerierFromContext(ctx, s.pool).Exec(ctx,
		`UPDATE tickets SET last_synced_at = $3, sync_status = 'synced', external_poll_failures = 0, external_poll_next_at = NULL
		 WHERE tenant_id = $1 AND id = $2 AND external_ticket_id IS NOT NULL`, tenantID, ticketID, at)
	return err
}

// BackOffTickets implements ports.StatusPollStore in the platform session (the tenant's own session could not be opened): the same backoff as
// MarkPollFailed, for the given tickets of that tenant only.
func (s *LocalTicketStore) BackOffTickets(ctx context.Context, tenantID uuid.UUID, ticketIDs []uuid.UUID, at time.Time) error {
	_, err := platformdb.QuerierFromContext(ctx, s.pool).Exec(ctx, `
		UPDATE tickets SET external_poll_failures = external_poll_failures + 1,
		       external_poll_next_at = $3::timestamptz + LEAST(interval '6 hours', interval '5 minutes' * power(2, LEAST(external_poll_failures, 10)))
		 WHERE tenant_id = $1 AND id = ANY($2) AND external_ticket_id IS NOT NULL`, tenantID, ticketIDs, at)
	return err
}

// MarkPollFailed implements ports.StatusPollStore: exponential backoff per ticket (5 min x 2^failures, capped at 6 h).
func (s *LocalTicketStore) MarkPollFailed(ctx context.Context, ticketID uuid.UUID, at time.Time) error {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return err
	}
	_, err = platformdb.QuerierFromContext(ctx, s.pool).Exec(ctx, `
		UPDATE tickets SET external_poll_failures = external_poll_failures + 1,
		       external_poll_next_at = $3::timestamptz + LEAST(interval '6 hours', interval '5 minutes' * power(2, LEAST(external_poll_failures, 10)))
		 WHERE tenant_id = $1 AND id = $2 AND external_ticket_id IS NOT NULL`, tenantID, ticketID, at)
	return err
}

// RecordExternalStatusChange appends to ticket_external_status_events (000233).
func (s *LocalTicketStore) RecordExternalStatusChange(ctx context.Context, t *domain.Ticket, toStatus, toLabel, source string, at time.Time) error {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return err
	}
	if t == nil || t.Provider == nil || t.ExternalTicketID == nil || toStatus == "" {
		return nil
	}
	var label *string
	if toLabel != "" {
		label = &toLabel
	}
	// The same move seen by two readers (the poller and an agent's refresh, a retried write) is one event: the newest event of the ticket already says
	// "to toStatus" (a real reopening and resolving again records the moves in between, so it is never swallowed).
	_, err = platformdb.QuerierFromContext(ctx, s.pool).Exec(ctx, `
		INSERT INTO ticket_external_status_events (tenant_id, ticket_id, conversation_id, provider, external_ticket_id, from_status, to_status, to_status_label, source, observed_at)
		SELECT $1::uuid, $2::uuid, $3::uuid, $4::text, $5::text, $6::text, $7::text, $8::text, $9::text, $10::timestamptz
		WHERE COALESCE((SELECT to_status FROM ticket_external_status_events WHERE tenant_id = $1 AND ticket_id = $2 ORDER BY observed_at DESC, id DESC LIMIT 1), '') <> $7::text`,
		tenantID, t.ID, t.ConversationID, *t.Provider, *t.ExternalTicketID, t.ExternalStatus, toStatus, label, source, at)
	if err != nil {
		return fmt.Errorf("tickets: record status change: %w", err)
	}
	return nil
}

// CompanyCandidates: the provider companies tied to the conversation on this connection. A group: its company and additional companies
// (ADR-0059); a private conversation: the ACTIVE company links of its contact (ADR-0018). Never derived from a phone number.
func (s *LocalTicketStore) CompanyCandidates(ctx context.Context, conversationID, connectionID uuid.UUID) ([]ports.CompanyCandidate, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := platformdb.QuerierFromContext(ctx, s.pool).Query(ctx, `
		WITH c AS (SELECT tenant_id, id, contact_id, wa_group_id, conversation_kind FROM conversations WHERE tenant_id = $1 AND id = $2),
		acc AS (
		  SELECT w.account_id, true AS is_primary, 'group' AS src FROM c JOIN wa_groups w ON w.tenant_id = c.tenant_id AND w.id = c.wa_group_id
		   WHERE c.conversation_kind = 'group' AND w.account_id IS NOT NULL
		  UNION
		  SELECT a.account_id, false, 'group' FROM c JOIN wa_group_additional_accounts a ON a.tenant_id = c.tenant_id AND a.group_id = c.wa_group_id
		   WHERE c.conversation_kind = 'group'
		  UNION
		  SELECT l.account_id, l.is_primary, 'contact' FROM c JOIN contact_account_links l ON l.tenant_id = c.tenant_id AND l.contact_id = c.contact_id
		   WHERE c.conversation_kind <> 'group' AND l.status = 'active')
		SELECT DISTINCT ON (x.external_company_id) x.external_company_id, acc.account_id::text, acc.is_primary, acc.src
		FROM acc JOIN account_external_links x ON x.tenant_id = $1 AND x.account_id = acc.account_id
		WHERE x.connection_id = $3 AND x.status = 'active'
		ORDER BY x.external_company_id, acc.is_primary DESC`, tenantID, conversationID, connectionID)
	if err != nil {
		return nil, fmt.Errorf("tickets: company candidates: %w", err)
	}
	defer rows.Close()
	var out []ports.CompanyCandidate
	for rows.Next() {
		var c ports.CompanyCandidate
		if err := rows.Scan(&c.ExternalID, &c.AccountID, &c.Primary, &c.Source); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ConversationTickets: the conversation's tickets (its own and one per demand) with who opened each, newest first.
func (s *LocalTicketStore) ConversationTickets(ctx context.Context, conversationID uuid.UUID, limit int) ([]ports.LinkedTicket, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := platformdb.QuerierFromContext(ctx, s.pool).Query(ctx, `
		WITH t AS (
			SELECT `+caseTicketColumns+`, service_case_id,
			       (SELECT a.actor_user_id FROM ticket_external_create_attempts a
			         WHERE a.tenant_id = tickets.tenant_id AND a.conversation_id = tickets.conversation_id AND a.local_ticket_id = tickets.id
			           AND a.state = 'confirmed_success' ORDER BY a.created_at, a.id LIMIT 1) AS opened_by
			FROM tickets WHERE tenant_id = $1 AND conversation_id = $2 ORDER BY created_at DESC, id DESC LIMIT $3)
		SELECT t.*, COALESCE(NULLIF(btrim(u.display_name), ''), tenant_peer_name($1, t.opened_by), '') FROM t LEFT JOIN users u ON u.id = t.opened_by
		ORDER BY t.created_at DESC, t.id DESC`, tenantID, conversationID, limit)
	if err != nil {
		return nil, fmt.Errorf("tickets: conversation tickets: %w", err)
	}
	defer rows.Close()
	var out []ports.LinkedTicket
	for rows.Next() {
		var l ports.LinkedTicket
		t := &l.Ticket
		if err := rows.Scan(&t.ID, &t.TenantID, &t.ConversationID, &t.Status, &t.Priority, &t.Subject, &t.AssignedTo, &t.CreatedAt, &t.UpdatedAt,
			&t.ResolvedAt, &t.ClosedAt, &t.Provider, &t.ExternalTicketID, &t.ExternalStatus, &t.ExternalStatusLabel, &t.SyncStatus, &t.LastSyncedAt, &l.ServiceCaseID,
			&l.OpenedBy, &l.OpenedByName); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
