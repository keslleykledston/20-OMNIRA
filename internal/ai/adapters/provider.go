package adapters

import (
	"os"
	"strings"
	"time"

	"github.com/omnira/omnira/internal/ai/ports"
)

// Provider names accepted by OMNIRA_AI_PROVIDER.
const (
	ProviderOpenAI = "openai"
	ProviderGemini = "gemini"
)

// Provider-neutral names of the errors every TextGenerator adapter returns. They are the same values the OpenAI adapter
// always returned, so callers that classify with errors.Is work for any provider.
var (
	ErrProviderNotConfigured     = ErrOpenAINotConfigured
	ErrProviderUnauthorized      = ErrOpenAIUnauthorized
	ErrProviderRateLimited       = ErrOpenAIRateLimited
	ErrProviderUnavailable       = ErrOpenAIUnavailable
	ErrProviderTimeout           = ErrOpenAITimeout
	ErrProviderMalformedResponse = ErrOpenAIMalformedResponse
)

// SupportedProvider reports whether a TextGenerator exists for the provider name.
func SupportedProvider(provider string) bool {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case ProviderOpenAI, ProviderGemini:
		return true
	}
	return false
}

// NewTextGenerator is the single place that turns the platform AI configuration into a generator. Every caller (summary
// endpoint, model router, flow AI nodes) goes through it, so adding a provider never means touching them.
func NewTextGenerator(provider, apiKey, model string, timeout time.Duration) (ports.TextGenerator, error) {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case ProviderOpenAI:
		g, err := NewOpenAIGenerator(OpenAIConfig{APIKey: apiKey, Model: model, Timeout: timeout})
		if err != nil {
			return nil, err // never a typed-nil pointer inside a non-nil interface
		}
		return g, nil
	case ProviderGemini:
		g, err := NewGeminiGenerator(GeminiConfig{APIKey: apiKey, Model: model, Timeout: timeout})
		if err != nil {
			return nil, err
		}
		return g, nil
	}
	return nil, ErrProviderNotConfigured
}

// NewChatGenerator is the chat-port sibling of NewTextGenerator: only Gemini implements multi-turn tool calling today; any other
// provider returns ports.ErrChatUnsupported so callers degrade to "AI unavailable". Platform callers never use it directly:
// internal/aiusage/platformai.PlatformChat wraps it with the budget Guard.
func NewChatGenerator(provider, apiKey, model string, timeout time.Duration) (ports.ChatGenerator, error) {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case ProviderGemini:
		g, err := NewGeminiGenerator(GeminiConfig{BaseURL: testBaseURL(), APIKey: apiKey, Model: model, Timeout: timeout})
		if err != nil {
			return nil, err
		}
		return g, nil
	}
	return nil, ports.ErrChatUnsupported
}

// testBaseURL: the end-to-end harness points the REAL binary at a simulated Gemini (scripts/e2e-copilot-journeys.sh). It is honoured ONLY when OMNIRA_ENV is exactly
// "test"; in any other environment the variable is ignored, so a stray value can never redirect the platform's AI traffic.
func testBaseURL() string {
	if os.Getenv("OMNIRA_ENV") != "test" {
		return ""
	}
	return strings.TrimSpace(os.Getenv("OMNIRA_AI_GEMINI_BASE_URL"))
}
