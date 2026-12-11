package config

import (
	"strings"
	"testing"
)

func TestAIReadyAcceptsOpenAIAndGeminiOnly(t *testing.T) {
	for _, tc := range []struct {
		provider string
		want     bool
	}{{"openai", true}, {"gemini", true}, {"anthropic", false}, {"", false}} {
		c := &Config{AIEnabled: true, AIProvider: tc.provider, AIModel: "m", AIAPIKey: "k"}
		if got := c.AIReady(); got != tc.want {
			t.Fatalf("provider %q: AIReady = %v, want %v", tc.provider, got, tc.want)
		}
	}
	for name, c := range map[string]*Config{
		"disabled": {AIEnabled: false, AIProvider: "gemini", AIModel: "m", AIAPIKey: "k"},
		"no model": {AIEnabled: true, AIProvider: "gemini", AIAPIKey: "k"},
		"no key":   {AIEnabled: true, AIProvider: "gemini", AIModel: "m"},
	} {
		if c.AIReady() {
			t.Fatalf("%s must not be ready", name)
		}
	}
}

func TestGeminiKeyFallbackOnlyForGeminiAndNeverOverridesTheExplicitKey(t *testing.T) {
	t.Setenv("OMNIRA_GEMINI_API_KEY", "gem-key")
	t.Setenv("OMNIRA_AI_API_KEY", "")
	t.Setenv("OMNIRA_AI_PROVIDER", "gemini")
	if got := Load().AIAPIKey; got != "gem-key" {
		t.Fatalf("gemini fallback key = %q", got)
	}
	t.Setenv("OMNIRA_AI_PROVIDER", " Gemini ")
	if c := Load(); c.AIAPIKey != "gem-key" || c.AIProvider != "gemini" {
		t.Fatalf("provider/key not normalised: %q %q", c.AIProvider, c.AIAPIKey)
	}
	t.Setenv("OMNIRA_AI_API_KEY", "explicit")
	if got := Load().AIAPIKey; got != "explicit" {
		t.Fatalf("explicit key must win, got %q", got)
	}
	// the Gemini key must never be used as the OpenAI key
	t.Setenv("OMNIRA_AI_API_KEY", "")
	t.Setenv("OMNIRA_AI_PROVIDER", "openai")
	if got := Load().AIAPIKey; got != "" {
		t.Fatalf("openai must not borrow the gemini key, got %q", got)
	}
	t.Setenv("OMNIRA_AI_PROVIDER", "")
	if got := Load().AIAPIKey; got != "" {
		t.Fatalf("default provider (openai) must not borrow the gemini key, got %q", got)
	}
}

// OMNIRA_AI_REQUIRE_BUDGET is on unless it is literally "false": unset, empty and typos keep the paid AI blocked without budget/prices.
func TestAIRequireBudgetDefaultsToTrueAndOnlyLiteralFalseTurnsItOff(t *testing.T) {
	for val, want := range map[string]bool{"": true, "true": true, "TRUE": true, "1": true, "flase": true, "no": true, "false": false, " False ": false} {
		t.Setenv("OMNIRA_AI_REQUIRE_BUDGET", val)
		if got := Load().AIRequireBudget; got != want {
			t.Fatalf("OMNIRA_AI_REQUIRE_BUDGET=%q -> %v, want %v", val, got, want)
		}
	}
}

func TestTwoDifferentPlatformAIKeysAreRefusedNeverAFallback(t *testing.T) {
	t.Setenv("OMNIRA_AI_PROVIDER", "gemini")
	for name, tc := range map[string]struct {
		ai, gem string
		refuse  bool
	}{"only gemini": {"", "key-gem-111", false}, "only ai": {"key-ai-222", "", false}, "same value": {"key-same-333", "key-same-333", false}, "different": {"key-ai-222", "key-gem-111", true}} {
		t.Setenv("OMNIRA_AI_API_KEY", tc.ai)
		t.Setenv("OMNIRA_GEMINI_API_KEY", tc.gem)
		err := aiKeyAmbiguity()
		if (err != nil) != tc.refuse {
			t.Fatalf("%s: err=%v refuse=%v", name, err, tc.refuse)
		}
		if err != nil && (strings.Contains(err.Error(), tc.ai) || strings.Contains(err.Error(), tc.gem)) {
			t.Fatalf("%s: the message carries a key: %v", name, err)
		}
	}
	t.Setenv("OMNIRA_AI_PROVIDER", "openai") // the Gemini name means nothing for another provider
	t.Setenv("OMNIRA_AI_API_KEY", "key-ai-222")
	t.Setenv("OMNIRA_GEMINI_API_KEY", "key-gem-111")
	if err := aiKeyAmbiguity(); err != nil {
		t.Fatalf("openai provider: %v", err)
	}
}
