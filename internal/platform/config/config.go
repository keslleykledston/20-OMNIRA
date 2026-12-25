package config

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Build info injected via ldflags
var (
	Version   = "dev"
	Commit    = "unknown"
	BuildTime = "unknown"
)

type Config struct {
	Env              string
	HTTPAddr         string
	DatabaseURL      string
	NatsURL          string
	ValkeyURL        string
	OtelEndpoint     string
	AuthIssuer       string
	AuthAudience     string
	AuthMode         string
	AuthClientID     string
	AuthClientSecret string
	AuthRedirectURL  string
	AuthPostLoginURL string
	AuthCookieSecure bool
	// OutboundMediaEnabled turns on operator file uploads and sending (ADR-0024). Needs OMNIRA_MEDIA_DIR (with a writable outbound/ area
	// for the API) and OMNIRA_CLAMAV_ADDR: without the antivirus nothing is accepted.
	OutboundMediaEnabled bool
	// HubAPIEnabled mounts the read-only Hub API (/api/v1/hubs/...). Off by default; the Hub tables must be migrated first.
	HubAPIEnabled bool
	// HubProjectorEnabled makes the worker keep hub_inbox_items in step with the tenants' conversations every
	// HubProjectorIntervalSeconds. Off by default; needs the Hub migrations (093+).
	HubProjectorEnabled bool
	// HeadlessEnabled mounts the external (CRM) API under /api/v1/external and the administration of external applications (ADR-0048).
	// Default off: with it off none of those routes exists and the domain-event triggers emit nothing.
	HeadlessEnabled bool
	// HeadlessEventRetentionDays / HeadlessWebhookRetryHours: how long the journal of facts is kept and how long a webhook delivery is retried (ADR-0048).
	// HeadlessWriteEnabled turns on the write commands of the external API (claim, release, transfer, messages, finalize). OFF by default; it needs HeadlessEnabled.
	HeadlessWriteEnabled       bool
	HeadlessEventRetentionDays int
	HeadlessWebhookRetryHours  int
	// HubAdminAPIEnabled mounts the control-plane routes (companies, capabilities) of ADR-0038. Needs HubAPIEnabled.
	HubAdminAPIEnabled bool
	// HubAccessAPIEnabled mounts the people-and-permissions routes of ADR-0039 (hub admins only). Needs HubAPIEnabled.
	HubAccessAPIEnabled bool
	// GroupOrganizerAPIEnabled mounts the group catalog/links/relationships routes of ADR-0059 Gate 2. Needs HubAccessAPIEnabled
	// (same mount point as pools/audit). The schema (migrations 000185/000186) exists and is harmless with this off: no route, no
	// effect. OFF by default; no contract gets the 'groups' management scope automatically either way.
	GroupOrganizerAPIEnabled bool
	// OperationalCommunitiesEnabled mounts the ADR-0061 Communities routes (tenant-scoped organizational grouping of
	// wa_groups/conversations). The schema (migrations 000217-000219) exists and is harmless with this off: no route,
	// no effect. OFF by default; never mutates wa_groups/conversations RLS.
	OperationalCommunitiesEnabled bool
	// OperationalCommunitiesAIClassifyEnabled gates ONLY the AI classification suggestion sub-feature
	// (Fase 4, ADR-0061) — manual classification/rules work with it off; GenerateSuggestions answers 503.
	// Platform-funded (the same router group memory/copilot already use), not the tenant's own key.
	OperationalCommunitiesAIClassifyEnabled bool
	// WorkspaceOpsEnabled mounts GET /api/v1/me/operations: the (tenant, acting) pairs a person can work in from the single
	// Workspace (own memberships + delegated hub service). Read-only, describes only; OFF by default.
	WorkspaceOpsEnabled bool
	// HubLegacyInboxEnabled keeps the Hub's old per-item inbox routes (GET/POST /hubs/{id}/inbox/{item}..., /hubs/{id}/events) answering. ON by
	// default (today's behaviour); false makes them answer 410 Gone, pointing at the Workspace (docs/product/W5-W6-PARITY.md, reversible).
	HubLegacyInboxEnabled bool
	// HubServeEnabled admits requests that declare `X-Omnira-Acting-As: hub:<id>` on the tenant routes (ADR-0040 phase 02). The data layer
	// does not accept the delegated context yet (phase 03), so turning it on changes nothing for people today; it exists to be tested.
	HubServeEnabled             bool
	HubProjectorIntervalSeconds int
	// HubDistributorEnabled makes the worker give new conversations to the least loaded member of a round-robin work pool
	// (ADR-0038 phase 4) every HubDistributorIntervalSeconds. Off by default; needs migration 104.
	HubDistributorEnabled         bool
	HubDistributorIntervalSeconds int
	// HubGroupAutodiscoveryEnabled makes the worker register a tenant's live WhatsApp groups into the Hub's
	// group organizer catalog by itself (ADR-0059 addendum), for every (hub, tenant, connection) a live
	// contract delegates 'groups' management to, every HubGroupAutodiscoveryIntervalSeconds. It never sets
	// wa_groups.enabled (ADR-0015 untouched) and never calls WAHA outside OMNIRA_WAHA_ENABLED. Off by
	// default; needs migrations 183/185/187.
	HubGroupAutodiscoveryEnabled         bool
	HubGroupAutodiscoveryIntervalSeconds int
	// TicketOpenNoticeEnabled sends the customer a message with the ticket number when an operator opens an external ticket
	// (on by default; OMNIRA_TICKET_OPEN_NOTICE_ENABLED=false turns it off).
	TicketOpenNoticeEnabled bool
	// Native (Android/iOS) credential endpoints, ADR-0022. Off by default; needs OIDC.
	MobileAuthEnabled  bool
	MobileClientID     string
	MobileRedirectURIs []string
	// Per-minute quotas enforced after tenant authorization (R-2). Generous on purpose: they stop a runaway client, not a busy operator.
	RateLimitUserPerMin   int
	RateLimitTenantPerMin int
	DevAuthEnabled        bool
	CredentialsKey        []byte
	credentialsKeyErr     error
	WahaEnabled           bool
	WahaBaseURL           string
	WahaAPIKey            string
	WahaEngine            string
	// OutboundRecipientAllowlist (OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST): homologation guard; when set, the worker sends only to these
	// addresses (parsed and enforced by channels/application.RecipientAllowlist). Empty = no guard.
	OutboundRecipientAllowlist string
	// MediaDir: where the media pipeline keeps files (ADR-0016). Empty disables the pipeline reader.
	MediaDir string
	// ClamAVAddr: clamd host:port used by the worker's antivirus stage.
	ClamAVAddr string
	// WhisperURL: the local speech-to-text server (omnira-whisper systemd unit). Empty disables transcription.
	WhisperURL  string
	MetaEnabled bool
	// ServiceContextEnabled mounts the Service Context & Operations API (ADR-0049): service sessions with a protocol, cases, tasks and external records.
	// Off by default: nothing changes when unset.
	ServiceContextEnabled bool
	// ServiceFinalizeHookEnabled makes the attendance finalization (ADR-0020) also close the conversation's service session in the same transaction.
	ServiceFinalizeHookEnabled bool
	// ServiceAutoOpenOnClaimEnabled opens the conversation's service session (the protocol) when a person assumes the conversation: a member's self-claim, or a Hub
	// agent's claim in the workspace. Taking the conversation never depends on it. Needs ServiceContextEnabled.
	ServiceAutoOpenOnClaimEnabled bool
	// ServiceProtocolNoticeEnabled installs the notice that tells the customer, in the conversation, when the protocol opens and when it ends (ADR-0049 addendum).
	// Which companies get it is each company's own switch (entitlement service_protocol_notice, off by default). Needs ServiceContextEnabled.
	ServiceProtocolNoticeEnabled bool
	// TicketStatusPollEnabled (worker) reads, every few minutes, the CRM status of linked tickets that are still open, with each tenant's own
	// credential, and records the changes the agent sees in the conversation timeline (K3G-CRM-INTEGRATION.md; the K3G CRM has no webhook). Off by default.
	TicketStatusPollEnabled bool
	// CRMAllowHTTP (OMNIRA_CRM_ALLOW_HTTP): plain http to a tenant's CRM. Development only: Validate refuses it in staging/production.
	CRMAllowHTTP bool
	// CRMPrivateAllow (OMNIRA_CRM_PRIVATE_ALLOW): "<tenant>=<cidr>,..." private CRM destinations the operator released per tenant.
	CRMPrivateAllow string
	// GroupConversationsEnabled (GROUPCONV.1) lets a person with group.read AND group.manage open an attendance for a WhatsApp group: the group gets a
	// conversation (conversation_kind 'group') that the Inbox lists and the routing endpoints assign/transfer. Off by default: the endpoint answers 404 and
	// the Inbox never lists a group conversation, exactly as before. Never sends anything to the group.
	GroupConversationsEnabled bool
	// InboxGroupWindowHours (OMNIRA_INBOX_GROUP_WINDOW_HOURS, default 24) is the window of the inbox's "Todos" view for GROUP conversations (group-operations F2, entitlement
	// inbox_group_views): a group whose last valid message is older than this (and has no known pendency) is out of "Todos" but stays in "Grupos". Absolute time, computed by the server.
	InboxGroupWindowHours int
	// FlowsEnabled turns on the Flow Builder API and runtime (ADR-0019). Off by default: nothing changes when unset.
	FlowsEnabled bool
	// FlowsAIEnabled lets Flow AI nodes call the platform's configured model (also needs OMNIRA_AI_* ready). Off by default:
	// AI nodes then take their error port.
	FlowsAIEnabled bool
	// FlowsHTTPEnabled lets the HTTP node of the Flow Builder call the destinations the company's administrator registered (ADR-0019 addendum).
	// Off by default: the node then takes its error port. FlowsHTTPPrivateAllow is the OPERATOR's list of private ranges opened per company
	// ("<tenant uuid>=<cidr>,..."); FlowsHTTPPerMinute bounds the calls of one company per minute.
	FlowsHTTPEnabled      bool
	FlowsHTTPPrivateAllow string
	FlowsHTTPPerMinute    int
	PublicBaseURL         string
	// WebBaseURL: host do frontend como o navegador enxerga (links de e-mail). Diferente
	// de PublicBaseURL, que é a URL server-to-server usada por webhooks.
	WebBaseURL string

	// AllowedOrigins: extra origins ("https://host[:port]") a cookie-authenticated state-changing request may come from, besides the origins of AuthRedirectURL and
	// WebBaseURL, the host the request was addressed to and loopback. OriginCheck (default on) is the same-origin defense in depth against CSRF.
	AllowedOrigins []string
	OriginCheck    bool

	// SessionCtxRequireEnforce: refuse to start unless the database trusts ONLY signed session contexts (ADR-0042 mode enforce). Explicit OMNIRA_SESSION_CTX_REQUIRE_ENFORCE
	// wins; unset means ON whenever real sign-in (OIDC) is configured, because that is when there are real people whose identity a forged setting would let anyone take.
	SessionCtxRequireEnforce bool

	SMTPHost     string
	SMTPPort     int
	SMTPUsername string
	SMTPPassword string
	SMTPFrom     string
	SMTPReplyTo  string
	SMTPTLS      string // starttls (padrão) | implicit | none (só dev)

	// ADR-0046: with real sign-in (OIDC/Keycloak), invitations prepare the invitee's sign-in account through a client that may only
	// view and manage users of the realm. Off unless InviteProvisionLogin and a secret are set.
	InviteProvisionLogin bool
	// AuthAdminMFA (OMNIRA_AUTH_ADMIN_MFA): off | sync | enforce - two-step verification of administrators (docs/ops/KEYCLOAK-2FA.md).
	// sync/enforce need the Keycloak provisioner (InviteProvisionLogin), which puts administrators in the group omnira-mfa-required.
	AuthAdminMFA                string
	KeycloakAdminURL            string
	KeycloakProvisionerClientID string
	KeycloakProvisionerSecret   string

	AllowPrivilegedDB  bool
	GracefulShutdown   int // segundos
	SessionIdleTimeout int // segundos (padrão 7200 = 2h): a sessão do navegador termina depois disso SEM uso; cada uso empurra o prazo
	SessionMaxLifetime int // segundos (padrão 36000 = 10h, o mesmo teto do SSO no Keycloak): nenhuma sessão passa disso depois do login; 0 = sem teto

	// AI* (PRODUCT.7C0/7C1): deliberately NOT validated by Validate() below.
	// AI is an optional, best-effort subsystem — a misconfigured/incomplete
	// AI_* set must never fail the whole API's boot (PRODUCT.7C0 §4,
	// PRODUCT.7C1 §4). AIReady() is the single place that decides whether
	// the feature may actually run; callers (apps/api/cmd/omnira-api)
	// consult it and construct no generator at all when false, which is
	// what makes the AI HTTP endpoint fail closed by construction.
	AIEnabled        bool
	AIProvider       string
	AIModel          string
	AIAPIKey         string
	AITimeoutSeconds int
	// AIRequireBudget (OMNIRA_AI_REQUIRE_BUDGET, default true): the paid platform AI is refused (aiusage.ErrBudgetExceeded, callers
	// degrade as if AI were off) while the platform has no limit configured or the model has no price. Only the literal "false"
	// turns it off (laboratory); any other value, including a typo, keeps it on.
	AIRequireBudget bool
	// CopilotWorkspaceEnabled (OMNIRA_COPILOT_WORKSPACE_ENABLED, default false): the agent's private assistant in the Workspace side panel
	// (docs/product/COPILOT-WORKSPACE-API-CONTRACT.md). Needs the platform AI (AIReady) with a provider that supports tool calling (Gemini); without it
	// the panel says so and the rest of the panel keeps working. CopilotModel (OMNIRA_AI_MODEL_COPILOT_CHAT) overrides AIModel for it and
	// CopilotTimeoutSeconds (OMNIRA_COPILOT_TIMEOUT_SECONDS, default 45) bounds ONE model call of the tool loop.
	CopilotWorkspaceEnabled bool
	// RetentionExecuteEnabled (OMNIRA_RETENTION_EXECUTE_ENABLED, default false): the server's own switch for ERASING derived data under the retention policy. Even on, a
	// tenant must enable enforcement and an administrator must confirm each erasure. Never turned on by default or by a tenant.
	RetentionExecuteEnabled bool
	// RetentionMediaFromPolicy (OMNIRA_RETENTION_MEDIA_FROM_POLICY, default false): the media file sweeps (inbound, group capture, sent outbound) take their window from the
	// tenant's retention policy (media_days, default 180) instead of the fixed 60 days they always used. Off: they behave exactly as before. A legal hold protects files in both modes.
	RetentionMediaFromPolicy bool
	// CopilotDelegatedEnabled (OMNIRA_COPILOT_DELEGATED_ENABLED, default false): a Hub agent acting by delegation may use the Copilot (needs the copilot.use key in the
	// contract's ceiling and in the agent's grant). Off: a delegate gets 404 from every Copilot route, exactly as before.
	CopilotDelegatedEnabled bool
	// CopilotMediaEnabled (OMNIRA_COPILOT_MEDIA_ENABLED, default false): the model may ask, during an answer, to look at ONE of the conversation's images, PDFs, audios or short
	// videos (at most 2 per answer, small ceilings, cleared files only). It sends the file to the platform's AI provider, so it stays off until the processing policy is approved.
	CopilotMediaEnabled bool
	// CopilotCRMConcurrency (OMNIRA_COPILOT_CRM_CONCURRENCY, default 2, 0 = unlimited): how many CRM-bound operations of the assistant (CRM reads and confirmed writes) may run at once
	// in this process. Each holds one database connection while the CRM answers; the default keeps them at half of the smallest default pool (4).
	CopilotCRMConcurrency int
	// Limits of what the assistant may show to the model (CP.08; MB, whole numbers; defaults = the CP.04 values): per file by kind, all files of one answer, files per answer.
	// A file above its limit stays in the conversation for the agent; only the assistant does not read it (and says so). None may exceed the provider request ceiling (13 MB).
	CopilotMediaImageMB, CopilotMediaPDFMB, CopilotMediaAudioMB, CopilotMediaVideoMB, CopilotMediaAnswerMB, CopilotMediaFilesPerAnswer int
	// CopilotAskTimeoutSeconds (OMNIRA_COPILOT_ASK_TIMEOUT_SECONDS, default 120): the ceiling of ONE answer (model + tool calls). It must stay under the proxy read timeout (150 s).
	CopilotAskTimeoutSeconds int
	CopilotModel             string
	CopilotTimeoutSeconds    int

	// PlatformReleaseAPIEnabled mounts the Update Manager API (/api/v1/platform/..., ADR-0054 §2.1,
	// F6). Off by default; needs migration 173 and a platform operator (ADR-0038, platform_operators).
	PlatformReleaseAPIEnabled bool
	// PlatformReleaseLedgerPath/InstallationID/Lease MUST match the Update Agent's own
	// OMNIRA_AGENT_LEDGER_PATH/OMNIRA_AGENT_INSTALLATION_ID/OMNIRA_AGENT_LEASE on this host — the API
	// writes a run into the SAME local SQLite ledger the agent reconciles, never a separate channel
	// (ADR-0054 §2.4, internal/platformrelease/updatemgr's package doc).
	PlatformReleaseLedgerPath     string
	PlatformReleaseInstallationID string
	PlatformReleaseLease          time.Duration

	// SessionCtxKey is OMNIRA_SESSION_CTX_KEY as given (ADR-0042). The signing itself reads it in internal/platform/sessionctx; it is here only so that
	// staging/production can refuse a missing or malformed key before anything connects.
	SessionCtxKey string
	// GroupImportAllowUnscanned mirrors OMNIRA_GROUP_IMPORT_ALLOW_UNSCANNED (internal/groupai/application/flags.go): files imported without the antivirus.
	GroupImportAllowUnscanned bool

	// envImplicit / authModeImplicit: OMNIRA_ENV / OMNIRA_AUTH_MODE were not set and Load used the built-in default. The mock sign-in is only accepted when
	// BOTH were written down; a forgotten variable must never be what turns it on.
	envImplicit      bool
	authModeImplicit bool
	// defaulted lists the variables that staging/production need written down but that Load filled with a built-in (localhost) default.
	defaulted []string
}

// AIReady reports whether enough configuration exists to actually construct
// a provider generator. False for any reason (disabled, unsupported
// provider, missing model/key) means the AI capability must not be wired —
// never a partially-configured attempt that could fail unpredictably at
// request time instead of being visibly absent at boot.
func (c *Config) AIReady() bool {
	if !c.AIEnabled {
		return false
	}
	switch c.AIProvider {
	case "openai", "gemini":
	default:
		return false
	}
	return strings.TrimSpace(c.AIModel) != "" && strings.TrimSpace(c.AIAPIKey) != ""
}

var errEmptyCredentialsKey = fmt.Errorf("OMNIRA_CREDENTIALS_KEY não pode estar vazio")

func Load() *Config {
	keyRaw := os.Getenv("OMNIRA_CREDENTIALS_KEY")
	var key []byte
	var keyErr error
	if keyRaw == "" {
		keyErr = errEmptyCredentialsKey
	} else {
		key, keyErr = base64.StdEncoding.DecodeString(keyRaw)
		if keyErr != nil {
			// never the decoder's message: it may quote part of the value
			keyErr = fmt.Errorf("OMNIRA_CREDENTIALS_KEY não é base64 válido")
		} else if len(key) != 32 {
			keyErr = fmt.Errorf("OMNIRA_CREDENTIALS_KEY deve decodificar para 32 bytes")
		}
	}
	var defaulted []string
	for _, name := range []string{"OMNIRA_NATS_URL", "OMNIRA_AUTH_ISSUER", "OMNIRA_AUTH_AUDIENCE"} {
		if os.Getenv(name) == "" {
			defaulted = append(defaulted, name)
		}
	}
	return &Config{
		envImplicit:                os.Getenv("OMNIRA_ENV") == "",
		authModeImplicit:           os.Getenv("OMNIRA_AUTH_MODE") == "",
		defaulted:                  defaulted,
		SessionCtxKey:              strings.TrimSpace(os.Getenv("OMNIRA_SESSION_CTX_KEY")),
		GroupImportAllowUnscanned:  envTruthy("OMNIRA_GROUP_IMPORT_ALLOW_UNSCANNED"),
		Env:                        getEnv("OMNIRA_ENV", "development"),
		HTTPAddr:                   getEnv("OMNIRA_HTTP_ADDR", ":8080"),
		DatabaseURL:                getEnv("OMNIRA_DATABASE_URL", ""),
		NatsURL:                    getEnv("OMNIRA_NATS_URL", "nats://localhost:4222"),
		ValkeyURL:                  getEnv("OMNIRA_VALKEY_URL", "redis://localhost:6379/0"),
		OtelEndpoint:               getEnv("OMNIRA_OTEL_ENDPOINT", "http://localhost:4317"),
		AuthIssuer:                 getEnv("OMNIRA_AUTH_ISSUER", "http://localhost:8080"),
		AuthAudience:               getEnv("OMNIRA_AUTH_AUDIENCE", "omnira"),
		AuthMode:                   getEnv("OMNIRA_AUTH_MODE", "mock"),
		AuthClientID:               os.Getenv("OMNIRA_AUTH_CLIENT_ID"),
		AuthClientSecret:           os.Getenv("OMNIRA_AUTH_CLIENT_SECRET"),
		AuthRedirectURL:            os.Getenv("OMNIRA_AUTH_REDIRECT_URL"),
		AuthPostLoginURL:           getEnv("OMNIRA_AUTH_POST_LOGIN_URL", "/login?oidc=complete"),
		AuthCookieSecure:           getEnv("OMNIRA_AUTH_COOKIE_SECURE", "false") == "true",
		OutboundMediaEnabled:       getEnv("OMNIRA_OUTBOUND_MEDIA_ENABLED", "false") == "true",
		HubAPIEnabled:              getEnv("OMNIRA_HUB_API_ENABLED", "false") == "true",
		HubProjectorEnabled:        getEnv("OMNIRA_HUB_PROJECTOR_ENABLED", "false") == "true",
		HeadlessEnabled:            getEnv("OMNIRA_HEADLESS_ENABLED", "false") == "true",
		HeadlessWriteEnabled:       getEnv("OMNIRA_HEADLESS_WRITE_ENABLED", "false") == "true",
		HeadlessEventRetentionDays: getEnvInt("OMNIRA_HEADLESS_EVENT_RETENTION_DAYS", 30),
		HeadlessWebhookRetryHours:  getEnvInt("OMNIRA_HEADLESS_WEBHOOK_RETRY_HOURS", 72),
		PlatformReleaseAPIEnabled:  getEnv("OMNIRA_PLATFORM_RELEASE_API_ENABLED", "false") == "true",
		// Mesmos nomes de variável do Update Agent (internal/platformrelease/agentconfig) de propósito —
		// são o MESMO host, o mesmo arquivo de ledger; nunca uma configuração separada.
		PlatformReleaseLedgerPath:               getEnv("OMNIRA_AGENT_LEDGER_PATH", "/var/lib/omnira-update-agent/ledger.db"),
		PlatformReleaseInstallationID:           os.Getenv("OMNIRA_AGENT_INSTALLATION_ID"),
		PlatformReleaseLease:                    getEnvDuration("OMNIRA_AGENT_LEASE", 5*time.Minute),
		HubAdminAPIEnabled:                      getEnv("OMNIRA_HUB_ADMIN_API_ENABLED", "false") == "true",
		HubAccessAPIEnabled:                     getEnv("OMNIRA_HUB_ACCESS_API_ENABLED", "false") == "true",
		GroupOrganizerAPIEnabled:                getEnv("OMNIRA_GROUP_ORGANIZER_ENABLED", "false") == "true",
		WorkspaceOpsEnabled:                     getEnv("OMNIRA_WORKSPACE_OPS_ENABLED", "false") == "true",
		HubLegacyInboxEnabled:                   getEnv("OMNIRA_HUB_LEGACY_INBOX_ENABLED", "true") != "false",
		HubServeEnabled:                         getEnv("OMNIRA_HUB_SERVE_ENABLED", "false") == "true",
		HubProjectorIntervalSeconds:             getEnvInt("OMNIRA_HUB_PROJECTOR_INTERVAL_SECONDS", 60),
		HubDistributorEnabled:                   getEnv("OMNIRA_HUB_DISTRIBUTOR_ENABLED", "false") == "true",
		HubDistributorIntervalSeconds:           getEnvInt("OMNIRA_HUB_DISTRIBUTOR_INTERVAL_SECONDS", 15),
		HubGroupAutodiscoveryEnabled:            getEnv("OMNIRA_HUB_GROUP_AUTODISCOVERY_ENABLED", "false") == "true",
		HubGroupAutodiscoveryIntervalSeconds:    getEnvInt("OMNIRA_HUB_GROUP_AUTODISCOVERY_INTERVAL_SECONDS", 300),
		TicketOpenNoticeEnabled:                 getEnv("OMNIRA_TICKET_OPEN_NOTICE_ENABLED", "true") != "false",
		MobileAuthEnabled:                       getEnv("OMNIRA_AUTH_MOBILE_ENABLED", "false") == "true",
		MobileClientID:                          getEnv("OMNIRA_AUTH_MOBILE_CLIENT_ID", "omnira-mobile"),
		MobileRedirectURIs:                      splitList(os.Getenv("OMNIRA_AUTH_MOBILE_REDIRECT_URIS")),
		RateLimitUserPerMin:                     getEnvInt("OMNIRA_RATELIMIT_USER_PER_MIN", 1200),
		RateLimitTenantPerMin:                   getEnvInt("OMNIRA_RATELIMIT_TENANT_PER_MIN", 6000),
		DevAuthEnabled:                          getEnv("OMNIRA_DEV_AUTH_ENABLED", "false") == "true",
		CredentialsKey:                          key,
		credentialsKeyErr:                       keyErr,
		WahaEnabled:                             getEnv("OMNIRA_WAHA_ENABLED", "false") == "true",
		WahaBaseURL:                             getEnv("OMNIRA_WAHA_BASE_URL", "http://waha:3000"),
		WahaAPIKey:                              os.Getenv("OMNIRA_WAHA_API_KEY"),
		WahaEngine:                              getEnv("OMNIRA_WAHA_ENGINE", "GOWS"),
		OutboundRecipientAllowlist:              os.Getenv("OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST"),
		MediaDir:                                os.Getenv("OMNIRA_MEDIA_DIR"),
		ClamAVAddr:                              os.Getenv("OMNIRA_CLAMAV_ADDR"),
		WhisperURL:                              os.Getenv("OMNIRA_WHISPER_URL"),
		MetaEnabled:                             getEnv("OMNIRA_META_ENABLED", "false") == "true",
		ServiceContextEnabled:                   getEnv("OMNIRA_SERVICE_CONTEXT_ENABLED", "false") == "true",
		ServiceFinalizeHookEnabled:              getEnv("OMNIRA_SERVICE_FINALIZE_HOOK_ENABLED", "false") == "true",
		ServiceAutoOpenOnClaimEnabled:           getEnv("OMNIRA_SERVICE_AUTO_OPEN_ON_CLAIM_ENABLED", "false") == "true",
		ServiceProtocolNoticeEnabled:            getEnv("OMNIRA_SERVICE_PROTOCOL_NOTICE_ENABLED", "false") == "true",
		TicketStatusPollEnabled:                 getEnv("OMNIRA_TICKET_STATUS_POLL_ENABLED", "false") == "true",
		CRMAllowHTTP:                            getEnv("OMNIRA_CRM_ALLOW_HTTP", "false") == "true",
		CRMPrivateAllow:                         getEnv("OMNIRA_CRM_PRIVATE_ALLOW", ""),
		GroupConversationsEnabled:               getEnv("OMNIRA_GROUP_CONVERSATIONS_ENABLED", "false") == "true",
		InboxGroupWindowHours:                   getEnvInt("OMNIRA_INBOX_GROUP_WINDOW_HOURS", 24),
		FlowsEnabled:                            getEnv("OMNIRA_FLOWS_ENABLED", "false") == "true",
		FlowsAIEnabled:                          getEnv("OMNIRA_FLOWS_AI_ENABLED", "false") == "true",
		FlowsHTTPEnabled:                        getEnv("OMNIRA_FLOWS_HTTP_ENABLED", "false") == "true",
		FlowsHTTPPrivateAllow:                   getEnv("OMNIRA_FLOWS_HTTP_PRIVATE_ALLOW", ""),
		FlowsHTTPPerMinute:                      getEnvInt("OMNIRA_FLOWS_HTTP_PER_MINUTE", 60),
		PublicBaseURL:                           os.Getenv("OMNIRA_PUBLIC_BASE_URL"),
		WebBaseURL:                              os.Getenv("OMNIRA_WEB_BASE_URL"),
		AllowedOrigins:                          splitList(os.Getenv("OMNIRA_ALLOWED_ORIGINS")),
		OriginCheck:                             getEnv("OMNIRA_ORIGIN_CHECK", "true") != "false",
		SessionCtxRequireEnforce:                sessionCtxRequireEnforce(getEnv("OMNIRA_AUTH_MODE", "mock")),
		SMTPHost:                                os.Getenv("OMNIRA_SMTP_HOST"),
		SMTPPort:                                getEnvInt("OMNIRA_SMTP_PORT", 587),
		SMTPUsername:                            os.Getenv("OMNIRA_SMTP_USERNAME"),
		SMTPPassword:                            os.Getenv("OMNIRA_SMTP_PASSWORD"),
		SMTPFrom:                                os.Getenv("OMNIRA_SMTP_FROM"),
		SMTPReplyTo:                             os.Getenv("OMNIRA_SMTP_REPLY_TO"),
		SMTPTLS:                                 getEnv("OMNIRA_SMTP_TLS", "starttls"),
		InviteProvisionLogin:                    getEnv("OMNIRA_INVITE_PROVISION_LOGIN", "false") == "true",
		AuthAdminMFA:                            strings.ToLower(strings.TrimSpace(getEnv("OMNIRA_AUTH_ADMIN_MFA", "off"))),
		KeycloakAdminURL:                        getEnv("OMNIRA_KEYCLOAK_ADMIN_URL", "http://keycloak:8888"),
		KeycloakProvisionerClientID:             getEnv("OMNIRA_KEYCLOAK_PROVISIONER_CLIENT_ID", "omnira-provisioner"),
		KeycloakProvisionerSecret:               os.Getenv("OMNIRA_KEYCLOAK_PROVISIONER_SECRET"),
		AllowPrivilegedDB:                       getEnv("OMNIRA_ALLOW_PRIVILEGED_DB", "false") == "true",
		GracefulShutdown:                        getEnvInt("OMNIRA_GRACEFUL_SHUTDOWN", 30),
		SessionIdleTimeout:                      getEnvInt("OMNIRA_SESSION_IDLE_TIMEOUT", 7200),  // padrão: 2h
		SessionMaxLifetime:                      getEnvInt("OMNIRA_SESSION_MAX_LIFETIME", 36000), // padrão: 10h
		OperationalCommunitiesEnabled:           getEnv("OMNIRA_OPERATIONAL_COMMUNITIES_ENABLED", "false") == "true",
		OperationalCommunitiesAIClassifyEnabled: getEnv("OMNIRA_OPERATIONAL_COMMUNITIES_AI_CLASSIFY_ENABLED", "false") == "true",

		AIEnabled:                  getEnv("OMNIRA_AI_ENABLED", "false") == "true",
		AIProvider:                 strings.ToLower(strings.TrimSpace(getEnv("OMNIRA_AI_PROVIDER", "openai"))),
		AIModel:                    os.Getenv("OMNIRA_AI_MODEL"),
		AIAPIKey:                   aiAPIKeyFromEnv(),
		AITimeoutSeconds:           getEnvInt("OMNIRA_AI_TIMEOUT_SECONDS", 15),
		AIRequireBudget:            strings.ToLower(strings.TrimSpace(os.Getenv("OMNIRA_AI_REQUIRE_BUDGET"))) != "false",
		CopilotWorkspaceEnabled:    getEnv("OMNIRA_COPILOT_WORKSPACE_ENABLED", "false") == "true",
		RetentionExecuteEnabled:    getEnv("OMNIRA_RETENTION_EXECUTE_ENABLED", "false") == "true",
		CopilotDelegatedEnabled:    getEnv("OMNIRA_COPILOT_DELEGATED_ENABLED", "false") == "true",
		RetentionMediaFromPolicy:   getEnv("OMNIRA_RETENTION_MEDIA_FROM_POLICY", "false") == "true",
		CopilotMediaEnabled:        getEnv("OMNIRA_COPILOT_MEDIA_ENABLED", "false") == "true",
		CopilotCRMConcurrency:      getEnvInt("OMNIRA_COPILOT_CRM_CONCURRENCY", 2),
		CopilotMediaImageMB:        getEnvInt("OMNIRA_COPILOT_MEDIA_IMAGE_MB", 6),
		CopilotMediaPDFMB:          getEnvInt("OMNIRA_COPILOT_MEDIA_PDF_MB", 10),
		CopilotMediaAudioMB:        getEnvInt("OMNIRA_COPILOT_MEDIA_AUDIO_MB", 4),
		CopilotMediaVideoMB:        getEnvInt("OMNIRA_COPILOT_MEDIA_VIDEO_MB", 8),
		CopilotMediaAnswerMB:       getEnvInt("OMNIRA_COPILOT_MEDIA_ANSWER_MB", 10),
		CopilotMediaFilesPerAnswer: getEnvInt("OMNIRA_COPILOT_MEDIA_FILES_PER_ANSWER", 2),
		CopilotAskTimeoutSeconds:   getEnvInt("OMNIRA_COPILOT_ASK_TIMEOUT_SECONDS", 120),
		CopilotModel:               strings.TrimSpace(os.Getenv("OMNIRA_AI_MODEL_COPILOT_CHAT")),
		CopilotTimeoutSeconds:      getEnvInt("OMNIRA_COPILOT_TIMEOUT_SECONDS", 45),
	}
}

// aiAPIKeyFromEnv: OMNIRA_AI_API_KEY is the platform AI key for whichever provider is selected. For Gemini the
// provider-named OMNIRA_GEMINI_API_KEY is accepted too, so an operator can name the key after what it is.
func aiAPIKeyFromEnv() string {
	if k := strings.TrimSpace(os.Getenv("OMNIRA_AI_API_KEY")); k != "" {
		return k
	}
	if strings.EqualFold(strings.TrimSpace(getEnv("OMNIRA_AI_PROVIDER", "openai")), "gemini") {
		return strings.TrimSpace(os.Getenv("OMNIRA_GEMINI_API_KEY"))
	}
	return ""
}

// aiKeyAmbiguity refuses two DIFFERENT platform AI keys set at once (OMNIRA_AI_API_KEY and OMNIRA_GEMINI_API_KEY). The first wins in aiAPIKeyFromEnv, so a
// forgotten second key (a LAB / Free Tier one) would take over silently the day the first is cleared: there is no automatic fallback between credentials,
// an operator keeps exactly one (docs/product/COPILOT-HOMOLOGATION.md 17.3). The message never contains a key.
func aiKeyAmbiguity() error {
	a, g := strings.TrimSpace(os.Getenv("OMNIRA_AI_API_KEY")), strings.TrimSpace(os.Getenv("OMNIRA_GEMINI_API_KEY"))
	if a != "" && g != "" && a != g && strings.EqualFold(strings.TrimSpace(getEnv("OMNIRA_AI_PROVIDER", "openai")), "gemini") {
		return fmt.Errorf("OMNIRA_AI_API_KEY e OMNIRA_GEMINI_API_KEY estão definidas com valores DIFERENTES: não há fallback entre credenciais; deixe só uma (a de LAB nunca convive com a de PROD)")
	}
	return nil
}

// envTruthy reads a switch the way internal/groupai/application/flags.go does (true/1/yes/on), so both see the same value.
func envTruthy(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "true", "1", "yes", "on":
		return true
	}
	return false
}

func getEnv(key, defaultVal string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return defaultVal
}

func getEnvInt(key string, defaultVal int) int {
	if v := os.Getenv(key); v != "" {
		if i, err := strconv.Atoi(v); err == nil {
			return i
		}
	}
	return defaultVal
}

func getEnvDuration(key string, defaultVal time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return defaultVal
}

func (c *Config) Validate() error {
	if !knownEnv(c.Env) {
		return fmt.Errorf("OMNIRA_ENV=%q desconhecido; use development, test, lab, local, dev, staging ou production", c.Env)
	}
	if StrictEnv(c.Env) {
		if problems := c.productionProblems(); len(problems) > 0 {
			return fmt.Errorf("OMNIRA_ENV=%s recusa iniciar (%d problema(s)): %s", c.Env, len(problems), strings.Join(problems, "; "))
		}
	}
	if err := aiKeyAmbiguity(); err != nil {
		return err
	}
	if c.DatabaseURL == "" {
		return fmt.Errorf("OMNIRA_DATABASE_URL não pode estar vazio")
	}
	// 0 is the only explicit "unlimited"; a negative value is a typo that would silently remove the protection of the database pool (Codex CP.07 r3)
	if c.CopilotCRMConcurrency < 0 {
		return fmt.Errorf("OMNIRA_COPILOT_CRM_CONCURRENCY=%d inválido: use 0 (sem limite) ou um inteiro positivo", c.CopilotCRMConcurrency)
	}
	// Load() always fills these (defaults), so the checks apply to every real configuration; a Config built by hand with none of them set (tests) is left alone
	if c.CopilotMediaImageMB|c.CopilotMediaPDFMB|c.CopilotMediaAudioMB|c.CopilotMediaVideoMB|c.CopilotMediaAnswerMB|c.CopilotMediaFilesPerAnswer|c.CopilotAskTimeoutSeconds != 0 {
		for name, mb := range map[string]int{"IMAGE_MB": c.CopilotMediaImageMB, "PDF_MB": c.CopilotMediaPDFMB, "AUDIO_MB": c.CopilotMediaAudioMB, "VIDEO_MB": c.CopilotMediaVideoMB, "ANSWER_MB": c.CopilotMediaAnswerMB} {
			if mb < 1 || mb > 13 {
				return fmt.Errorf("OMNIRA_COPILOT_MEDIA_%s=%d inválido: use 1 a 13 (MB; o provedor aceita no máximo 13 MB de mídia por requisição)", name, mb)
			}
		}
		if c.CopilotMediaFilesPerAnswer < 1 || c.CopilotMediaFilesPerAnswer > 8 {
			return fmt.Errorf("OMNIRA_COPILOT_MEDIA_FILES_PER_ANSWER=%d inválido: use 1 a 8", c.CopilotMediaFilesPerAnswer)
		}
		// under the proxy's 150 s read timeout (docs/architecture/DEPLOYMENT-NGINX.md), or the proxy cuts an answer the API is still building
		if c.CopilotAskTimeoutSeconds < 10 || c.CopilotAskTimeoutSeconds > 140 {
			return fmt.Errorf("OMNIRA_COPILOT_ASK_TIMEOUT_SECONDS=%d inválido: use 10 a 140 (abaixo do proxy_read_timeout de 150 s)", c.CopilotAskTimeoutSeconds)
		}
	}
	if c.credentialsKeyErr != nil {
		return c.credentialsKeyErr
	}
	if len(c.CredentialsKey) != 32 {
		return fmt.Errorf("OMNIRA_CREDENTIALS_KEY deve decodificar para 32 bytes")
	}
	authMode := c.AuthMode
	if authMode == "" {
		authMode = "mock"
	}
	if authMode != "mock" && authMode != "oidc" {
		return fmt.Errorf("OMNIRA_AUTH_MODE deve ser mock ou oidc")
	}
	if c.Env == "staging" || c.Env == "production" {
		if authMode == "mock" {
			return fmt.Errorf("OMNIRA_AUTH_MODE=mock é proibido em staging/production; exigido: oidc")
		}
		// o token do CRM de um tenant nunca trafega em http puro fora de desenvolvimento (K3G-CRM-INTEGRATION.md §4.5)
		if c.CRMAllowHTTP {
			return fmt.Errorf("OMNIRA_CRM_ALLOW_HTTP=true é proibido em staging/production; o CRM só é chamado por https")
		}
	}
	// The mock sign-in is a development tool: it needs BOTH variables written down, so a forgotten OMNIRA_ENV or OMNIRA_AUTH_MODE never turns it on.
	if authMode == "mock" {
		if c.envImplicit {
			return fmt.Errorf("OMNIRA_AUTH_MODE=mock exige OMNIRA_ENV explícito (development, test, lab, local ou dev); OMNIRA_ENV não foi definido")
		}
		if c.authModeImplicit {
			return fmt.Errorf("OMNIRA_AUTH_MODE não foi definido: o login mock só vale com OMNIRA_AUTH_MODE=mock explícito (desenvolvimento/teste); fora disso use oidc")
		}
	}
	// Fail-closed: a flag ligada fora de um ambiente de desenvolvimento é um
	// deploy mal configurado. Recusar o boot torna isso visível na hora, em vez
	// de ignorar a flag em silêncio e deixar a dúvida sobre o que está ativo.
	if c.DevAuthEnabled && !DevAuthEnvAllowed(c.Env) {
		return fmt.Errorf("OMNIRA_DEV_AUTH_ENABLED=true é proibido em OMNIRA_ENV=%s", c.Env)
	}
	if authMode == "oidc" {
		if c.AuthIssuer == "" || c.AuthAudience == "" || c.AuthClientID == "" || c.AuthClientSecret == "" || c.AuthRedirectURL == "" {
			return fmt.Errorf("OIDC exige issuer, audience, client id, client secret e redirect URL")
		}
		if c.Env == "production" && !c.AuthCookieSecure {
			return fmt.Errorf("OIDC em produção exige OMNIRA_AUTH_COOKIE_SECURE=true")
		}
		issuerURL, err := url.Parse(c.AuthIssuer)
		if err != nil || issuerURL.Host == "" || (issuerURL.Scheme != "http" && issuerURL.Scheme != "https") {
			return fmt.Errorf("OMNIRA_AUTH_ISSUER deve ser uma URL HTTP(S) absoluta")
		}
		redirectURL, err := url.Parse(c.AuthRedirectURL)
		if err != nil || redirectURL.Host == "" || (redirectURL.Scheme != "http" && redirectURL.Scheme != "https") {
			return fmt.Errorf("OMNIRA_AUTH_REDIRECT_URL deve ser uma URL HTTP(S) absoluta")
		}
		if c.AuthPostLoginURL == "" || !strings.HasPrefix(c.AuthPostLoginURL, "/") || strings.HasPrefix(c.AuthPostLoginURL, "//") {
			return fmt.Errorf("OMNIRA_AUTH_POST_LOGIN_URL deve ser um caminho local iniciado por /, mas não //")
		}
		if c.Env == "production" && (issuerURL.Scheme != "https" || redirectURL.Scheme != "https") {
			return fmt.Errorf("OIDC em produção exige issuer e redirect URL HTTPS")
		}
	}
	if c.SessionIdleTimeout < 0 || c.SessionMaxLifetime < 0 {
		return fmt.Errorf("OMNIRA_SESSION_IDLE_TIMEOUT e OMNIRA_SESSION_MAX_LIFETIME não podem ser negativos")
	}
	if c.SessionIdleTimeout > 0 && c.SessionMaxLifetime > 0 && c.SessionMaxLifetime < c.SessionIdleTimeout {
		return fmt.Errorf("OMNIRA_SESSION_MAX_LIFETIME (%d s) não pode ser menor que OMNIRA_SESSION_IDLE_TIMEOUT (%d s)", c.SessionMaxLifetime, c.SessionIdleTimeout)
	}
	// 2FA de administradores (docs/ops/KEYCLOAK-2FA.md): quem entra no grupo omnira-mfa-required é o provisionador do Keycloak.
	switch c.AuthAdminMFA {
	case "", "off":
	case "sync", "enforce":
		if authMode != "oidc" || !c.InviteProvisionLogin {
			return fmt.Errorf("OMNIRA_AUTH_ADMIN_MFA=%s exige OMNIRA_AUTH_MODE=oidc e o provisionador do Keycloak (OMNIRA_INVITE_PROVISION_LOGIN=true)", c.AuthAdminMFA)
		}
	default:
		return fmt.Errorf("OMNIRA_AUTH_ADMIN_MFA=%q: use off, sync ou enforce", c.AuthAdminMFA)
	}
	// ADR-0046: com a flag ligada, o e-mail do convite promete uma senha que só o Keycloak honra. Configuração incompleta não sobe:
	// ignorar a flag mandaria de novo senhas que o login não aceita.
	if c.InviteProvisionLogin {
		if authMode != "oidc" {
			return fmt.Errorf("OMNIRA_INVITE_PROVISION_LOGIN=true exige OMNIRA_AUTH_MODE=oidc")
		}
		if c.KeycloakProvisionerSecret == "" || c.KeycloakProvisionerClientID == "" {
			return fmt.Errorf("OMNIRA_INVITE_PROVISION_LOGIN=true exige OMNIRA_KEYCLOAK_PROVISIONER_SECRET e OMNIRA_KEYCLOAK_PROVISIONER_CLIENT_ID")
		}
		if !strings.Contains(c.AuthIssuer, "/realms/") {
			return fmt.Errorf("OMNIRA_INVITE_PROVISION_LOGIN=true exige um OMNIRA_AUTH_ISSUER do Keycloak (.../realms/<realm>)")
		}
		adminURL, err := url.Parse(c.KeycloakAdminURL)
		if err != nil || adminURL.Host == "" || (adminURL.Scheme != "http" && adminURL.Scheme != "https") {
			return fmt.Errorf("OMNIRA_KEYCLOAK_ADMIN_URL deve ser uma URL HTTP(S) absoluta")
		}
	}
	if c.OutboundMediaEnabled && (c.MediaDir == "" || c.ClamAVAddr == "") {
		return fmt.Errorf("OMNIRA_OUTBOUND_MEDIA_ENABLED=true exige OMNIRA_MEDIA_DIR e OMNIRA_CLAMAV_ADDR (sem antivírus nada é aceito)")
	}
	if c.MobileAuthEnabled {
		if authMode != "oidc" {
			return fmt.Errorf("OMNIRA_AUTH_MOBILE_ENABLED=true exige OMNIRA_AUTH_MODE=oidc")
		}
		if c.MobileClientID == "" || len(c.MobileRedirectURIs) == 0 {
			return fmt.Errorf("OMNIRA_AUTH_MOBILE_ENABLED=true exige OMNIRA_AUTH_MOBILE_CLIENT_ID e OMNIRA_AUTH_MOBILE_REDIRECT_URIS")
		}
		if c.MobileClientID == c.AuthClientID {
			return fmt.Errorf("OMNIRA_AUTH_MOBILE_CLIENT_ID deve ser diferente do cliente web (audiência própria do app)")
		}
		for _, raw := range c.MobileRedirectURIs {
			u, err := url.Parse(raw)
			if err != nil || u.Scheme == "" || u.Fragment != "" || (u.Scheme == "https" && u.Host == "") || strings.Contains(raw, "*") || (u.Scheme == "http" && u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost") {
				return fmt.Errorf("OMNIRA_AUTH_MOBILE_REDIRECT_URIS contém uma URI inválida (sem curinga/fragmento; http só em loopback): %q", raw)
			}
		}
	}
	if c.SMTPHost != "" {
		if c.SMTPFrom == "" {
			return fmt.Errorf("SMTP habilitado exige OMNIRA_SMTP_FROM")
		}
		if c.SMTPTLS != "starttls" && c.SMTPTLS != "implicit" && c.SMTPTLS != "none" {
			return fmt.Errorf("OMNIRA_SMTP_TLS deve ser starttls, implicit ou none")
		}
		if (c.Env == "staging" || c.Env == "production") && c.SMTPTLS == "none" {
			return fmt.Errorf("OMNIRA_SMTP_TLS=none é proibido em staging/production")
		}
		webURL, err := url.Parse(c.WebBaseURL)
		if err != nil || webURL.Host == "" || (webURL.Scheme != "http" && webURL.Scheme != "https") {
			return fmt.Errorf("SMTP habilitado exige OMNIRA_WEB_BASE_URL como URL HTTP(S) absoluta (host do frontend usado nos links de e-mail)")
		}
		if c.Env == "production" && webURL.Scheme != "https" {
			return fmt.Errorf("OMNIRA_WEB_BASE_URL deve ser HTTPS em produção")
		}
	}
	if c.WahaEnabled {
		if c.WahaBaseURL == "" || c.WahaAPIKey == "" {
			return fmt.Errorf("WAHA habilitado exige OMNIRA_WAHA_BASE_URL e OMNIRA_WAHA_API_KEY")
		}
		if c.WahaEngine != "GOWS" && c.WahaEngine != "NOWEB" && c.WahaEngine != "WEBJS" {
			return fmt.Errorf("OMNIRA_WAHA_ENGINE inválido")
		}
	}
	return nil
}

// knownEnv: OMNIRA_ENV must be one of these. A typo ("prod", "producton") would otherwise run with development rules.
func knownEnv(env string) bool {
	return DevAuthEnvAllowed(env) || StrictEnv(env)
}

// StrictEnv: staging (homologação) and production. Both refuse to start with the mock sign-in, a missing credential, an invalid key or an
// insecure switch (productionProblems).
func StrictEnv(env string) bool {
	return env == "staging" || env == "production"
}

// publishedCredentialsKeySHA256 is the SHA-256 of the OMNIRA_CREDENTIALS_KEY committed in the lab compose file (docker-compose.prod.yml, removed;
// still in the Git history). Only the digest is kept here, never the key. Rotation plan: docs/architecture/DEPLOYMENT-NGINX.md.
const publishedCredentialsKeySHA256 = "f59b20d213174d3fd54a5742fc0efb1f0aee0b59b1928911bdd9e8ddafc087f2"

// placeholderMarkers are the markers of the example values in .env.example.
var placeholderMarkers = []string{"REPLACE_WITH", "CHANGE_ME", "CHANGEME"}

func isPlaceholder(v string) bool {
	u := strings.ToUpper(v)
	for _, m := range placeholderMarkers {
		if strings.Contains(u, m) {
			return true
		}
	}
	return false
}

// weakDBPasswords: the passwords migrations and compose use in development (migration 000006 creates omnira_app with "omnira_app").
var weakDBPasswords = map[string]bool{"": true, "omnira_app": true, "omnira": true, "postgres": true, "password": true}

// productionProblems lists everything that keeps a staging/production configuration from starting. The messages name the variable and the
// rule, never the value: they end up in logs.
func (c *Config) productionProblems() []string {
	var p []string
	add := func(format string, a ...any) { p = append(p, fmt.Sprintf(format, a...)) }

	switch c.AuthMode {
	case "oidc":
	case "", "mock":
		add("OMNIRA_AUTH_MODE=mock é proibido em staging/production; exigido: oidc")
	default:
		add("OMNIRA_AUTH_MODE deve ser oidc")
	}
	if c.DevAuthEnabled {
		add("OMNIRA_DEV_AUTH_ENABLED=true é proibido (login sem senha)")
	}
	for _, name := range c.defaulted {
		add("%s não foi definido (o padrão embutido aponta para localhost)", name)
	}
	for _, r := range []struct{ name, val string }{
		{"OMNIRA_DATABASE_URL", c.DatabaseURL},
		{"OMNIRA_NATS_URL", c.NatsURL},
		{"OMNIRA_AUTH_ISSUER", c.AuthIssuer},
		{"OMNIRA_AUTH_AUDIENCE", c.AuthAudience},
		{"OMNIRA_AUTH_CLIENT_ID", c.AuthClientID},
		{"OMNIRA_AUTH_CLIENT_SECRET", c.AuthClientSecret},
		{"OMNIRA_AUTH_REDIRECT_URL", c.AuthRedirectURL},
		{"OMNIRA_SESSION_CTX_KEY", c.SessionCtxKey},
	} {
		switch v := strings.TrimSpace(r.val); {
		case v == "":
			add("%s é obrigatório", r.name)
		case isPlaceholder(v):
			add("%s ainda tem o valor de exemplo (CHANGE_ME/REPLACE_WITH_...)", r.name)
		}
	}
	if v := strings.TrimSpace(c.DatabaseURL); v != "" && !isPlaceholder(v) {
		u, err := url.Parse(v) // never quote err: it carries the URL, password included
		if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Host == "" {
			add("OMNIRA_DATABASE_URL deve ser uma URL postgres:// absoluta")
		} else if pw, _ := u.User.Password(); weakDBPasswords[pw] {
			add("OMNIRA_DATABASE_URL usa senha vazia ou de desenvolvimento; defina OMNIRA_APP_DB_PASSWORD forte (o migrate a aplica ao papel omnira_app)")
		}
	}
	switch {
	case c.credentialsKeyErr != nil:
		add("%s", c.credentialsKeyErr.Error())
	case len(c.CredentialsKey) != 32:
		add("OMNIRA_CREDENTIALS_KEY deve decodificar para 32 bytes (AES-256, ADR-0009)")
	case weakKey(c.CredentialsKey):
		add("OMNIRA_CREDENTIALS_KEY é previsível (bytes repetidos, sequência ou pouca variedade); gere com: head -c 32 /dev/urandom | base64")
	case sha256Hex(c.CredentialsKey) == publishedCredentialsKeySHA256:
		add("OMNIRA_CREDENTIALS_KEY é a chave publicada no histórico do Git (compose do lab); use outra chave e siga o plano de rotação")
	}
	if v := strings.TrimSpace(c.SessionCtxKey); v != "" && !isPlaceholder(v) {
		if b, err := hex.DecodeString(v); err != nil {
			add("OMNIRA_SESSION_CTX_KEY deve ser hexadecimal (scripts/session-ctx.sh gen-key)")
		} else if len(b) < 32 {
			add("OMNIRA_SESSION_CTX_KEY deve ter pelo menos 32 bytes (64 caracteres hex)")
		} else if weakKey(b) {
			add("OMNIRA_SESSION_CTX_KEY é previsível (bytes repetidos, sequência ou pouca variedade); gere com: scripts/session-ctx.sh gen-key")
		}
	}
	if !c.SessionCtxRequireEnforce {
		add("OMNIRA_SESSION_CTX_REQUIRE_ENFORCE=false é proibido: o banco deve aceitar só contextos assinados (modo enforce, ADR-0042)")
	}
	if !c.AuthCookieSecure {
		add("OMNIRA_AUTH_COOKIE_SECURE=true é obrigatório (cookie de sessão só por HTTPS)")
	}
	for _, r := range []struct{ name, val string }{{"OMNIRA_AUTH_ISSUER", c.AuthIssuer}, {"OMNIRA_AUTH_REDIRECT_URL", c.AuthRedirectURL}} {
		if v := strings.TrimSpace(r.val); v != "" && !isPlaceholder(v) {
			if u, err := url.Parse(v); err != nil || u.Scheme != "https" || u.Host == "" {
				add("%s deve ser uma URL HTTPS absoluta", r.name)
			}
		}
	}
	if !c.OriginCheck {
		add("OMNIRA_ORIGIN_CHECK=false é proibido (defesa contra CSRF)")
	}
	for _, o := range c.AllowedOrigins {
		if strings.Contains(o, "*") {
			add("OMNIRA_ALLOWED_ORIGINS não aceita curinga (*)")
			break
		}
		if u, err := url.Parse(o); err != nil || u.Scheme != "https" || u.Host == "" {
			add("OMNIRA_ALLOWED_ORIGINS só aceita origens https://host")
			break
		}
	}
	if c.AllowPrivilegedDB {
		add("OMNIRA_ALLOW_PRIVILEGED_DB=true é proibido (papel privilegiado ignora a RLS)")
	}
	if c.GroupImportAllowUnscanned {
		add("OMNIRA_GROUP_IMPORT_ALLOW_UNSCANNED=true é proibido (arquivo sem antivírus)")
	}
	if v := strings.TrimSpace(c.WebBaseURL); v != "" {
		if u, err := url.Parse(v); err != nil || u.Scheme != "https" || u.Host == "" {
			add("OMNIRA_WEB_BASE_URL deve ser HTTPS")
		}
	}
	if c.SMTPHost != "" && c.SMTPTLS == "none" {
		add("OMNIRA_SMTP_TLS=none é proibido em staging/production")
	}
	if c.WahaEnabled && isPlaceholder(c.WahaAPIKey) {
		add("OMNIRA_WAHA_API_KEY ainda tem o valor de exemplo")
	}
	if c.InviteProvisionLogin && isPlaceholder(c.KeycloakProvisionerSecret) {
		add("OMNIRA_KEYCLOAK_PROVISIONER_SECRET ainda tem o valor de exemplo")
	}
	return p
}

// weakKey: a key someone typed or a test fixture, not random bytes. All bytes equal (zeros, "c5c5..."), any repeating block up to half the
// length ("0123456789abcdef" x4, a 16-byte key written twice), or fewer than 16 distinct byte values (32 random bytes have ~30).
// Used for both OMNIRA_CREDENTIALS_KEY (AES-256-GCM) and OMNIRA_SESSION_CTX_KEY (HMAC of the session context).
func weakKey(b []byte) bool {
	if len(b) == 0 {
		return true
	}
	for period := 1; period <= len(b)/2; period++ {
		repeating := true
		for i := period; i < len(b); i++ {
			if b[i] != b[i-period] {
				repeating = false
				break
			}
		}
		if repeating {
			return true
		}
	}
	distinct := map[byte]struct{}{}
	for _, x := range b {
		distinct[x] = struct{}{}
	}
	return len(distinct) < 16
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// DevAuthEnvAllowed diz se o ambiente admite o login de desenvolvimento.
//
// É metade da defesa: a outra é OMNIRA_DEV_AUTH_ENABLED. Só a combinação
// ambiente permitido + flag explícita habilita o dev auth, para que nem um
// OMNIRA_ENV errado nem uma flag esquecida bastem sozinhos.
func DevAuthEnvAllowed(env string) bool {
	switch env {
	case "local", "dev", "development", "lab", "test":
		return true
	default:
		return false
	}
}

// DevAuthActive é a resposta única sobre o dev auth estar ligado. Config,
// registro de rota e o endpoint de descoberta consultam esta função, para que
// não exista um caminho em que uma delas discorde das outras.
func (c *Config) DevAuthActive() bool {
	return c.DevAuthEnabled && DevAuthEnvAllowed(c.Env)
}

// sessionCtxRequireEnforce: the explicit setting wins ("true"/"false"); unset means on when the sign-in is OIDC.
func sessionCtxRequireEnforce(authMode string) bool {
	switch os.Getenv("OMNIRA_SESSION_CTX_REQUIRE_ENFORCE") {
	case "true":
		return true
	case "false":
		return false
	}
	return authMode == "oidc"
}

// splitList parses a comma-separated env value into trimmed, non-empty items.
func splitList(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}
