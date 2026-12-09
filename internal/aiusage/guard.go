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
	return &guarded{g: g, gen: gen, provider: provider, model: model, ttl: reservationTTL(timeout)}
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
	var resp aiports.GenerateResponse
	err := w.g.run(ctx, route{w.provider, w.model, w.ttl}, req.TenantID, req.Feature,
		EstimateInputTokens(req.Instructions, req.Input), req.MaxOutputTokens,
		func() (int, int, error) {
			var callErr error
			resp, callErr = w.gen.Generate(ctx, req)
			return resp.InputTokens, resp.OutputTokens, callErr
		})
	return resp, err
}

// WrapChat is Wrap for the chat port: same attribution, reservation, settle and fail-closed rules (they share Guard.run).
func (g *Guard) WrapChat(gen aiports.ChatGenerator, provider, model string, timeout time.Duration) aiports.ChatGenerator {
	if gen == nil {
		return nil
	}
	return &guardedChat{g: g, gen: gen, r: route{provider, model, reservationTTL(timeout)}}
}

type guardedChat struct {
	g   *Guard
	gen aiports.ChatGenerator
	r   route
}

// mediaPartTokens is the generous per-attachment estimate (an image or a PDF page costs a few hundred tokens; PDFs can be several pages).
const mediaPartTokens = 1500

// EstimateChatInputTokens sizes the reservation of a chat call: system + tool declarations + every turn's text + the JSON of calls and
// results (+ opaque signatures) at ~1 token per 3 bytes, plus mediaPartTokens per media part. The settled value is the provider's.
func EstimateChatInputTokens(req aiports.ChatRequest) int {
	n := len(req.System) + len(req.JSONSchema)
	for _, td := range req.Tools {
		n += len(td.Name) + len(td.Description) + len(td.Parameters)
	}
	media := 0
	for _, t := range req.Turns {
		n += len(t.Text)
		if !utf8.ValidString(t.Text) {
			n += len(t.Text)
		}
		media += len(t.Media)
		for _, c := range t.Calls {
			n += len(c.Name) + len(c.Args) + len(c.Signature)
		}
		for _, r := range t.Results {
			n += len(r.Name) + len(r.Content)
		}
	}
	return n/3 + 1 + media*mediaPartTokens
}

func (w *guardedChat) Chat(ctx context.Context, req aiports.ChatRequest) (aiports.ChatResponse, error) {
	var resp aiports.ChatResponse
	err := w.g.run(ctx, w.r, req.TenantID, req.Feature, EstimateChatInputTokens(req), req.MaxOutputTokens,
		func() (int, int, error) {
			var callErr error
			resp, callErr = w.gen.Chat(ctx, req)
			return resp.InputTokens, resp.OutputTokens, callErr
		})
	return resp, err
}

// route is what the price lookup and the reservation life depend on.
type route struct {
	provider string
	model    string
	ttl      time.Duration
}

func reservationTTL(timeout time.Duration) time.Duration {
	ttl := 2*timeout + time.Minute
	if ttl < 5*time.Minute {
		ttl = 5 * time.Minute
	}
	return ttl
}

// run is the single guard flow shared by every port: attribute, reserve, call, settle (always), fail closed.
// call performs the provider call and returns the provider's own token counts and error.
func (g *Guard) run(ctx context.Context, r route, tenantID [16]byte, feature string, estIn, maxOut int, call func() (in, out int, err error)) error {
	if tenantID == [16]byte{} || feature == "" {
		g.metrics.Call("unattributed")
		log.Printf("aiusage: refused an AI call without tenant/feature (feature=%q)", feature)
		return ErrUnattributed
	}
	res, err := g.store.Reserve(ctx, ReserveRequest{TenantID: tenantID, Feature: feature, Provider: r.provider, Model: r.model,
		EstInputTokens: estIn, MaxOutputTokens: maxOut, TTL: r.ttl})
	if err != nil {
		var be *BudgetError
		if errors.As(err, &be) {
			g.metrics.Call("denied")
			g.metrics.Denied(be.Scope(), be.Reason)
			log.Printf("aiusage: AI call refused tenant=%s feature=%s: %v", tenantID, feature, be)
			return err
		}
		g.metrics.Call("store_error")
		return fmt.Errorf("aiusage: budget check failed, call not made: %w", err)
	}
	g.reportCrossings(res.Crossings)
	in, out, callErr := call()
	if callErr != nil {
		g.metrics.Call("error")
	} else {
		g.metrics.Call("allowed")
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
			case <-time.After(time.Duration(attempt) * g.settleBackoff):
			}
		}
		if crossings, serr = g.store.Settle(sctx, res.ID, in, out, callErr); serr == nil || sctx.Err() != nil {
			break
		}
	}
	if serr != nil {
		// the reservation keeps counting and, once expired, is charged at its RESERVED value (never dropped)
		log.Printf("aiusage: cannot settle reservation %s (tenant=%s feature=%s in=%d out=%d): %v", res.ID, tenantID, feature, in, out, serr)
	}
	g.reportCrossings(crossings)
	return callErr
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
