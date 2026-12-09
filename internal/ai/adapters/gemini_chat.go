package adapters

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/omnira/omnira/internal/ai/ports"
)

// Chat implements ports.ChatGenerator over the same raw transport as Generate (GeminiGenerator.post): key only in x-goog-api-key,
// no redirect, no retry, 4 MB response cap, timeout from the constructor.
//
// Wire format (generateContent, checked 2026-12 against the official reference and guides:
//
//   - https://aistudio.google.com/docs/function-calling.md?generate-content=true  (ai.google.dev/gemini-api/docs/function-calling redirects here)
//
//   - https://aistudio.google.com/docs/structured-output.md?generate-content=true
//
//   - https://aistudio.google.com/api-reference/generate-content/generate-content.md
//
//   - systemInstruction: {parts:[{text}]}
//
//   - contents[]: {role:"user"|"model", parts:[...]}; part = {text} | {inlineData:{mimeType,data(base64)}} |
//     {functionCall:{id?,name,args}, thoughtSignature?} | {functionResponse:{id?,name,response(object)}}
//
//   - the answer to a functionCall is a functionResponse part inside a content with role "user" (several results of one model turn
//     travel in the same content);
//
//   - tools: [{functionDeclarations:[{name,description,parameters}]}], toolConfig.functionCallingConfig.mode = "AUTO";
//
//   - structured output: generationConfig.responseMimeType="application/json" + responseJsonSchema (the field the reference lists;
//     the legacy OpenAPI-style responseSchema is not in the current field list);
//
//   - response: candidates[0].content.parts[] (skip parts with thought=true), usageMetadata, promptFeedback.blockReason.
//
// Notes: (1) Google now documents generateContent as the legacy API (Interactions API is the new default); it remains supported.
// (2) Gemini 3 requires the thoughtSignature of a functionCall part to be returned in the same part: it travels in ToolCall.Signature.
// (3) Structured output together with function calling is only documented for Gemini 3/4 preview models, so a request with both Tools and
// JSONSchema is refused here (ErrChatInvalidRequest): use two calls (tools loop, then a final structured call).
func (g *GeminiGenerator) Chat(ctx context.Context, req ports.ChatRequest) (ports.ChatResponse, error) {
	if g == nil || g.client == nil {
		return ports.ChatResponse{}, ErrProviderNotConfigured
	}
	thinking, headroom := thinkingFor(g.model)
	wire, err := buildGeminiChatRequest(req, thinking, headroom)
	if err != nil {
		return ports.ChatResponse{}, err
	}
	body, err := json.Marshal(wire)
	if err != nil {
		return ports.ChatResponse{}, fmt.Errorf("%w: encode request", ErrChatInvalidRequest)
	}
	if len(body) > geminiMaxRequestBytes {
		return ports.ChatResponse{}, chatInvalid("request exceeds %d MB once encoded", geminiMaxRequestBytes/1_000_000)
	}
	respBody, err := g.post(ctx, body)
	if err != nil {
		return ports.ChatResponse{}, err
	}
	return parseGeminiChatResponse(respBody)
}

var _ ports.ChatGenerator = (*GeminiGenerator)(nil)

// ErrChatInvalidRequest: the ChatRequest cannot be expressed to the provider (bad media, tools together with a schema, empty turn...).
// Nothing was sent. The message never carries user content.
var ErrChatInvalidRequest = errors.New("gemini chat: invalid request")

const (
	// geminiMaxMediaBytes bounds the raw media of one request. The API limits the WHOLE serialized request to 20 MB and base64 grows media by 4/3,
	// so 13 MiB of media (~18.2 MB encoded) leaves room for the text and the JSON structure; geminiMaxRequestBytes is the hard cap on the body.
	geminiMaxMediaBytes   = 13 << 20
	geminiMaxRequestBytes = 19_500_000
	// generatedCallIDPrefix marks ToolCall IDs made here because the provider sent none; they are never sent back to the provider.
	generatedCallIDPrefix = "gemini-call-"
)

// geminiChatMIMEs lists the inline media the chat port forwards. Audio and short video are accepted by the provider; the product path for
// customer audio is still the local transcription, so the Copilot does not send them yet (see the status doc).
var geminiChatMIMEs = map[string]bool{
	"image/jpeg": true, "image/png": true, "image/webp": true, "application/pdf": true,
	"audio/wav": true, "audio/mpeg": true, "audio/ogg": true, "audio/flac": true, "audio/aac": true, "audio/mp4": true,
	"video/mp4": true, "video/webm": true, "video/quicktime": true,
}

type geminiInline struct {
	MIMEType string `json:"mimeType"`
	Data     string `json:"data"`
}

type geminiFunctionCall struct {
	ID   string          `json:"id,omitempty"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args,omitempty"`
}

type geminiFunctionResponse struct {
	ID       string          `json:"id,omitempty"`
	Name     string          `json:"name"`
	Response json.RawMessage `json:"response"`
}

type geminiChatPart struct {
	Text             *string                 `json:"text,omitempty"`
	InlineData       *geminiInline           `json:"inlineData,omitempty"`
	FunctionCall     *geminiFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse *geminiFunctionResponse `json:"functionResponse,omitempty"`
	ThoughtSignature string                  `json:"thoughtSignature,omitempty"`
	Thought          bool                    `json:"thought,omitempty"`
}

type geminiChatContent struct {
	Role  string           `json:"role,omitempty"`
	Parts []geminiChatPart `json:"parts"`
}

type geminiFuncDecl struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type geminiTool struct {
	FunctionDeclarations []geminiFuncDecl `json:"functionDeclarations"`
}

type geminiFuncCallingConfig struct {
	Mode string `json:"mode"`
}

type geminiToolConfig struct {
	FunctionCallingConfig geminiFuncCallingConfig `json:"functionCallingConfig"`
}

type geminiChatGenConfig struct {
	MaxOutputTokens    int             `json:"maxOutputTokens,omitempty"`
	Temperature        float64         `json:"temperature"`
	ThinkingConfig     *geminiThinking `json:"thinkingConfig,omitempty"`
	ResponseMimeType   string          `json:"responseMimeType,omitempty"`
	ResponseJSONSchema json.RawMessage `json:"responseJsonSchema,omitempty"`
}

type geminiChatRequest struct {
	SystemInstruction *geminiChatContent  `json:"systemInstruction,omitempty"`
	Contents          []geminiChatContent `json:"contents"`
	Tools             []geminiTool        `json:"tools,omitempty"`
	ToolConfig        *geminiToolConfig   `json:"toolConfig,omitempty"`
	GenerationConfig  geminiChatGenConfig `json:"generationConfig"`
}

func chatInvalid(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrChatInvalidRequest}, a...)...)
}

func strPtr(s string) *string { return &s }

func buildGeminiChatRequest(req ports.ChatRequest, thinking *geminiThinking, headroom int) (geminiChatRequest, error) {
	if len(req.Tools) > 0 && len(req.JSONSchema) > 0 {
		return geminiChatRequest{}, chatInvalid("tools and a response schema cannot be combined in one request")
	}
	if len(req.Turns) == 0 {
		return geminiChatRequest{}, chatInvalid("no turns")
	}
	var wire geminiChatRequest
	if strings.TrimSpace(req.System) != "" {
		wire.SystemInstruction = &geminiChatContent{Parts: []geminiChatPart{{Text: strPtr(req.System)}}}
	}

	mediaBytes := 0
	callNames := map[string]string{} // call id -> function name, to fill a functionResponse whose Name was left empty
	for i, t := range req.Turns {
		switch t.Role {
		case ports.ChatRoleUser:
			if len(t.Calls) > 0 || len(t.Results) > 0 {
				return geminiChatRequest{}, chatInvalid("turn %d: user turn carries tool data", i)
			}
			var parts []geminiChatPart
			if t.Text != "" {
				parts = append(parts, geminiChatPart{Text: strPtr(t.Text)})
			}
			for _, m := range t.Media {
				mime := strings.ToLower(strings.TrimSpace(m.MIME))
				if !geminiChatMIMEs[mime] {
					return geminiChatRequest{}, chatInvalid("turn %d: media type %q is not accepted (image, PDF, audio or short video)", i, truncateForError(mime))
				}
				if len(m.Data) == 0 {
					return geminiChatRequest{}, chatInvalid("turn %d: empty media", i)
				}
				mediaBytes += len(m.Data)
				if mediaBytes > geminiMaxMediaBytes {
					return geminiChatRequest{}, chatInvalid("media exceeds %d MB in total", geminiMaxMediaBytes>>20)
				}
				parts = append(parts, geminiChatPart{InlineData: &geminiInline{MIMEType: mime, Data: base64.StdEncoding.EncodeToString(m.Data)}})
			}
			if len(parts) == 0 {
				return geminiChatRequest{}, chatInvalid("turn %d: empty user turn", i)
			}
			// media shown right after a tool turn (CP.04) joins that turn's function responses: Gemini wants a function response to answer the call immediately, and a
			// second "user" content between the call and what follows is not guaranteed to be accepted
			if n := len(wire.Contents); n > 0 && wire.Contents[n-1].Role == "user" && endsWithFunctionResponse(wire.Contents[n-1].Parts) {
				wire.Contents[n-1].Parts = append(wire.Contents[n-1].Parts, parts...)
			} else {
				wire.Contents = append(wire.Contents, geminiChatContent{Role: "user", Parts: parts})
			}
		case ports.ChatRoleModel:
			if len(t.Media) > 0 || len(t.Results) > 0 {
				return geminiChatRequest{}, chatInvalid("turn %d: model turn carries media or results", i)
			}
			var parts []geminiChatPart
			if t.Text != "" {
				parts = append(parts, geminiChatPart{Text: strPtr(t.Text)})
			}
			for _, c := range t.Calls {
				if c.Name == "" {
					return geminiChatRequest{}, chatInvalid("turn %d: tool call without name", i)
				}
				callNames[c.ID] = c.Name
				fc := &geminiFunctionCall{Name: c.Name, Args: objectOrEmpty(c.Args)}
				if !strings.HasPrefix(c.ID, generatedCallIDPrefix) {
					fc.ID = c.ID
				}
				parts = append(parts, geminiChatPart{FunctionCall: fc, ThoughtSignature: c.Signature})
			}
			if len(parts) == 0 {
				return geminiChatRequest{}, chatInvalid("turn %d: empty model turn", i)
			}
			wire.Contents = append(wire.Contents, geminiChatContent{Role: "model", Parts: parts})
		case ports.ChatRoleTool:
			if t.Text != "" || len(t.Media) > 0 || len(t.Calls) > 0 || len(t.Results) == 0 {
				return geminiChatRequest{}, chatInvalid("turn %d: a tool turn carries only results", i)
			}
			var parts []geminiChatPart
			for _, r := range t.Results {
				name := r.Name
				if name == "" {
					name = callNames[r.CallID]
				}
				if name == "" {
					return geminiChatRequest{}, chatInvalid("turn %d: tool result without function name", i)
				}
				fr := &geminiFunctionResponse{Name: name, Response: resultObject(r.Content)}
				if !strings.HasPrefix(r.CallID, generatedCallIDPrefix) {
					fr.ID = r.CallID
				}
				parts = append(parts, geminiChatPart{FunctionResponse: fr})
			}
			// a function response travels as a "user" content
			wire.Contents = append(wire.Contents, geminiChatContent{Role: "user", Parts: parts})
		default:
			return geminiChatRequest{}, chatInvalid("turn %d: unknown role", i)
		}
	}

	if len(req.Tools) > 0 {
		decls := make([]geminiFuncDecl, 0, len(req.Tools))
		for _, td := range req.Tools {
			if td.Name == "" {
				return geminiChatRequest{}, chatInvalid("tool without name")
			}
			var params json.RawMessage
			if len(td.Parameters) > 0 {
				if !json.Valid(td.Parameters) {
					return geminiChatRequest{}, chatInvalid("tool %q: parameters are not valid JSON", truncateForError(td.Name))
				}
				params = td.Parameters
			}
			decls = append(decls, geminiFuncDecl{Name: td.Name, Description: td.Description, Parameters: params})
		}
		wire.Tools = []geminiTool{{FunctionDeclarations: decls}}
		wire.ToolConfig = &geminiToolConfig{FunctionCallingConfig: geminiFuncCallingConfig{Mode: "AUTO"}}
	}

	wire.GenerationConfig = geminiChatGenConfig{ThinkingConfig: thinking}
	if req.MaxOutputTokens > 0 {
		wire.GenerationConfig.MaxOutputTokens = req.MaxOutputTokens + headroom
	}
	if len(req.JSONSchema) > 0 {
		if !json.Valid(req.JSONSchema) {
			return geminiChatRequest{}, chatInvalid("response schema is not valid JSON")
		}
		wire.GenerationConfig.ResponseMimeType = "application/json"
		wire.GenerationConfig.ResponseJSONSchema = req.JSONSchema
	}
	return wire, nil
}

func truncateForError(s string) string {
	if len(s) > 40 {
		return s[:40] + "..."
	}
	return s
}

// objectOrEmpty: functionCall.args must be a JSON object.
func objectOrEmpty(raw json.RawMessage) json.RawMessage {
	t := strings.TrimSpace(string(raw))
	if strings.HasPrefix(t, "{") && json.Valid(raw) {
		return raw
	}
	return json.RawMessage("{}")
}

// resultObject: functionResponse.response must be a JSON object; anything else is wrapped as {"result": value}.
func resultObject(raw json.RawMessage) json.RawMessage {
	t := strings.TrimSpace(string(raw))
	if t == "" || !json.Valid(raw) {
		return json.RawMessage(`{"result":null}`)
	}
	if strings.HasPrefix(t, "{") {
		return raw
	}
	return json.RawMessage(`{"result":` + t + `}`)
}

type geminiChatResponse struct {
	Candidates []struct {
		Content struct {
			Parts []geminiChatPart `json:"parts"`
		} `json:"content"`
		FinishReason string `json:"finishReason"`
	} `json:"candidates"`
	PromptFeedback struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
	UsageMetadata struct {
		PromptTokenCount        int `json:"promptTokenCount"`
		CandidatesTokenCount    int `json:"candidatesTokenCount"`
		ThoughtsTokenCount      int `json:"thoughtsTokenCount"`
		ToolUsePromptTokenCount int `json:"toolUsePromptTokenCount"`
	} `json:"usageMetadata"`
}

func parseGeminiChatResponse(body []byte) (ports.ChatResponse, error) {
	var parsed geminiChatResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return ports.ChatResponse{}, fmt.Errorf("%w: decode response", ErrProviderMalformedResponse)
	}
	u := parsed.UsageMetadata
	// usage is reported even when nothing was produced: a blocked or truncated call may still have been billed
	out := ports.ChatResponse{InputTokens: u.PromptTokenCount + u.ToolUsePromptTokenCount, OutputTokens: u.CandidatesTokenCount + u.ThoughtsTokenCount}
	if parsed.PromptFeedback.BlockReason != "" {
		return out, ErrGeminiBlocked
	}
	if len(parsed.Candidates) == 0 {
		return out, fmt.Errorf("%w: no candidate in response", ErrProviderMalformedResponse)
	}
	cand := parsed.Candidates[0]
	var sb strings.Builder
	for _, p := range cand.Content.Parts {
		if p.Thought {
			continue
		}
		if p.Text != nil {
			sb.WriteString(*p.Text)
		}
		if p.FunctionCall != nil && p.FunctionCall.Name != "" {
			id := p.FunctionCall.ID
			if id == "" {
				id = fmt.Sprintf("%s%d", generatedCallIDPrefix, len(out.Calls))
			}
			args := p.FunctionCall.Args
			if len(args) == 0 || string(args) == "null" {
				args = json.RawMessage("{}")
			}
			out.Calls = append(out.Calls, ports.ToolCall{ID: id, Name: p.FunctionCall.Name, Args: args, Signature: p.ThoughtSignature})
		}
	}
	out.Text = strings.TrimSpace(sb.String())
	if out.Text == "" && len(out.Calls) == 0 {
		switch cand.FinishReason {
		case "SAFETY", "PROHIBITED_CONTENT", "BLOCKLIST", "SPII", "RECITATION", "IMAGE_SAFETY":
			return out, ErrGeminiBlocked
		}
		return out, fmt.Errorf("%w: no text or tool call in response (%s)", ErrProviderMalformedResponse, cand.FinishReason)
	}
	return out, nil
}

func endsWithFunctionResponse(parts []geminiChatPart) bool {
	return len(parts) > 0 && parts[len(parts)-1].FunctionResponse != nil
}
