package adapters_test

// CP.09 item 9, measured: the database nudges the Hub event streams when the rows that decide a Hub agent's access change, so an open screen learns in about a second
// instead of at the next periodic re-check. The periodic re-check is set to an hour here, so every frame below can only come from the nudge. What must hold:
//   - a change of the agent's grant, contract or membership reaches the open stream as `event: access` (no content), within a bound this test measures and logs;
//   - the removal of the membership ends the stream (the screen then reads 404 and drops the panel);
//   - a change in ANOTHER Hub does not nudge this one;
//   - with no nudge (the listener not running) nothing changes: the stream stays as before (the periodic re-check is the safety net).

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	hubadapters "github.com/omnira/omnira/internal/hub/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
)

func TestHubEventsAccessSignal(t *testing.T) {
	w := newWorld(t)
	w.connect("A")
	alice := w.hubAgent("alice-signal")
	grant := w.grantReply(alice, "A")

	signals := hubadapters.NewAccessSignals(w.app)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go signals.Run(ctx)
	deadline := time.Now().Add(10 * time.Second)
	for w.count(`SELECT count(*) FROM pg_stat_activity WHERE query LIKE 'LISTEN omnira_hub_access%'`) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the listener never connected")
		}
		time.Sleep(50 * time.Millisecond)
	}

	opts := hubadapters.EventsOptions{Recheck: time.Hour, MinInterval: 150 * time.Millisecond, Keepalive: time.Hour, VisibilityTTL: 50 * time.Millisecond, MaxPerUser: 4,
		SessionRecheck: func(context.Context, *authn.Principal) error { return nil }}
	api := w.eventsAPI(t, opts)
	api.withSignals(signals)

	stream := api.open(t, alice, "")
	if stream.status != 200 {
		t.Fatalf("open: %d", stream.status)
	}
	if f := stream.next(400 * time.Millisecond); f != "" {
		t.Fatalf("a quiet stream sent %q", f)
	}

	t.Run("a change of the agent's grant reaches the open stream at once, with no content", func(t *testing.T) {
		start := time.Now()
		w.exec(`UPDATE effective_access_grants SET can_reply = false WHERE id = $1`, grant)
		f := stream.next(5 * time.Second)
		took := time.Since(start)
		if f != "event: access|data: {}" {
			t.Fatalf("frame = %q, want the content-free access event", f)
		}
		if took > 3*time.Second {
			t.Errorf("the nudge took %s", took)
		}
		t.Logf("MEASURED grant change -> access event on the stream: %s (periodic re-check disabled)", took.Round(time.Millisecond))
	})

	t.Run("a contract change reaches it too, and a burst of changes costs few frames", func(t *testing.T) {
		start := time.Now()
		for i := 0; i < 20; i++ {
			w.exec(`UPDATE hub_tenant_service_contracts SET updated_at = now() WHERE id = $1`, w.contract["A"])
		}
		if f := stream.next(5 * time.Second); f != "event: access|data: {}" {
			t.Fatalf("frame = %q", f)
		}
		t.Logf("MEASURED contract change -> access event: %s", time.Since(start).Round(time.Millisecond))
		extra := 0
		for stream.next(600*time.Millisecond) != "" {
			extra++
		}
		if extra > 3 {
			t.Errorf("a burst of 20 changes produced %d more frames", extra)
		}
	})

	t.Run("a change in another Hub does not nudge this one", func(t *testing.T) {
		other := uuid.New()
		w.exec(`INSERT INTO service_hubs (id, name) VALUES ($1, 'other hub')`, other)
		w.exec(`UPDATE service_hubs SET name = 'other hub 2' WHERE id = $1`, other)
		if f := stream.next(900 * time.Millisecond); f != "" {
			t.Fatalf("another Hub's change reached this stream: %q", f)
		}
	})

	t.Run("removing the membership ends the stream (the screen then reads 404 and drops the panel)", func(t *testing.T) {
		start := time.Now()
		w.exec(`DELETE FROM hub_memberships WHERE hub_id = $1 AND user_id = $2`, w.hub, alice)
		if !stream.endsWithin(5 * time.Second) {
			t.Fatal("the stream outlived the membership")
		}
		t.Logf("MEASURED membership removal -> stream ended: %s", time.Since(start).Round(time.Millisecond))
	})
}
