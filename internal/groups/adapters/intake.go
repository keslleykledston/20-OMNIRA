// Package adapters implements ADR-0015: read-only WhatsApp group messages, kept apart from
// contacts/conversations/messages. A group stores messages while an administrator has enabled it; a
// group an administrator excluded is always dropped before anything is persisted, and a group nobody
// classified yet (pending) is dropped too unless the company opted into pending capture (migration 000211).
package adapters

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	channeldomain "github.com/omnira/omnira/internal/channels/domain"
	channelports "github.com/omnira/omnira/internal/channels/ports"
	"github.com/omnira/omnira/internal/entitlements"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// DefaultMaxBytes caps the size of the group tables on the local disk (1 GiB). The archive job normally
// keeps them far below it; the cap only matters when the external disk stays unreachable for a long time.
const DefaultMaxBytes int64 = 1 << 30

const sizeCheckEvery = time.Minute

// Intake is the webhook-side half: it decides, inside a tenant system session derived from the
// resolved connection (never from the payload), whether a group message is stored.
type Intake struct {
	pool    *pgxpool.Pool
	events  channelports.WebhookEventStore
	counter metric.Int64Counter

	maxBytes int64 // <= 0 disables the cap
	// conversations: GROUPCONV.2, an enabled group's message is also written into its conversation (groupconv_messages.go)
	conversations bool
	now           func() time.Time
	mu            sync.Mutex
	checked       time.Time
	over          bool
}

func NewIntake(pool *pgxpool.Pool, events channelports.WebhookEventStore) *Intake {
	counter, _ := otel.Meter("omnira/groups").Int64Counter("group_message_total")
	return &Intake{pool: pool, events: events, counter: counter, maxBytes: DefaultMaxBytes, now: time.Now}
}

// WithMaxBytes sets the size cap for the group tables; zero or negative disables it.
func (i *Intake) WithMaxBytes(n int64) *Intake {
	i.maxBytes = n
	return i
}

// overLimit reports whether the group tables exceed the cap. The size is read at most once a minute,
// so a burst of group traffic does not turn into a burst of catalog queries. When the cap is hit only
// group storage pauses (messages are rejected for provider retry and counted); nothing already stored is deleted, and 1:1
// conversations are unaffected.
func (i *Intake) overLimit(ctx context.Context) bool {
	if i.maxBytes <= 0 {
		return false
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.checked.IsZero() && i.now().Sub(i.checked) < sizeCheckEvery {
		return i.over
	}
	var size int64
	err := platformdb.QuerierFromContext(ctx, i.pool).QueryRow(ctx,
		`SELECT pg_total_relation_size('wa_group_messages') + pg_total_relation_size('wa_groups') + pg_total_relation_size('wa_group_archive_batches')`).Scan(&size)
	if err != nil {
		return i.over // keep the last known answer; a failed size read must not stop ingestion
	}
	i.checked, i.over = i.now(), size > i.maxBytes
	if i.over {
		log.Printf("groups: storage paused, group tables use %d bytes (cap %d); archive to the external disk is not catching up", size, i.maxBytes)
	}
	return i.over
}

// Group reading states (wa_groups.reading_state, migration 000211).
const (
	readingPending  = "pending"
	readingEnabled  = "enabled"
	readingExcluded = "excluded"
)

// intakeDecision is the whole storage rule for one group message, kept pure so it is unit-tested without a database:
//   - excluded (an administrator turned the group off): always dropped;
//   - enabled: stored, media included;
//   - pending or unknown: dropped, unless the company has group_pending_capture on — then stored as pending WITH its media
//     (an authorized but unclassified group loses nothing; WAHA keeps files only minutes, so it is fetched now or never).
//     Media goes through the same quarantine/antivirus; AI never reads a group that is not enabled.
func intakeDecision(state string, known, captureOn bool) (store, storeMedia bool) {
	switch {
	case known && state == readingExcluded:
		return false, false
	case known && state == readingEnabled:
		return true, true
	default: // pending, or a group this tenant has never seen
		return captureOn, captureOn
	}
}

// resolveGroup finds (or, with pending capture on, registers as pending) the group a message belongs to and says whether
// the message is kept. The capture switch is only read for pending/unknown groups, so enabled/excluded traffic costs
// nothing extra. A group row created here is only ever 'pending' (ON CONFLICT DO NOTHING): it never overrides an
// administrator's decision taken concurrently, and the state is re-read after the insert.
func (i *Intake) resolveGroup(ctx context.Context, q platformdb.Querier, conn channeldomain.ChannelConnection, jid string) (id uuid.UUID, storeMedia, keep, enabled bool, err error) {
	lookup := func() (uuid.UUID, string, bool, error) {
		var id uuid.UUID
		var state string
		err := q.QueryRow(ctx, `
			SELECT id, reading_state FROM wa_groups
			WHERE tenant_id = $1 AND channel_connection_id = $2 AND provider_group_id = $3
			FOR SHARE`, // serializes with an administrator excluding the group: the state read here holds until commit
			conn.TenantID, conn.ID, jid).Scan(&id, &state)
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, "", false, nil
		}
		return id, state, err == nil, err
	}
	id, state, known, err := lookup()
	if err != nil {
		return uuid.Nil, false, false, false, err
	}
	captureOn := false
	if !known || state == readingPending {
		if captureOn, err = entitlements.NewChecker(i.pool).Enabled(ctx, conn.TenantID, entitlements.GroupPendingCapture); err != nil {
			return uuid.Nil, false, false, false, err
		}
	}
	keep, storeMedia = intakeDecision(state, known, captureOn)
	if !keep || known {
		return id, storeMedia, keep, state == readingEnabled, nil
	}
	if _, err := q.Exec(ctx, `
		INSERT INTO wa_groups (tenant_id, channel_connection_id, provider_group_id, reading_state)
		VALUES ($1, $2, $3, 'pending')
		ON CONFLICT (tenant_id, channel_connection_id, provider_group_id) DO NOTHING`, conn.TenantID, conn.ID, jid); err != nil {
		return uuid.Nil, false, false, false, err
	}
	if id, state, known, err = lookup(); err != nil || !known {
		return uuid.Nil, false, false, false, err
	}
	keep, storeMedia = intakeDecision(state, true, captureOn)
	return id, storeMedia, keep, state == readingEnabled, nil
}

// touchGroup is the bookkeeping of a stored group message, whichever table holds it.
func (i *Intake) touchGroup(ctx context.Context, q platformdb.Querier, conn channeldomain.ChannelConnection, groupID uuid.UUID,
	msg channeldomain.InboundGroupMessage, senderID *uuid.UUID) error {
	if _, err := q.Exec(ctx, `
		UPDATE wa_groups SET last_message_at = GREATEST(COALESCE(last_message_at, '-infinity'::timestamptz), $3), updated_at = now()
		WHERE tenant_id = $1 AND id = $2`, conn.TenantID, groupID, msg.SentAt); err != nil {
		return err
	}
	// ADR-0018: each participant is classified individually; the group's kind follows (internal / customer_service /
	// external_other / unclassified, never a guess).
	if senderID != nil {
		_, err := q.Exec(ctx, `SELECT recompute_group_kind($1, $2)`, conn.TenantID, groupID)
		return err
	}
	return nil
}

// ProcessGroupMessage returns ingested=true when the message was stored, duplicate=true when the
// provider event was already seen, and both false when the message was dropped (an excluded group, or a
// pending/unknown one while the company's group_pending_capture is off): not even the dedup record is
// written, so nothing about a group nobody enabled persists.
func (i *Intake) ProcessGroupMessage(ctx context.Context, conn channeldomain.ChannelConnection, dedupKey, eventType, digest string, msg channeldomain.InboundGroupMessage) (ingested, duplicate bool, err error) {
	if i == nil || i.pool == nil || i.events == nil {
		return false, false, errors.New("groups: intake is not configured")
	}
	var pending bool

	err = platformdb.WithSystemTenantSession(ctx, i.pool, conn.TenantID, func(scoped context.Context) error {
		q := platformdb.QuerierFromContext(scoped, i.pool)
		// A suspended company is not served (ADR-0038): the group message is dropped before anything is persisted.
		if active, err := platformdb.LockTenantActive(scoped, q, conn.TenantID); err != nil {
			return err
		} else if !active {
			return nil
		}
		groupID, storeMedia, keep, enabled, err := i.resolveGroup(scoped, q, conn, msg.GroupJID)
		if err != nil || !keep {
			return err
		}
		pending = !enabled
		dup, err := i.events.MarkReceived(scoped, conn, dedupKey, eventType, digest)
		if err != nil {
			return err
		}
		if dup {
			duplicate = true
			return nil
		}
		// Only authorized groups are retried. Excluded groups remain unpersisted.
		if i.overLimit(scoped) {
			if i.counter != nil {
				i.counter.Add(scoped, 1, metric.WithAttributes(attribute.String("outcome", "paused_size_limit")))
			}
			return errors.New("groups: storage capacity exceeded")
		}
		// Who wrote it, in the provider's own terms (an opaque id, never a phone): the same participant row serves topics
		// and, later, handoff. A message without a usable author id is stored anyway.
		var senderID *uuid.UUID
		if msg.AuthorJID != "" {
			id, err := channeladapters.UpsertChannelParticipant(scoped, q, channeladapters.ParticipantRef{
				TenantID: conn.TenantID, ConnectionID: conn.ID, Provider: string(conn.Provider), ExternalID: msg.AuthorJID, DisplayName: msg.AuthorName,
			})
			if err != nil {
				return err
			}
			senderID = &id
		}
		// Media (ADR-0015 addendum 2): only the opaque reference, never bytes here. Setting it on INSERT is
		// what the wa_group_messages_media_enqueue trigger (migration 000200) watches for.
		// A pending group captured under group_pending_capture keeps its media too (fetch + antivirus); vision/AI only ever read
		// enabled groups (group_vision_repository), and pending history is shown only to who can classify the group.
		var mediaRef, mimeType string
		if msg.Media != nil && storeMedia {
			mediaRef, mimeType = msg.Media.MediaRef, msg.Media.MimeType
		}
		// ADR-0062 G3b: a message that goes into the group's conversation is stored there ONLY (flag on, group enabled); everything else is
		// captured in wa_group_messages (pending group, flag off, a phone message while no attendance is open, a message the inbox cannot show).
		if i.conversations && enabled {
			handled, stored, err := i.storeInConversation(scoped, q, conn, groupID, msg, senderID, mediaRef, mimeType)
			if err != nil {
				return err
			}
			if handled {
				if !stored {
					duplicate = true
					return nil
				}
				ingested = true
				return i.touchGroup(scoped, q, conn, groupID, msg, senderID)
			}
		}
		var groupMessageID uuid.UUID
		err = q.QueryRow(scoped, `
			INSERT INTO wa_group_messages
			  (tenant_id, group_id, provider_message_id, author_jid, author_name, from_me, message_type, body, sent_at,
			   sender_channel_participant_id, reply_to_external_message_id, reply_to_group_message_id, media_ref, mime_type)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,
			  CASE WHEN $11 = '' THEN NULL ELSE (
			    SELECT g.id FROM wa_group_messages g
			    WHERE g.tenant_id = $1 AND g.group_id = $2 AND (g.provider_message_id = $11 OR split_part(g.provider_message_id, '_', 3) = $11)
			    ORDER BY g.sent_at DESC LIMIT 1) END, $12, $13)
			ON CONFLICT (tenant_id, group_id, provider_message_id) DO NOTHING
			RETURNING id`,
			conn.TenantID, groupID, msg.ProviderMessageID, msg.AuthorJID, msg.AuthorName, msg.FromMe, msg.Type, msg.Text, msg.SentAt,
			senderID, msg.ReplyToExternalID, mediaRef, mimeType).Scan(&groupMessageID)
		if errors.Is(err, pgx.ErrNoRows) {
			duplicate = true
			return nil
		}
		if err != nil {
			return err
		}
		ingested = true
		return i.touchGroup(scoped, q, conn, groupID, msg, senderID)
	})
	if i.counter != nil {
		outcome := "dropped_not_enabled"
		switch {
		case err != nil:
			outcome = "error"
		case duplicate:
			outcome = "duplicate"
		case ingested && pending:
			outcome = "ingested_pending"
		case ingested:
			outcome = "ingested"
		}
		i.counter.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", outcome)))
	}
	return ingested, duplicate, err
}
