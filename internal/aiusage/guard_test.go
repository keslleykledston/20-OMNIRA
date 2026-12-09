package aiusage

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	aiports "github.com/omnira/omnira/internal/ai/ports"
)

type fakeStore struct {
	reserveErr error
	reserved   []ReserveRequest
	settled    []settleCall
	crossings  []Crossing
	settleCtx  error
}

type settleCall struct {
	id      uuid.UUID
	in, out int
	err     error
}

func (s *fakeStore) Reserve(_ context.Context, r ReserveRequest) (Reservation, error) {
	s.reserved = append(s.reserved, r)
	if s.reserveErr != nil {
		return Reservation{}, s.reserveErr
	}
	return Reservation{ID: uuid.New()}, nil
}

func (s *fakeStore) Settle(ctx context.Context, id uuid.UUID, in, out int, err error) ([]Crossing, error) {
	s.settleCtx = ctx.Err()
	s.settled = append(s.settled, settleCall{id, in, out, err})
	return s.crossings, nil
}

type fakeGen struct {
	calls int
	resp  aiports.GenerateResponse
	err   error
}

func (g *fakeGen) Generate(ctx context.Context, _ aiports.GenerateRequest) (aiports.GenerateResponse, error) {
	g.calls++
	return g.resp, g.err
}

func req() aiports.GenerateRequest {
	return aiports.GenerateRequest{Instructions: "sys", Input: strings.Repeat("a", 300), MaxOutputTokens: 200, TenantID: uuid.New(), Feature: "copilot_reply"}
}

func TestGuardRefusesUnattributedCallsWithoutCallingTheProvider(t *testing.T) {
	st, gen := &fakeStore{}, &fakeGen{}
	g := NewGuard(st, nil).Wrap(gen, "gemini", "m", time.Second)
	r := req()
	r.TenantID = uuid.Nil
	if _, err := g.Generate(context.Background(), r); !errors.Is(err, ErrUnattributed) {
		t.Fatalf("err = %v", err)
	}
	r = req()
	r.Feature = ""
	if _, err := g.Generate(context.Background(), r); !errors.Is(err, ErrUnattributed) {
		t.Fatalf("err = %v", err)
	}
	if gen.calls != 0 || len(st.reserved) != 0 {
		t.Fatal("nothing may be reserved or sent")
	}
}

func TestGuardDeniedCallNeverReachesTheProviderAndIsTyped(t *testing.T) {
	st, gen := &fakeStore{reserveErr: &BudgetError{Platform: true, Period: PeriodMonth, Reason: DenyTokens}}, &fakeGen{}
	m := NewCounters()
	g := NewGuard(st, m).Wrap(gen, "gemini", "m", time.Second)
	_, err := g.Generate(context.Background(), req())
	if !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("err = %v", err)
	}
	var be *BudgetError
	if !errors.As(err, &be) || !be.Platform || be.Reason != DenyTokens {
		t.Fatalf("typed error lost: %v", err)
	}
	if gen.calls != 0 || len(st.settled) != 0 {
		t.Fatal("a denied call is never sent nor settled")
	}
	if out := m.Render(); !strings.Contains(out, `omnira_ai_budget_denied_total{scope="platform",reason="tokens"} 1`) {
		t.Fatalf("metric missing:\n%s", out)
	}
}

func TestGuardStoreFailureIsFailClosed(t *testing.T) {
	st, gen := &fakeStore{reserveErr: errors.New("db down")}, &fakeGen{}
	_, err := NewGuard(st, nil).Wrap(gen, "gemini", "m", time.Second).Generate(context.Background(), req())
	if err == nil || gen.calls != 0 {
		t.Fatalf("a failed budget check must not call the provider: err=%v calls=%d", err, gen.calls)
	}
}

func TestGuardReservesEstimateAndSettlesWithProviderTokens(t *testing.T) {
	st := &fakeStore{crossings: []Crossing{{Period: PeriodDay, Level: 80, Ratio: 0.81}}}
	gen := &fakeGen{resp: aiports.GenerateResponse{OutputText: "ok", InputTokens: 120, OutputTokens: 30}}
	m := NewCounters()
	r := req()
	resp, err := NewGuard(st, m).Wrap(gen, "gemini", "gemini-x", 30*time.Second).Generate(context.Background(), r)
	if err != nil || resp.OutputText != "ok" {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
	rr := st.reserved[0]
	if rr.TenantID != r.TenantID || rr.Feature != "copilot_reply" || rr.Provider != "gemini" || rr.Model != "gemini-x" || rr.MaxOutputTokens != 200 {
		t.Fatalf("reserve = %+v", rr)
	}
	if rr.EstInputTokens < 300/3 || rr.TTL < 5*time.Minute {
		t.Fatalf("estimate too small or TTL too short: %+v", rr)
	}
	if len(st.settled) != 1 || st.settled[0].in != 120 || st.settled[0].out != 30 || st.settled[0].err != nil {
		t.Fatalf("settled = %+v", st.settled)
	}
	if out := m.Render(); !strings.Contains(out, `omnira_ai_budget_threshold_crossed_total{scope="platform",level="80"} 1`) {
		t.Fatalf("alert metric missing:\n%s", out)
	}
}

func TestGuardReleasesTheReservationOnProviderErrorAndOnCancelledContext(t *testing.T) {
	st := &fakeStore{}
	gen := &fakeGen{err: context.DeadlineExceeded}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the caller gave up: the settle must still run on a live context
	if _, err := NewGuard(st, nil).Wrap(gen, "gemini", "m", time.Second).Generate(ctx, req()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if len(st.settled) != 1 || st.settled[0].err == nil {
		t.Fatalf("settle on error = %+v", st.settled)
	}
	if st.settleCtx != nil {
		t.Fatalf("settle ran on a dead context: %v", st.settleCtx)
	}
}

type flakySettle struct {
	fakeStore
	fails int
}

func (s *flakySettle) Settle(ctx context.Context, id uuid.UUID, in, out int, err error) ([]Crossing, error) {
	s.settled = append(s.settled, settleCall{id, in, out, err})
	if s.fails > 0 {
		s.fails--
		return nil, errors.New("db blip")
	}
	return nil, nil
}

// Codex HIGH 2: a transient settle failure is retried, so the real usage is not lost.
func TestGuardRetriesAFailedSettle(t *testing.T) {
	st := &flakySettle{fails: 2}
	g := NewGuard(st, nil)
	g.settleBackoff = time.Millisecond
	gen := &fakeGen{resp: aiports.GenerateResponse{InputTokens: 7, OutputTokens: 3}}
	if _, err := g.Wrap(gen, "gemini", "m", time.Second).Generate(context.Background(), req()); err != nil {
		t.Fatal(err)
	}
	if len(st.settled) != 3 {
		t.Fatalf("settle attempts = %d, want 3", len(st.settled))
	}
}

type crossingOnReserve struct{ fakeStore }

func (s *crossingOnReserve) Reserve(context.Context, ReserveRequest) (Reservation, error) {
	return Reservation{ID: uuid.New(), Crossings: []Crossing{{Period: PeriodMonth, Level: 100, Ratio: 1}}}, nil
}

// Crossings found while charging expired reservations (reported by Reserve) reach the metrics too.
func TestGuardReportsCrossingsFoundAtReservation(t *testing.T) {
	m := NewCounters()
	if _, err := NewGuard(&crossingOnReserve{}, m).Wrap(&fakeGen{}, "gemini", "m", time.Second).Generate(context.Background(), req()); err != nil {
		t.Fatal(err)
	}
	if out := m.Render(); !strings.Contains(out, `omnira_ai_budget_threshold_crossed_total{scope="platform",level="100"} 1`) {
		t.Fatalf("metric missing:\n%s", out)
	}
}

// OMNIRA_AI_REQUIRE_BUDGET: a refusal for missing configuration is an ErrBudgetExceeded like any other (consumers degrade as if
// AI were off), the provider is never called, and the metric names the reason.
func TestGuardNotConfiguredAndPriceMissingAreTypedAsBudgetExceededAndNeverReachTheProvider(t *testing.T) {
	for _, reason := range []string{DenyNotConfigured, DenyPriceMissing} {
		st, gen := &fakeStore{reserveErr: &BudgetError{Platform: true, Period: PeriodMonth, Reason: reason}}, &fakeGen{}
		m := NewCounters()
		_, err := NewGuard(st, m).Wrap(gen, "gemini", "m", time.Second).Generate(context.Background(), req())
		var be *BudgetError
		if !errors.Is(err, ErrBudgetExceeded) || !errors.As(err, &be) || be.Reason != reason || !be.Platform {
			t.Fatalf("%s: err = %v", reason, err)
		}
		if gen.calls != 0 || len(st.settled) != 0 {
			t.Fatalf("%s: the provider must not be called nor a settle written", reason)
		}
		if out := m.Render(); !strings.Contains(out, `omnira_ai_budget_denied_total{scope="platform",reason="`+reason+`"} 1`) {
			t.Fatalf("%s: metric missing:\n%s", reason, out)
		}
	}
	if DenyNotConfigured != "budget_not_configured" || DenyPriceMissing != "price_missing" {
		t.Fatal("the reason codes are part of the admin contract")
	}
}
