package adapters

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	groupaidomain "github.com/omnira/omnira/internal/groupai/domain"
	"github.com/omnira/omnira/internal/grouptriage/application"
	"github.com/omnira/omnira/internal/grouptriage/domain"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

var _ application.CopilotStore = (*Store)(nil)

// CopilotEnabled reads group_copilot_subjects through group_ops_flag (member, delegate or Hub reach alike).
func (s *Store) CopilotEnabled(ctx context.Context, tenant uuid.UUID) (bool, error) {
	var on bool
	err := s.q(ctx).QueryRow(ctx, `SELECT group_ops_flag($1,'group_copilot_subjects')`, tenant).Scan(&on)
	return on, err
}

const suggestionColumns = `id, conversation_id, kind, status, service_case_id, external_ticket_id, title, body, evidence_message_ids, confidence, watermark_message_id, based_on_state_hash,
	prompt_version, superseded_reason, decided_by, decided_at, decision_reason, accepted_ref, version, created_at, updated_at`

func scanSuggestion(row pgx.Row) (*domain.Suggestion, error) {
	var g domain.Suggestion
	var ref []byte
	if err := row.Scan(&g.ID, &g.ConversationID, &g.Kind, &g.Status, &g.ServiceCaseID, &g.ExternalTicketID, &g.Title, &g.Text, &g.EvidenceMessageIDs, &g.Confidence, &g.WatermarkMessageID,
		&g.BasedOnStateHash, &g.PromptVersion, &g.SupersededReason, &g.DecidedByUserID, &g.DecidedAt, &g.DecisionReason, &ref, &g.Version, &g.CreatedAt, &g.UpdatedAt); err != nil {
		return nil, err
	}
	if len(ref) > 0 {
		_ = json.Unmarshal(ref, &g.AcceptedRef)
	}
	return &g, nil
}

// ListSuggestions: newest first, at most 100; status "all" = every state.
func (s *Store) ListSuggestions(ctx context.Context, tenant, conversation uuid.UUID, status string) ([]*domain.Suggestion, error) {
	rows, err := s.q(ctx).Query(ctx, `SELECT `+suggestionColumns+` FROM group_copilot_suggestions
		WHERE tenant_id = $1 AND conversation_id = $2 AND ($3 = 'all' OR status = $3) ORDER BY created_at DESC, id DESC LIMIT 100`, tenant, conversation, status)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	out := []*domain.Suggestion{}
	for rows.Next() {
		g, err := scanSuggestion(rows)
		if err != nil {
			return nil, mapErr(err)
		}
		out = append(out, g)
	}
	return out, mapErr(rows.Err())
}

func (s *Store) GetSuggestion(ctx context.Context, tenant, conversation, id uuid.UUID, forUpdate bool) (*domain.Suggestion, error) {
	q := `SELECT ` + suggestionColumns + ` FROM group_copilot_suggestions WHERE tenant_id = $1 AND conversation_id = $2 AND id = $3`
	if forUpdate {
		q += ` FOR UPDATE`
	}
	g, err := scanSuggestion(s.q(ctx).QueryRow(ctx, q, tenant, conversation, id))
	return g, mapErr(err)
}

// CurrentStateHash recomputes the hash the copilot stored, from the rows the CALLER sees (the same rows the model's run saw as the system).
func (s *Store) CurrentStateHash(ctx context.Context, tenant, conversation uuid.UUID, g *domain.Suggestion) (string, error) {
	q := s.q(ctx)
	snap := groupaidomain.StateSnapshot{Cases: map[uuid.UUID]string{}, Messages: map[uuid.UUID]string{}}
	if g.ServiceCaseID != nil {
		var status string
		var reopen, evidence int
		err := q.QueryRow(ctx, `SELECT c.status, c.reopen_count, (SELECT count(*) FROM service_case_message_links l WHERE l.tenant_id = c.tenant_id AND l.service_case_id = c.id)
			FROM service_cases c WHERE c.tenant_id = $1 AND c.id = $2`, tenant, *g.ServiceCaseID).Scan(&status, &reopen, &evidence)
		switch {
		case err == nil:
			snap.Cases[*g.ServiceCaseID] = groupaidomain.CaseState(status, reopen, evidence)
		case errors.Is(err, pgx.ErrNoRows): // gone for the caller: the hash says "gone"
		default:
			return "", mapErr(err)
		}
	}
	rows, err := q.Query(ctx, `
		SELECT m.id,
		  COALESCE((SELECT array_agg(l.service_case_id::text) FROM service_case_message_links l WHERE l.tenant_id = m.tenant_id AND l.message_id = m.id), '{}'),
		  COALESCE((SELECT array_agg(o.status) FROM group_reply_obligations o WHERE o.tenant_id = m.tenant_id AND o.origin_message_id = m.id), '{}')
		FROM messages m WHERE m.tenant_id = $1 AND m.conversation_id = $2 AND m.id = ANY($3)`, tenant, conversation, g.EvidenceMessageIDs)
	if err != nil {
		return "", mapErr(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var links, obl []string
		if err := rows.Scan(&id, &links, &obl); err != nil {
			return "", mapErr(err)
		}
		snap.Messages[id] = groupaidomain.MessageState(links, obl)
	}
	if err := rows.Err(); err != nil {
		return "", mapErr(err)
	}
	return snap.HashFor(groupaidomain.Suggestion{Kind: groupaidomain.SuggestionKind(g.Kind), CaseID: g.ServiceCaseID, Evidence: g.EvidenceMessageIDs}), nil
}

// Decide moves a PROPOSED suggestion (zero rows: it is not visible, or it is not proposed any more).
func (s *Store) Decide(ctx context.Context, tenant, conversation, id uuid.UUID, to string, reason *string, ref map[string]any, supersededReason string) (*domain.Suggestion, error) {
	var refJSON []byte
	if ref != nil {
		refJSON, _ = json.Marshal(ref)
	}
	g, err := scanSuggestion(s.q(ctx).QueryRow(ctx, `
		UPDATE group_copilot_suggestions SET status = $4, decision_reason = $5, accepted_ref = $6::jsonb, superseded_reason = NULLIF($7, '')
		WHERE tenant_id = $1 AND conversation_id = $2 AND id = $3 AND status = 'proposed'
		RETURNING `+suggestionColumns, tenant, conversation, id, to, reason, refJSON, supersededReason))
	if err == nil {
		return g, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, mapErr(err)
	}
	if _, gerr := s.GetSuggestion(ctx, tenant, conversation, id, false); gerr != nil {
		return nil, gerr
	}
	return nil, domain.ErrInvalidState
}

// ConversationSession: the active service session of the conversation, else the latest one.
func (s *Store) ConversationSession(ctx context.Context, tenant, conversation uuid.UUID) (*uuid.UUID, error) {
	var id uuid.UUID
	err := s.q(ctx).QueryRow(ctx, `SELECT id FROM service_sessions WHERE tenant_id = $1 AND conversation_id = $2
		ORDER BY (status IN ('open', 'in_progress', 'waiting')) DESC, opened_at DESC, id DESC LIMIT 1`, tenant, conversation).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, mapErr(err)
	}
	return &id, nil
}

// Atomic runs fn in a SAVEPOINT of the request transaction: a refusal half way leaves nothing behind and keeps the transaction usable for the answer.
func (s *Store) Atomic(ctx context.Context, fn func(ctx context.Context) error) error {
	return platformdb.WithSavepoint(ctx, s.pool, fn)
}
