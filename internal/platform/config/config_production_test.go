package config

import (
	"bufio"
	"encoding/base64"
	"os"
	"strings"
	"testing"
)

// envExampleValue reads a key of the repository's .env.example (the template people copy).
func envExampleValue(key string) string {
	f, err := os.Open("../../../.env.example")
	if err != nil {
		panic(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), key+"="); ok {
			return v
		}
	}
	return ""
}

// errFromExample loads .env.example's OMNIRA_CREDENTIALS_KEY the way Load does.
func errFromExample() error {
	os.Setenv("OMNIRA_CREDENTIALS_KEY", envExampleValue("OMNIRA_CREDENTIALS_KEY"))
	defer os.Unsetenv("OMNIRA_CREDENTIALS_KEY")
	return Load().credentialsKeyErr
}

// Secrets used only to build test configurations. None of them is a real key.
const (
	testClientSecret = "kc-client-secret-for-tests-0123456789"
	testDBPassword   = "app-db-password-for-tests"
	testSessionKey   = "3f9a0c71e84b26d5a1c7f03e9b6d2847c51ea093f6b8d2e4170c9a5b3e8f6d12"
)

func testCredentialsKey() []byte {
	k := make([]byte, 32)
	for i := range k {
		k[i] = byte(i*7 + 3)
	}
	return k
}

// validProduction is a complete, safe production configuration: every refusal test below changes exactly one thing in it.
func validProduction() *Config {
	return &Config{
		Env:                      "production",
		DatabaseURL:              "postgres://omnira_app:" + testDBPassword + "@postgres:5432/omnira?sslmode=disable",
		NatsURL:                  "nats://nats:4222",
		AuthMode:                 "oidc",
		AuthIssuer:               "https://auth.example.test/realms/omnira",
		AuthAudience:             "omnira-web",
		AuthClientID:             "omnira-web",
		AuthClientSecret:         testClientSecret,
		AuthRedirectURL:          "https://app.example.test/api/v1/auth/oidc/callback",
		AuthPostLoginURL:         "/login?oidc=complete",
		AuthCookieSecure:         true,
		CredentialsKey:           testCredentialsKey(),
		SessionCtxKey:            testSessionKey,
		SessionCtxRequireEnforce: true,
		OriginCheck:              true,
		SessionIdleTimeout:       7200,
		SessionMaxLifetime:       36000,
		SMTPTLS:                  "starttls",
	}
}

func TestProductionValidConfigStarts(t *testing.T) {
	for _, env := range []string{"production", "staging"} {
		c := validProduction()
		c.Env = env
		if err := c.Validate(); err != nil {
			t.Fatalf("OMNIRA_ENV=%s: a complete production configuration must start, got: %v", env, err)
		}
	}
}

// Every refusal: the configuration must not start, the error must name what is wrong, and it must never carry a secret value.
func TestProductionRefusals(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(c *Config)
		want   string
	}{
		{"auth mock", func(c *Config) { c.AuthMode = "mock" }, "OMNIRA_AUTH_MODE=mock"},
		{"auth mode empty (defaults to mock)", func(c *Config) { c.AuthMode = "" }, "OMNIRA_AUTH_MODE=mock"},
		{"dev login on", func(c *Config) { c.DevAuthEnabled = true }, "OMNIRA_DEV_AUTH_ENABLED"},
		{"database url missing", func(c *Config) { c.DatabaseURL = "" }, "OMNIRA_DATABASE_URL"},
		{"database url with the development password", func(c *Config) {
			c.DatabaseURL = "postgres://omnira_app:omnira_app@postgres:5432/omnira_dev?sslmode=disable"
		}, "OMNIRA_DATABASE_URL"},
		{"database url placeholder", func(c *Config) {
			c.DatabaseURL = "postgres://omnira_app:CHANGE_ME@postgres:5432/omnira"
		}, "OMNIRA_DATABASE_URL"},
		{"nats url missing", func(c *Config) { c.NatsURL = "" }, "OMNIRA_NATS_URL"},
		{"nats url left at the built-in default", func(c *Config) { c.defaulted = []string{"OMNIRA_NATS_URL"} }, "OMNIRA_NATS_URL"},
		{"oidc issuer missing", func(c *Config) { c.AuthIssuer = "" }, "OMNIRA_AUTH_ISSUER"},
		{"oidc issuer left at the built-in default", func(c *Config) { c.defaulted = []string{"OMNIRA_AUTH_ISSUER"} }, "OMNIRA_AUTH_ISSUER"},
		{"oidc issuer http", func(c *Config) { c.AuthIssuer = "http://auth.example.test/realms/omnira" }, "HTTPS"},
		{"oidc client id missing", func(c *Config) { c.AuthClientID = "" }, "OMNIRA_AUTH_CLIENT_ID"},
		{"oidc client secret missing", func(c *Config) { c.AuthClientSecret = "" }, "OMNIRA_AUTH_CLIENT_SECRET"},
		{"oidc client secret placeholder", func(c *Config) { c.AuthClientSecret = "REPLACE_WITH_OIDC_CLIENT_SECRET" }, "OMNIRA_AUTH_CLIENT_SECRET"},
		{"oidc audience missing", func(c *Config) { c.AuthAudience = "" }, "OMNIRA_AUTH_AUDIENCE"},
		{"oidc redirect http", func(c *Config) { c.AuthRedirectURL = "http://app.example.test/api/v1/auth/oidc/callback" }, "HTTPS"},
		{"credentials key missing", func(c *Config) {
			c.CredentialsKey, c.credentialsKeyErr = nil, errEmptyCredentialsKey
		}, "OMNIRA_CREDENTIALS_KEY"},
		{"credentials key wrong size", func(c *Config) { c.CredentialsKey = make([]byte, 16) }, "OMNIRA_CREDENTIALS_KEY"},
		{"credentials key all zero", func(c *Config) { c.CredentialsKey = make([]byte, 32) }, "OMNIRA_CREDENTIALS_KEY"},
		{"credentials key published in git history (lab compose)", func(c *Config) {
			k, _ := base64.StdEncoding.DecodeString("TUlSds2/+c+9Kx7mPNm5E5sZPf9nc0u6zW50k/c5YgE=")
			c.CredentialsKey = k
		}, "OMNIRA_CREDENTIALS_KEY"},
		{"session ctx key missing", func(c *Config) { c.SessionCtxKey = "" }, "OMNIRA_SESSION_CTX_KEY"},
		{"session ctx key not hex", func(c *Config) { c.SessionCtxKey = strings.Repeat("zz", 32) }, "OMNIRA_SESSION_CTX_KEY"},
		{"session ctx key too short", func(c *Config) { c.SessionCtxKey = "a1b2c3d4" }, "OMNIRA_SESSION_CTX_KEY"},
		{"session ctx key all zero", func(c *Config) { c.SessionCtxKey = strings.Repeat("0", 64) }, "OMNIRA_SESSION_CTX_KEY"},
		{"session ctx key of the e2e scripts (repeated byte)", func(c *Config) { c.SessionCtxKey = strings.Repeat("c5", 32) }, "OMNIRA_SESSION_CTX_KEY"},
		{"session ctx key repeating sequence", func(c *Config) { c.SessionCtxKey = strings.Repeat("0123456789abcdef", 4) }, "OMNIRA_SESSION_CTX_KEY"},
		{"session ctx key repeating half", func(c *Config) { c.SessionCtxKey = strings.Repeat("a1b2c3d4e5f60718293a4b5c6d7e8f90", 2) }, "OMNIRA_SESSION_CTX_KEY"},
		{"session ctx key placeholder of .env.example", func(c *Config) { c.SessionCtxKey = envExampleValue("OMNIRA_SESSION_CTX_KEY") }, "OMNIRA_SESSION_CTX_KEY"},
		{"credentials key repeating sequence", func(c *Config) {
			k := make([]byte, 32)
			for i := range k {
				k[i] = byte(i % 4)
			}
			c.CredentialsKey = k
		}, "OMNIRA_CREDENTIALS_KEY"},
		{"credentials key placeholder of .env.example", func(c *Config) {
			c.CredentialsKey, c.credentialsKeyErr = nil, errFromExample()
		}, "OMNIRA_CREDENTIALS_KEY"},
		{"session ctx enforcement off", func(c *Config) { c.SessionCtxRequireEnforce = false }, "OMNIRA_SESSION_CTX_REQUIRE_ENFORCE"},
		{"cookie without Secure", func(c *Config) { c.AuthCookieSecure = false }, "OMNIRA_AUTH_COOKIE_SECURE"},
		{"origin check off", func(c *Config) { c.OriginCheck = false }, "OMNIRA_ORIGIN_CHECK"},
		{"allowed origins wildcard (CORS *)", func(c *Config) { c.AllowedOrigins = []string{"*"} }, "OMNIRA_ALLOWED_ORIGINS"},
		{"allowed origins over http", func(c *Config) { c.AllowedOrigins = []string{"http://crm.example.test"} }, "OMNIRA_ALLOWED_ORIGINS"},
		{"privileged database role allowed", func(c *Config) { c.AllowPrivilegedDB = true }, "OMNIRA_ALLOW_PRIVILEGED_DB"},
		{"unscanned group imports allowed", func(c *Config) { c.GroupImportAllowUnscanned = true }, "OMNIRA_GROUP_IMPORT_ALLOW_UNSCANNED"},
		{"web base url over http", func(c *Config) { c.WebBaseURL = "http://app.example.test" }, "OMNIRA_WEB_BASE_URL"},
		{"smtp without tls", func(c *Config) {
			c.SMTPHost, c.SMTPFrom, c.SMTPTLS, c.WebBaseURL = "smtp.example.test", "x@example.test", "none", "https://app.example.test"
		}, "OMNIRA_SMTP_TLS"},
		{"waha key placeholder", func(c *Config) {
			c.WahaEnabled, c.WahaBaseURL, c.WahaEngine, c.WahaAPIKey = true, "http://waha:3000", "GOWS", "REPLACE_WITH_WAHA_PLAINTEXT_KEY"
		}, "OMNIRA_WAHA_API_KEY"},
		{"keycloak provisioner secret placeholder", func(c *Config) {
			c.InviteProvisionLogin, c.KeycloakAdminURL, c.KeycloakProvisionerClientID, c.KeycloakProvisionerSecret = true, "http://keycloak:8888", "omnira-provisioner", "CHANGE_ME"
		}, "OMNIRA_KEYCLOAK_PROVISIONER_SECRET"},
	}
	for _, tc := range cases {
		for _, env := range []string{"production", "staging"} {
			t.Run(env+"/"+tc.name, func(t *testing.T) {
				c := validProduction()
				c.Env = env
				tc.mutate(c)
				err := c.Validate()
				if err == nil {
					t.Fatalf("must refuse to start")
				}
				msg := err.Error()
				if !strings.Contains(msg, tc.want) {
					t.Fatalf("error must name %q, got: %s", tc.want, msg)
				}
				for _, secret := range []string{testClientSecret, testDBPassword, testSessionKey, "TUlSds2", base64.StdEncoding.EncodeToString(testCredentialsKey())} {
					if strings.Contains(msg, secret) {
						t.Fatalf("error leaks a secret value: %s", msg)
					}
				}
			})
		}
	}
}

// All problems are reported at once, so an operator fixes the .env in one pass.
func TestProductionReportsEveryProblemAtOnce(t *testing.T) {
	c := validProduction()
	c.AuthCookieSecure = false
	c.OriginCheck = false
	c.AllowPrivilegedDB = true
	err := c.Validate()
	if err == nil {
		t.Fatal("must refuse")
	}
	for _, want := range []string{"OMNIRA_AUTH_COOKIE_SECURE", "OMNIRA_ORIGIN_CHECK", "OMNIRA_ALLOW_PRIVILEGED_DB"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %s in: %v", want, err)
		}
	}
}

func TestUnknownEnvironmentRefused(t *testing.T) {
	for _, env := range []string{"prod", "Production", "homolog", "producton"} {
		c := validProduction()
		c.Env = env
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), "OMNIRA_ENV") {
			t.Errorf("OMNIRA_ENV=%q must be refused as unknown, got %v", env, err)
		}
	}
}

// The mock sign-in needs an explicit development/test configuration: neither an unset OMNIRA_ENV nor an unset OMNIRA_AUTH_MODE may produce it.
func TestMockNeedsExplicitDevelopmentConfiguration(t *testing.T) {
	t.Setenv("OMNIRA_DATABASE_URL", "postgres://omnira_app:x@localhost/db")
	t.Setenv("OMNIRA_CREDENTIALS_KEY", base64.StdEncoding.EncodeToString(testCredentialsKey()))

	t.Setenv("OMNIRA_ENV", "")
	t.Setenv("OMNIRA_AUTH_MODE", "mock")
	if err := Load().Validate(); err == nil || !strings.Contains(err.Error(), "OMNIRA_ENV") {
		t.Errorf("mock with OMNIRA_ENV unset must be refused, got %v", err)
	}

	t.Setenv("OMNIRA_ENV", "development")
	t.Setenv("OMNIRA_AUTH_MODE", "")
	if err := Load().Validate(); err == nil || !strings.Contains(err.Error(), "OMNIRA_AUTH_MODE") {
		t.Errorf("mock by default (OMNIRA_AUTH_MODE unset) must be refused, got %v", err)
	}

	for _, env := range []string{"development", "test", "lab", "local", "dev"} {
		t.Setenv("OMNIRA_ENV", env)
		t.Setenv("OMNIRA_AUTH_MODE", "mock")
		if err := Load().Validate(); err != nil {
			t.Errorf("explicit OMNIRA_ENV=%s + OMNIRA_AUTH_MODE=mock must start, got %v", env, err)
		}
	}
}

// Load records the production-required variables that were not set, so a built-in default (localhost) never passes for a real value.
func TestLoadMarksDefaultedProductionVariables(t *testing.T) {
	t.Setenv("OMNIRA_ENV", "production")
	t.Setenv("OMNIRA_AUTH_MODE", "oidc")
	t.Setenv("OMNIRA_DATABASE_URL", "postgres://omnira_app:"+testDBPassword+"@postgres:5432/omnira")
	t.Setenv("OMNIRA_CREDENTIALS_KEY", base64.StdEncoding.EncodeToString(testCredentialsKey()))
	t.Setenv("OMNIRA_AUTH_ISSUER", "https://auth.example.test/realms/omnira")
	t.Setenv("OMNIRA_AUTH_AUDIENCE", "omnira-web")
	t.Setenv("OMNIRA_AUTH_CLIENT_ID", "omnira-web")
	t.Setenv("OMNIRA_AUTH_CLIENT_SECRET", testClientSecret)
	t.Setenv("OMNIRA_AUTH_REDIRECT_URL", "https://app.example.test/api/v1/auth/oidc/callback")
	t.Setenv("OMNIRA_AUTH_COOKIE_SECURE", "true")
	t.Setenv("OMNIRA_SESSION_CTX_KEY", testSessionKey)
	t.Setenv("OMNIRA_SESSION_CTX_REQUIRE_ENFORCE", "")
	t.Setenv("OMNIRA_NATS_URL", "")
	err := Load().Validate()
	if err == nil || !strings.Contains(err.Error(), "OMNIRA_NATS_URL") {
		t.Fatalf("NATS left at its localhost default must be refused in production, got %v", err)
	}
	t.Setenv("OMNIRA_NATS_URL", "nats://nats:4222")
	if err := Load().Validate(); err != nil {
		t.Fatalf("complete production environment must start, got %v", err)
	}
}
