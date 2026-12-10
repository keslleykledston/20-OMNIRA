package adapters_test

// The Hub's change signal (events.go) on a real PostgreSQL (application role, RLS) and a real NATS: a person receives "something changed" for the companies they
// serve through the Hub, for those only, nothing about WHAT changed, and loses it when the relationship ends.

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	hubadapters "github.com/omnira/omnira/internal/hub/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	"github.com/omnira/omnira/internal/testhelpers"
)

type evAPI struct {
	w   *world
	srv *httptest.Server
	nc  *nats.Conn
	h   *hubadapters.HTTPHandler
}

// withSignals gives the handler the database's access nudge (CP.09); the streams opened afterwards use it.
func (a *evAPI) withSignals(s *hubadapters.AccessSignals) { a.h.WithAccessSignals(s) }

func (w *world) eventsAPI(t *testing.T, opts hubadapters.EventsOptions) *evAPI {
	t.Helper()
	cfg := testhelpers.RequireIntegrationNATS(t)
	nc, err := nats.Connect(cfg.URL)
	w.must(err)
	t.Cleanup(nc.Close)
	h := hubadapters.NewHTTPHandler(w.app).WithEvents(nc, opts)
	mux := http.NewServeMux()
	mux.Handle("GET /api/v1/hubs/{hub_id}/events", http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if u, err := uuid.Parse(r.Header.Get("X-Test-User")); err == nil {
			r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{UserID: u, Subject: "u"}))
		}
		h.StreamEvents(rw, r)
	}))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &evAPI{w: w, srv: srv, nc: nc, h: h}
}

type evStream struct {
	status int
	frames chan string // the raw text of each frame that carries an event or data
	closed chan struct{}
}

func (a *evAPI) open(t *testing.T, user uuid.UUID, query string) *evStream {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, a.srv.URL+"/api/v1/hubs/"+a.w.hub.String()+"/events"+query, nil)
	if user != uuid.Nil {
		req.Header.Set("X-Test-User", user.String())
	}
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
		time.Sleep(200 * time.Millisecond) // the subscriptions are made before the first byte; give the broker a moment
	}
	return s
}

func (s *evStream) next(wait time.Duration) string {
	select {
	case f := <-s.frames:
		return f
	case <-time.After(wait):
		return ""
	}
}

// nextChange is next() that skips the content-free `access` frames: tests of WHICH changes are signalled do not care that the screen was also told the reach changed
// (that is asserted in events_access_propagation_integration_test.go).
func (s *evStream) nextChange(wait time.Duration) string {
	deadline := time.Now().Add(wait)
	for {
		f := s.next(time.Until(deadline))
		if f != "event: access|data: {}" {
			return f
		}
	}
}

func (s *evStream) endsWithin(d time.Duration) bool {
	select {
	case <-s.closed:
		return true
	case <-time.After(d):
		return false
	}
}

func (a *evAPI) publish(tenant, conv uuid.UUID) {
	body, _ := json.Marshal(map[string]any{"type": "message_received", "id": conv.String(), "timestamp": time.Now().UTC().Format(time.RFC3339Nano), "data": map[string]any{"message_id": "SECRET-BODY-REFERENCE"}})
	a.w.must(a.nc.Publish("inbox.events."+tenant.String()+"."+conv.String(), body))
	_ = a.nc.Flush()
}

var fastEvents = hubadapters.EventsOptions{Recheck: 250 * time.Millisecond, MinInterval: 150 * time.Millisecond, Keepalive: time.Hour, VisibilityTTL: 50 * time.Millisecond, MaxPerUser: 2}

// countedRechecks returns fastEvents with a SessionRecheck that counts, and a wait for one WHOLE recheck after the call:
// the stream asks the session at the START of every recheck, so two calls after a change prove one whole recheck (reach +
// new scope applied) finished since — no guess about how long a recheck takes on a loaded machine.
func countedRechecks(t *testing.T) (hubadapters.EventsOptions, func()) {
	var rechecks atomic.Int64
	opts := fastEvents
	opts.SessionRecheck = func(context.Context, *authn.Principal) error { rechecks.Add(1); return nil }
	return opts, func() {
		t.Helper()
		start := rechecks.Load()
		deadline := time.Now().Add(15 * time.Second)
		for rechecks.Load() < start+2 {
			if time.Now().After(deadline) {
				t.Fatal("the stream did not recheck within 15s")
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

func TestHubEvents_SignalsOnlyTheCompaniesThePersonServesAndNeverSaysWhat(t *testing.T) {
	w := newWorld(t)
	api := w.eventsAPI(t, fastEvents)
	agent := w.hubAgent("agent")
	w.grant(agent, "A")
	w.grant(agent, "B") // not C

	s := api.open(t, agent, "")
	if s.status != 200 {
		t.Fatalf("status %d", s.status)
	}
	api.publish(w.tenant["A"], w.conv["A"])
	if got := s.next(2 * time.Second); got != "event: changed|data: {}" {
		t.Fatalf("a company the person serves signalled %q, want exactly 'changed' with an empty object", got)
	}
	api.publish(w.tenant["B"], w.conv["B"])
	if got := s.next(2 * time.Second); got != "event: changed|data: {}" {
		t.Fatalf("the second served company signalled %q", got)
	}
	// a company the person does not serve: nothing, not even that something happened
	api.publish(w.tenant["C"], w.conv["C"])
	if got := s.next(600 * time.Millisecond); got != "" {
		t.Fatalf("a company the person does not serve signalled %q", got)
	}
	// nothing of the event travels: no id, no reference
	api.publish(w.tenant["A"], w.conv["A"])
	if got := s.next(2 * time.Second); strings.Contains(got, w.conv["A"].String()) || strings.Contains(got, w.tenant["A"].String()) || strings.Contains(got, "SECRET") {
		t.Fatalf("the signal leaked content: %q", got)
	}
}

func TestHubEvents_ABurstIsOneSignalAndAScopedContractHidesTheOtherQueues(t *testing.T) {
	w := newWorld(t)
	api := w.eventsAPI(t, fastEvents)
	agent := w.hubAgent("agent")
	w.grant(agent, "A")

	s := api.open(t, agent, "")
	for i := 0; i < 30; i++ {
		api.publish(w.tenant["A"], w.conv["A"])
	}
	n := 0
	for s.nextChange(700*time.Millisecond) != "" {
		n++
	}
	if n < 1 || n > 4 {
		t.Fatalf("30 events in a burst produced %d signals, want a few (coalesced)", n)
	}

	// the contract names only queue 1: a conversation of queue 2 (or of none) must not be signalled; one of queue 1 is
	w.queueScope("A", w.queue1["A"])
	time.Sleep(700 * time.Millisecond) // the scope is part of what the stream asks again every recheck
	api.publish(w.tenant["A"], w.conv["A2"])
	if got := s.nextChange(700 * time.Millisecond); got != "" {
		t.Fatalf("a conversation outside the contract's queues was signalled: %q", got)
	}
	api.publish(w.tenant["A"], w.conv["A"])
	if got := s.nextChange(2 * time.Second); got != "event: changed|data: {}" {
		t.Fatalf("a conversation inside the contract's queues was not signalled: %q", got)
	}
}

func TestHubEvents_TheRelationshipEndingEndsOrNarrowsTheStream(t *testing.T) {
	w := newWorld(t)
	api := w.eventsAPI(t, fastEvents)
	agent := w.hubAgent("agent")
	gA := w.grant(agent, "A")
	w.grant(agent, "B")

	s := api.open(t, agent, "")
	api.publish(w.tenant["B"], w.conv["B"])
	if s.nextChange(2*time.Second) == "" {
		t.Fatal("no signal before the revocation")
	}
	// the grant on B is revoked: B stops being signalled after the next recheck, A keeps working
	w.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE user_id = $1 AND tenant_id = $2`, agent, w.tenant["B"])
	time.Sleep(700 * time.Millisecond)
	api.publish(w.tenant["B"], w.conv["B"])
	if got := s.nextChange(700 * time.Millisecond); got != "" {
		t.Fatalf("a revoked company was still signalled: %q", got)
	}
	api.publish(w.tenant["A"], w.conv["A"])
	if s.nextChange(2*time.Second) == "" {
		t.Fatal("the company that is still served stopped being signalled")
	}
	// leaving the Hub ends the stream
	_ = gA
	w.exec(`DELETE FROM hub_memberships WHERE hub_id = $1 AND user_id = $2`, w.hub, agent)
	if !s.endsWithin(2 * time.Second) {
		t.Fatal("the stream outlived the person's membership of the Hub")
	}
}

func TestHubEvents_AdmissionAndLimits(t *testing.T) {
	w := newWorld(t)
	api := w.eventsAPI(t, fastEvents)
	agent := w.hubAgent("agent")
	w.grant(agent, "A")
	stranger := w.user("stranger")
	memberOnly := w.user("member")
	w.directMember(memberOnly, "A")

	if s := api.open(t, uuid.Nil, ""); s.status != http.StatusUnauthorized {
		t.Errorf("no credential: %d, want 401", s.status)
	}
	if s := api.open(t, stranger, ""); s.status != http.StatusNotFound {
		t.Errorf("a person who is not in the Hub: %d, want 404", s.status)
	}
	if s := api.open(t, memberOnly, ""); s.status != http.StatusNotFound {
		t.Errorf("a company member who is not in the Hub: %d, want 404 (a company membership is not a Hub membership)", s.status)
	}
	if s := api.open(t, agent, "?tenant_id="+w.tenant["A"].String()); s.status != http.StatusBadRequest {
		t.Errorf("a company chosen by the client: %d, want 400", s.status)
	}
	one, two := api.open(t, agent, ""), api.open(t, agent, "")
	if one.status != 200 || two.status != 200 {
		t.Fatalf("the first two streams: %d, %d", one.status, two.status)
	}
	if third := api.open(t, agent, ""); third.status != http.StatusTooManyRequests {
		t.Errorf("a third stream for the same person: %d, want 429", third.status)
	}
}

// Codex (pre-gate): the queue scope must be THIS Hub's, not whatever the person can read in general. A direct member of the company reads every queue through
// their own membership; the Hub's signal still follows the Hub's contract. And a verdict learned under one scope must not outlive a change of the scope.
func TestHubEvents_TheScopeIsTheHubsEvenForADirectMemberAndAChangeOfScopeIsNotRemembered(t *testing.T) {
	w := newWorld(t)
	opts, waitFullRecheck := countedRechecks(t)
	api := w.eventsAPI(t, opts)
	agent := w.hubAgent("agent")
	w.grant(agent, "A")
	w.directMember(agent, "A") // reads every queue of A through the membership
	w.queueScope("A", w.queue1["A"])

	s := api.open(t, agent, "")
	api.publish(w.tenant["A"], w.conv["A2"]) // queue 2: readable as a member, outside this Hub's contract
	if got := s.nextChange(700 * time.Millisecond); got != "" {
		t.Fatalf("a conversation outside THIS Hub's queues was signalled because the person is also a member: %q", got)
	}
	api.publish(w.tenant["A"], w.conv["A"]) // queue 1
	if got := s.nextChange(2 * time.Second); got != "event: changed|data: {}" {
		t.Fatalf("a conversation inside the Hub's queues was not signalled: %q", got)
	}
	// the contract now lists queue 2 only: what was true for conversation A (queue 1) a moment ago must not be reused
	w.queueScope("A", w.queue2["A"])
	waitFullRecheck()
	api.publish(w.tenant["A"], w.conv["A"])
	if got := s.nextChange(700 * time.Millisecond); got != "" {
		t.Fatalf("a verdict learned under the old scope was reused after the scope changed: %q", got)
	}
	api.publish(w.tenant["A"], w.conv["A2"])
	if got := s.nextChange(2 * time.Second); got != "event: changed|data: {}" {
		t.Fatalf("the new scope was not applied: %q", got)
	}
}

// A company that leaves the person's reach stops mattering at once, even for an event that was already on its way.
func TestHubEvents_AnEventOfACompanyThatLeftIsDroppedAfterTheNextRecheck(t *testing.T) {
	w := newWorld(t)
	opts, waitFullRecheck := countedRechecks(t)
	api := w.eventsAPI(t, opts)
	agent := w.hubAgent("agent")
	w.grant(agent, "A")
	w.grant(agent, "B")
	s := api.open(t, agent, "")
	w.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE user_id = $1 AND tenant_id = $2`, agent, w.tenant["A"])
	waitFullRecheck()
	for i := 0; i < 5; i++ {
		api.publish(w.tenant["A"], w.conv["A"])
	}
	if got := s.nextChange(700 * time.Millisecond); got != "" {
		t.Fatalf("a company that left was signalled: %q", got)
	}
}

// GROUPCONV.2 / G4 (ADR-0062): an event the bridge marked as a WhatsApp group conversation's is signalled to a Hub person only while THIS hub delegates
// group.read to them (grant AND ceiling), even under an unrestricted contract; losing the key stops it at the next recheck.
func TestHubEvents_SignalAGroupConversationOnlyWithGroupRead(t *testing.T) {
	w := newWorld(t)
	opts, waitFullRecheck := countedRechecks(t)
	api := w.eventsAPI(t, opts)
	agent := w.hubAgent("agent")
	g := w.grant(agent, "A")
	w.ceiling("A", "conversation.read", "group.read")
	w.grantKeys(g, "conversation.read")
	groupEvent := func() {
		group, _ := json.Marshal(map[string]any{"type": "message_received", "id": w.conv["A"].String(), "timestamp": time.Now().UTC().Format(time.RFC3339Nano), "data": map[string]any{}, "group": true})
		w.must(api.nc.Publish("inbox.events."+w.tenant["A"].String()+"."+w.conv["A"].String(), group))
		_ = api.nc.Flush()
	}
	s := api.open(t, agent, "")
	groupEvent()
	if got := s.next(600 * time.Millisecond); got != "" {
		t.Fatalf("a group conversation's event was signalled without group.read: %q", got)
	}
	api.publish(w.tenant["A"], w.conv["A"])
	if got := s.next(2 * time.Second); got != "event: changed|data: {}" {
		t.Fatalf("an ordinary event after it: %q", got)
	}

	w.grantKeys(g, "conversation.read", "group.read")
	waitFullRecheck()
	_ = s.next(300 * time.Millisecond) // drain
	groupEvent()
	if got := s.next(2 * time.Second); got != "event: changed|data: {}" {
		t.Fatalf("with group.read through this hub the group event must be signalled: %q", got)
	}

	w.ceiling("A", "conversation.read") // the contract stops delegating it: the grant's claim no longer counts
	waitFullRecheck()
	_ = s.next(300 * time.Millisecond)
	groupEvent()
	if got := s.next(700 * time.Millisecond); got != "" {
		t.Fatalf("a group event was signalled after the ceiling lost group.read: %q", got)
	}
}
