package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	"github.com/omnira/omnira/internal/channels/domain"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

type PostgresOutboundStore struct{ pool *pgxpool.Pool }

var _ OutboundStore = (*PostgresOutboundStore)(nil)

func NewPostgresOutboundStore(pool *pgxpool.Pool) *PostgresOutboundStore {
	return &PostgresOutboundStore{pool: pool}
}

func (s *PostgresOutboundStore) RunForMessage(ctx context.Context, messageID uuid.UUID, fn func(context.Context) error) error {
	if s == nil || s.pool == nil || messageID == uuid.Nil || fn == nil {
		return fmt.Errorf("%w: invalid message runner input", ErrPermanent)
	}
	var tenantID uuid.UUID
	err := platformdb.WithTenantSession(ctx, s.pool, uuid.Nil, true, func(system context.Context) error {
		return platformdb.QuerierFromContext(system, s.pool).QueryRow(system,
			`SELECT tenant_id FROM messages WHERE id=$1 AND direction='outbound'`, messageID).Scan(&tenantID)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: unknown message", ErrPermanent)
	}
	if err != nil {
		return err
	}
	return platformdb.WithSystemTenantSession(ctx, s.pool, tenantID, fn)
}

func tenantOf(ctx context.Context) (uuid.UUID, error) {
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil {
		return uuid.Nil, errors.New("channel delivery: tenant context required")
	}
	return tc.TenantID, nil
}

func (s *PostgresOutboundStore) LockOutbound(ctx context.Context, messageID uuid.UUID) (*OutboundJob, error) {
	tenantID, err := tenantOf(ctx)
	if err != nil {
		return nil, err
	}
	job := &OutboundJob{MessageID: messageID}
	var connection *uuid.UUID
	var active *bool
	var phone *string
	var tplName, tplLang *string
	var tplParams []byte
	var itxBody, itxLabel *string
	var itxOptions []byte
	var mediaID *uuid.UUID
	var mediaKind, mediaMime, mediaName, mediaSHA *string
	var mediaSize *int64
	var groupChat, provider, replyTo *string
	// A contact's conversation, or (ADR-0062 G2b) a WhatsApp group's: the group is addressed by its own chat id and only a PERSON's message is
	// ever delivered there (the bot, notices and external applications never queue one; a row without a person is not a send for a group).
	err = platformdb.QuerierFromContext(ctx, s.pool).QueryRow(ctx, `
		SELECT m.channel_connection_id, ct.phone_e164, c.provider_chat_id, m.body, m.status,
		       m.reserved_provider_message_id, m.provider_message_id, (cc.status = 'active'),
		       ts.template_name, ts.language, ts.params, isn.body, isn.list_label, isn.options,
		       om.id, om.kind, om.mime, om.file_name, om.sha256, om.size_bytes,
		       (c.wa_group_id IS NOT NULL), wg.provider_group_id, cc.provider, NULLIF(rq.provider_message_id, ''),
		       COALESCE(m.attendance_name, ''), COALESCE(m.attendance_header, '')
		FROM messages m
		JOIN conversations c ON c.tenant_id = m.tenant_id AND c.id = m.conversation_id
		LEFT JOIN contacts ct ON ct.tenant_id = c.tenant_id AND ct.id = c.contact_id
		LEFT JOIN wa_groups wg ON wg.tenant_id = c.tenant_id AND wg.id = c.wa_group_id
		LEFT JOIN channel_connections cc ON cc.tenant_id = m.tenant_id AND cc.id = m.channel_connection_id
		LEFT JOIN message_template_sends ts ON ts.tenant_id = m.tenant_id AND ts.message_id = m.id
		LEFT JOIN message_interactive_sends isn ON isn.tenant_id = m.tenant_id AND isn.message_id = m.id
		LEFT JOIN message_outbound_media om ON om.tenant_id = m.tenant_id AND om.message_id = m.id
		LEFT JOIN messages rq ON rq.tenant_id = m.tenant_id AND rq.id = m.reply_to_message_id AND rq.conversation_id = m.conversation_id
		WHERE m.tenant_id = $1 AND m.id = $2 AND m.direction = 'outbound'
		  AND (ct.id IS NOT NULL
		       OR (c.wa_group_id IS NOT NULL AND m.sent_by_user_id IS NOT NULL AND m.sent_by_installation_id IS NULL)) -- G2b: a person's, to a group
		FOR UPDATE OF m`, tenantID, messageID).
		Scan(&connection, &phone, &job.ProviderChatID, &job.Text, &job.Status, &job.ReservedProviderMessageID, &job.ProviderMessageID, &active,
			&tplName, &tplLang, &tplParams, &itxBody, &itxLabel, &itxOptions,
			&mediaID, &mediaKind, &mediaMime, &mediaName, &mediaSHA, &mediaSize,
			&job.Group, &groupChat, &provider, &replyTo, &job.AttendanceName, &job.AttendanceHeader)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("channel delivery: lock message: %w", err)
	}
	if connection != nil {
		job.ConnectionID = *connection
	}
	if job.Group {
		// the group's address, never a phone; an unusable one fails in the adapter as a permanent error
		job.ToE164, job.ProviderChatID = "", ""
		if groupChat != nil {
			job.ProviderChatID = *groupChat
		}
	} else if phone != nil {
		job.ToE164 = *phone
	}
	if provider != nil {
		job.Provider = *provider
	}
	if replyTo != nil {
		job.ReplyToProviderMessageID = *replyTo
	}
	if job.Group && mediaID == nil && strings.Contains(job.Text, "@") {
		// a person's "@" in a group: who the "@<digits>" of the body stand for, among the people who wrote in that group
		var conversationID uuid.UUID
		q := platformdb.QuerierFromContext(ctx, s.pool)
		if err := q.QueryRow(ctx, `SELECT conversation_id FROM messages WHERE tenant_id = $1 AND id = $2`, tenantID, messageID).Scan(&conversationID); err != nil {
			return nil, fmt.Errorf("channel delivery: load conversation of message: %w", err)
		}
		targets, err := channeladapters.GroupMentionTargets(ctx, q, tenantID, conversationID)
		if err != nil {
			return nil, fmt.Errorf("channel delivery: load mention targets: %w", err)
		}
		job.Mentions = channeladapters.MentionedIDs(job.Text, targets)
	}
	job.ConnectionActive = active != nil && *active
	// The company must still be active, and stay so until this transaction ends (share lock on its row).
	tenantActive, err := platformdb.LockTenantActive(ctx, platformdb.QuerierFromContext(ctx, s.pool), tenantID)
	if err != nil {
		return nil, fmt.Errorf("channel delivery: check company status: %w", err)
	}
	job.TenantSuspended = !tenantActive
	if tplName != nil && tplLang != nil {
		t := &TemplateJob{Name: *tplName, Language: *tplLang}
		if err := json.Unmarshal(tplParams, &t.Params); err != nil {
			return nil, fmt.Errorf("%w: malformed template params", ErrPermanent)
		}
		job.Template = t
	}
	if mediaID != nil && mediaKind != nil && mediaMime != nil && mediaSHA != nil && mediaSize != nil {
		j := &MediaJob{AttachmentID: *mediaID, TenantID: tenantID, Kind: *mediaKind, Mime: *mediaMime, SHA256: *mediaSHA, Size: *mediaSize}
		if mediaName != nil {
			j.FileName = *mediaName
		}
		job.Media = j
	}
	if itxBody != nil && len(itxOptions) > 0 {
		var raw []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		}
		if err := json.Unmarshal(itxOptions, &raw); err != nil {
			return nil, fmt.Errorf("%w: malformed interactive options", ErrPermanent)
		}
		j := &InteractiveJob{Body: *itxBody}
		if itxLabel != nil {
			j.ListLabel = *itxLabel
		}
		for _, o := range raw {
			j.Options = append(j.Options, domain.InteractiveOption{ID: o.ID, Title: o.Title})
		}
		job.Interactive = j
	}
	return job, nil
}

// EnsureReservedProviderMessageID implements the store side of PILOT.4A1's
// central durability property: the reservation is committed in its own
// transaction, independent of (and always before) any transaction that calls
// the provider. See the interface doc in send.go for the race-safety
// contract.
func (s *PostgresOutboundStore) EnsureReservedProviderMessageID(ctx context.Context, messageID uuid.UUID, generate func(context.Context) (string, error)) (string, error) {
	tenantID, existing, err := s.readReservation(ctx, messageID)
	if err != nil {
		return "", err
	}
	if existing != "" {
		return existing, nil
	}

	// The provider call happens inside a short transaction of its own that holds ONLY the share lock on the COMPANY's row
	// (ADR-0038): a suspension waits for the call in progress and no call starts after it is visible. The message row is not
	// locked and the reservation still commits in its own transaction, independent of (and before) the delivery transaction:
	// new-message-id has no delivery side effect, so a wasted candidate from a losing race is harmless (PILOT.4A1 §7).
	var won bool
	var reserved string
	err = platformdb.WithSystemTenantSession(ctx, s.pool, tenantID, func(scoped context.Context) error {
		q := platformdb.QuerierFromContext(scoped, s.pool)
		active, err := platformdb.LockTenantActive(scoped, q, tenantID)
		if err != nil {
			return err
		}
		if !active {
			return ErrTenantSuspended
		}
		candidate, err := generate(ctx)
		if err != nil {
			return err
		}
		if candidate == "" {
			return fmt.Errorf("%w: provider returned an empty reserved message id", ErrPermanent)
		}
		tag, err := q.Exec(scoped, `
			UPDATE messages SET reserved_provider_message_id=$3, updated_at=now()
			WHERE tenant_id=$1 AND id=$2 AND reserved_provider_message_id=''`, tenantID, messageID, candidate)
		if err != nil {
			return fmt.Errorf("channel delivery: persist reservation: %w", err)
		}
		if won = tag.RowsAffected() == 1; won {
			reserved = candidate
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if won {
		return reserved, nil
	}

	// Lost the race: another delivery attempt persisted first. Read and reuse its value rather than proceeding with our own candidate.
	_, winner, err := s.readReservation(ctx, messageID)
	if err != nil {
		return "", err
	}
	if winner == "" {
		return "", errors.New("channel delivery: reservation vanished after a lost race")
	}
	return winner, nil
}

func (s *PostgresOutboundStore) readReservation(ctx context.Context, messageID uuid.UUID) (uuid.UUID, string, error) {
	var tenantID uuid.UUID
	var reserved string
	err := platformdb.WithTenantSession(ctx, s.pool, uuid.Nil, true, func(system context.Context) error {
		return platformdb.QuerierFromContext(system, s.pool).QueryRow(system,
			`SELECT tenant_id, reserved_provider_message_id FROM messages WHERE id=$1 AND direction='outbound'`,
			messageID).Scan(&tenantID, &reserved)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, "", fmt.Errorf("%w: unknown message", ErrPermanent)
	}
	if err != nil {
		return uuid.Nil, "", fmt.Errorf("channel delivery: read reservation: %w", err)
	}
	return tenantID, reserved, nil
}

func (s *PostgresOutboundStore) MarkSent(ctx context.Context, messageID uuid.UUID, providerMessageID string) error {
	if err := s.dropDeviceTwin(ctx, messageID, providerMessageID); err != nil {
		return err
	}
	return s.finish(ctx, messageID, `UPDATE messages SET status='sent', provider_message_id=$3, updated_at=now()
		WHERE tenant_id=$1 AND id=$2 AND status='queued'`, providerMessageID)
}

// dropDeviceTwin (ADR-0062 G2b): WAHA echoes what we send to a group back as a from-me group message. The intake recognizes the echo by the
// reserved id (text) or the stored provider id, but a FILE has no reserved id, and its echo can arrive while this delivery is still waiting for
// WAHA's answer: the intake then records it as typed on the phone ("device"). Once the provider names the id, that row is this very message:
// it goes, and the person's message keeps the id (stored once, with its author). Only a device row of the same group conversation qualifies.
func (s *PostgresOutboundStore) dropDeviceTwin(ctx context.Context, messageID uuid.UUID, providerMessageID string) error {
	if providerMessageID == "" {
		return nil
	}
	tenantID, err := tenantOf(ctx)
	if err != nil {
		return err
	}
	q := platformdb.QuerierFromContext(ctx, s.pool)
	// serialize with the group intake (mirrorDeviceMessage takes the same lock): until this transaction commits the provider id, an echo
	// waits, and then recognizes the message as ours; an echo recorded before this point is visible to the DELETE below (Codex MEDIUM).
	if _, err := q.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('omnira.group-echo:' || conversation_id::text, 0))
		FROM messages WHERE tenant_id = $1 AND id = $2 AND in_group_conversation`, tenantID, messageID); err != nil {
		return fmt.Errorf("channel delivery: lock the group conversation echo: %w", err)
	}
	_, err = q.Exec(ctx, `
		DELETE FROM messages d
		USING messages m
		WHERE m.tenant_id = $1 AND m.id = $2 AND m.in_group_conversation
		  AND d.tenant_id = m.tenant_id AND d.conversation_id = m.conversation_id AND d.id <> m.id
		  AND d.direction = 'outbound' AND d.sent_by_user_id IS NULL AND d.sent_by_installation_id IS NULL AND d.idempotency_key IS NULL
		  AND (d.provider_message_id = $3 OR ($4 <> '' AND split_part(d.provider_message_id, '_', 3) = $4))`,
		tenantID, messageID, providerMessageID, wahaIDTail(providerMessageID))
	if err != nil {
		return fmt.Errorf("channel delivery: drop the echo of a sent group message: %w", err)
	}
	return nil
}

// wahaIDTail is the bare id of WAHA's serialized form "<fromMe>_<chatId>_<id>[_<participant>]" ("" for any other shape).
func wahaIDTail(id string) string {
	parts := strings.Split(id, "_")
	if len(parts) >= 3 && (parts[0] == "true" || parts[0] == "false") && parts[2] != "" {
		return parts[2]
	}
	return ""
}

func (s *PostgresOutboundStore) MarkFailed(ctx context.Context, messageID uuid.UUID, reason string) error {
	return s.finish(ctx, messageID, `UPDATE messages SET status='failed', failure_reason=$3, updated_at=now()
		WHERE tenant_id=$1 AND id=$2 AND status='queued'`, reason)
}

// MarkUncertain (PILOT.4A2) records an unproven provider outcome.
// provider_message_id is deliberately left untouched by this statement
// (stays empty, since no confirmed success occurred) and
// reserved_provider_message_id is never cleared — see the OutboundStore
// interface doc.
func (s *PostgresOutboundStore) MarkUncertain(ctx context.Context, messageID uuid.UUID, reason string) error {
	return s.finish(ctx, messageID, `UPDATE messages SET status='uncertain', failure_reason=$3, updated_at=now()
		WHERE tenant_id=$1 AND id=$2 AND status='queued'`, reason)
}

func (s *PostgresOutboundStore) finish(ctx context.Context, messageID uuid.UUID, sql, value string) error {
	tenantID, err := tenantOf(ctx)
	if err != nil {
		return err
	}
	tag, err := platformdb.QuerierFromContext(ctx, s.pool).Exec(ctx, sql, tenantID, messageID, value)
	if err != nil {
		return fmt.Errorf("channel delivery: update message: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errors.New("channel delivery: message was not queued")
	}
	return nil
}
