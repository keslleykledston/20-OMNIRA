package adapters

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	mediaports "github.com/omnira/omnira/internal/media/ports"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/tickets/ports"
)

// FollowupMedia implements ports.FollowupMedia on the SAME reader that serves a file to the agent (media/adapters.Reader: the request's tenant session, RLS —
// and for a Hub agent the `media` read domain —, only the clean area opened). The message rows are read in that session too, so a message the caller cannot
// see (another tenant, a conversation outside the contract's queues, an internal note) simply does not exist here.
type FollowupMedia struct {
	pool   *pgxpool.Pool
	reader mediaports.MediaReader
}

func NewFollowupMedia(pool *pgxpool.Pool, reader mediaports.MediaReader) *FollowupMedia {
	return &FollowupMedia{pool: pool, reader: reader}
}

func (m *FollowupMedia) MessagesInConversation(ctx context.Context, conversationID uuid.UUID, messageIDs []uuid.UUID) (bool, error) {
	if len(messageIDs) == 0 {
		return true, nil
	}
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return false, err
	}
	var n int
	if err := platformdb.QuerierFromContext(ctx, m.pool).QueryRow(ctx, `
		SELECT count(*) FROM messages WHERE tenant_id = $1 AND conversation_id = $2 AND id = ANY($3) AND NOT private`,
		tenantID, conversationID, messageIDs).Scan(&n); err != nil {
		return false, fmt.Errorf("tickets: check selected messages: %w", err)
	}
	return n == len(messageIDs), nil
}

func (m *FollowupMedia) messageCreatedAt(ctx context.Context, tenantID, conversationID, messageID uuid.UUID) (time.Time, error) {
	var at time.Time
	err := platformdb.QuerierFromContext(ctx, m.pool).QueryRow(ctx, `
		SELECT created_at FROM messages WHERE tenant_id = $1 AND conversation_id = $2 AND id = $3 AND NOT private`, tenantID, conversationID, messageID).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, ports.ErrMessageOutsideConversation
	}
	return at, err
}

func (m *FollowupMedia) Describe(ctx context.Context, conversationID, messageID uuid.UUID) (*ports.MediaInfo, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return nil, err
	}
	at, err := m.messageCreatedAt(ctx, tenantID, conversationID, messageID)
	if err != nil {
		return nil, err
	}
	served, err := m.reader.Open(ctx, tenantID, messageID)
	if errors.Is(err, mediaports.ErrMediaNotFound) {
		return nil, ports.ErrNoMedia
	}
	if err != nil {
		return nil, fmt.Errorf("tickets: read media row: %w", err)
	}
	if served.File != nil {
		_ = served.File.Close() // only the description is wanted here
	}
	return &ports.MediaInfo{MessageID: messageID, MediaID: served.ID, Status: served.Status, MIME: served.Mime, SizeBytes: served.Size, SHA256: served.SHA256, CreatedAt: at}, nil
}

var (
	// ErrMediaChanged: the file behind the message is not the one that was offered (another media row, another content) or is no longer clean.
	ErrMediaChanged = errors.New("tickets: the file is not the one that was selected any more")
)

func (m *FollowupMedia) Open(ctx context.Context, conversationID, messageID, mediaID uuid.UUID, sha256 string) (io.ReadCloser, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := m.messageCreatedAt(ctx, tenantID, conversationID, messageID); err != nil {
		return nil, err
	}
	served, err := m.reader.Open(ctx, tenantID, messageID)
	if errors.Is(err, mediaports.ErrMediaNotFound) {
		return nil, ports.ErrNoMedia
	}
	if err != nil {
		return nil, fmt.Errorf("tickets: open media: %w", err)
	}
	if served.File == nil {
		return nil, ErrMediaChanged
	}
	if served.ID != mediaID || served.Status != string(mediaports.StatusClean) || (sha256 != "" && served.SHA256 != sha256) {
		_ = served.File.Close()
		return nil, ErrMediaChanged
	}
	return served.File, nil
}

var _ ports.FollowupMedia = (*FollowupMedia)(nil)
