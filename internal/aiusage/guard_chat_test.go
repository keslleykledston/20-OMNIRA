package aiusage

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	aiports "github.com/omnira/omnira/internal/ai/ports"
)

type fakeChat struct {
	calls int
	resp  aiports.ChatResponse
	err   error
}

func (g *fakeChat) Chat(context.Context, aiports.ChatRequest) (aiports.ChatResponse, error) {
	g.calls++
	return g.resp, g.err
}

func chatReq() aiports.ChatRequest {
	return aiports.ChatRequest{
		System:          "sys",
		Turns:           []aiports.ChatTurn{{Role: aiports.ChatRoleUser, Text: strings.Repeat("a", 300)}},
		MaxOutputTokens: 200, TenantID: uuid.New(), Feature: "copilot_workspace",
	}
}

func TestGuardChatRefusesUnattributedCalls(t *testing.T) {
	st, gen := &fakeStore{}, &fakeChat{}
	g := NewGuard(st, nil).WrapChat(gen, "gemini", "m", time.Second)
	r := chatReq()
	r.TenantID = uuid.Nil
	if _, err := g.Chat(context.Background(), r); !errors.Is(err, ErrUnattributed) {
		t.Fatalf("err = %v", err)
	}
	r = chatReq()
	r.Feature = ""
	if _, err := g.Chat(context.Background(), r); !errors.Is(err, ErrUnattributed) {
		t.Fatalf("err = %v", err)
	}
	if gen.calls != 0 || len(st.reserved) != 0 {
		t.Fatal("nothing may be reserved or sent")
	}
}

func TestGuardChatDeniedNeverReachesProviderAndStoreFailureIsFailClosed(t *testing.T) {
	st, gen := &fakeStore{reserveErr: &BudgetError{Platform: true, Period: PeriodMonth, Reason: DenyTokens}}, &fakeChat{}
	if _, err := NewGuard(st, nil).WrapChat(gen, "gemini", "m", time.Second).Chat(context.Background(), chatReq()); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("err = %v", err)
	}
	if gen.calls != 0 || len(st.settled) != 0 {
		t.Fatal("a denied call is never sent nor settled")
	}
	st2, gen2 := &fakeStore{reserveErr: errors.New("db down")}, &fakeChat{}
	if _, err := NewGuard(st2, nil).WrapChat(gen2, "gemini", "m", time.Second).Chat(context.Background(), chatReq()); err == nil || gen2.calls != 0 {
		t.Fatalf("fail-closed: err=%v calls=%d", err, gen2.calls)
	}
}

func TestGuardChatReservesEstimateAndSettlesWithProviderTokens(t *testing.T) {
	st := &fakeStore{}
	gen := &fakeChat{resp: aiports.ChatResponse{Text: "ok", InputTokens: 120, OutputTokens: 30}}
	r := chatReq()
	resp, err := NewGuard(st, nil).WrapChat(gen, "gemini", "gemini-x", 30*time.Second).Chat(context.Background(), r)
	if err != nil || resp.Text != "ok" {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
	rr := st.reserved[0]
	if rr.TenantID != r.TenantID || rr.Feature != "copilot_workspace" || rr.Provider != "gemini" || rr.Model != "gemini-x" || rr.MaxOutputTokens != 200 || rr.TTL < 5*time.Minute {
		t.Fatalf("reserve = %+v", rr)
	}
	if len(st.settled) != 1 || st.settled[0].in != 120 || st.settled[0].out != 30 || st.settled[0].err != nil {
		t.Fatalf("settled = %+v", st.settled)
	}
}

func TestGuardChatSettlesOnProviderErrorWithTheTokensItReported(t *testing.T) {
	st := &fakeStore{}
	gen := &fakeChat{resp: aiports.ChatResponse{InputTokens: 50}, err: context.DeadlineExceeded}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewGuard(st, nil).WrapChat(gen, "gemini", "m", time.Second).Chat(ctx, chatReq()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if len(st.settled) != 1 || st.settled[0].err == nil || st.settled[0].in != 50 || st.settleCtx != nil {
		t.Fatalf("settle on error = %+v (ctx err %v)", st.settled, st.settleCtx)
	}
}

func TestEstimateChatInputTokensCountsEverythingGenerously(t *testing.T) {
	base := aiports.ChatRequest{System: strings.Repeat("s", 300)}
	if got := EstimateChatInputTokens(base); got < 100 {
		t.Fatalf("system only = %d", got)
	}
	req := aiports.ChatRequest{
		System: strings.Repeat("s", 300),
		Turns: []aiports.ChatTurn{
			{Role: aiports.ChatRoleUser, Text: strings.Repeat("u", 300), Media: []aiports.MediaPart{{MIME: "image/png", Data: []byte("x")}, {MIME: "application/pdf", Data: []byte("y")}}},
			{Role: aiports.ChatRoleModel, Calls: []aiports.ToolCall{{ID: "1", Name: "find", Args: json.RawMessage(strings.Repeat("a", 300))}}},
			{Role: aiports.ChatRoleTool, Results: []aiports.ToolResult{{CallID: "1", Content: json.RawMessage(strings.Repeat("r", 300))}}},
		},
	}
	// 3 x 300 bytes of text/JSON + system = 1200 bytes (~400 tokens) + 2 media x 1500
	if got := EstimateChatInputTokens(req); got < 400+2*1500 {
		t.Fatalf("estimate = %d, want >= 3400", got)
	}
}
