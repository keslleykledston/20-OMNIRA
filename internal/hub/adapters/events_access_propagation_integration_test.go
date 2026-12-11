package adapters_test

// HML.04 / CJ27: how fast a revoked agent's open screen is told, and that it is told on EVERY path (not only the database's nudge). Real PostgreSQL (application role,
// RLS), real NATS, the production listener. Cases:
//   - healthy channel: revoke -> `event: access` within 1 s, measured over several revocations;
//   - the LISTEN connection dies (repeatedly): every loss recovers within ~1 s and re-nudges (the backoff starts over after a healthy connection);
//   - the nudge is lost (listener not running): the periodic look finds the reach different and tells the screen itself; an unchanged reach stays silent;
//   - two replicas: independent listeners/handlers, each tells its own streams; one with a dead listener is still told by its own periodic look;
//   - a revocation that commits between the stream's admission and its nudge subscription is not missed;
//   - a re-check that fails (fail closed) says `access` before the stream is closed;
//   - the per-person limit frees a slot the moment the client disconnects.

import (
	"bufio"
	"context"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	hubadapters "github.com/omnira/omnira/internal/hub/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
)

const accessFrame = "event: access|data: {}"

func (w *world) listeners() int {
	return w.count(`SELECT count(*) FROM pg_stat_activity WHERE query LIKE 'LISTEN omnira_hub_access%'`)
}

func (w *world) waitListeners(want int) {
	w.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for w.listeners() < want {
		if time.Now().After(deadline) {
			w.t.Fatalf("the listener never connected (%d of %d)", w.listeners(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// killListeners terminates every LISTEN connection of the database (a network drop, a restart of the database, a failover).
func (w *world) killListeners() {
	w.exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE query LIKE 'LISTEN omnira_hub_access%'`)
}

// replica is one API process: its own handler, its own NATS connection, its own nudge listener (run=false: the listener never starts, i.e. every nudge is lost).
func (w *world) replica(t *testing.T, opts hubadapters.EventsOptions, run bool) *evAPI {
	t.Helper()
	api := w.eventsAPI(t, opts)
	s := hubadapters.NewAccessSignals(w.app)
	if run {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		go s.Run(ctx)
	}
	api.withSignals(s)
	return api
}

// openC is open() with a client the test can disconnect.
func (a *evAPI) openC(t *testing.T, user uuid.UUID) (*evStream, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, a.srv.URL+"/api/v1/hubs/"+a.w.hub.String()+"/events", nil)
	req.Header.Set("X-Test-User", user.String())
	res, err := http.DefaultClient.Do(req)
	a.w.must(err)
	t.Cleanup(func() { res.Body.Close() })
	s := &evStream{status: res.StatusCode, frames: make(chan string, 64), closed: make(chan struct{})}
	go func() {
		defer close(s.closed)
		r := bufio.NewReader(res.Body)
		var frame []string
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				if len(frame) > 0 {
					s.frames <- strings.Join(frame, "|")
				}
				frame = nil
				continue
			}
			if !strings.HasPrefix(line, ":") && !strings.HasPrefix(line, "retry:") {
				frame = append(frame, line)
			}
		}
	}()
	if res.StatusCode == 200 {
		time.Sleep(100 * time.Millisecond)
	}
	return s, cancel
}

// expectAccess waits for the access frame and returns how long it took.
func (s *evStream) expectAccess(t *testing.T, within time.Duration, what string) time.Duration {
	t.Helper()
	start := time.Now()
	if f := s.next(within); f != accessFrame {
		t.Fatalf("%s: frame = %q within %s, want the content-free access event", what, f, within)
	}
	return time.Since(start)
}

func quietRecheckOpts() hubadapters.EventsOptions {
	return hubadapters.EventsOptions{Recheck: time.Hour, MinInterval: 150 * time.Millisecond, Keepalive: time.Hour, VisibilityTTL: 50 * time.Millisecond, MaxPerUser: 4,
		SessionRecheck: func(context.Context, *authn.Principal) error { return nil }}
}

func summary(d []time.Duration) string {
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	return "n=" + strconv.Itoa(len(d)) + " min=" + d[0].Round(time.Millisecond).String() + " median=" + d[len(d)/2].Round(time.Millisecond).String() + " max=" + d[len(d)-1].Round(time.Millisecond).String()
}

// Healthy channel: the periodic look is an hour away, so every frame comes from the database's nudge. The reach of the person does not change (the grant is only
// narrowed), exactly the case the periodic look cannot see.
func TestHubEventsAccessPropagation_HealthyChannelTellsTheScreenWithinOneSecond(t *testing.T) {
	w := newWorld(t)
	alice := w.hubAgent("alice-latency")
	grant := w.grantReply(alice, "A")
	api := w.replica(t, quietRecheckOpts(), true)
	w.waitListeners(1)
	s, _ := api.openC(t, alice)
	if s.status != 200 {
		t.Fatalf("open: %d", s.status)
	}
	var took []time.Duration
	for i := 0; i < 10; i++ {
		start := time.Now()
		w.exec(`UPDATE effective_access_grants SET can_reply = $2 WHERE id = $1`, grant, i%2 == 1)
		d := s.expectAccess(t, 3*time.Second, "revocation")
		if total := time.Since(start); total > time.Second {
			t.Errorf("revocation %d: commit -> access frame took %s (> 1 s)", i, total)
		}
		took = append(took, time.Since(start))
		_ = d
		time.Sleep(60 * time.Millisecond)
	}
	t.Logf("MEASURED healthy channel, commit -> access frame: %s", summary(took))
}

// The listener's connection is lost, again and again: every loss is recovered fast (the backoff used to keep doubling for the life of the process: 1 s, 2 s, 4 s...) and
// the reconnection re-nudges every stream, so a change made while the listener was away still reaches the screen.
func TestHubEventsAccessPropagation_ListenReconnectionAfterEveryLoss(t *testing.T) {
	w := newWorld(t)
	alice := w.hubAgent("alice-reconnect")
	grant := w.grantReply(alice, "A")
	api := w.replica(t, quietRecheckOpts(), true)
	w.waitListeners(1)
	s, _ := api.openC(t, alice)
	var took []time.Duration
	for i := 0; i < 4; i++ {
		start := time.Now()
		w.killListeners()
		w.exec(`UPDATE effective_access_grants SET can_reply = $2 WHERE id = $1`, grant, i%2 == 1) // committed while the listener is gone, or just back
		s.expectAccess(t, 4*time.Second, "after the listener was lost")
		d := time.Since(start)
		took = append(took, d)
		if d > 1500*time.Millisecond {
			t.Errorf("loss %d: change -> access frame took %s (> 1.5 s): the reconnection is not starting over", i, d)
		}
		for s.next(400*time.Millisecond) != "" { // drain the reconnection's own nudge
		}
		w.waitListeners(1)
		// and the channel is healthy again: a plain change arrives the normal way
		start = time.Now()
		w.exec(`UPDATE effective_access_grants SET can_reply = $2 WHERE id = $1`, grant, i%2 == 0)
		s.expectAccess(t, 3*time.Second, "after the listener came back")
		if d := time.Since(start); d > time.Second {
			t.Errorf("loss %d: a change after the return took %s", i, d)
		}
		for s.next(300*time.Millisecond) != "" {
		}
	}
	t.Logf("MEASURED LISTEN lost -> access frame (change committed during the outage): %s", summary(took))
}

// The nudge never arrives (listener not running, which is also what a lost notification looks like): the periodic look must find the reach different and tell the screen
// itself. Before the fix it only reverified and stayed silent, so only the screen's own 15 s poll closed the panel.
func TestHubEventsAccessPropagation_PeriodicLookTellsTheScreenWhenTheNudgeIsLost(t *testing.T) {
	w := newWorld(t)
	alice := w.hubAgent("alice-lost")
	grant := w.grantReply(alice, "A")
	opts := quietRecheckOpts()
	opts.Recheck = 400 * time.Millisecond
	api := w.replica(t, opts, false)
	s, _ := api.openC(t, alice)
	if f := s.next(900 * time.Millisecond); f != "" {
		t.Fatalf("an unchanged reach must stay silent, got %q", f)
	}
	start := time.Now()
	w.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, grant)
	d := s.expectAccess(t, 3*time.Second, "reach changed, nudge lost")
	t.Logf("MEASURED nudge lost, only the periodic look (every ~%s): commit -> access frame %s", opts.Recheck/2, time.Since(start).Round(time.Millisecond))
	_ = d
	if f := s.next(900 * time.Millisecond); f != "" {
		t.Fatalf("the periodic look repeated itself with nothing new: %q", f)
	}
}

// Two replicas: each has its own listener and its own streams; one change reaches both. A replica whose listener is dead is still told by its own periodic look.
func TestHubEventsAccessPropagation_TwoReplicasAreInformedIndependently(t *testing.T) {
	w := newWorld(t)
	alice := w.hubAgent("alice-replicas")
	grant := w.grantReply(alice, "A")
	opts := quietRecheckOpts()
	r1 := w.replica(t, opts, true)
	opts2 := quietRecheckOpts()
	opts2.Recheck = 600 * time.Millisecond
	r2 := w.replica(t, opts2, false) // its listener never runs
	r3 := w.replica(t, opts, true)
	w.waitListeners(2)
	s1, _ := r1.openC(t, alice)
	s2, _ := r2.openC(t, alice)
	s3, _ := r3.openC(t, alice)
	start := time.Now()
	w.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, grant)
	d1 := s1.expectAccess(t, 3*time.Second, "replica 1 (nudge)")
	d3 := s3.expectAccess(t, 3*time.Second, "replica 3 (nudge)")
	s2.expectAccess(t, 3*time.Second, "replica 2 (periodic look only)")
	t.Logf("MEASURED two replicas, one change: replica1 %s, replica3 %s (nudge); replica2 %s (dead listener, periodic look)", d1.Round(time.Millisecond), d3.Round(time.Millisecond), time.Since(start).Round(time.Millisecond))
	if time.Since(start) > 2*time.Second {
		t.Errorf("all replicas took %s", time.Since(start))
	}
}

// The change commits AFTER the stream's admission read the reach and BEFORE its nudge subscription exists: its notification went to nobody. The look right after Subscribe
// finds the reach different. (No listener at all here, so only that look can tell the screen; the periodic look is an hour away.)
func TestHubEventsAccessPropagation_RevocationBetweenAdmissionAndSubscribe(t *testing.T) {
	w := newWorld(t)
	alice := w.hubAgent("alice-gap")
	grant := w.grantReply(alice, "A")
	api := w.eventsAPI(t, quietRecheckOpts())
	signals := hubadapters.NewAccessSignals(w.app)
	api.withSignals(signals)
	release := signals.HoldSubscriptionsForTest() // the stream's Subscribe waits here, after its admission
	released := false
	defer func() {
		if !released {
			release()
		}
	}()
	s, _ := api.openC(t, alice) // 200: the admission passed with the company still served
	if s.status != 200 {
		t.Fatalf("open: %d", s.status)
	}
	w.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, grant)
	released = true
	release()
	start := time.Now()
	s.expectAccess(t, 3*time.Second, "revocation between admission and subscription")
	t.Logf("MEASURED revocation in the admission->subscribe gap: access frame %s after the subscription", time.Since(start).Round(time.Millisecond))
}

// A re-check that cannot confirm the access (here a credential check that fails) closes the stream fail-closed; the screen is told first (best effort), not only by the
// 404 of its reconnection.
func TestHubEventsAccessPropagation_FailedRecheckSaysAccessBeforeClosing(t *testing.T) {
	w := newWorld(t)
	alice := w.hubAgent("alice-fail")
	w.grantReply(alice, "A")
	var fail atomic.Bool
	opts := quietRecheckOpts()
	opts.Recheck = 400 * time.Millisecond
	opts.SessionRecheck = func(context.Context, *authn.Principal) error {
		if fail.Load() {
			return errors.New("transient")
		}
		return nil
	}
	api := w.replica(t, opts, false)
	s, _ := api.openC(t, alice)
	if f := s.next(600 * time.Millisecond); f != "" {
		t.Fatalf("quiet stream sent %q", f)
	}
	start := time.Now()
	fail.Store(true)
	s.expectAccess(t, 3*time.Second, "failed recheck")
	if !s.endsWithin(2 * time.Second) {
		t.Fatal("the stream outlived the failed re-check")
	}
	t.Logf("MEASURED failed re-check -> access frame + close: %s", time.Since(start).Round(time.Millisecond))
}

// Membership removed: the screen is told, then the stream closes (the reconnection then reads 404).
func TestHubEventsAccessPropagation_MembershipRemovedSaysAccessThenCloses(t *testing.T) {
	w := newWorld(t)
	alice := w.hubAgent("alice-leaves")
	w.grantReply(alice, "A")
	api := w.replica(t, quietRecheckOpts(), true)
	w.waitListeners(1)
	s, _ := api.openC(t, alice)
	start := time.Now()
	w.exec(`DELETE FROM hub_memberships WHERE hub_id = $1 AND user_id = $2`, w.hub, alice)
	s.expectAccess(t, 3*time.Second, "membership removed")
	if !s.endsWithin(2 * time.Second) {
		t.Fatal("the stream outlived the membership")
	}
	t.Logf("MEASURED membership removed -> access frame + close: %s", time.Since(start).Round(time.Millisecond))
}

// The per-person limit (MaxPerUser) frees the slot as soon as the client disconnects: tests that left their streams open used to starve the next ones (429, then backoff).
func TestHubEventsAccessPropagation_LimitFreesTheSlotOnDisconnect(t *testing.T) {
	w := newWorld(t)
	alice := w.hubAgent("alice-limit")
	w.grantReply(alice, "A")
	opts := quietRecheckOpts()
	opts.MaxPerUser = 2
	api := w.replica(t, opts, true)
	s1, cancel1 := api.openC(t, alice)
	s2, _ := api.openC(t, alice)
	if s1.status != 200 || s2.status != 200 {
		t.Fatalf("first two: %d %d", s1.status, s2.status)
	}
	if s3, _ := api.openC(t, alice); s3.status != http.StatusTooManyRequests {
		t.Fatalf("third: %d, want 429", s3.status)
	}
	cancel1()
	start := time.Now()
	for {
		s4, _ := api.openC(t, alice)
		if s4.status == 200 {
			break
		}
		if time.Since(start) > 2*time.Second {
			t.Fatalf("the slot was not freed within 2 s of the disconnect (last status %d)", s4.status)
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("MEASURED disconnect -> slot free: %s", time.Since(start).Round(time.Millisecond))
}

// A permission is revoked or reduced while the company stays in reach (the listener is dead, so only the periodic look can tell the screen): before, the look compared companies,
// queues and group.read only, so an open Copilot panel stayed on stale permissions until the listener came back. Now the effective keys (grant AND contract ceiling) and the
// grant's own switches are part of what the look compares.
func TestHubEventsAccessPropagation_NarrowingOnePermissionIsToldByThePeriodicLook(t *testing.T) {
	w := newWorld(t)
	alice := w.hubAgent("alice-perms")
	grant := w.grantReply(alice, "A")
	keys := []string{"conversation.read", "copilot.use", "ticket.read"}
	w.ceiling("A", keys...)
	w.grantKeys(grant, keys...)
	opts := quietRecheckOpts()
	opts.Recheck = 400 * time.Millisecond // the look runs every 200 ms; "<= 1 tick" is asserted as 1 s here, with a loaded host's margin
	api := w.replica(t, opts, false)      // the listener is dead: no nudge reaches the stream
	s, _ := api.openC(t, alice)
	if f := s.next(700 * time.Millisecond); f != "" {
		t.Fatalf("unchanged permissions must stay silent, got %q", f)
	}
	reachBefore := w.count(`SELECT count(*) FROM effective_access_grants WHERE id = $1 AND status = 'active'`, grant)

	t.Run("a key removed from the grant", func(t *testing.T) {
		start := time.Now()
		w.grantKeys(grant, "conversation.read", "copilot.use")
		s.expectAccess(t, time.Second, "grant key removed, company still in reach")
		t.Logf("MEASURED key removed from the grant, listener dead: access frame after %s", time.Since(start).Round(time.Millisecond))
	})
	t.Run("a key removed from the contract's ceiling", func(t *testing.T) {
		start := time.Now()
		w.ceiling("A", "conversation.read")
		s.expectAccess(t, time.Second, "ceiling narrowed, company still in reach")
		t.Logf("MEASURED key removed from the contract ceiling, listener dead: access frame after %s", time.Since(start).Round(time.Millisecond))
	})
	t.Run("the reply capability switched off", func(t *testing.T) {
		start := time.Now()
		w.exec(`UPDATE effective_access_grants SET can_reply = false WHERE id = $1`, grant)
		s.expectAccess(t, time.Second, "can_reply off, company still in reach")
		t.Logf("MEASURED reply capability off, listener dead: access frame after %s", time.Since(start).Round(time.Millisecond))
	})
	t.Run("widening is re-read (access) and closes nothing", func(t *testing.T) {
		w.ceiling("A", keys...)
		w.grantKeys(grant, keys...)
		s.expectAccess(t, time.Second, "permissions widened")
		for s.next(300*time.Millisecond) != "" {
		}
		select {
		case <-s.closed:
			t.Fatal("widening a permission closed the stream")
		default:
		}
		if f := s.next(700 * time.Millisecond); f != "" {
			t.Fatalf("nothing changed after the widening, got %q", f)
		}
	})
	if reachBefore != 1 {
		t.Fatalf("fixture: the company was not in reach")
	}
}
