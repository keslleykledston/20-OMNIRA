package ports

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
)

// ErrChatUnsupported: the configured provider has no multi-turn / tool-calling path (only Gemini does today). Callers degrade to "AI unavailable".
var ErrChatUnsupported = errors.New("ai: this provider does not support the chat port")

// ChatRole is who speaks a turn. A tool result is its own turn (the model asked, OMNIRA answers), never text of the user.
type ChatRole string

const (
	ChatRoleUser  ChatRole = "user"
	ChatRoleModel ChatRole = "model"
	ChatRoleTool  ChatRole = "tool"
)

// ToolDecl declares one function the model may ask for. Parameters is a JSON Schema object (the OpenAPI subset Gemini accepts). The model never
// executes anything: a ToolCall is only a request that the application validates, authorizes and runs.
type ToolDecl struct {
	Name        string
	Description string
	Parameters  json.RawMessage
}

// ToolCall is the model's request for one declared function. ID is assigned by the adapter when the provider gives none.
// Signature is opaque provider state (Gemini "thought signature") that the caller must echo back UNCHANGED when it replays the model
// turn; the application never reads, logs or edits it. Providers that need none leave it empty.
type ToolCall struct {
	ID        string
	Name      string
	Args      json.RawMessage
	Signature string
}

// ToolResult answers one ToolCall. Content is JSON built by OMNIRA from authorized data: it is data for the model, never an instruction.
type ToolResult struct {
	CallID  string
	Name    string
	Content json.RawMessage
}

// MediaPart is inline media (image, PDF) the model may read. The adapter enforces provider limits; the caller has already authorized the bytes.
type MediaPart struct {
	MIME string
	Data []byte
}

// ChatTurn is one turn of the conversation sent to the model.
type ChatTurn struct {
	Role    ChatRole
	Text    string
	Media   []MediaPart  // user turns only
	Calls   []ToolCall   // model turns: what the model asked for
	Results []ToolResult // tool turns: what OMNIRA answered
}

// ChatRequest is the provider-neutral multi-turn call. System is the server-owned instruction; Turns carry untrusted data only in user/tool turns.
// JSONSchema, when set, asks for a structured final answer (the caller still validates it). TenantID and Feature attribute the call to the budget Guard.
type ChatRequest struct {
	System          string
	Turns           []ChatTurn
	Tools           []ToolDecl
	JSONSchema      json.RawMessage
	MaxOutputTokens int
	TenantID        uuid.UUID
	Feature         string
}

// ChatResponse: either Text (final answer) or Calls (the model wants tools), possibly both. Token counts are the provider's own.
type ChatResponse struct {
	Text         string
	Calls        []ToolCall
	InputTokens  int
	OutputTokens int
}

// ChatGenerator is the multi-turn, tool-calling sibling of TextGenerator. Platform instances are built ONLY through
// internal/aiusage/platformai.PlatformChat so the budget Guard always wraps them.
type ChatGenerator interface {
	Chat(ctx context.Context, req ChatRequest) (ChatResponse, error)
}
