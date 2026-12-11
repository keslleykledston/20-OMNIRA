package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/platform/opsmetrics"
	"github.com/omnira/omnira/internal/platform/ratelimit"
)

// The Hub's change signal: GET /api/v1/hubs/{hub_id}/events (Server-Sent Events).
//
// The aggregated "Todas" tab reads many instances at once and cannot reuse the per-instance streams (they authorize one instance). This stream tells the
// tab "something changed in an instance you serve" so it re-reads the list through the normal REST API, which decides what the person may see. It therefore
// carries NO content at all: every event is `event: changed` with an empty object, no id of a company, conversation or person. The worst a stale
// subscription can leak is that something happened, and the stream is re-authorized every few seconds anyway.
//
//   - admission: the person is a live member of the Hub (short transaction, none is held while streaming); the companies are the live (Hub, company) pairs
//     of their grants (hub_reach), one NATS subject per company, nothing else is subscribed;
//   - a contract limited to some queues: an event of a conversation outside the scope is not signalled (the visibility is asked of the database under
//     the person's own session, reused for a few seconds);
//   - every Recheck the credential, the membership and the set of companies are asked again: a company that left is unsubscribed, a new one is subscribed,
//     and a person who lost the Hub is cut off;
//   - CP.09/HML.04: the screen is told `event: access` (content-free) whenever the reach is found different: on the database's nudge, on the periodic look (the safety
//     net for a nudge that never came), once right after the nudge subscription exists (a change between admission and subscription), and, best effort, just before
//     a stream is cut because the access is gone;
//   - bounded: signals are coalesced (at most one every MinInterval), a keepalive, a maximum lifetime (the client reconnects), a limit of streams per person
//     and per process, a deadline on every write.
type EventsOptions struct {
	Recheck         time.Duration // credential, membership and companies are asked again this often (default 15s)
	MinInterval     time.Duration // at most one signal per interval (default 2s)
	Keepalive       time.Duration // comment line so proxies keep the connection (default 20s)
	MaxLifetime     time.Duration // the stream ends after this long and the client reconnects (default 30m)
	WriteTimeout    time.Duration // deadline armed before every write (default 15s)
	DatabaseTimeout time.Duration // every lookup (default 5s)
	VisibilityTTL   time.Duration // how long "this conversation is visible to the person" is reused (default 10s)
	MaxPerUser      int           // concurrent streams per person (default 4)
	MaxTotal        int           // concurrent streams per process (default 500)
	MaxCompanies    int           // companies followed by one stream (default 100); the rest keep the list's own poll
	// SessionRecheck re-validates the credential the stream was opened with; an error ends the stream. nil skips it.
	SessionRecheck func(ctx context.Context, p *authn.Principal) error
}

// lostGrace is how long the watchdog waits for the event loop to write the final `access` frame before closing the stream regardless.
const lostGrace = time.Second

var (
	eventsOpened  = opsmetrics.NewCounter("omnira_hub_events_streams_total", "Hub change-signal streams by how they began or ended", "outcome", "opened", "refused_limit", "refused_access", "ended_access_lost", "ended_lifetime")
	eventsSignals = opsmetrics.NewCounter("omnira_hub_events_signals_total", "Change signals written to Hub streams", "")
)

type eventsConfig struct {
	nc      *nats.Conn
	opts    EventsOptions
	signals *AccessSignals // optional (CP.09): the database's "access rows of this Hub changed" nudge; nil keeps the periodic re-check alone

	mu      sync.Mutex
	perUser map[uuid.UUID]int
	total   int
}

// WithEvents mounts the change signal (needs NATS). Without it the route is not served and the tab keeps polling.
func (h *HTTPHandler) WithEvents(nc *nats.Conn, opts EventsOptions) *HTTPHandler {
	if opts.Recheck <= 0 {
		opts.Recheck = 15 * time.Second
	}
	if opts.MinInterval <= 0 {
		opts.MinInterval = 2 * time.Second
	}
	if opts.Keepalive <= 0 {
		opts.Keepalive = 20 * time.Second
	}
	if opts.MaxLifetime <= 0 {
		opts.MaxLifetime = 30 * time.Minute
	}
	if opts.WriteTimeout <= 0 {
		opts.WriteTimeout = 15 * time.Second
	}
	if opts.DatabaseTimeout <= 0 {
		opts.DatabaseTimeout = 5 * time.Second
	}
	if opts.VisibilityTTL <= 0 {
		opts.VisibilityTTL = 10 * time.Second
	}
	if opts.MaxPerUser <= 0 {
		opts.MaxPerUser = 4
	}
	if opts.MaxTotal <= 0 {
		opts.MaxTotal = 500
	}
	if opts.MaxCompanies <= 0 {
		opts.MaxCompanies = 100
	}
	h.events = &eventsConfig{nc: nc, opts: opts, perUser: map[uuid.UUID]int{}}
	return h
}

// WithAccessSignals lets the streams re-check the person's access the moment the database says the Hub's authorization rows changed (CP.09: a revoked agent's open screen
// learns in about a second instead of at the next periodic re-check). It only shortens the delay: the re-check it triggers is the same one the timer runs. Call after WithEvents.
func (h *HTTPHandler) WithAccessSignals(a *AccessSignals) *HTTPHandler {
	if h.events != nil {
		h.events.signals = a
	}
	return h
}

func (e *eventsConfig) acquire(user uuid.UUID) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.total >= e.opts.MaxTotal || e.perUser[user] >= e.opts.MaxPerUser {
		return false
	}
	e.total++
	e.perUser[user]++
	return true
}

func (e *eventsConfig) release(user uuid.UUID) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.total--
	if e.perUser[user]--; e.perUser[user] <= 0 {
		delete(e.perUser, user)
	}
}

// reach is one company the person serves through THIS Hub, as the database says right now, with the queues THIS Hub's contract allows.
type reach struct {
	tenant       uuid.UUID
	unrestricted bool     // the contract names no queue list: every event of the company may be signalled
	queues       []string // otherwise, the queues the contract lists (canonical text)
	groups       bool     // ADR-0062 G4: group.read through THIS Hub (grant AND contract ceiling): events of the company's group conversations may be signalled
	// What the person may DO through this Hub in this company (HML.04): the effective delegated keys (grant AND contract ceiling, sorted) and the grant's own switches
	// (reply capability, validity). They never widen what is signalled; they are compared so that narrowing ONE key, with the company still in reach, is noticed by the
	// periodic look too (a lost nudge must not leave an open Copilot panel on stale permissions).
	perms string
	grant string
}

// reachOf asks, in a short transaction under the person's own session, whether they are a live member of the Hub and which companies they serve through it.
func (h *HTTPHandler) reachOf(ctx context.Context, actor, hubID uuid.UUID) ([]reach, error) {
	var out []reach
	err := platformdb.WithTenantSession(ctx, h.pool, actor, false, func(c context.Context) error {
		if err := h.authz.AuthorizeHubMember(c, actor, hubID); err != nil {
			return err
		}
		rows, err := platformdb.QuerierFromContext(c, h.pool).Query(c, `SELECT tenant_id, unrestricted, queue_texts, COALESCE('group.read' = ANY (delegated_permissions(tenant_id, $2, $1)) AND group_conversation_hub_reach(tenant_id, NULL, false), false),
			COALESCE(array_to_string(delegated_permissions(tenant_id, $2, $1), ','), ''),
			COALESCE((SELECT string_agg(g.id::text || ':' || g.status || ':' || g.can_reply::text || ':' || COALESCE(g.valid_until::text, ''), ';' ORDER BY g.id)
			          FROM effective_access_grants g WHERE g.hub_id = $1 AND g.user_id = $2 AND g.tenant_id = hub_reach.tenant_id), '')
			FROM hub_reach() WHERE hub_id = $1 ORDER BY tenant_id`, hubID, actor)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r reach
			if err := rows.Scan(&r.tenant, &r.unrestricted, &r.queues, &r.groups, &r.perms, &r.grant); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

// queueOf reads the queue of a conversation the person can read at all (their own session, RLS applies). found=false: not readable or not there. A conversation
// with no queue answers found=true and "" (it is in no queue a contract can list).
func (h *HTTPHandler) queueOf(ctx context.Context, actor, tenant, conversation uuid.UUID) (queue string, found bool, err error) {
	err = platformdb.WithTenantSession(ctx, h.pool, actor, false, func(c context.Context) error {
		var q *string
		e := platformdb.QuerierFromContext(c, h.pool).QueryRow(c, `SELECT queue_id::text FROM conversations WHERE tenant_id = $1 AND id = $2`, tenant, conversation).Scan(&q)
		if errors.Is(e, pgx.ErrNoRows) {
			return nil
		}
		if e != nil {
			return e
		}
		found = true
		if q != nil {
			queue = *q
		}
		return nil
	})
	return queue, found, err
}

func sameKeys(a, b map[string]bool) bool {
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return len(a) == len(b)
}

// company is what the stream knows about one served company.
type company struct {
	unrestricted bool
	queues       map[string]bool
	groups       bool
	perms, grant string
}

type queueAnswer struct {
	queue string
	found bool
	at    time.Time
}

// StreamEvents serves the change signal. Mount it behind the authentication middleware ONLY (never behind UserSessionMiddleware: that holds a database
// transaction for the whole request, and a stream lasts minutes).
func (h *HTTPHandler) StreamEvents(w http.ResponseWriter, r *http.Request) {
	ev := h.events
	if ev == nil || ev.nc == nil {
		httpError(w, "not found", http.StatusNotFound)
		return
	}
	principal, err := authn.FromContext(r.Context())
	if err != nil || principal.UserID == uuid.Nil {
		httpError(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	hubID, err := uuid.Parse(r.PathValue("hub_id"))
	if err != nil || r.URL.Query().Has("tenant_id") {
		httpError(w, "invalid request", http.StatusBadRequest)
		return
	}
	actor := principal.UserID
	if !ratelimit.EnforceUser(w, r, actor) {
		return
	}
	if _, ok := w.(http.Flusher); !ok {
		httpError(w, "streaming not supported", http.StatusInternalServerError)
		return
	}
	adm, cancelAdm := context.WithTimeout(r.Context(), ev.opts.DatabaseTimeout*2)
	current, err := h.reachOf(adm, actor, hubID)
	cancelAdm()
	if err != nil {
		eventsOpened.Inc("refused_access")
		writeAccessError(w, err) // one answer for no Hub, not a member, no grant: 404
		return
	}
	if !ev.acquire(actor) {
		eventsOpened.Inc("refused_limit")
		w.Header().Set("Retry-After", "5")
		httpError(w, "too many realtime connections", http.StatusTooManyRequests)
		return
	}
	defer ev.release(actor)

	var watchdog sync.WaitGroup
	defer watchdog.Wait() // runs AFTER stop(): the watchdog never touches the response once the handler has returned
	ctx, stop := context.WithCancel(r.Context())
	defer stop()
	rc := http.NewResponseController(w)
	var closing atomic.Bool // set the moment the watchdog ends the stream: nothing is written after it
	write := func(b []byte) bool {
		if closing.Load() {
			return false
		}
		_ = rc.SetWriteDeadline(time.Now().Add(ev.opts.WriteTimeout))
		if closing.Load() { // the watchdog closed the stream between the check and the arming: its "now" deadline must win
			_ = rc.SetWriteDeadline(time.Now())
			return false
		}
		if _, err := w.Write(b); err != nil {
			return false
		}
		return rc.Flush() == nil
	}

	// One subscription per company (bounded); callbacks only note that something arrived (a full channel already means "pending").
	type arrival struct {
		tenant, conversation uuid.UUID
		group                bool // the bridge marked it as an event of a WhatsApp group's conversation (from the database)
	}
	arrivals := make(chan arrival, 128)
	var mu sync.Mutex // guards companies, subs and cache
	companies := map[uuid.UUID]company{}
	subs := map[uuid.UUID]*nats.Subscription{}
	cache := map[[2]uuid.UUID]queueAnswer{}
	// apply makes the subscriptions follow the person's reach. changed: the reach differs from what the stream knew (a company came or left, or its scope changed).
	apply := func(now []reach) (ok, changed bool) {
		mu.Lock()
		defer mu.Unlock()
		if len(now) > ev.opts.MaxCompanies {
			log.Printf("hub events: %d companies for one person, following the first %d (the list keeps its own poll for the rest)", len(now), ev.opts.MaxCompanies)
			now = now[:ev.opts.MaxCompanies]
		}
		want := map[uuid.UUID]bool{}
		for _, c := range now {
			want[c.tenant] = true
			q := map[string]bool{}
			for _, id := range c.queues {
				q[id] = true
			}
			prev, had := companies[c.tenant]
			if !had || prev.groups != c.groups || prev.perms != c.perms || prev.grant != c.grant || prev.unrestricted != c.unrestricted || len(prev.queues) != len(q) || !sameKeys(prev.queues, q) {
				changed = true
			}
			if had && (prev.unrestricted != c.unrestricted || len(prev.queues) != len(q) || !sameKeys(prev.queues, q)) {
				for key := range cache { // what was learned under the old list is forgotten
					if key[0] == c.tenant {
						delete(cache, key)
					}
				}
			}
			companies[c.tenant] = company{unrestricted: c.unrestricted, queues: q, groups: c.groups, perms: c.perms, grant: c.grant}
			if subs[c.tenant] != nil {
				continue
			}
			tenant := c.tenant
			sub, err := ev.nc.Subscribe("inbox.events."+tenant.String()+".*", func(m *nats.Msg) {
				// subject = inbox.events.<tenant>.<conversation>: the pair was verified by the realtime bridge before it was published
				parts := strings.Split(m.Subject, ".")
				if len(parts) != 4 {
					return
				}
				conv, err := uuid.Parse(parts[3])
				if err != nil {
					return
				}
				// GROUPCONV.2 (ADR-0062): the bridge marks the events of a WhatsApp group's conversation from the database; since G4 they are signalled
				// only when this Hub delegates group.read to the person (decided in visible, against the company's current answer)
				var kind struct {
					Group bool `json:"group"`
				}
				if json.Unmarshal(m.Data, &kind) != nil {
					return
				}
				select {
				case arrivals <- arrival{tenant: tenant, conversation: conv, group: kind.Group}:
				default: // the loop is behind: it will signal once for the whole burst
				}
			})
			if err != nil {
				log.Printf("hub events: subscribe failed: %v", err)
				return false, changed
			}
			subs[c.tenant] = sub
		}
		for tenant, sub := range subs {
			if !want[tenant] {
				_ = sub.Unsubscribe()
				delete(subs, tenant)
				delete(companies, tenant)
				changed = true
			}
		}
		// what was learned about a conversation of a company that left (or of one whose queue list changed) is forgotten with it
		for key := range cache {
			if _, ok := companies[key[0]]; !ok {
				delete(cache, key)
			}
		}
		return true, changed
	}
	defer func() {
		mu.Lock()
		for _, s := range subs {
			_ = s.Unsubscribe()
		}
		mu.Unlock()
	}()
	if ok, _ := apply(current); !ok {
		httpError(w, "failed to subscribe", http.StatusInternalServerError)
		return
	}

	// The relationship is asked again APART from the event loop, so a slow write or a backlog of events cannot postpone a revocation.
	accessChanged := make(chan struct{}, 1) // the watchdog asks the event loop (the only writer) to tell the screen that the access rows changed
	lost := make(chan struct{}, 1)          // ... and, when the access is gone, to say so before the stream is closed (best effort)
	lostDone := make(chan struct{})         // closed by the event loop once it tried to write that
	watchdog.Add(1)
	go func() {
		defer watchdog.Done()
		every := ev.opts.Recheck - ev.opts.DatabaseTimeout
		if every <= 0 {
			every = ev.opts.Recheck / 2
		}
		tick := time.NewTicker(every)
		defer tick.Stop()
		// the database's nudge (CP.09): the Hub's authorization rows changed; the same re-check runs now, after a short settle so a burst of changes costs one
		var nudge <-chan struct{}
		if ev.signals != nil {
			ch, unsubscribe := ev.signals.Subscribe(hubID)
			defer unsubscribe()
			nudge = ch
		}
		var settle <-chan time.Time
		recheck := func() (alive, changed bool) {
			c, cancel := context.WithTimeout(ctx, ev.opts.DatabaseTimeout)
			defer cancel()
			alive = true
			if ev.opts.SessionRecheck != nil {
				if err := ev.opts.SessionRecheck(c, principal); err != nil && !errors.Is(err, context.Canceled) {
					alive = false
				}
			}
			if alive {
				now, err := h.reachOf(c, actor, hubID)
				if alive = err == nil; alive { // fail closed: a membership that cannot be confirmed ends the stream
					alive, changed = apply(now)
				}
			}
			return alive, changed
		}
		tellScreen := func() {
			select {
			case accessChanged <- struct{}{}:
			default:
			}
		}
		// the access is gone: the screen is told (the event loop writes it, as the only writer; a client that is not reading cannot hold the stream open past lostGrace), then
		// the stream ends. Without the frame the screen only learned from the reconnection's 404, a second later at best.
		lose := func() {
			eventsOpened.Inc("ended_access_lost")
			select {
			case lost <- struct{}{}:
			default:
			}
			select {
			case <-lostDone:
			case <-time.After(lostGrace):
			case <-ctx.Done():
			}
			closing.Store(true)
			stop()
			_ = rc.SetWriteDeadline(time.Now()) // a write blocked on a client that is not reading fails now
		}
		// What changed between the admission (read before this subscription existed) and now is asked ONCE, right after Subscribe: a revocation that committed in that gap
		// sent its nudge to nobody, and the periodic re-check is seconds away.
		if alive, changed := recheck(); !alive {
			if ctx.Err() == nil {
				lose()
			}
			return
		} else if changed {
			tellScreen()
		}
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				// the safety net for a nudge that never came (a dead LISTEN connection, a lost notification): when the periodic look finds the reach different, the screen is told too
				alive, changed := recheck()
				if !alive && ctx.Err() == nil {
					lose()
					return
				}
				if alive && changed {
					tellScreen()
				}
			case <-nudge:
				if settle == nil {
					settle = time.After(250 * time.Millisecond)
				}
			case <-settle:
				settle = nil
				if alive, _ := recheck(); !alive {
					if ctx.Err() == nil {
						lose()
					}
					return
				}
				// still served: the screen is told to ask the API again (a change may have narrowed what it may do without ending the stream)
				tellScreen()
			}
		}
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	if !write([]byte("retry: 5000\n: connected\n\n")) {
		return
	}
	eventsOpened.Inc("opened")

	// May this arrival be signalled to THIS person through THIS Hub? The company must still be served, and when the contract lists queues the conversation's
	// queue must be one of them. The queue is read under the person's session, but the VERDICT is taken against this Hub's list, so a direct membership or
	// another Hub with a wider scope cannot widen it.
	visible := func(a arrival) bool {
		mu.Lock()
		c, ok := companies[a.tenant]
		e, hit := cache[[2]uuid.UUID{a.tenant, a.conversation}]
		mu.Unlock()
		if !ok {
			return false // a company that left, or an event that was already queued when it left
		}
		if a.group && !c.groups {
			return false // ADR-0062 G4: no group.read through this Hub, no signal of a group conversation
		}
		if c.unrestricted {
			return true
		}
		if !hit || time.Since(e.at) >= ev.opts.VisibilityTTL {
			qc, cancel := context.WithTimeout(ctx, ev.opts.DatabaseTimeout)
			queue, found, err := h.queueOf(qc, actor, a.tenant, a.conversation)
			cancel()
			if err != nil {
				return false // fail closed: no signal
			}
			e = queueAnswer{queue: queue, found: found, at: time.Now()}
			mu.Lock()
			if _, still := companies[a.tenant]; still {
				if len(cache) > 4096 {
					cache = map[[2]uuid.UUID]queueAnswer{}
				}
				cache[[2]uuid.UUID{a.tenant, a.conversation}] = e
			}
			c, ok = companies[a.tenant] // the scope may have changed while the query ran
			mu.Unlock()
			if !ok {
				return false
			}
		}
		return e.found && c.queues[e.queue]
	}

	lifetime := time.NewTimer(ev.opts.MaxLifetime)
	defer lifetime.Stop()
	keepalive := time.NewTicker(ev.opts.Keepalive)
	defer keepalive.Stop()
	var pending bool
	var lastSignal time.Time
	var flush <-chan time.Time // armed when a signal is owed but the minimum interval has not passed
	signal := func() bool {
		pending = false
		flush = nil
		lastSignal = time.Now()
		eventsSignals.Inc("")
		return write([]byte("event: changed\ndata: {}\n\n"))
	}
	for {
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-lifetime.C:
			eventsOpened.Inc("ended_lifetime")
			return
		case a := <-arrivals:
			if !visible(a) {
				continue
			}
			pending = true
			if wait := ev.opts.MinInterval - time.Since(lastSignal); wait > 0 {
				if flush == nil {
					flush = time.After(wait)
				}
				continue
			}
			if !signal() {
				return
			}
		case <-flush:
			if pending && !signal() {
				return
			}
		case <-lost:
			// best effort: the person lost the Hub (or the credential): say so, content-free, then close
			eventsSignals.Inc("")
			_ = write([]byte("event: access\ndata: {}\n\n"))
			close(lostDone)
			return
		case <-accessChanged:
			// not subject to the minimum interval of ordinary signals: it is what closes a revoked screen
			eventsSignals.Inc("")
			if !write([]byte("event: access\ndata: {}\n\n")) {
				return
			}
		case <-keepalive.C:
			if !write([]byte(": keepalive\n\n")) {
				return
			}
		}
	}
}
