package adapters

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/omnira/omnira/internal/copilot/application"
	mediaports "github.com/omnira/omnira/internal/media/ports"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
)

// Backend implements application.Backend: what the assistant may read, ALWAYS inside a short database session as the agent (RLS applies: a revoked
// membership or a conversation outside the agent's scope reads nothing) and always filtered by the tenant and conversation the SERVER fixed in Env.
type Backend struct {
	pool   *pgxpool.Pool
	browse *ticketsapplication.CRMBrowseService
	media  mediaports.MediaReader
}

func NewBackend(pool *pgxpool.Pool, browse *ticketsapplication.CRMBrowseService) *Backend {
	return &Backend{pool: pool, browse: browse}
}

// WithMediaReader lets the assistant look at the files of the conversation on demand (CP.04). Without it inspect_media answers "not available".
func (b *Backend) WithMediaReader(r mediaports.MediaReader) *Backend {
	b.media = r
	return b
}

var _ application.Backend = (*Backend)(nil)

func (b *Backend) as(ctx context.Context, env application.Env, fn func(ctx context.Context, q platformdb.Querier) error) error {
	return inSession(ctx, b.pool, env.UserID, func(ctx context.Context) error {
		return fn(ctx, platformdb.QuerierFromContext(ctx, b.pool))
	})
}

// shortSession adapts b.as to the browse service's SessionRunner: every call is its own short session as the author, so nothing is held while the CRM answers.
func (b *Backend) shortSession(env application.Env) ticketsapplication.SessionRunner {
	return func(ctx context.Context, fn func(ctx context.Context) error) error {
		return b.as(ctx, env, func(ctx context.Context, _ platformdb.Querier) error { return fn(ctx) })
	}
}

// CompanyAllowed asks the browse service (the conversation's own candidates) whether the company belongs to this conversation.
func (b *Backend) CompanyAllowed(ctx context.Context, env application.Env) error {
	if env.CompanyID == "" {
		return nil
	}
	err := b.as(ctx, env, func(ctx context.Context, _ platformdb.Querier) error {
		return b.browse.CheckCompany(ctx, env.TenantID, env.ConversationID, env.CompanyID)
	})
	if errors.Is(err, ticketsapplication.ErrCompanyNotAllowed) {
		return application.ErrContextChanged
	}
	return err
}

// StillAuthorized is the live re-check of the access the question started with: a fresh short session as the person (for a delegate the hub, contract, grant and
// instance are validated again by ShortSession), the key that lets them use the assistant (a delegate also the key that reads the conversation) and the conversation
// itself under RLS. Anything else that goes wrong is a real error, not a lost access.
func (b *Backend) StillAuthorized(ctx context.Context, env application.Env) error {
	err := b.as(ctx, env, func(ctx context.Context, q platformdb.Querier) error {
		return accessStillHeld(ctx, q, env.TenantID, env.UserID, env.ConversationID)
	})
	if errors.Is(err, tenancyadapters.ErrServeDenied) {
		return application.ErrAccessLost
	}
	return err
}

// accessStillHeld runs INSIDE a short session of the person: the key that lets them use the assistant (a delegate also the key that reads the conversation) and the
// conversation itself under RLS. It is shared by the early gate (StillAuthorized) and by the transaction that stores the exchange (Store.SaveExchange): the check and the write
// are one transaction (a delegate's grant rows are also share-locked by lock_served_tenant); a direct member's key rows cannot be locked by the app role (actor_has_permission is
// SECURITY DEFINER, RLS hides them from FOR SHARE), so the Service checks ONCE MORE after the write and delivers nothing if the access went away. ErrAccessLost, or a real error.
func accessStillHeld(ctx context.Context, q platformdb.Querier, tenantID, userID, conversationID uuid.UUID) error {
	tc, _ := tenancydomain.FromContext(ctx)
	keys := []string{PermissionUse}
	if tc != nil && tc.Source == tenancydomain.AccessSourceHubServe {
		keys = append(keys, "conversation.read")
	}
	for _, k := range keys {
		can, err := tenancyadapters.ActorHasPermission(ctx, q, tenantID, userID, k)
		if err != nil {
			return err
		}
		if !can {
			return application.ErrAccessLost
		}
	}
	var one bool
	if err := q.QueryRow(ctx, `SELECT true FROM conversations WHERE tenant_id=$1 AND id=$2`, tenantID, conversationID).Scan(&one); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return application.ErrAccessLost
		}
		return err
	}
	return nil
}

func (b *Backend) ConversationInfo(ctx context.Context, env application.Env) (application.ConversationInfo, error) {
	var out application.ConversationInfo
	err := b.as(ctx, env, func(ctx context.Context, q platformdb.Querier) error {
		var kind, title *string
		var status string
		if err := q.QueryRow(ctx, `SELECT conversation_kind, title, status FROM conversations WHERE tenant_id=$1 AND id=$2`, env.TenantID, env.ConversationID).Scan(&kind, &title, &status); err != nil {
			return err
		}
		out.Kind, out.Status, out.Open = "private", status, status == "open"
		if kind != nil && *kind == "group" {
			out.Kind = "group"
		}
		if title != nil {
			out.Title = *title
		}
		return nil
	})
	return out, err
}

func (b *Backend) messages(ctx context.Context, env application.Env, where string, args ...any) ([]application.MessageView, error) {
	var out []application.MessageView
	err := b.as(ctx, env, func(ctx context.Context, q platformdb.Querier) error {
		all := append([]any{env.TenantID, env.ConversationID}, args...)
		rows, err := q.Query(ctx, `SELECT id, direction, created_at, COALESCE(body,''), COALESCE(private,false), message_type FROM messages
			WHERE tenant_id=$1 AND conversation_id=$2 `+where, all...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m application.MessageView
			var typ string
			if err := rows.Scan(&m.ID, &m.Direction, &m.At, &m.Text, &m.Private, &typ); err != nil {
				return err
			}
			if typ != "text" {
				m.Media = typ
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	// oldest first for reading
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, err
}

func (b *Backend) RecentMessages(ctx context.Context, env application.Env, limit int) ([]application.MessageView, error) {
	return b.messages(ctx, env, `ORDER BY created_at DESC, id DESC LIMIT $3`, limit)
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func (b *Backend) SearchMessages(ctx context.Context, env application.Env, query string, limit int) ([]application.MessageView, error) {
	return b.messages(ctx, env, `AND body ILIKE $3 ESCAPE '\' ORDER BY created_at DESC, id DESC LIMIT $4`, "%"+likeEscaper.Replace(query)+"%", limit)
}

func (b *Backend) MediaAnalysis(ctx context.Context, env application.Env, messageID uuid.UUID) (*application.MediaView, error) {
	var out *application.MediaView
	err := b.as(ctx, env, func(ctx context.Context, q platformdb.Querier) error {
		var v application.MediaView
		var engine *string
		err := q.QueryRow(ctx, `SELECT a.kind, a.status, a.engine, COALESCE(a.body,''), COALESCE(a.suspicious,false)
			FROM message_media_analysis a JOIN messages m ON m.tenant_id=a.tenant_id AND m.id=a.message_id
			WHERE a.tenant_id=$1 AND m.conversation_id=$2 AND a.message_id=$3 ORDER BY a.created_at DESC LIMIT 1`, env.TenantID, env.ConversationID, messageID).
			Scan(&v.Kind, &v.Status, &engine, &v.Text, &v.Suspect)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		v.MessageID = messageID
		if engine != nil {
			v.Engine = *engine
		}
		out = &v
		return nil
	})
	return out, err
}

func (b *Backend) ListTickets(ctx context.Context, env application.Env, scope string, page int) (*application.TicketList, error) {
	// the CRM is called with NO connection held: the browse service opens short sessions (through b.shortSession) only to authorize and, after the CRM answered, to
	// revalidate; a permission or company link revoked meanwhile refuses the answer
	res, err := b.browse.ListShort(ctx, b.shortSession(env), env.TenantID, env.ConversationID, ticketsapplication.BrowseQuery{CompanyID: env.CompanyID, Scope: scope, Page: page, PageSize: 10})
	if err != nil {
		return nil, err
	}
	out := &application.TicketList{State: res.State, HasMore: res.HasMore, Total: res.Total}
	for _, t := range res.Items {
		out.Items = append(out.Items, application.TicketRow{ID: t.ExternalID, Title: t.Title, StatusCode: t.StatusCode, StatusLabel: t.StatusLabel, Assignee: t.Assignee, UpdatedAt: t.UpdatedAt, Linked: t.Linked, Active: t.Active})
	}
	return out, nil
}

func (b *Backend) GetTicket(ctx context.Context, env application.Env, externalID string) (*application.TicketDetailView, error) {
	res, err := b.browse.DetailShort(ctx, b.shortSession(env), env.TenantID, env.ConversationID, env.CompanyID, externalID)
	if errors.Is(err, ticketsapplication.ErrTicketNotInCompany) {
		return nil, nil // another company's ticket is indistinguishable from an unknown one
	}
	if err != nil {
		return nil, err
	}
	out := &application.TicketDetailView{State: res.State}
	d := res.Detail
	if d == nil {
		return out, nil
	}
	out.ID, out.Title, out.StatusCode, out.StatusLabel, out.Assignee, out.Company, out.Description = d.ExternalID, d.Title, d.StatusCode, d.StatusLabel, d.Assignee, d.CompanyName, d.Description
	if d.Timeline != nil {
		items := d.Timeline.Items
		if len(items) > 15 {
			items = items[len(items)-15:]
		}
		for _, it := range items {
			row := application.TimelineRow{Author: it.Author, Type: it.Type, Text: it.Content, At: it.Date, Private: it.Private}
			for _, a := range it.Attachments {
				row.Attachments = append(row.Attachments, a.Name)
			}
			out.Timeline = append(out.Timeline, row)
		}
	}
	_ = time.Now
	return out, nil
}
