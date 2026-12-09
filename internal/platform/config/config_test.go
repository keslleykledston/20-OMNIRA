package config

import (
	"encoding/base64"
	"os"
	"strings"
	"testing"
)

func TestLoadDefaults(t *testing.T) {
	cfg := Load()
	if cfg.Env != "development" {
		t.Errorf("expected env=development, got %s", cfg.Env)
	}
	if cfg.HTTPAddr != ":8080" {
		t.Errorf("expected HTTPAddr=:8080, got %s", cfg.HTTPAddr)
	}
}

func TestLoadFromEnv(t *testing.T) {
	os.Setenv("OMNIRA_ENV", "production")
	os.Setenv("OMNIRA_HTTP_ADDR", ":9000")
	defer func() {
		os.Unsetenv("OMNIRA_ENV")
		os.Unsetenv("OMNIRA_HTTP_ADDR")
	}()

	cfg := Load()
	if cfg.Env != "production" {
		t.Errorf("expected env=production, got %s", cfg.Env)
	}
	if cfg.HTTPAddr != ":9000" {
		t.Errorf("expected HTTPAddr=:9000, got %s", cfg.HTTPAddr)
	}
}

func TestValidateMissingDatabaseURL(t *testing.T) {
	cfg := &Config{Env: "test", HTTPAddr: ":8080", DatabaseURL: ""}
	if err := cfg.Validate(); err == nil {
		t.Error("expected validation error for missing DatabaseURL")
	}
}

func TestValidateValidConfig(t *testing.T) {
	cfg := &Config{
		Env:            "test",
		HTTPAddr:       ":8080",
		DatabaseURL:    "postgres://test",
		CredentialsKey: make([]byte, 32),
	}
	if err := cfg.Validate(); err != nil {
		t.Errorf("unexpected validation error: %v", err)
	}
}

func TestLoadRejectsMalformedCredentialKey(t *testing.T) {
	t.Setenv("OMNIRA_ENV", "test")
	t.Setenv("OMNIRA_AUTH_MODE", "mock")
	t.Setenv("OMNIRA_DATABASE_URL", "postgres://test")
	t.Setenv("OMNIRA_CREDENTIALS_KEY", "bad-base64")
	if err := Load().Validate(); err == nil {
		t.Fatal("malformed credential key accepted")
	}
	t.Setenv("OMNIRA_CREDENTIALS_KEY", base64.StdEncoding.EncodeToString(make([]byte, 31)))
	if err := Load().Validate(); err == nil {
		t.Fatal("short credential key accepted")
	}
	t.Setenv("OMNIRA_CREDENTIALS_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err := Load().Validate(); err != nil {
		t.Fatalf("valid credential key rejected: %v", err)
	}
}

func TestValidateWAHAConfig(t *testing.T) {
	base := Config{
		Env:            "test",
		HTTPAddr:       ":8080",
		DatabaseURL:    "postgres://test",
		CredentialsKey: make([]byte, 32),
		WahaEnabled:    true,
		WahaBaseURL:    "http://waha:3000",
		WahaAPIKey:     "runtime-secret",
		WahaEngine:     "GOWS",
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("valid WAHA config rejected: %v", err)
	}

	missingKey := base
	missingKey.WahaAPIKey = ""
	if err := missingKey.Validate(); err == nil {
		t.Fatal("missing WAHA API key accepted")
	}

	badEngine := base
	badEngine.WahaEngine = "UNKNOWN"
	if err := badEngine.Validate(); err == nil {
		t.Fatal("unsupported WAHA engine accepted")
	}
}

func TestValidateOIDCConfig(t *testing.T) {
	base := *validProduction() // production also needs NATS, a real key, the session-context key... (config_production_test.go)
	if err := base.Validate(); err != nil {
		t.Fatalf("valid OIDC config rejected: %v", err)
	}

	for name, mutate := range map[string]func(*Config){
		"insecure issuer":        func(c *Config) { c.AuthIssuer = "http://idp.example.com" },
		"insecure redirect":      func(c *Config) { c.AuthRedirectURL = "http://app.example.com/callback" },
		"external post-login":    func(c *Config) { c.AuthPostLoginURL = "https://evil.example.com" },
		"scheme-relative target": func(c *Config) { c.AuthPostLoginURL = "//evil.example.com" },
		// RELEASE.1-B1: omnira_session must be Secure in production — a
		// non-Secure cookie over plain HTTP is interceptable on the wire.
		"insecure cookie in production": func(c *Config) { c.AuthCookieSecure = false },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := base
			mutate(&cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatal("unsafe OIDC config accepted")
			}
		})
	}
}

// Codex review round 2 (HIGH): OMNIRA_CRM_ALLOW_HTTP sends a tenant's CRM token over plain http; staging/production refuse to start with it.
func TestValidateRefusesCRMAllowHTTPOutsideDevelopment(t *testing.T) {
	base := Config{
		Env:              "production",
		DatabaseURL:      "postgres://test",
		CredentialsKey:   make([]byte, 32),
		AuthMode:         "oidc",
		AuthIssuer:       "https://idp.example.com",
		AuthAudience:     "omnira",
		AuthClientID:     "client-id",
		AuthClientSecret: "runtime-secret",
		AuthRedirectURL:  "https://app.example.com/api/v1/auth/oidc/callback",
		AuthPostLoginURL: "/login?oidc=complete",
		AuthCookieSecure: true,
	}
	t.Setenv("OMNIRA_CRM_ALLOW_HTTP", "true")
	for _, env := range []string{"production", "staging"} {
		c := base
		c.Env = env
		c.CRMAllowHTTP = getEnv("OMNIRA_CRM_ALLOW_HTTP", "false") == "true"
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), "OMNIRA_CRM_ALLOW_HTTP") {
			t.Errorf("%s with OMNIRA_CRM_ALLOW_HTTP=true: err = %v, want a refusal naming the variable", env, err)
		}
	}
	dev := base
	dev.Env, dev.AuthMode, dev.CRMAllowHTTP = "development", "mock", true
	if err := dev.Validate(); err != nil {
		t.Errorf("development with OMNIRA_CRM_ALLOW_HTTP=true must be accepted: %v", err)
	}
}

func TestLoadReadsTheCRMNetworkSettings(t *testing.T) {
	t.Setenv("OMNIRA_CRM_ALLOW_HTTP", "true")
	t.Setenv("OMNIRA_CRM_PRIVATE_ALLOW", "t1=10.0.0.0/8")
	c := Load()
	if !c.CRMAllowHTTP || c.CRMPrivateAllow != "t1=10.0.0.0/8" {
		t.Fatalf("CRMAllowHTTP=%v CRMPrivateAllow=%q", c.CRMAllowHTTP, c.CRMPrivateAllow)
	}
}

func TestHubLegacyInboxDefaultsOnAndOnlyFalseTurnsItOff(t *testing.T) {
	for val, want := range map[string]bool{"": true, "true": true, "garbage": true, "false": false} {
		t.Setenv("OMNIRA_HUB_LEGACY_INBOX_ENABLED", val)
		if got := Load().HubLegacyInboxEnabled; got != want {
			t.Errorf("OMNIRA_HUB_LEGACY_INBOX_ENABLED=%q: got %v want %v", val, got, want)
		}
	}
}

// Flow Builder HTTP node (ADR-0019 addendum): off by default; no private range opened; 60 calls per company per minute.
func TestFlowsHTTPDefaultsAreClosed(t *testing.T) {
	for _, k := range []string{"OMNIRA_FLOWS_HTTP_ENABLED", "OMNIRA_FLOWS_HTTP_PRIVATE_ALLOW", "OMNIRA_FLOWS_HTTP_PER_MINUTE"} {
		t.Setenv(k, "")
	}
	c := Load()
	if c.FlowsHTTPEnabled || c.FlowsHTTPPrivateAllow != "" || c.FlowsHTTPPerMinute != 60 {
		t.Fatalf("defaults must be closed: enabled=%v private=%q per_minute=%d", c.FlowsHTTPEnabled, c.FlowsHTTPPrivateAllow, c.FlowsHTTPPerMinute)
	}
	t.Setenv("OMNIRA_FLOWS_HTTP_ENABLED", "yes")
	if Load().FlowsHTTPEnabled {
		t.Fatal("only the literal true enables the HTTP node")
	}
}
