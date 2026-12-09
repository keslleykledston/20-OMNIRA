package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/omnira/omnira/internal/ai/ports"
)

func chatBody(t *testing.T, c *geminiCapture) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(c.body, &m); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	return m
}

func at(t *testing.T, v any, path ...any) any {
	t.Helper()
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, ok := v.(map[string]any)
			if !ok {
				t.Fatalf("path %v: not an object at %q", path, k)
			}
			v = m[k]
		case int:
			a, ok := v.([]any)
			if !ok || k >= len(a) {
				t.Fatalf("path %v: bad index %d", path, k)
			}
			v = a[k]
		}
	}
	return v
}

func TestGeminiChatBodyHasSystemTurnsToolsAndMedia(t *testing.T) {
	srv, c := geminiServer(t, 200, `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2}}`)
	g := newGem(t, srv.URL, "gemini-3.5-flash-lite")
	_, err := g.Chat(context.Background(), ports.ChatRequest{
		System: "regra do servidor",
		Turns: []ports.ChatTurn{
			{Role: ports.ChatRoleUser, Text: "oi", Media: []ports.MediaPart{{MIME: "image/png", Data: []byte("abc")}, {MIME: "application/pdf", Data: []byte("pdf")}}},
			{Role: ports.ChatRoleModel, Text: "vou ver", Calls: []ports.ToolCall{{ID: "c1", Name: "find", Args: json.RawMessage(`{"q":"x"}`), Signature: "SIG1"}, {ID: "gemini-call-1", Name: "other", Args: json.RawMessage(`{}`)}}},
			{Role: ports.ChatRoleTool, Results: []ports.ToolResult{
				{CallID: "c1", Name: "find", Content: json.RawMessage(`{"n":1}`)},
				{CallID: "gemini-call-1", Content: json.RawMessage(`[1,2]`)},
			}},
		},
		Tools:           []ports.ToolDecl{{Name: "find", Description: "busca", Parameters: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`)}},
		MaxOutputTokens: 400,
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if c.path != "/v1beta/models/gemini-3.5-flash-lite:generateContent" || c.header.Get("x-goog-api-key") == "" {
		t.Fatalf("transport: %q", c.path)
	}
	b := chatBody(t, c)
	if at(t, b, "systemInstruction", "parts", 0, "text") != "regra do servidor" {
		t.Fatalf("systemInstruction: %s", c.body)
	}
	if at(t, b, "contents", 0, "role") != "user" || at(t, b, "contents", 0, "parts", 0, "text") != "oi" ||
		at(t, b, "contents", 0, "parts", 1, "inlineData", "mimeType") != "image/png" || at(t, b, "contents", 0, "parts", 1, "inlineData", "data") != "YWJj" ||
		at(t, b, "contents", 0, "parts", 2, "inlineData", "mimeType") != "application/pdf" {
		t.Fatalf("user turn: %s", c.body)
	}
	if at(t, b, "contents", 1, "role") != "model" || at(t, b, "contents", 1, "parts", 1, "functionCall", "name") != "find" ||
		at(t, b, "contents", 1, "parts", 1, "functionCall", "id") != "c1" || at(t, b, "contents", 1, "parts", 1, "thoughtSignature") != "SIG1" ||
		at(t, b, "contents", 1, "parts", 1, "functionCall", "args", "q") != "x" {
		t.Fatalf("model turn: %s", c.body)
	}
	// adapter-generated ids are never sent to the provider
	if _, has := at(t, b, "contents", 1, "parts", 2, "functionCall").(map[string]any)["id"]; has {
		t.Fatalf("generated id leaked to the provider: %s", c.body)
	}
	if at(t, b, "contents", 2, "role") != "user" || at(t, b, "contents", 2, "parts", 0, "functionResponse", "name") != "find" ||
		at(t, b, "contents", 2, "parts", 0, "functionResponse", "id") != "c1" || at(t, b, "contents", 2, "parts", 0, "functionResponse", "response", "n") != float64(1) {
		t.Fatalf("tool turn: %s", c.body)
	}
	// result name filled from the call; non-object content wrapped
	if at(t, b, "contents", 2, "parts", 1, "functionResponse", "name") != "other" ||
		len(at(t, b, "contents", 2, "parts", 1, "functionResponse", "response", "result").([]any)) != 2 {
		t.Fatalf("second result: %s", c.body)
	}
	if at(t, b, "tools", 0, "functionDeclarations", 0, "name") != "find" || at(t, b, "tools", 0, "functionDeclarations", 0, "parameters", "type") != "object" ||
		at(t, b, "toolConfig", "functionCallingConfig", "mode") != "AUTO" {
		t.Fatalf("tools: %s", c.body)
	}
	if at(t, b, "generationConfig", "maxOutputTokens") != float64(400) {
		t.Fatalf("generationConfig: %s", c.body)
	}
	if _, has := b["generationConfig"].(map[string]any)["responseMimeType"]; has {
		t.Fatalf("no schema was requested: %s", c.body)
	}
}

func TestGeminiChatStructuredOutput(t *testing.T) {
	srv, c := geminiServer(t, 200, `{"candidates":[{"content":{"parts":[{"text":"{\"a\":1}"}]},"finishReason":"STOP"}]}`)
	g := newGem(t, srv.URL, "gemini-2.5-flash")
	resp, err := g.Chat(context.Background(), ports.ChatRequest{
		Turns:           []ports.ChatTurn{{Role: ports.ChatRoleUser, Text: "x"}},
		JSONSchema:      json.RawMessage(`{"type":"object","properties":{"a":{"type":"integer"}}}`),
		MaxOutputTokens: 100,
	})
	if err != nil || resp.Text != `{"a":1}` {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
	b := chatBody(t, c)
	if at(t, b, "generationConfig", "responseMimeType") != "application/json" || at(t, b, "generationConfig", "responseJsonSchema", "type") != "object" {
		t.Fatalf("generationConfig: %s", c.body)
	}
	if _, has := b["systemInstruction"]; has {
		t.Fatalf("empty System must not send a systemInstruction: %s", c.body)
	}
	if at(t, b, "generationConfig", "thinkingConfig", "thinkingBudget") != float64(0) {
		t.Fatalf("flash keeps thinking off: %s", c.body)
	}
}

func TestGeminiChatParsesFunctionCallsTextAndTokens(t *testing.T) {
	srv, _ := geminiServer(t, 200, `{"candidates":[{"content":{"parts":[
		{"text":"pensando","thought":true},
		{"text":"vou consultar"},
		{"functionCall":{"id":"srv-9","name":"find","args":{"q":"x"}},"thoughtSignature":"SIGA"},
		{"functionCall":{"name":"noargs"}}
	]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":20,"thoughtsTokenCount":7}}`)
	g := newGem(t, srv.URL, "m")
	resp, err := g.Chat(context.Background(), ports.ChatRequest{Turns: []ports.ChatTurn{{Role: ports.ChatRoleUser, Text: "x"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "vou consultar" || resp.InputTokens != 100 || resp.OutputTokens != 27 || len(resp.Calls) != 2 {
		t.Fatalf("resp = %+v", resp)
	}
	if c := resp.Calls[0]; c.ID != "srv-9" || c.Name != "find" || c.Signature != "SIGA" || string(c.Args) != `{"q":"x"}` {
		t.Fatalf("call0 = %+v", c)
	}
	if c := resp.Calls[1]; c.ID != "gemini-call-1" || c.Name != "noargs" || string(c.Args) != `{}` {
		t.Fatalf("call1 (deterministic id, empty args) = %+v", c)
	}
}

func TestGeminiChatBlockedAndEmptyAnswers(t *testing.T) {
	cases := map[string]struct {
		body string
		want error
	}{
		"prompt block":   {`{"promptFeedback":{"blockReason":"SAFETY"},"usageMetadata":{"promptTokenCount":5}}`, ErrGeminiBlocked},
		"safety finish":  {`{"candidates":[{"content":{"parts":[]},"finishReason":"SAFETY"}]}`, ErrGeminiBlocked},
		"no candidates":  {`{"candidates":[]}`, ErrProviderMalformedResponse},
		"malformed call": {`{"candidates":[{"finishReason":"MALFORMED_FUNCTION_CALL"}]}`, ErrProviderMalformedResponse},
		"only thought":   {`{"candidates":[{"content":{"parts":[{"text":"x","thought":true}]},"finishReason":"MAX_TOKENS"}]}`, ErrProviderMalformedResponse},
		"not json":       {`<html>`, ErrProviderMalformedResponse},
	}
	for name, tc := range cases {
		srv, _ := geminiServer(t, 200, tc.body)
		resp, err := newGem(t, srv.URL, "m").Chat(context.Background(), ports.ChatRequest{Turns: []ports.ChatTurn{{Role: ports.ChatRoleUser, Text: "SEGREDO-DO-CLIENTE"}}})
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v", name, err)
		} else if strings.Contains(err.Error(), "SEGREDO") {
			t.Errorf("%s: error leaks content: %v", name, err)
		}
		if name == "prompt block" && resp.InputTokens != 5 {
			t.Errorf("blocked call still reports usage, got %+v", resp)
		}
	}
}

func TestGeminiChatValidationRefusesBeforeAnyRequest(t *testing.T) {
	srv, c := geminiServer(t, 200, geminiOK)
	g := newGem(t, srv.URL, "m")
	user := func(media ...ports.MediaPart) []ports.ChatTurn {
		return []ports.ChatTurn{{Role: ports.ChatRoleUser, Text: "x", Media: media}}
	}
	big := make([]byte, 10<<20)
	cases := map[string]ports.ChatRequest{
		"tools+schema": {Turns: user(), Tools: []ports.ToolDecl{{Name: "f"}}, JSONSchema: json.RawMessage(`{"type":"object"}`)},
		"bad mime":     {Turns: user(ports.MediaPart{MIME: "application/x-msdownload", Data: []byte("x")})},
		"gif":          {Turns: user(ports.MediaPart{MIME: "image/gif", Data: []byte("x")})},
		"too much":     {Turns: user(ports.MediaPart{MIME: "image/png", Data: big}, ports.MediaPart{MIME: "image/png", Data: big})},
		"no turns":     {},
		"empty user":   {Turns: []ports.ChatTurn{{Role: ports.ChatRoleUser}}},
		"tool no name": {Turns: []ports.ChatTurn{{Role: ports.ChatRoleTool, Results: []ports.ToolResult{{CallID: "z", Content: json.RawMessage(`{}`)}}}}},
		"bad role":     {Turns: []ports.ChatTurn{{Role: "x", Text: "y"}}},
		"bad schema":   {Turns: user(), JSONSchema: json.RawMessage(`{`)},
	}
	for name, req := range cases {
		if _, err := g.Chat(context.Background(), req); !errors.Is(err, ErrChatInvalidRequest) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if c.hits != 0 {
		t.Fatalf("invalid requests must never reach the provider (hits=%d)", c.hits)
	}
}

func TestGeminiChatKeyNeverInErrors(t *testing.T) {
	for _, status := range []int{401, 403, 429, 500, 504, 400} {
		srv, _ := geminiServer(t, status, `{"error":{"message":"bad key k-secret-do-not-log-0123456789"}}`)
		_, err := newGem(t, srv.URL, "m").Chat(context.Background(), ports.ChatRequest{Turns: []ports.ChatTurn{{Role: ports.ChatRoleUser, Text: "x"}}})
		if err == nil || strings.Contains(err.Error(), "k-secret") {
			t.Errorf("status %d: err = %v", status, err)
		}
	}
	// unreachable server: the transport error must not carry the key either
	g := newGem(t, "http://127.0.0.1:1", "m")
	_, err := g.Chat(context.Background(), ports.ChatRequest{Turns: []ports.ChatTurn{{Role: ports.ChatRoleUser, Text: "x"}}})
	if err == nil || strings.Contains(err.Error(), "k-secret") {
		t.Fatalf("err = %v", err)
	}
}

func TestNewChatGeneratorOnlyGemini(t *testing.T) {
	if _, err := NewChatGenerator("openai", "k", "gpt-x", 0); !errors.Is(err, ports.ErrChatUnsupported) {
		t.Fatalf("openai: %v", err)
	}
	if _, err := NewChatGenerator("", "k", "m", 0); !errors.Is(err, ports.ErrChatUnsupported) {
		t.Fatalf("empty: %v", err)
	}
	if _, err := NewChatGenerator("gemini", "", "m", 0); !errors.Is(err, ErrProviderNotConfigured) {
		t.Fatalf("no key: %v", err)
	}
	g, err := NewChatGenerator("Gemini", "k", "gemini-2.5-flash", 0)
	if err != nil || g == nil {
		t.Fatalf("gemini: %v", err)
	}
}

func TestGeminiInvalidKeyIs400ButMapsToUnauthorized(t *testing.T) {
	srv, _ := geminiServer(t, 400, `{"error":{"code":400,"message":"API key not valid. Please pass a valid API key.","status":"INVALID_ARGUMENT","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"API_KEY_INVALID","domain":"googleapis.com"}]}}`)
	g, err := NewGeminiGenerator(GeminiConfig{BaseURL: srv.URL, APIKey: "k", Model: "gemini-3.5-flash-lite"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = g.Chat(context.Background(), ports.ChatRequest{Turns: []ports.ChatTurn{{Role: ports.ChatRoleUser, Text: "oi"}}})
	if !errors.Is(err, ErrProviderUnauthorized) {
		t.Fatalf("want unauthorized, got %v", err)
	}
	// any other 400 stays a client error
	srv2, _ := geminiServer(t, 400, `{"error":{"code":400,"status":"INVALID_ARGUMENT","details":[{"reason":"SOMETHING_ELSE"}]}}`)
	g2, _ := NewGeminiGenerator(GeminiConfig{BaseURL: srv2.URL, APIKey: "k", Model: "gemini-3.5-flash-lite"})
	if _, err = g2.Chat(context.Background(), ports.ChatRequest{Turns: []ports.ChatTurn{{Role: ports.ChatRoleUser, Text: "oi"}}}); errors.Is(err, ErrProviderUnauthorized) || err == nil {
		t.Fatalf("other 400 must not be unauthorized: %v", err)
	}
}

func TestGeminiChatAcceptsAudioAndVideoMedia(t *testing.T) {
	for _, mime := range []string{"audio/wav", "audio/ogg", "video/mp4"} {
		if _, err := buildGeminiChatRequest(ports.ChatRequest{Turns: []ports.ChatTurn{{Role: ports.ChatRoleUser, Text: "x", Media: []ports.MediaPart{{MIME: mime, Data: []byte{1}}}}}}, nil, 0); err != nil {
			t.Fatalf("%s must be accepted: %v", mime, err)
		}
	}
	if _, err := buildGeminiChatRequest(ports.ChatRequest{Turns: []ports.ChatTurn{{Role: ports.ChatRoleUser, Text: "x", Media: []ports.MediaPart{{MIME: "application/zip", Data: []byte{1}}}}}}, nil, 0); err == nil {
		t.Fatal("zip must be refused")
	}
}

func TestGeminiChatRefusesAnEncodedBodyAboveTheRequestCap(t *testing.T) {
	// 13 MiB of raw media is within the media cap but, once base64-encoded with the JSON around it, must stay under the 20 MB the API accepts.
	media := make([]byte, geminiMaxMediaBytes)
	wire, err := buildGeminiChatRequest(ports.ChatRequest{Turns: []ports.ChatTurn{{Role: ports.ChatRoleUser, Text: "x", Media: []ports.MediaPart{{MIME: "application/pdf", Data: media}}}}}, nil, 0)
	if err != nil {
		t.Fatalf("media at the cap must build: %v", err)
	}
	body, _ := json.Marshal(wire)
	if len(body) > geminiMaxRequestBytes {
		t.Fatalf("a request with the maximum media is %d bytes, above the cap %d: the media cap is too high", len(body), geminiMaxRequestBytes)
	}
	// a request that exceeds the cap once encoded (text) is refused before anything is sent
	g := &GeminiGenerator{client: &http.Client{}}
	big := strings.Repeat("a", geminiMaxRequestBytes)
	if _, err := g.Chat(context.Background(), ports.ChatRequest{Turns: []ports.ChatTurn{{Role: ports.ChatRoleUser, Text: big}}}); !errors.Is(err, ErrChatInvalidRequest) {
		t.Fatalf("an oversized encoded body must be refused as invalid: %v", err)
	}
}

// CP.04: media the Copilot shows right after a tool turn joins that turn's function responses in ONE "user" content (the call is answered immediately), keeping the
// order function responses first, files after.
func TestGeminiChatMediaAfterToolResultsJoinsTheFunctionResponseTurn(t *testing.T) {
	wire, err := buildGeminiChatRequest(ports.ChatRequest{Turns: []ports.ChatTurn{
		{Role: ports.ChatRoleUser, Text: "o que mostra o anexo?"},
		{Role: ports.ChatRoleModel, Calls: []ports.ToolCall{{ID: "c1", Name: "inspect_media", Args: json.RawMessage(`{"message_id":"m"}`)}}},
		{Role: ports.ChatRoleTool, Results: []ports.ToolResult{{CallID: "c1", Name: "inspect_media", Content: json.RawMessage(`{"anexado":true}`)}}},
		{Role: ports.ChatRoleUser, Text: "Conteúdo de terceiros", Media: []ports.MediaPart{{MIME: "image/png", Data: []byte{1, 2, 3}}}},
	}}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(wire.Contents) != 3 {
		t.Fatalf("user, model, and ONE user content carrying the responses and the file; got %d contents", len(wire.Contents))
	}
	parts := wire.Contents[2].Parts
	if len(parts) != 3 || parts[0].FunctionResponse == nil || parts[1].Text == nil || parts[2].InlineData == nil {
		t.Fatalf("expected [functionResponse, text, inlineData], got %+v", parts)
	}
	// a plain user turn after a MODEL turn is untouched
	wire, err = buildGeminiChatRequest(ports.ChatRequest{Turns: []ports.ChatTurn{
		{Role: ports.ChatRoleUser, Text: "a"}, {Role: ports.ChatRoleModel, Text: "b"}, {Role: ports.ChatRoleUser, Text: "c"},
	}}, nil, 0)
	if err != nil || len(wire.Contents) != 3 {
		t.Fatalf("ordinary turns must stay separate: %v %d", err, len(wire.Contents))
	}
}
