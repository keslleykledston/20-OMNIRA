package aiusage

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"
	"unicode/utf8"

	aiports "github.com/omnira/omnira/internal/ai/ports"
)

// Guard is the ONE budget check of the platform's AI key. Every platform TextGenerator is wrapped by it (the only constructor is
// internal/aiusage/platformai.PlatformGenerator; an architecture test forbids any other). Per call:
//  1. refuse without tenant/feature (ErrUnattributed);
//  2. reserve an estimate atomically (BudgetStore.Reserve) — a limit refuses with a *BudgetError (errors.Is ErrBudgetExceeded),
//     and the provider is never called;
//  3. call the provider;
//  4. settle with the tokens the provider reported, also on error/timeout/cancel (the reservation is always freed).
//
// The store failing is fail-CLOSED: no budget check, no call.
type Guard struct {
	store   BudgetStore
	metrics GuardMetrics
	now     func() time.Time
	// settleBackoff spaces the settle retries (a transient database error must not lose the real usage)
	settleBackoff time.Duration
}

func NewGuard(store BudgetStore, metrics GuardMetrics) *Guard {
	if metrics == nil {
		metrics = noMetrics{}
	}
	return &Guard{store: store, metrics: metrics, now: time.Now, settleBackoff: 200 * time.Millisecond}
}

type noMetrics struct{}

func (noMetrics) Call(string)           {}
func (noMetrics) Denied(string, string) {}
func (noMetrics) Crossed(string, int)   {}

// Wrap returns gen guarded. provider/model are the route's (the price is looked up by them); timeout bounds the reservation's life.
func (g *Guard) Wrap(gen aiports.TextGenerator, provider, model string, timeout time.Duration) aiports.TextGenerator {
	if gen == nil {
		return nil
	}
	ttl := 2*timeout + time.Minute
	if ttl < 5*time.Minute {
		ttl = 5 * time.Minute
	}
	return &guarded{g: g, gen: gen, provider: provider, model: model, ttl: ttl}
}

type guarded struct {
	g        *Guard
	gen      aiports.TextGenerator
	provider string
	model    string
	ttl      time.Duration
}

// EstimateInputTokens is a deliberately generous estimate (≈ 1 token per 3 UTF-8 bytes, the conservative side for Portuguese
// text) used only to size the reservation; the settled value is always the provider's own count.
func EstimateInputTokens(instructions, input string) int {
	n := len(instructions) + len(input)
	if !utf8.ValidString(input) {
		n += len(input)
	}
	return n/3 + 1
}

func (w *guarded) Generate(ctx context.Context, req aiports.GenerateRequest) (aiports.GenerateResponse, error) {
	if req.TenantID == [16]byte{} || req.Feature == "" {
		w.g.metrics.Call("unattributed")
		log.Printf("aiusage: refused an AI call without tenant/feature (feature=%q)", req.Feature)
		return aiports.GenerateResponse{}, ErrUnattributed
	}
	res, err := w.g.store.Reserve(ctx, ReserveRequest{TenantID: req.TenantID, Feature: req.Feature, Provider: w.provider, Model: w.model,
		EstInputTokens: EstimateInputTokens(req.Instructions, req.Input), MaxOutputTokens: req.MaxOutputTokens, TTL: w.ttl})
	if err != nil {
		var be *BudgetError
		if errors.As(err, &be) {
			w.g.metrics.Call("denied")
			w.g.metrics.Denied(be.Scope(), be.Reason)
			log.Printf("aiusage: AI call refused tenant=%s feature=%s: %v", req.TenantID, req.Feature, be)
			return aiports.GenerateResponse{}, err
		}
		w.g.metrics.Call("store_error")
		return aiports.GenerateResponse{}, fmt.Errorf("aiusage: budget check failed, call not made: %w", err)
	}
	w.g.reportCrossings(res.Crossings)
	resp, callErr := w.gen.Generate(ctx, req)
	if callErr != nil {
		w.g.metrics.Call("error")
	} else {
		w.g.metrics.Call("allowed")
	}
	// settle even when ctx was cancelled or timed out: the reservation must be replaced by what was really consumed
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var crossings []Crossing
	var serr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-sctx.Done():
			case <-time.After(time.Duration(attempt) * w.g.settleBackoff):
			}
		}
		if crossings, serr = w.g.store.Settle(sctx, res.ID, resp.InputTokens, resp.OutputTokens, callErr); serr == nil || sctx.Err() != nil {
			break
		}
	}
	if serr != nil {
		// the reservation keeps counting and, once expired, is charged at its RESERVED value (never dropped)
		log.Printf("aiusage: cannot settle reservation %s (tenant=%s feature=%s in=%d out=%d): %v", res.ID, req.TenantID, req.Feature, resp.InputTokens, resp.OutputTokens, serr)
	}
	w.g.reportCrossings(crossings)
	return resp, callErr
}

func (g *Guard) reportCrossings(crossings []Crossing) {
	for _, c := range crossings {
		scope := "tenant"
		if c.TenantID == [16]byte{} {
			scope = "platform"
		}
		g.metrics.Crossed(scope, c.Level)
		log.Printf("aiusage: ALERT AI budget %s %s reached %d%% (ratio %.3f, tenant=%s)", scope, c.Period, c.Level, c.Ratio, c.TenantID)
	}
}
