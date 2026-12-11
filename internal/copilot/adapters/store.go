// Package adapters: PostgreSQL storage of the private Copilot session, the tool backend over OMNIRA's own data and the CRM browser, and the HTTP handler.
package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/omnira/omnira/internal/copilot/application"
	"github.com/omnira/omnira/internal/copilot/domain"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// Store implements application.Store. Every method opens its OWN short database session as the agent (RLS: the author's rows only), so nothing is held
// open while the model thinks.
type Store struct{ pool *pgxpool.Pool }

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

var _ application.Store = (*Store)(nil)

func (s *Store) as(ctx context.Context, user uuid.UUID, fn func(ctx context.Context, q platformdb.Querier) error) error {
	return inSession(ctx, s.pool, user, func(ctx context.Context) error {
		return fn(ctx, platformdb.QuerierFromContext(ctx, s.pool))
	})
}

func (s *Store) EnsureSession(ctx context.Context, tenantID, userID, conversationID uuid.UUID) (domain.Session, error) {
	sess := domain.Session{TenantID: tenantID, UserID: userID, ConversationID: conversationID}
	err := s.as(ctx, userID, func(ctx context.Context, q platformdb.Querier) error {
		return q.QueryRow(ctx, `INSERT INTO copilot_sessions (tenant_id, user_id, conversation_id) VALUES ($1,$2,$3)
			ON CONFLICT (tenant_id, user_id, conversation_id) DO UPDATE SET updated_at = now() RETURNING id`, tenantID, userID, conversationID).Scan(&sess.ID)
	})
	return sess, err
}

func scanMessage(row pgx.Row) (domain.Message, error) {
	var m domain.Message
	var role, unc string
	var company *string
	var src, blk []byte
	if err := row.Scan(&m.ID, &role, &m.Text, &src, &unc, &company, &m.CreatedAt, &blk); err != nil {
		return m, err
	}
	m.Role, m.Uncertainty = domain.Role(role), domain.Uncertainty(unc)
	if company != nil {
		m.CompanyID = *company
	}
	if err := json.Unmarshal(src, &m.Sources); err != nil || m.Sources == nil {
		m.Sources = []domain.Source{}
	}
	var blocks []domain.Block
	_ = json.Unmarshal(blk, &blocks)
	m.Blocks = domain.CleanBlocks(blocks) // what was stored is validated again on the way out
	return m, nil
}

const msgCols = `id, role, text, sources, uncertainty, company_id, created_at, blocks`

func (s *Store) History(ctx context.Context, sess domain.Session, companyID string, limit int) ([]domain.Message, error) {
	var out []domain.Message
	err := s.as(ctx, sess.UserID, func(ctx context.Context, q platformdb.Querier) error {
		rows, err := q.Query(ctx, `SELECT `+msgCols+` FROM copilot_messages WHERE tenant_id=$1 AND session_id=$2 AND COALESCE(company_id,'')=$3
			ORDER BY created_at DESC, id DESC LIMIT $4`, sess.TenantID, sess.ID, companyID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			m, err := scanMessage(rows)
			if err != nil {
				return err
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, err
}

func scanProposal(row pgx.Row) (domain.Proposal, error) {
	var p domain.Proposal
	var kind, state string
	var company, vis *string
	var payload []byte
	if err := row.Scan(&p.ID, &kind, &state, &company, &p.Summary, &payload, &p.PayloadHash, &vis, &p.Error, &p.ExpiresAt, &p.CreatedAt); err != nil {
		return p, err
	}
	p.Kind, p.State, p.Payload = domain.ProposalKind(kind), domain.ProposalState(state), json.RawMessage(payload)
	p.ErrorCode, p.Error = domain.SplitFailure(p.Error)
	if company != nil {
		p.CompanyID = *company
	}
	if vis != nil {
		p.Visibility = *vis
	}
	return p, nil
}

const propCols = `id, kind, state, company_id, summary, payload, payload_hash, visibility, error, expires_at, created_at`

func (s *Store) Answered(ctx context.Context, sess domain.Session, requestID string) (*domain.Message, []domain.Proposal, error) {
	var m *domain.Message
	var props []domain.Proposal
	err := s.as(ctx, sess.UserID, func(ctx context.Context, q platformdb.Querier) error {
		got, err := scanMessage(q.QueryRow(ctx, `SELECT `+msgCols+` FROM copilot_messages WHERE tenant_id=$1 AND session_id=$2 AND client_request_id=$3 AND role='assistant'`, sess.TenantID, sess.ID, requestID))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		m = &got
		props, err = proposalsOfMessage(ctx, q, sess, got.ID)
		return err
	})
	return m, props, err
}

func proposalsOfMessage(ctx context.Context, q platformdb.Querier, sess domain.Session, messageID uuid.UUID) ([]domain.Proposal, error) {
	rows, err := q.Query(ctx, `SELECT `+propCols+` FROM copilot_proposals WHERE tenant_id=$1 AND session_id=$2 AND message_id=$3 ORDER BY created_at, id`, sess.TenantID, sess.ID, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Proposal
	for rows.Next() {
		p, err := scanProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (s *Store) SaveExchange(ctx context.Context, sess domain.Session, requestID, companyID, question string, answer domain.Message, proposals []application.NewProposal) (domain.Message, []domain.Proposal, error) {
	var saved domain.Message
	var props []domain.Proposal
	err := s.as(ctx, sess.UserID, func(ctx context.Context, q platformdb.Querier) error {
		// the last access check IS this transaction: nothing of a question whose person lost the assistant or the conversation is written (Codex review of the revocation fix)
		if err := accessStillHeld(ctx, q, sess.TenantID, sess.UserID, sess.ConversationID); err != nil {
			return err
		}
		if _, err := q.Exec(ctx, `INSERT INTO copilot_messages (tenant_id, user_id, session_id, role, text, client_request_id, company_id) VALUES ($1,$2,$3,'user',$4,$5,$6)
			ON CONFLICT DO NOTHING`, sess.TenantID, sess.UserID, sess.ID, question, requestID, nullIfEmpty(companyID)); err != nil {
			return err
		}
		src, _ := json.Marshal(answer.Sources)
		blk, _ := json.Marshal(domain.CleanBlocks(answer.Blocks))
		got, err := scanMessage(q.QueryRow(ctx, `INSERT INTO copilot_messages (tenant_id, user_id, session_id, role, text, sources, uncertainty, client_request_id, company_id, blocks)
			VALUES ($1,$2,$3,'assistant',$4,$5,$6,$7,$8,$9) ON CONFLICT DO NOTHING RETURNING `+msgCols,
			sess.TenantID, sess.UserID, sess.ID, answer.Text, src, string(answer.Uncertainty), requestID, nullIfEmpty(companyID), blk))
		if errors.Is(err, pgx.ErrNoRows) {
			// a concurrent retry of the same request already stored the answer: return that one
			saved, err = scanMessage(q.QueryRow(ctx, `SELECT `+msgCols+` FROM copilot_messages WHERE tenant_id=$1 AND session_id=$2 AND client_request_id=$3 AND role='assistant'`, sess.TenantID, sess.ID, requestID))
			if err != nil {
				return err
			}
			props, err = proposalsOfMessage(ctx, q, sess, saved.ID)
			return err
		}
		if err != nil {
			return err
		}
		saved = got
		for _, p := range proposals {
			hash, err := domain.Hash(p.Kind, p.CompanyID, p.Visibility, p.Payload)
			if err != nil {
				return err
			}
			dp, err := scanProposal(q.QueryRow(ctx, `INSERT INTO copilot_proposals (tenant_id, user_id, session_id, message_id, kind, company_id, summary, payload, payload_hash, visibility, expires_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) RETURNING `+propCols,
				sess.TenantID, sess.UserID, sess.ID, saved.ID, string(p.Kind), nullIfEmpty(p.CompanyID), p.Summary, []byte(p.Payload), hash, nullIfEmpty(p.Visibility), time.Now().Add(domain.ProposalTTL)))
			if err != nil {
				return err
			}
			props = append(props, dp)
		}
		_, err = q.Exec(ctx, `UPDATE copilot_sessions SET updated_at = now(), company_id = $3 WHERE tenant_id=$1 AND id=$2`, sess.TenantID, sess.ID, nullIfEmpty(companyID))
		return err
	})
	return saved, props, err
}

func (s *Store) Snapshot(ctx context.Context, sess domain.Session, limit int) ([]domain.Message, []domain.Proposal, error) {
	var msgs []domain.Message
	var props []domain.Proposal
	err := s.as(ctx, sess.UserID, func(ctx context.Context, q platformdb.Querier) error {
		rows, err := q.Query(ctx, `SELECT `+msgCols+` FROM copilot_messages WHERE tenant_id=$1 AND session_id=$2 ORDER BY created_at DESC, id DESC LIMIT $3`, sess.TenantID, sess.ID, limit)
		if err != nil {
			return err
		}
		for rows.Next() {
			m, err := scanMessage(rows)
			if err != nil {
				rows.Close()
				return err
			}
			msgs = append(msgs, m)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		prows, err := q.Query(ctx, `SELECT `+propCols+` FROM copilot_proposals WHERE tenant_id=$1 AND session_id=$2 AND state IN ('proposed','executing','uncertain','failed','done') ORDER BY created_at DESC LIMIT 20`, sess.TenantID, sess.ID)
		if err != nil {
			return err
		}
		defer prows.Close()
		for prows.Next() {
			p, err := scanProposal(prows)
			if err != nil {
				return err
			}
			props = append(props, p)
		}
		return prows.Err()
	})
	for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
		msgs[i], msgs[j] = msgs[j], msgs[i]
	}
	return msgs, props, err
}

func (s *Store) Clear(ctx context.Context, sess domain.Session) error {
	return s.as(ctx, sess.UserID, func(ctx context.Context, q platformdb.Querier) error {
		if _, err := q.Exec(ctx, `DELETE FROM copilot_proposals WHERE tenant_id=$1 AND session_id=$2 AND state NOT IN ('executing','uncertain')`, sess.TenantID, sess.ID); err != nil {
			return err
		}
		_, err := q.Exec(ctx, `DELETE FROM copilot_messages WHERE tenant_id=$1 AND session_id=$2`, sess.TenantID, sess.ID)
		return err
	})
}

func (s *Store) BeginExecution(ctx context.Context, sess domain.Session, id uuid.UUID, payloadHash string) (bool, error) {
	var ok bool
	err := s.as(ctx, sess.UserID, func(ctx context.Context, q platformdb.Querier) error {
		ct, err := q.Exec(ctx, `UPDATE copilot_proposals SET state='executing', decided_at=now() WHERE tenant_id=$1 AND session_id=$2 AND id=$3 AND state='proposed' AND payload_hash=$4`,
			sess.TenantID, sess.ID, id, payloadHash)
		if err != nil {
			return err
		}
		ok = ct.RowsAffected() == 1
		return nil
	})
	return ok, err
}

func (s *Store) GetProposal(ctx context.Context, sess domain.Session, id uuid.UUID) (*domain.Proposal, error) {
	var out *domain.Proposal
	err := s.as(ctx, sess.UserID, func(ctx context.Context, q platformdb.Querier) error {
		p, err := scanProposal(q.QueryRow(ctx, `SELECT `+propCols+` FROM copilot_proposals WHERE tenant_id=$1 AND session_id=$2 AND id=$3`, sess.TenantID, sess.ID, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		out = &p
		return nil
	})
	return out, err
}

func (s *Store) Transition(ctx context.Context, sess domain.Session, id uuid.UUID, from, to domain.ProposalState, edit *application.Edit, result json.RawMessage, errText string) (bool, error) {
	var ok bool
	err := s.as(ctx, sess.UserID, func(ctx context.Context, q platformdb.Querier) error {
		var tag int64
		if edit != nil {
			ct, err := q.Exec(ctx, `UPDATE copilot_proposals SET payload=$5, payload_hash=$6, visibility=$7, summary=$8 WHERE tenant_id=$1 AND session_id=$2 AND id=$3 AND state=$4`,
				sess.TenantID, sess.ID, id, string(from), []byte(edit.Payload), edit.PayloadHash, nullIfEmpty(edit.Visibility), edit.Summary)
			if err != nil {
				return err
			}
			tag = ct.RowsAffected()
		} else {
			var res any
			if len(result) > 0 {
				res = []byte(result)
			}
			ct, err := q.Exec(ctx, `UPDATE copilot_proposals SET state=$5, error=$6, result=$7,
					decided_at = CASE WHEN $5 IN ('executing','cancelled','expired') THEN now() ELSE decided_at END,
					executed_at = CASE WHEN $5 IN ('done','uncertain','failed') THEN now() ELSE executed_at END
				WHERE tenant_id=$1 AND session_id=$2 AND id=$3 AND state=$4`, sess.TenantID, sess.ID, id, string(from), string(to), errText, res)
			if err != nil {
				return err
			}
			tag = ct.RowsAffected()
		}
		ok = tag == 1
		return nil
	})
	return ok, err
}
