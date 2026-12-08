// Package realtime bridges Postgres NOTIFY (emitted by row triggers, migration 000026) to NATS
// subjects consumed by the SSE endpoint. Realtime is best-effort and ephemeral: if the bridge is
// down, events are lost and clients recover by refetching through the REST API.
package realtime

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/platform/opsmetrics"
)

// A NOTIFY is only a hint: the subject it is published on carries the tenant, and the SSE endpoint trusts the subject (it subscribes to the tenant it authorized).
// So the bridge does not take the (tenant, conversation) pair from the payload on faith: it asks the database that the conversation belongs to that tenant (a pair
// that never changes once true, so a verified pair is remembered). An unverifiable pair is dropped. Without this, anything able to run pg_notify could make
// the events (identifiers, statuses) of one company's conversation appear on another company's live stream.
var droppedMetric = opsmetrics.NewCounter("omnira_realtime_bridge_dropped_total", "Notifications the realtime bridge refused to publish, by reason", "reason", "malformed", "unverified_pair", "verify_error", "rate_limited")

// The verification must not become a lever: whoever can run pg_notify could otherwise make the bridge query the database for every forged pair and delay the
// genuine events behind them. So an answer is remembered for a while IN BOTH DIRECTIONS (a refusal for 30 s, an acceptance for 10 min: relations that never change
// in practice, re-asked anyway), a query is bounded in time, and the number of queries per second is bounded (events beyond it are dropped and counted, never queued).
const (
	cacheCap       = 20000
	positiveTTL    = 10 * time.Minute
	negativeTTL    = 30 * time.Second
	verifyTimeout  = 3 * time.Second
	verifiesPerSec = 100
	verifyBurst    = 200
)

type pairAnswer struct {
	ok    bool
	group bool // the conversation is a WhatsApp group's (migration 000209): a fact that never changes once true
	until time.Time
}

const Channel = "omnira_inbox_events"

// Publisher is the NATS subset the bridge needs.
type Publisher interface {
	Publish(subject string, data []byte) error
}

type Bridge struct {
	pool *pgxpool.Pool
	nc   Publisher
	// Backoff bounds for reconnecting the dedicated LISTEN connection.
	MinBackoff, MaxBackoff time.Duration
	// verify answers "does this conversation belong to this tenant?"; nil (no database: unit tests only) accepts every pair.
	verify func(ctx context.Context, tenant, conversation uuid.UUID) (bool, error)
	// verifyKind is verify that also says whether the conversation is a WhatsApp group's (GROUPCONV.2); when set it is used instead of verify.
	verifyKind func(ctx context.Context, tenant, conversation uuid.UUID) (ok, group bool, err error)
	now        func() time.Time // the clock (tests move it)
	mu         sync.Mutex
	known      map[[2]uuid.UUID]pairAnswer
	tokens     float64   // token bucket for database verifications
	refill     time.Time // when tokens was last refilled
}

var _ Publisher = (*nats.Conn)(nil)

func NewBridge(pool *pgxpool.Pool, nc Publisher) *Bridge {
	b := &Bridge{pool: pool, nc: nc, MinBackoff: time.Second, MaxBackoff: 15 * time.Second, known: map[[2]uuid.UUID]pairAnswer{}, now: time.Now, tokens: verifyBurst}
	if pool != nil {
		b.verifyKind = func(ctx context.Context, tenant, conversation uuid.UUID) (bool, bool, error) {
			var ok, group bool
			err := platformdb.WithSystemTenantSession(ctx, pool, tenant, func(c context.Context) error {
				return platformdb.QuerierFromContext(c, pool).QueryRow(c, `
					SELECT count(*) > 0, COALESCE(bool_or(wa_group_id IS NOT NULL), false)
					FROM conversations WHERE tenant_id = $1 AND id = $2`, tenant, conversation).Scan(&ok, &group)
			})
			return ok, group, err
		}
	}
	return b
}

// pairBelongs is true when the conversation is the tenant's; group says it is a WhatsApp group's conversation. Answers are remembered with a lifetime; a failed
// or rate-limited verification is not (the event is dropped and the next one asks again).
func (b *Bridge) pairBelongs(ctx context.Context, tenant, conversation uuid.UUID) (belongs, group bool) {
	if b.verify == nil && b.verifyKind == nil {
		return true, false
	}
	key := [2]uuid.UUID{tenant, conversation}
	now := b.now()
	b.mu.Lock()
	if a, hit := b.known[key]; hit && now.Before(a.until) {
		b.mu.Unlock()
		if !a.ok {
			droppedMetric.Inc("unverified_pair")
		}
		return a.ok, a.group
	}
	// a database query is allowed only while the bucket has a token
	if b.refill.IsZero() {
		b.refill = now
	}
	b.tokens += now.Sub(b.refill).Seconds() * verifiesPerSec
	if b.tokens > verifyBurst {
		b.tokens = verifyBurst
	}
	b.refill = now
	if b.tokens < 1 {
		b.mu.Unlock()
		droppedMetric.Inc("rate_limited")
		return false, false
	}
	b.tokens--
	b.mu.Unlock()

	vctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	var ok, isGroup bool
	var err error
	if b.verifyKind != nil {
		ok, isGroup, err = b.verifyKind(vctx, tenant, conversation)
	} else {
		ok, err = b.verify(vctx, tenant, conversation)
	}
	if err != nil {
		droppedMetric.Inc("verify_error")
		log.Printf("realtime bridge: could not verify a notification (dropped): %v", err)
		return false, false
	}
	b.mu.Lock()
	if len(b.known) >= cacheCap {
		b.known = map[[2]uuid.UUID]pairAnswer{}
	}
	ttl := positiveTTL
	if !ok {
		ttl = negativeTTL
	}
	b.known[key] = pairAnswer{ok: ok, group: isGroup, until: now.Add(ttl)}
	b.mu.Unlock()
	if !ok {
		droppedMetric.Inc("unverified_pair")
		log.Printf("realtime bridge: dropping a notification whose conversation does not belong to its tenant")
	}
	return ok, isGroup
}

type notification struct {
	TenantID       uuid.UUID       `json:"tenant_id"`
	ConversationID uuid.UUID       `json:"conversation_id"`
	Type           string          `json:"type"`
	Data           json.RawMessage `json:"data"`
}

// Subject is where the SSE endpoint subscribes: tenant-scoped, then conversation.
func Subject(tenant, conversation uuid.UUID) string {
	return fmt.Sprintf("inbox.events.%s.%s", tenant, conversation)
}

// Run listens until ctx is cancelled, reconnecting with exponential backoff.
func (b *Bridge) Run(ctx context.Context) {
	backoff := b.MinBackoff
	for ctx.Err() == nil {
		started := time.Now()
		err := b.listen(ctx)
		if ctx.Err() != nil {
			return
		}
		// A connection that stayed healthy for a while resets the backoff.
		if time.Since(started) > 30*time.Second {
			backoff = b.MinBackoff
		}
		log.Printf("realtime bridge: listen ended (%v); reconnecting in %s", err, backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff *= 2; backoff > b.MaxBackoff {
			backoff = b.MaxBackoff
		}
	}
}

func (b *Bridge) listen(ctx context.Context) error {
	conn, err := b.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "LISTEN "+Channel); err != nil {
		return err
	}
	log.Printf("realtime bridge: listening on %s", Channel)
	for {
		n, err := conn.Conn().WaitForNotification(ctx)
		if err != nil {
			// Do not return a possibly broken connection to the pool.
			_ = conn.Conn().Close(context.Background())
			return err
		}
		b.forward(ctx, n.Payload)
	}
}

func (b *Bridge) forward(ctx context.Context, payload string) {
	var n notification
	if err := json.Unmarshal([]byte(payload), &n); err != nil || n.TenantID == uuid.Nil || n.ConversationID == uuid.Nil || n.Type == "" {
		droppedMetric.Inc("malformed")
		log.Printf("realtime bridge: dropping malformed notification")
		return
	}
	belongs, group := b.pairBelongs(ctx, n.TenantID, n.ConversationID)
	if !belongs {
		return
	}
	event := map[string]any{
		"event_id":  uuid.NewString(), // unique per event: clients de-duplicate with it (it is also the SSE `id:`)
		"v":         1,                // payload version
		"type":      n.Type,
		"id":        n.ConversationID.String(),
		"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"data":      n.Data,
	}
	// GROUPCONV.2 (ADR-0061): a group conversation's event is marked from what the DATABASE says about the conversation (never from the NOTIFY
	// payload), so the SSE endpoint can withhold it from whoever may not read groups.
	if group {
		event["group"] = true
	}
	body, err := json.Marshal(event)
	if err != nil {
		return
	}
	if err := b.nc.Publish(Subject(n.TenantID, n.ConversationID), body); err != nil {
		log.Printf("realtime bridge: publish failed: %v", err)
	}
}
