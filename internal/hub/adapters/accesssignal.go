package adapters

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/omnira/omnira/internal/platform/opsmetrics"
)

// AccessSignals turns the database's `omnira_hub_access` notifications (migration 243: a grant, contract, membership or Hub row changed) into an immediate nudge for the
// Hub event streams of THIS process. One dedicated connection per process LISTENs (so every replica hears every change, whoever made it, including direct operator SQL).
//
// It carries only a Hub id and authorizes nothing: a stream that is nudged asks the database again (reachOf) exactly as it does on its periodic re-check, and tells the
// screen to ask the API again. If the connection is down or a notification is lost, the periodic re-check (EventsOptions.Recheck) and the screen's own poll still bound the
// delay; that delay, and how often the nudge fired, are measured (omnira_hub_access_signals_total).
type AccessSignals struct {
	connCfg *pgx.ConnConfig

	mu   sync.Mutex
	subs map[uuid.UUID]map[chan struct{}]struct{}
}

var accessSignalsMetric = opsmetrics.NewCounter("omnira_hub_access_signals_total", "Hub access change notifications by how they ended", "outcome", "delivered", "no_listener", "bad_payload", "reconnect")

// NewAccessSignals uses the pool's own connection settings (same database and role) for the dedicated listening connection; it does not take a pool connection.
func NewAccessSignals(pool *pgxpool.Pool) *AccessSignals {
	return &AccessSignals{connCfg: pool.Config().ConnConfig.Copy(), subs: map[uuid.UUID]map[chan struct{}]struct{}{}}
}

// Subscribe returns a channel that receives a (coalesced) value whenever something changed for the Hub, and the function that ends the subscription.
func (a *AccessSignals) Subscribe(hub uuid.UUID) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	a.mu.Lock()
	if a.subs[hub] == nil {
		a.subs[hub] = map[chan struct{}]struct{}{}
	}
	a.subs[hub][ch] = struct{}{}
	a.mu.Unlock()
	return ch, func() {
		a.mu.Lock()
		delete(a.subs[hub], ch)
		if len(a.subs[hub]) == 0 {
			delete(a.subs, hub)
		}
		a.mu.Unlock()
	}
}

func (a *AccessSignals) notify(hub uuid.UUID) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.subs[hub]) == 0 {
		accessSignalsMetric.Inc("no_listener")
		return
	}
	for ch := range a.subs[hub] {
		select {
		case ch <- struct{}{}:
		default: // one is already pending: the stream will re-check once for the burst
		}
	}
	accessSignalsMetric.Inc("delivered")
}

// Run listens until ctx ends, reconnecting with a bounded backoff. Every (re)connection nudges every subscriber once: a notification may have been missed while the
// connection was down, so the streams re-check rather than trust silence.
func (a *AccessSignals) Run(ctx context.Context) {
	backoff := initialListenBackoff
	for ctx.Err() == nil {
		// a connection that got as far as LISTEN was healthy: the NEXT loss starts the backoff over (it used to keep doubling for the life of the process, so the third
		// loss left the screens without the nudge for 4 s, the fifth for 16 s)
		err := a.listen(ctx, func() { backoff = initialListenBackoff })
		if ctx.Err() != nil {
			return
		}
		accessSignalsMetric.Inc("reconnect")
		log.Printf("hub access signal: listener stopped (%v), reconnecting in %s", err, backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

// initialListenBackoff is how long the first reconnection waits (doubling up to 30 s while the database stays unreachable).
const initialListenBackoff = 250 * time.Millisecond

func (a *AccessSignals) listen(ctx context.Context, up func()) error {
	conn, err := pgx.ConnectConfig(ctx, a.connCfg)
	if err != nil {
		return err
	}
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = conn.Close(c)
	}()
	if _, err := conn.Exec(ctx, `LISTEN omnira_hub_access`); err != nil {
		return err
	}
	up()
	a.mu.Lock()
	hubs := make([]uuid.UUID, 0, len(a.subs))
	for h := range a.subs {
		hubs = append(hubs, h)
	}
	a.mu.Unlock()
	for _, h := range hubs {
		a.notify(h)
	}
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		hub, perr := uuid.Parse(n.Payload)
		if perr != nil {
			accessSignalsMetric.Inc("bad_payload")
			continue
		}
		a.notify(hub)
	}
}
