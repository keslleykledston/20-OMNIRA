package httpserver

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"github.com/omnira/omnira/internal/aiusage/platformai"
	"log"
	"net"
	"net/http"
	"net/url"
	"time" // import já existe

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	accountsadapters "github.com/omnira/omnira/internal/accounts/adapters"
	aiadapters "github.com/omnira/omnira/internal/ai/adapters"
	aiports "github.com/omnira/omnira/internal/ai/ports"
	"github.com/omnira/omnira/internal/aiusage"
	aiusageadapters "github.com/omnira/omnira/internal/aiusage/adapters"
	attendanceadapters "github.com/omnira/omnira/internal/attendance/adapters"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	auditapplication "github.com/omnira/omnira/internal/audit/application"
	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	communitiesadapters "github.com/omnira/omnira/internal/communities/adapters"
	contactsadapters "github.com/omnira/omnira/internal/contacts/adapters"
	"github.com/omnira/omnira/internal/conversationcontrol"
	copilotadapters "github.com/omnira/omnira/internal/copilot/adapters"
	dashboardadapters "github.com/omnira/omnira/internal/dashboard/adapters"
	"github.com/omnira/omnira/internal/entitlements"
	externaladapters "github.com/omnira/omnira/internal/external/adapters"
	externaldelivery "github.com/omnira/omnira/internal/external/delivery"
	externaldomain "github.com/omnira/omnira/internal/external/domain"
	flowsadapters "github.com/omnira/omnira/internal/flows/adapters"
	groupaiadapters "github.com/omnira/omnira/internal/groupai/adapters"
	groupsadapters "github.com/omnira/omnira/internal/groups/adapters"
	grouptriageadapters "github.com/omnira/omnira/internal/grouptriage/adapters"
	grouptriageapplication "github.com/omnira/omnira/internal/grouptriage/application"
	hubadapters "github.com/omnira/omnira/internal/hub/adapters"
	"github.com/omnira/omnira/internal/hub/provisioning"
	identityadapters "github.com/omnira/omnira/internal/identity/adapters"
	identityapp "github.com/omnira/omnira/internal/identity/application"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	intelligenceadapters "github.com/omnira/omnira/internal/intelligence/adapters"
	mediaadapters "github.com/omnira/omnira/internal/media/adapters"
	mediaports "github.com/omnira/omnira/internal/media/ports"
	messagesadapters "github.com/omnira/omnira/internal/messages/adapters"
	messagesapplication "github.com/omnira/omnira/internal/messages/application"
	"github.com/omnira/omnira/internal/platform/authn"
	"github.com/omnira/omnira/internal/platform/claimhook"
	"github.com/omnira/omnira/internal/platform/config"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/platform/health"
	"github.com/omnira/omnira/internal/platform/ratelimit"
	"github.com/omnira/omnira/internal/platformrelease/updatemgr"
	presenceadapters "github.com/omnira/omnira/internal/presence/adapters"
	presenceapplication "github.com/omnira/omnira/internal/presence/application"
	quickrepliesadapters "github.com/omnira/omnira/internal/quickreplies/adapters"
	retentionadapters "github.com/omnira/omnira/internal/retention/adapters"
	routingadapters "github.com/omnira/omnira/internal/routing/adapters"
	routingapplication "github.com/omnira/omnira/internal/routing/application"
	sectorsadapters "github.com/omnira/omnira/internal/sectors/adapters"
	servicectxadapters "github.com/omnira/omnira/internal/servicectx/adapters"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	"github.com/redis/go-redis/v9"
)

// Issuer/audience do JWT mock — precisam bater com os valores gravados nas
// claims em internal/platform/authn/mock_login.go.
const (
	mockJWTIssuer   = "omnira-mock"
	mockJWTAudience = "omnira-api"
)

type Server struct {
	srv        *http.Server
	mux        *http.ServeMux
	addr       string
	ln         net.Listener
	closed     chan struct{}
	closedOnce bool
	// invitations is the tenant invitation flow, kept for the control plane's first-administrator invitation (set by RegisterInvitationHandlers).
	invitations   *tenancyadapters.InvitationsHandler
	health        *health.HealthCheck
	rateLimiter   *ratelimit.Limiter
	privateKey    *rsa.PrivateKey
	publicKey     *rsa.PublicKey
	authenticator authn.Authenticator
	// contactClassification is wired to the company directory by main once the ticketing runtime exists.
	contactClassification *contactsadapters.ClassificationHandler
	// tickets is wired to the ERP runtime by main (the reconciliation action names the provider and may verify with one read).
	tickets      *ticketsadapters.Handler
	sessionStore authn.SessionStore
	// sessionChecker lets long-lived streams (SSE) re-validate the credential they were opened with (R-3). Optional.
	sessionChecker authn.SessionChecker
	natsConn       *nats.Conn
	valkeyClient   *redis.Client
	// claimHook tells the optional Service Context module that a person assumed a conversation (ADR-0049); main installs the module's function on it.
	claimHook claimhook.Hook
	// aiGuard is the platform AI budget guard (simp/ai-cost); without it the platform AI routes stay off.
	aiGuard *aiusage.Guard
	// outboundAttachments / uploadBuffer are set by RegisterInboxHandlers when outbound media is on (ADR-0024); the Hub's routes (registered after) reuse them for a Hub agent's files.
	outboundAttachments *messagesapplication.Attachments
	uploadBuffer        func(http.Handler) http.Handler
}

// ClaimHook is the hook the claim routes (member self-claim, Hub agent claim in the workspace) run after a conversation was assumed. Empty = nothing happens.
func (s *Server) ClaimHook() *claimhook.Hook { return &s.claimHook }

// SetupPresence wires the Valkey client used by presence heartbeats
// (ADR-0010). Optional: when nil, RegisterPresenceHandlers still registers
// routes but every heartbeat fails closed with 503 (never a silent "online").
func (s *Server) SetupPresence(valkeyClient *redis.Client) {
	s.valkeyClient = valkeyClient
}

func New(addr string) *Server {
	mux := http.NewServeMux()
	s := &Server{
		addr:        addr,
		mux:         mux,
		closed:      make(chan struct{}),
		rateLimiter: ratelimit.NewLimiter(),
	}
	s.srv = &http.Server{
		Addr:         addr,
		Handler:      mux,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}
	return s
}

// ConfigureRateLimits sets the per-user and per-tenant quotas (requests per minute) enforced after tenant authorization (R-2). Values <= 0 keep
// the limiter defaults. Calibrate against real Web traffic before lowering them: a burst of one active operator must never be throttled.
func (s *Server) ConfigureRateLimits(userPerMinute, tenantPerMinute int) {
	if userPerMinute > 0 {
		s.rateLimiter.SetQuota(ratelimit.QuotaTypeUser, userPerMinute, time.Minute)
	}
	if tenantPerMinute > 0 {
		s.rateLimiter.SetQuota(ratelimit.QuotaTypeTenant, tenantPerMinute, time.Minute)
	}
}

// SetupRateLimiting — ativa rate limiting no mux.
func (s *Server) SetupRateLimiting() {
	middleware := ratelimit.Middleware(s.rateLimiter)
	s.srv.Handler = middleware(s.mux)
}

// SetupHealth — configura health check com dependências.
func (s *Server) SetupHealth(dbPool *pgxpool.Pool, natsConn *nats.Conn) {
	s.natsConn = natsConn
	s.health = health.NewHealthCheck(dbPool, natsConn)
}

// SetAIGuard installs the platform AI budget guard (every platform AI call goes through it) and appends its metrics to /metrics.
// Call after SetupHealth and before RegisterInboxHandlers.
func (s *Server) SetAIGuard(g *aiusage.Guard, metrics func() string) {
	s.aiGuard = g
	if s.health != nil && metrics != nil {
		prev := s.health.ExtraMetrics
		s.health.ExtraMetrics = func() string {
			if prev != nil {
				return prev() + metrics()
			}
			return metrics()
		}
	}
}

// RegisterHealthHandlers — registra handlers de health/ready check.
// ContactClassification returns the contact classification handler (nil until RegisterInboxHandlers ran) so main can
// give it the tenant-scoped company directory.
func (s *Server) ContactClassification() *contactsadapters.ClassificationHandler {
	return s.contactClassification
}

// Tickets returns the tickets handler (nil until RegisterInboxHandlers ran) so main can enable the reconciliation action.
func (s *Server) Tickets() *ticketsadapters.Handler {
	return s.tickets
}

func (s *Server) RegisterHealthHandlers() {
	// /healthz — liveness + readiness (comprehensive health check)
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if s.health == nil {
			// Fallback se health não foi configurado
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"status":"ok"}`))
			return
		}
		s.health.HealthHandler(w, r)
	})

	// /metrics — Prometheus format
	s.mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		if s.health == nil {
			w.Header().Set("Content-Type", "text/plain; version=0.0.4")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("# No metrics available\n"))
			return
		}
		s.health.MetricsHandler(w, r)
	})

	// Backward compatibility
	s.mux.HandleFunc("GET /internal/health/live", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	})

	s.mux.HandleFunc("GET /internal/health/ready", func(w http.ResponseWriter, r *http.Request) {
		if s.health != nil {
			// Fresh probe on every call: IsHealthy() alone only reflects the last /healthz run, so a
			// database outage would keep answering "ready" until somebody hit /healthz.
			s.health.Check(r.Context())
		}
		if s.health == nil || s.health.IsHealthy() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"status":"ready"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"status":"not ready"}`))
	})

	s.mux.HandleFunc("GET /internal/health/modules", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"modules":{"platform":"ok"}}`))
	})
}

// RegisterAuthHandlers — endpoints de autenticação quando não há OIDC.
//
// devAuthEnabled decide se a rota de login de desenvolvimento passa a existir.
// Quando é false a rota não é registrada: responder 403 de dentro do handler
// ainda deixaria a superfície publicada, e o que queremos é que ela não exista.
// Autoridade é do backend — o frontend esconder o formulário não substitui isto.
// sessionIdleTimeoutSeconds: idle timeout da sessão em segundos (padrão 7200 = 2h)
func (s *Server) RegisterAuthHandlers(dbPool *pgxpool.Pool, devAuthEnabled bool, sessionStore authn.SessionStore, sessionIdleTimeoutSeconds int, secureCookie ...bool) {
	// Gerar chave RSA para JWT (use valores reais em produção).
	// A mesma keypair é reutilizada por RegisterTenancyHandlers para
	// verificar os tokens emitidos aqui — por isso fica salva no Server em
	// vez de local à função.
	privateKey, publicKey, err := authn.GenerateTestRSAKeys()
	if err != nil {
		// Fallback: chave simplificada
		privateKey = nil
	}
	s.privateKey = privateKey
	s.publicKey = publicKey
	s.sessionStore = sessionStore
	if publicKey != nil {
		s.authenticator = authn.NewJWTAuthenticator(publicKey, mockJWTIssuer, mockJWTAudience)
	}

	if s.privateKey == nil {
		s.mux.HandleFunc("GET /api/v1/auth/mode", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(authModeResponse{Mode: "unavailable"})
		})
		return
	}

	sessionTTL := time.Duration(sessionIdleTimeoutSeconds) * time.Second
	authHandler := authn.NewAuthHandler(s.privateKey, sessionStore, sessionTTL, secureCookie...)
	s.mux.HandleFunc("GET /api/v1/auth/health", authHandler.HealthCheck)
	s.mux.HandleFunc("POST /api/v1/auth/logout", authHandler.Logout)

	// No local password routes (reset, reset-request, change): the password lives only in Keycloak (its "forgot password" and the account's
	// UPDATE_PASSWORD action, GET /api/v1/auth/oidc/start?action=password). The old routes wrote users.password_hash, which sign-in never reads.

	mode := "unavailable"
	if devAuthEnabled {
		// Caminho próprio, separado de /auth/login: não existe login local de
		// verdade, e um path genérico faria o mock parecer o mecanismo normal.
		s.mux.HandleFunc("POST /api/v1/auth/dev/login", authHandler.DevLogin)
		mode = "dev"
	}
	s.mux.HandleFunc("GET /api/v1/auth/mode", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(authModeResponse{Mode: mode, DevAuth: devAuthEnabled})
	})
}

// authModeResponse diz ao cliente quais formas de entrar existem de fato, para
// que a tela de login não ofereça um caminho que o servidor não atende.
type authModeResponse struct {
	Mode    string `json:"mode"` // oidc | dev | unavailable
	DevAuth bool   `json:"dev_auth"`
}

// RegisterOIDCAuthHandlers installs the production authentication boundary.
// The browser receives only an HttpOnly cookie; tenant authority is still
// derived later from persisted memberships by the tenancy middleware.
type oidcHTTPHandler interface {
	Start(http.ResponseWriter, *http.Request)
	Callback(http.ResponseWriter, *http.Request)
	Session(http.ResponseWriter, *http.Request)
	Logout(http.ResponseWriter, *http.Request)
}

func (s *Server) RegisterOIDCAuthHandlers(authenticator authn.Authenticator, sessionStore authn.SessionStore, handler oidcHTTPHandler) {
	if authenticator == nil || handler == nil {
		return
	}
	s.authenticator = authenticator
	s.sessionStore = sessionStore
	s.mux.HandleFunc("GET /api/v1/auth/oidc/start", handler.Start)
	s.mux.HandleFunc("GET /api/v1/auth/oidc/callback", handler.Callback)
	// /auth/session is reached right after Callback sets the opaque cookie
	// (never a Bearer header here), so it must resolve through the session
	// store like every other web route — not authn.Middleware's JWT-only path.
	s.mux.Handle("GET /api/v1/auth/session", authn.WebMiddleware(authenticator, sessionStore)(http.HandlerFunc(handler.Session)))
	// Guarded like /auth/mode below: RegisterAuthHandlers may already have
	// registered its own dev-mode logout (real deployments call exactly one
	// of the two registrars, but contract tests call both to exercise the
	// full route surface).
	if _, logoutPattern := s.mux.Handler(&http.Request{Method: http.MethodPost, URL: &url.URL{Path: "/api/v1/auth/logout"}}); logoutPattern == "" {
		s.mux.HandleFunc("POST /api/v1/auth/logout", handler.Logout)
	}
	_, modePattern := s.mux.Handler(&http.Request{Method: http.MethodGet, URL: &url.URL{Path: "/api/v1/auth/mode"}})
	if modePattern == "" {
		s.mux.HandleFunc("GET /api/v1/auth/mode", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(authModeResponse{Mode: "oidc"})
		})
	}
}

// mobileAuthHTTPHandler is the native-client credential surface (ADR-0022, MOBILE.1).
type mobileAuthHTTPHandler interface {
	Token(http.ResponseWriter, *http.Request)
	Refresh(http.ResponseWriter, *http.Request)
	Logout(http.ResponseWriter, *http.Request)
	ListDevices(http.ResponseWriter, *http.Request)
	DeleteDevice(http.ResponseWriter, *http.Request)
}

// deviceAdminHTTPHandler is the administrator view of other users' app installations.
type deviceAdminHTTPHandler interface {
	List(http.ResponseWriter, *http.Request)
	Revoke(http.ResponseWriter, *http.Request)
}

// RegisterDeviceAdminHandlers installs the tenant-scoped administration of app installations. The handler authorizes membership.manage in
// the path tenant AND in every tenant of the target (see tenancyadapters.DeviceAdminHandler). Needs the tenant session like any tenant route.
func (s *Server) RegisterDeviceAdminHandlers(dbPool *pgxpool.Pool, handler deviceAdminHTTPHandler) {
	if s.authenticator == nil || handler == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	authzSvc := tenancyapplication.NewAuthorizationService(
		tenancyadapters.NewPostgresMembershipRepository(dbPool),
		tenancyadapters.NewPostgresTenantRepository(dbPool),
	)
	tenantSession := tenancyadapters.AuthorizationMiddleware(dbPool, authzSvc)
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/team/{membership_id}/devices", authnMiddleware(tenantSession(http.HandlerFunc(handler.List))))
	s.mux.Handle("DELETE /api/v1/tenants/{tenant_id}/team/{membership_id}/devices/{device_id}", authnMiddleware(tenantSession(http.HandlerFunc(handler.Revoke))))
}

// SetSessionChecker installs the credential re-check used by SSE streams.
func (s *Server) SetSessionChecker(c authn.SessionChecker) { s.sessionChecker = c }

// RegisterMobileAuthHandlers installs the native credential endpoints. The authenticator handed to RegisterOIDCAuthHandlers must already
// recognise device access tokens (authn.NewDeviceAuthenticator), so every authenticated route accepts them without further wiring.
// token/refresh/logout carry their own proof (code+PKCE, refresh token, access token); /me/devices go through the normal boundary.
func (s *Server) RegisterMobileAuthHandlers(handler mobileAuthHTTPHandler) {
	if s.authenticator == nil || handler == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	s.mux.HandleFunc("POST /api/v1/auth/mobile/token", handler.Token)
	s.mux.HandleFunc("POST /api/v1/auth/mobile/refresh", handler.Refresh)
	s.mux.HandleFunc("POST /api/v1/auth/mobile/logout", handler.Logout)
	s.mux.Handle("GET /api/v1/me/devices", authnMiddleware(http.HandlerFunc(handler.ListDevices)))
	s.mux.Handle("DELETE /api/v1/me/devices/{device_id}", authnMiddleware(http.HandlerFunc(handler.DeleteDevice)))
}

// RegisterTenancyHandlers — registra as rotas REST do M01/R0.1 Tenant
// Management: GET /api/v1/me, GET /api/v1/tenants, GET/PATCH
// /api/v1/tenants/{tenant_id}, membros e auditoria. Requer que
// RegisterAuthHandlers já tenha rodado (usa a mesma keypair RSA).
// invitationDeliveryAvailable segue a mesma regra que RegisterInvitationHandlers
// usa para InvitationsHandler.deliveryAvailable: passada aqui também porque
// MyAccess (servido por este registro) é onde o frontend consulta a
// capability, e as duas precisam concordar sempre.
func (s *Server) RegisterTenancyHandlers(dbPool *pgxpool.Pool, invitationDeliveryAvailable bool) {
	if s.authenticator == nil {
		// Sem chave pública não há como verificar tokens; não registrar
		// rotas que dependeriam de autenticação funcional.
		return
	}

	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)

	tenantRepo := tenancyadapters.NewPostgresTenantRepository(dbPool)
	memberRepo := tenancyadapters.NewPostgresMembershipRepository(dbPool)
	roleRepo := tenancyadapters.NewPostgresRoleRepository(dbPool)

	tenantSvc := tenancyapplication.NewTenantService(tenantRepo)
	membershipSvc := tenancyapplication.NewMembershipService(memberRepo, roleRepo)
	authzSvc := tenancyapplication.NewAuthorizationService(memberRepo, tenantRepo)

	tenantHandler := tenancyadapters.NewTenantAPIHandler(tenantSvc, membershipSvc)

	auditRepo := auditadapters.NewPostgresAuditEventRepository(dbPool)
	auditSvc := auditapplication.NewAuditService(auditRepo)
	auditHandler := auditadapters.NewAuditAPIHandler(auditSvc, dbPool)

	userSession := tenancyadapters.UserSessionMiddleware(dbPool)
	tenantSession := tenancyadapters.AuthorizationMiddleware(dbPool, authzSvc)

	// GET /api/v1/me — identidade do Principal autenticado.
	s.mux.Handle("GET /api/v1/me", authnMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, err := authn.FromContext(r.Context())
		if err != nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]string{
			"user_id": principal.UserID.String(),
			"subject": principal.Subject,
		})
	})))

	// GET /api/v1/tenants — tenants do usuário autenticado.
	s.mux.Handle("GET /api/v1/tenants", authnMiddleware(userSession(http.HandlerFunc(tenantHandler.ListMyTenants))))

	// GET /api/v1/tenants/{tenant_id} — detalhe de um tenant (autorização
	// derivada de membership real, nunca do valor da URL isoladamente).
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}", authnMiddleware(tenantSession(http.HandlerFunc(tenantHandler.GetTenantMe))))

	// A API legada /members (GET/POST/DELETE) foi removida no IAM3: não checava permissão
	// nem restringia o role_id (um tenant_admin podia conceder system_admin/hub_admin).
	// Equipe e acesso usa /team, /roles e /team/invitations.

	// Equipe e acesso (IAM2A): payload com identidade+papel resolvidos (evita
	// N+1 no cliente) e autorização por permission (membership.read/manage),
	// não por comparação de string de role.
	teamHandler := tenancyadapters.NewTeamHandler(dbPool, auditRepo, invitationDeliveryAvailable)
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/team", authnMiddleware(tenantSession(http.HandlerFunc(teamHandler.ListTeam))))
	s.mux.Handle("PATCH /api/v1/tenants/{tenant_id}/team/{membership_id}", authnMiddleware(tenantSession(http.HandlerFunc(teamHandler.UpdateMembership))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/roles", authnMiddleware(tenantSession(http.HandlerFunc(teamHandler.ListAssignableRoles))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/me/access", tenancyadapters.Delegable("conversation.read", authnMiddleware(tenantSession(http.HandlerFunc(teamHandler.MyAccess)))))

	// Agentes (para co-atendimento)
	agentsHandler := tenancyadapters.NewAgentsHandler(dbPool)
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/users/agents", authnMiddleware(tenantSession(http.HandlerFunc(agentsHandler.ListAgents))))
	// Queues ("groups" in the UI): list/create/rename/mode/default/delete, gated on
	// agent.read / agent.manage inside the handler.
	queuesHandler := tenancyadapters.NewQueuesHandler(dbPool, auditRepo)
	inboxSettings := tenancyadapters.NewInboxSettingsHandler(dbPool, auditRepo)
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/settings/inbox", authnMiddleware(tenantSession(http.HandlerFunc(inboxSettings.Get))))
	s.mux.Handle("PUT /api/v1/tenants/{tenant_id}/settings/inbox", authnMiddleware(tenantSession(http.HandlerFunc(inboxSettings.Put))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/queues", authnMiddleware(tenantSession(http.HandlerFunc(queuesHandler.List))))
	// the queues a person may send a conversation to (names only; conversation.claim, because the plain agent has no agent.read)
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/queue-options", authnMiddleware(tenantSession(http.HandlerFunc(queuesHandler.Options))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/queues", authnMiddleware(tenantSession(http.HandlerFunc(queuesHandler.Create))))
	s.mux.Handle("PATCH /api/v1/tenants/{tenant_id}/queues/{queue_id}", authnMiddleware(tenantSession(http.HandlerFunc(queuesHandler.Update))))
	s.mux.Handle("DELETE /api/v1/tenants/{tenant_id}/queues/{queue_id}", authnMiddleware(tenantSession(http.HandlerFunc(queuesHandler.Delete))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/queues/lines", authnMiddleware(tenantSession(http.HandlerFunc(queuesHandler.ListLineQueues))))
	s.mux.Handle("PUT /api/v1/tenants/{tenant_id}/channels/lines/{connection_id}/queue", authnMiddleware(tenantSession(http.HandlerFunc(queuesHandler.SetLineQueue))))
	// ADR-0044: sectors, operational calendars and the availability of a queue (agent.read / agent.manage inside the handler)
	sectorsHandler := sectorsadapters.NewHandler(dbPool, auditRepo)
	if s.valkeyClient != nil { // "who can take it now" reads the same presence the routing worker reads; without it a company that requires presence would see everyone as unavailable
		sectorsHandler = sectorsHandler.WithPresence(presenceadapters.NewStore(s.valkeyClient))
	}
	for _, rt := range []struct {
		pattern string
		fn      http.HandlerFunc
	}{
		{"GET /api/v1/tenants/{tenant_id}/sectors", sectorsHandler.ListSectors},
		{"POST /api/v1/tenants/{tenant_id}/sectors", sectorsHandler.CreateSector},
		{"PATCH /api/v1/tenants/{tenant_id}/sectors/{sector_id}", sectorsHandler.UpdateSector},
		{"GET /api/v1/tenants/{tenant_id}/calendars", sectorsHandler.ListCalendars},
		{"POST /api/v1/tenants/{tenant_id}/calendars", sectorsHandler.CreateCalendar},
		{"GET /api/v1/tenants/{tenant_id}/calendars/{calendar_id}", sectorsHandler.GetCalendar},
		{"PUT /api/v1/tenants/{tenant_id}/calendars/{calendar_id}", sectorsHandler.UpdateCalendar},
		{"DELETE /api/v1/tenants/{tenant_id}/calendars/{calendar_id}", sectorsHandler.DeleteCalendar},
		{"POST /api/v1/tenants/{tenant_id}/calendars/{calendar_id}/suspensions", sectorsHandler.AddSuspension},
		{"DELETE /api/v1/tenants/{tenant_id}/calendars/{calendar_id}/suspensions/{suspension_id}", sectorsHandler.RemoveSuspension},
		{"PUT /api/v1/tenants/{tenant_id}/settings/default-calendar", sectorsHandler.SetDefaultCalendar},
		{"PUT /api/v1/tenants/{tenant_id}/queues/{queue_id}/sector", sectorsHandler.SetQueueSector},
		{"PUT /api/v1/tenants/{tenant_id}/queues/{queue_id}/calendar", sectorsHandler.SetQueueCalendar},
		{"GET /api/v1/tenants/{tenant_id}/queues/{queue_id}/availability", sectorsHandler.QueueAvailability},
		{"GET /api/v1/tenants/{tenant_id}/queues/{queue_id}/closed-notice", sectorsHandler.GetClosedNotice},
		{"PUT /api/v1/tenants/{tenant_id}/queues/{queue_id}/closed-notice", sectorsHandler.PutClosedNotice},
		{"GET /api/v1/tenants/{tenant_id}/queues/{queue_id}/open-notice", sectorsHandler.GetOpenNotice},
		{"PUT /api/v1/tenants/{tenant_id}/queues/{queue_id}/open-notice", sectorsHandler.PutOpenNotice},
		{"GET /api/v1/tenants/{tenant_id}/queues/{queue_id}/eligibility", sectorsHandler.QueueEligibility},
		{"GET /api/v1/tenants/{tenant_id}/hub-contracts", sectorsHandler.ListHubContracts},
		{"GET /api/v1/tenants/{tenant_id}/queues/{queue_id}/overflow-policy", sectorsHandler.GetOverflowPolicy},
		{"PUT /api/v1/tenants/{tenant_id}/queues/{queue_id}/overflow-policy", sectorsHandler.PutOverflowPolicy},
		{"DELETE /api/v1/tenants/{tenant_id}/queues/{queue_id}/overflow-policy", sectorsHandler.DeleteOverflowPolicy},
		{"GET /api/v1/tenants/{tenant_id}/sla-policies", sectorsHandler.ListSLAPolicies},
		{"PUT /api/v1/tenants/{tenant_id}/sla-policies", sectorsHandler.PutSLAPolicy},
		{"DELETE /api/v1/tenants/{tenant_id}/sla-policies", sectorsHandler.DeleteSLAPolicy},
		{"GET /api/v1/tenants/{tenant_id}/queues/{queue_id}/sla", sectorsHandler.QueueSLA},
		{"GET /api/v1/tenants/{tenant_id}/shifts", sectorsHandler.ListShifts},
		{"PUT /api/v1/tenants/{tenant_id}/shifts", sectorsHandler.SetShift},
		{"GET /api/v1/tenants/{tenant_id}/on-call/rosters", sectorsHandler.ListRosters},
		{"POST /api/v1/tenants/{tenant_id}/on-call/rosters", sectorsHandler.CreateRoster},
		{"PATCH /api/v1/tenants/{tenant_id}/on-call/rosters/{roster_id}", sectorsHandler.UpdateRoster},
		{"GET /api/v1/tenants/{tenant_id}/on-call/rosters/{roster_id}/periods", sectorsHandler.ListPeriods},
		{"POST /api/v1/tenants/{tenant_id}/on-call/rosters/{roster_id}/periods", sectorsHandler.AddPeriod},
		{"DELETE /api/v1/tenants/{tenant_id}/on-call/rosters/{roster_id}/periods/{period_id}", sectorsHandler.RemovePeriod},
	} {
		s.mux.Handle(rt.pattern, authnMiddleware(tenantSession(rt.fn)))
	}
	// Respostas rápidas (migration 000228): whoever attends reads (a Hub agent too, with conversation.reply, inside its contract); tenant.manage writes.
	quickReplies := quickrepliesadapters.NewHandler(dbPool, auditRepo)
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/quick-replies", tenancyadapters.Delegable("conversation.reply", authnMiddleware(tenantSession(http.HandlerFunc(quickReplies.List)))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/quick-replies", authnMiddleware(tenantSession(http.HandlerFunc(quickReplies.Create))))
	s.mux.Handle("PATCH /api/v1/tenants/{tenant_id}/quick-replies/{quick_reply_id}", authnMiddleware(tenantSession(http.HandlerFunc(quickReplies.Update))))
	// E1.3 attendance header (migration 000246): a member reads what the company sends and sets their own attendance name; tenant.manage
	// changes the company's switch and line. A per-company option, no environment flag.
	attendanceHeader := messagesadapters.NewAttendanceHeaderHandler(dbPool, auditRepo)
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/attendance-header", authnMiddleware(tenantSession(http.HandlerFunc(attendanceHeader.Get))))
	s.mux.Handle("PUT /api/v1/tenants/{tenant_id}/attendance-header", authnMiddleware(tenantSession(http.HandlerFunc(attendanceHeader.Put))))
	s.mux.Handle("PUT /api/v1/tenants/{tenant_id}/attendance-header/my-name", authnMiddleware(tenantSession(http.HandlerFunc(attendanceHeader.PutMyName))))
	// IAM4 operational agents; legacy /users/agents keeps its co-attendance semantics.
	agentProfiles := tenancyadapters.NewAgentProfilesHandler(dbPool, auditRepo)
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/agents", authnMiddleware(tenantSession(http.HandlerFunc(agentProfiles.List))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/agents", authnMiddleware(tenantSession(http.HandlerFunc(agentProfiles.Create))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/agents/{agent_profile_id}", authnMiddleware(tenantSession(http.HandlerFunc(agentProfiles.Get))))
	s.mux.Handle("PATCH /api/v1/tenants/{tenant_id}/agents/{agent_profile_id}", authnMiddleware(tenantSession(http.HandlerFunc(agentProfiles.Update))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/agents/{agent_profile_id}/queues", authnMiddleware(tenantSession(http.HandlerFunc(agentProfiles.ListQueues))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/agents/{agent_profile_id}/queues", authnMiddleware(tenantSession(http.HandlerFunc(agentProfiles.AddQueue))))
	s.mux.Handle("PATCH /api/v1/tenants/{tenant_id}/agents/{agent_profile_id}/queues/{queue_member_id}", authnMiddleware(tenantSession(http.HandlerFunc(agentProfiles.UpdateQueue))))
	s.mux.Handle("DELETE /api/v1/tenants/{tenant_id}/agents/{agent_profile_id}/queues/{queue_member_id}", authnMiddleware(tenantSession(http.HandlerFunc(agentProfiles.RemoveQueue))))

	// Auditoria
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/audit", authnMiddleware(tenantSession(http.HandlerFunc(auditHandler.ListTenantAuditEvents))))
}

// RegisterInvitationHandlers — convites de membership (IAM2B).
//
// devExposeInviteURL segue o mesmo par ambiente+flag do login de
// desenvolvimento (config.DevAuthActive): só nesse caso a resposta de criação
// devolve o link de convite. webBaseURL é o host do frontend usado nos links dos
// e-mails; sender é nil quando não há SMTP configurado (dev).
//
// O aceite não tem tenant_id na URL — quem aceita pode ainda não ter
// membership em lugar nenhum, e a AuthorizationMiddleware normal exigiria
// isso. Por isso usa só authnMiddleware, e o handler resolve o tenant a
// partir do próprio token.
// RegisterHubHandlers mounts the read-only Hub API (feature-flagged by the caller). Every route runs behind
// the authn middleware and UserSessionMiddleware: the caller's own RLS session, never system admin. Tenant
// authority is never taken from the request; see hubadapters.HTTPHandler.
// RegisterWorkspaceHandlers mounts the single-Workspace discovery route: which operations (tenant, acting) the caller can work in.
// Independent of the Hub API being on: a person with only own memberships still gets their member operations.
func (s *Server) RegisterWorkspaceHandlers(dbPool *pgxpool.Pool) {
	if s.authenticator == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	userSession := tenancyadapters.UserSessionMiddleware(dbPool)
	h := hubadapters.NewHTTPHandler(dbPool)
	s.mux.Handle("GET /api/v1/me/operations", authnMiddleware(userSession(http.HandlerFunc(h.ListMyOperations))))
}

func (s *Server) RegisterHubHandlers(dbPool *pgxpool.Pool, adminAPI, accessAPI, groupOrganizerAPI, legacyInbox bool) {
	if s.authenticator == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	userSession := tenancyadapters.UserSessionMiddleware(dbPool)
	h := hubadapters.NewHTTPHandler(dbPool).WithAdminAPI(adminAPI).WithAccessAPI(accessAPI).WithGroupOrganizerAPI(groupOrganizerAPI).WithLegacyInbox(legacyInbox).WithClaimHook(&s.claimHook)
	h = h.WithAttachments(s.outboundAttachments) // nil unless outbound media is on: the Hub's composer then offers no files
	if s.natsConn != nil {
		// the change signal of the aggregated tab (no content; see hub/adapters/events.go). Authentication only: a stream never sits behind the request transaction.
		h = h.WithEvents(s.natsConn, hubadapters.EventsOptions{SessionRecheck: s.streamCredentialRecheck()})
		// CP.09: the database nudges the streams when the Hub's authorization rows change (migration 243), so a revoked screen learns in about a second; the periodic re-check stays
		signals := hubadapters.NewAccessSignals(dbPool)
		go func() {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() {
				<-s.Done()
				cancel()
			}()
			signals.Run(ctx)
		}()
		h = h.WithAccessSignals(signals)
		s.mux.Handle("GET /api/v1/hubs/{hub_id}/events", authnMiddleware(h.LegacyInbox("events", http.HandlerFunc(h.StreamEvents))))
	}
	s.mux.Handle("GET /api/v1/hubs", authnMiddleware(userSession(http.HandlerFunc(h.ListMyHubs))))
	s.mux.Handle("GET /api/v1/hubs/{hub_id}/inbox", authnMiddleware(h.LegacyInbox("list", userSession(http.HandlerFunc(h.ListInbox)))))
	s.mux.Handle("GET /api/v1/hubs/{hub_id}/inbox/{item_id}", authnMiddleware(h.LegacyInbox("open", userSession(http.HandlerFunc(h.OpenInboxItem)))))
	s.mux.Handle("POST /api/v1/hubs/{hub_id}/inbox/{item_id}/claim", authnMiddleware(h.LegacyInbox("claim", userSession(http.HandlerFunc(h.ClaimItem)))))
	s.mux.Handle("POST /api/v1/hubs/{hub_id}/inbox/{item_id}/messages", authnMiddleware(h.LegacyInbox("reply", userSession(http.HandlerFunc(h.ReplyItem)))))
	s.mux.Handle("GET /api/v1/hubs/{hub_id}/inbox/{item_id}/channel", authnMiddleware(h.LegacyInbox("channel", userSession(http.HandlerFunc(h.ChannelItem)))))
	if s.outboundAttachments != nil && s.uploadBuffer != nil {
		// ADR-0024 x ADR-0040: a Hub agent's files. The body is read before the session, like a member's upload.
		s.mux.Handle("POST /api/v1/hubs/{hub_id}/inbox/{item_id}/attachments", authnMiddleware(h.LegacyInbox("attachment_upload", s.uploadBuffer(userSession(http.HandlerFunc(h.UploadAttachment))))))
		s.mux.Handle("DELETE /api/v1/hubs/{hub_id}/inbox/{item_id}/attachments/{attachment_id}", authnMiddleware(h.LegacyInbox("attachment_remove", userSession(http.HandlerFunc(h.RemoveAttachment)))))
	}
	s.mux.Handle("GET /api/v1/hubs/{hub_id}/inbox/{item_id}/transfer-candidates", authnMiddleware(h.LegacyInbox("transfer_candidates", userSession(http.HandlerFunc(h.TransferCandidates)))))
	s.mux.Handle("POST /api/v1/hubs/{hub_id}/inbox/{item_id}/transfer", authnMiddleware(h.LegacyInbox("transfer", userSession(http.HandlerFunc(h.TransferItem)))))
	if adminAPI {
		// ADR-0038 phase 3: the instances this person may manage through the hub (the same flag as the managed channel routes).
		s.mux.Handle("GET /api/v1/hubs/{hub_id}/managed", authnMiddleware(userSession(http.HandlerFunc(h.ListManaged))))
	}
	if accessAPI {
		// ADR-0039: people and permissions. Only an admin of the hub in the path gets past the handler (uniform 404 otherwise).
		a, err := hubadapters.NewAccessHandler(dbPool)
		if err != nil {
			log.Printf("hub access API disabled: %v", err)
		} else {
			s.mux.Handle("GET /api/v1/hubs/{hub_id}/access", authnMiddleware(userSession(http.HandlerFunc(a.Overview))))
			s.mux.Handle("POST /api/v1/hubs/{hub_id}/access/agents", authnMiddleware(userSession(http.HandlerFunc(a.AddAgent))))
			s.mux.Handle("POST /api/v1/hubs/{hub_id}/access/invitations", authnMiddleware(userSession(http.HandlerFunc(a.Invite))))
			s.mux.Handle("DELETE /api/v1/hubs/{hub_id}/access/invitations/{invitation_id}", authnMiddleware(userSession(http.HandlerFunc(a.RevokeInvitation))))
			s.mux.Handle("DELETE /api/v1/hubs/{hub_id}/access/agents/{user_id}", authnMiddleware(userSession(http.HandlerFunc(a.RemoveAgent))))
			s.mux.Handle("PUT /api/v1/hubs/{hub_id}/access/agents/{user_id}/instances/{tenant_id}", authnMiddleware(userSession(http.HandlerFunc(a.SetAccess))))
			s.mux.Handle("PUT /api/v1/hubs/{hub_id}/access/agents/{user_id}/instances/{tenant_id}/management", authnMiddleware(userSession(http.HandlerFunc(a.SetManage))))
			s.mux.Handle("POST /api/v1/hubs/{hub_id}/access/agents/{user_id}/instances/{tenant_id}/review/keep", authnMiddleware(userSession(http.HandlerFunc(a.KeepReviewed))))
			// ADR-0038 phase 4: work pools (who answers for which instance, and automatic distribution). Hub admins only.
			pools := hubadapters.NewPoolsHandler(dbPool)
			// ADR-0038 §6: who changed what in the instances of this hub (read-only, hub admins only).
			audit := hubadapters.NewAuditHandler(dbPool)
			s.mux.Handle("GET /api/v1/hubs/{hub_id}/audit", authnMiddleware(userSession(http.HandlerFunc(audit.List))))
			s.mux.Handle("GET /api/v1/hubs/{hub_id}/pools", authnMiddleware(userSession(http.HandlerFunc(pools.List))))
			s.mux.Handle("POST /api/v1/hubs/{hub_id}/pools", authnMiddleware(userSession(http.HandlerFunc(pools.Create))))
			s.mux.Handle("PATCH /api/v1/hubs/{hub_id}/pools/{pool_id}", authnMiddleware(userSession(http.HandlerFunc(pools.Update))))
			s.mux.Handle("DELETE /api/v1/hubs/{hub_id}/pools/{pool_id}", authnMiddleware(userSession(http.HandlerFunc(pools.Delete))))
			s.mux.Handle("PUT /api/v1/hubs/{hub_id}/pools/{pool_id}/members", authnMiddleware(userSession(http.HandlerFunc(pools.SetMembers))))
			s.mux.Handle("PUT /api/v1/hubs/{hub_id}/pools/{pool_id}/instances", authnMiddleware(userSession(http.HandlerFunc(pools.SetInstances))))
			s.mux.Handle("POST /api/v1/hubs/{hub_id}/access/instances/{tenant_id}/admins", authnMiddleware(userSession(http.HandlerFunc(a.AddInstanceAdmin))))
			s.mux.Handle("DELETE /api/v1/hubs/{hub_id}/access/instances/{tenant_id}/admins/{user_id}", authnMiddleware(userSession(http.HandlerFunc(a.RemoveInstanceAdmin))))
			if groupOrganizerAPI {
				// ADR-0059 Gate 2: group catalog, tenant links and B2B relationships. Authorization is NOT "hub admin"
				// like pools/access above — each call re-asks has_hub_manage_access(tenant, actor, 'groups', hub) for
				// every tenant it touches, inside the caller's own RLS session (see internal/hub/grouporganizer).
				grp := hubadapters.NewGroupOrganizerHandler(dbPool)
				s.mux.Handle("GET /api/v1/hubs/{hub_id}/groups/discover-connections", authnMiddleware(userSession(http.HandlerFunc(grp.DiscoverConnections))))
				s.mux.Handle("GET /api/v1/hubs/{hub_id}/groups/discover", authnMiddleware(userSession(http.HandlerFunc(grp.DiscoverGroups))))
				s.mux.Handle("GET /api/v1/hubs/{hub_id}/groups/catalog", authnMiddleware(userSession(http.HandlerFunc(grp.ListCatalog))))
				s.mux.Handle("POST /api/v1/hubs/{hub_id}/groups/catalog", authnMiddleware(userSession(http.HandlerFunc(grp.UpsertCatalogEntry))))
				s.mux.Handle("GET /api/v1/hubs/{hub_id}/groups/links", authnMiddleware(userSession(http.HandlerFunc(grp.ListLinksForHub))))
				s.mux.Handle("GET /api/v1/hubs/{hub_id}/groups/classification", authnMiddleware(userSession(http.HandlerFunc(grp.ListRelationshipContext))))
				s.mux.Handle("GET /api/v1/hubs/{hub_id}/groups/catalog/{group_id}/links", authnMiddleware(userSession(http.HandlerFunc(grp.ListLinks))))
				s.mux.Handle("POST /api/v1/hubs/{hub_id}/groups/catalog/{group_id}/links", authnMiddleware(userSession(http.HandlerFunc(grp.CreateLink))))
				s.mux.Handle("POST /api/v1/hubs/{hub_id}/groups/catalog/{group_id}/links/{tenant_id}/revoke", authnMiddleware(userSession(http.HandlerFunc(grp.RevokeLink))))
				s.mux.Handle("POST /api/v1/hubs/{hub_id}/groups/catalog/{group_id}/links/{tenant_id}/transfer", authnMiddleware(userSession(http.HandlerFunc(grp.TransferLink))))
				s.mux.Handle("GET /api/v1/hubs/{hub_id}/groups/catalog/{group_id}/resolve-context", authnMiddleware(userSession(http.HandlerFunc(grp.ResolveContext))))
				s.mux.Handle("GET /api/v1/hubs/{hub_id}/groups/relationships", authnMiddleware(userSession(http.HandlerFunc(grp.ListRelationships))))
				s.mux.Handle("POST /api/v1/hubs/{hub_id}/groups/relationships", authnMiddleware(userSession(http.HandlerFunc(grp.CreateRelationship))))
				s.mux.Handle("POST /api/v1/hubs/{hub_id}/groups/relationships/{relationship_id}/revoke", authnMiddleware(userSession(http.HandlerFunc(grp.RevokeRelationship))))
			}
		}
	}
	if adminAPI {
		// Control plane (ADR-0038 phase 1): only an active platform operator who administers the hub gets past the handler.
		a := hubadapters.NewAdminHandler(dbPool)
		if s.invitations != nil {
			a.WithFirstAdminInviter(s.invitations)
		}
		s.mux.Handle("GET /api/v1/hubs/{hub_id}/companies", authnMiddleware(userSession(http.HandlerFunc(a.ListCompanies))))
		s.mux.Handle("POST /api/v1/hubs/{hub_id}/companies", authnMiddleware(userSession(http.HandlerFunc(a.CreateCompany))))
		s.mux.Handle("PATCH /api/v1/hubs/{hub_id}/companies/{tenant_id}", authnMiddleware(userSession(http.HandlerFunc(a.UpdateCompany))))
		s.mux.Handle("POST /api/v1/hubs/{hub_id}/companies/{tenant_id}/initial-admin", authnMiddleware(userSession(http.HandlerFunc(a.InviteInitialAdmin))))
	}
}

// RegisterPlatformReleaseHandlers mounts the Update Manager API (ADR-0054 §2.1, F6) when enabled.
// Authority is always IsPlatformOperator (internal/hub/provisioning), never tenant/Hub membership
// nor the API Headless — see internal/platformrelease/updatemgr's package doc. svc is nil-safe:
// with the flag off, nothing here is routed (404, byte-for-byte what it was before this phase).
func (s *Server) RegisterPlatformReleaseHandlers(dbPool *pgxpool.Pool, enabled bool, svc *updatemgr.Service) {
	if !enabled || s.authenticator == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	userSession := tenancyadapters.UserSessionMiddleware(dbPool)
	h := updatemgr.NewHTTPHandler(svc, dbPool)
	s.mux.Handle("GET /api/v1/platform/releases", authnMiddleware(userSession(http.HandlerFunc(h.ListReleases))))
	s.mux.Handle("POST /api/v1/platform/releases", authnMiddleware(userSession(http.HandlerFunc(h.IngestRelease))))
	s.mux.Handle("GET /api/v1/platform/installation", authnMiddleware(userSession(http.HandlerFunc(h.GetInstallation))))
	s.mux.Handle("GET /api/v1/platform/monitoring/status", authnMiddleware(userSession(http.HandlerFunc(h.GetMonitoringStatus))))
	s.mux.Handle("PUT /api/v1/platform/installation/version", authnMiddleware(userSession(http.HandlerFunc(h.SetInstallationVersion))))
	s.mux.Handle("POST /api/v1/platform/backups", authnMiddleware(userSession(http.HandlerFunc(h.RecordBackupEvidence))))
	s.mux.Handle("POST /api/v1/platform/releases/{release_id}/revoke", authnMiddleware(userSession(http.HandlerFunc(h.RevokeRelease))))
	s.mux.Handle("GET /api/v1/platform/releases/retention", authnMiddleware(userSession(http.HandlerFunc(h.GetRetentionCandidates))))
	s.mux.Handle("DELETE /api/v1/platform/releases/{release_id}", authnMiddleware(userSession(http.HandlerFunc(h.DeleteReleaseCatalogEntry))))
	s.mux.Handle("POST /api/v1/platform/updates/plans", authnMiddleware(userSession(http.HandlerFunc(h.CreatePlan))))
	s.mux.Handle("GET /api/v1/platform/updates/plans/{plan_id}", authnMiddleware(userSession(http.HandlerFunc(h.GetPlan))))
	s.mux.Handle("POST /api/v1/platform/updates/runs", authnMiddleware(userSession(http.HandlerFunc(h.StartRun))))
	s.mux.Handle("GET /api/v1/platform/updates/runs", authnMiddleware(userSession(http.HandlerFunc(h.ListRuns))))
	s.mux.Handle("GET /api/v1/platform/updates/runs/{run_id}", authnMiddleware(userSession(http.HandlerFunc(h.GetRun))))
	s.mux.Handle("GET /api/v1/platform/updates/runs/{run_id}/events", authnMiddleware(userSession(http.HandlerFunc(h.ListEvents))))
}

// RegisterExternalHandlers mounts the Headless integration (ADR-0048) when OMNIRA_HEADLESS_ENABLED is on:
//   - the administration of external applications, for a PERSON (cookie session, same-origin, tenant authorization, integration.read/manage,
//     not delegable to the Hub);
//   - the external API itself, for an APPLICATION (bearer integration token; no cookie, no session, the tenant comes from the credential).
//
// With the flag off nothing here exists (404), so the platform is byte-for-byte what it was.
// ExternalOptions are the parts of the external API that depend on how the process is configured.
type ExternalOptions struct {
	Features      externaladapters.Features
	Media         mediaports.MediaReader  // cleared-files reader; nil: the media route answers 404
	Sealer        externaladapters.Sealer // encrypts webhook signing secrets; nil: the webhook administration is not mounted
	RetentionDays int                     // how long the journal is kept (reported by the checkpoint)
}

func (s *Server) RegisterExternalHandlers(dbPool *pgxpool.Pool, enabled bool, o ExternalOptions) {
	if !enabled {
		return
	}
	// the external API: authenticated by the integration token only
	ext := externaladapters.NewMiddleware(externaladapters.NewPostgresLookup(dbPool))
	s.mux.Handle("GET /api/v1/external/me", ext.Authenticated(externaladapters.NewMeHandler(dbPool, o.Features)))
	// the read side (H3): one visibility rule for all of it (externaladapters.Visibility)
	read := externaladapters.NewReadHandler(dbPool, o.Media)
	events := externaladapters.NewEventsHandler(dbPool, o.RetentionDays)
	s.mux.Handle("GET /api/v1/external/conversations", ext.Authenticated(externaladapters.RequireScope(externaldomain.ScopeConversationRead, http.HandlerFunc(read.ListConversations))))
	s.mux.Handle("GET /api/v1/external/conversations/{id}", ext.Authenticated(externaladapters.RequireScope(externaldomain.ScopeConversationRead, http.HandlerFunc(read.GetConversation))))
	s.mux.Handle("GET /api/v1/external/conversations/{id}/messages", ext.Authenticated(externaladapters.RequireScope(externaldomain.ScopeMessageRead, http.HandlerFunc(read.ListMessages))))
	s.mux.Handle("GET /api/v1/external/queues", ext.Authenticated(externaladapters.RequireScope(externaldomain.ScopeConversationRead, http.HandlerFunc(read.ListQueues))))
	s.mux.Handle("GET /api/v1/external/contacts/{id}", ext.Authenticated(externaladapters.RequireScope(externaldomain.ScopeContactRead, http.HandlerFunc(read.GetContact))))
	s.mux.Handle("GET /api/v1/external/contacts", ext.Authenticated(externaladapters.RequireScope(externaldomain.ScopeContactRead, http.HandlerFunc(read.SearchContacts))))
	s.mux.Handle("GET /api/v1/external/templates", ext.Authenticated(externaladapters.RequireScope(externaldomain.ScopeTemplateRead, http.HandlerFunc(read.ListTemplates))))
	s.mux.Handle("GET /api/v1/external/media/{id}", ext.Authenticated(externaladapters.RequireScope(externaldomain.ScopeMediaRead, http.HandlerFunc(read.GetMedia))))
	// ADR-0051: read-only surface for WhatsApp groups, its own scope (never group.manage, never message.send's territory).
	s.mux.Handle("GET /api/v1/external/groups", ext.Authenticated(externaladapters.RequireScope(externaldomain.ScopeGroupReadExternal, http.HandlerFunc(read.ListGroups))))
	s.mux.Handle("GET /api/v1/external/groups/{id}/messages", ext.Authenticated(externaladapters.RequireScope(externaldomain.ScopeGroupReadExternal, http.HandlerFunc(read.ListGroupMessages))))
	s.mux.Handle("GET /api/v1/external/groups/{id}/participants", ext.Authenticated(externaladapters.RequireScope(externaldomain.ScopeGroupReadExternal, http.HandlerFunc(read.ListGroupParticipants))))
	// the durable journal (H4): the checkpoint to bootstrap from and the facts after a sequence number
	s.mux.Handle("GET /api/v1/external/sync/checkpoint", ext.Authenticated(externaladapters.RequireScope(externaldomain.ScopeEventsRead, http.HandlerFunc(events.Checkpoint))))
	s.mux.Handle("GET /api/v1/external/events", ext.Authenticated(externaladapters.RequireScope(externaldomain.ScopeEventsRead, http.HandlerFunc(events.ListEvents))))

	if s.authenticator == nil {
		return // administration needs a working sign-in
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	memberRepo := tenancyadapters.NewPostgresMembershipRepository(dbPool)
	tenantRepo := tenancyadapters.NewPostgresTenantRepository(dbPool)
	authzSvc := tenancyapplication.NewAuthorizationService(memberRepo, tenantRepo)
	tenantSession := tenancyadapters.AuthorizationMiddleware(dbPool, authzSvc)
	auditRepo := auditadapters.NewPostgresAuditEventRepository(dbPool)
	// suspending or revoking an installation frees, in the same transaction, every conversation it holds (ADR-0048 §6)
	admin := externaladapters.NewAdminHandler(dbPool, auditRepo).WithDrainer(conversationcontrol.Service{}.DrainInstallation).WithScopeDrainer(conversationcontrol.Service{}.DrainOutOfScope)
	takeover := conversationcontrol.NewTakeoverHandler(dbPool, auditRepo)
	appsPath := "/api/v1/tenants/{tenant_id}/integrations/apps"
	route := func(pattern string, h http.HandlerFunc) {
		s.mux.Handle(pattern, authnMiddleware(tenantSession(h)))
	}
	route("GET "+appsPath, admin.List)
	route("POST "+appsPath, admin.Create)
	route("GET "+appsPath+"/{app_id}", admin.Get)
	route("GET "+appsPath+"/{app_id}/audit", admin.History)
	route("PATCH "+appsPath+"/{app_id}", admin.Update)
	route("POST "+appsPath+"/{app_id}/suspend", admin.Transition(externaladapters.Suspend, auditdomain.ActionExternalAppSuspended))
	route("POST "+appsPath+"/{app_id}/reactivate", admin.Transition(externaladapters.Reactivate, auditdomain.ActionExternalAppReactivated))
	route("POST "+appsPath+"/{app_id}/revoke", admin.Transition(externaladapters.Revoke, auditdomain.ActionExternalAppRevoked))
	route("POST "+appsPath+"/{app_id}/credentials", admin.IssueCredential)
	route("DELETE "+appsPath+"/{app_id}/credentials/{credential_id}", admin.RevokeCredential)
	if o.Sealer != nil { // the webhook subscriptions of an installation (needs the platform key to seal the signing secrets)
		hooks := externaladapters.NewWebhookHandler(admin, o.Sealer, externaldelivery.NewSecret)
		route("GET "+appsPath+"/{app_id}/webhooks", hooks.List)
		route("POST "+appsPath+"/{app_id}/webhooks", hooks.Create)
		route("PATCH "+appsPath+"/{app_id}/webhooks/{hook_id}", hooks.Update)
		route("DELETE "+appsPath+"/{app_id}/webhooks/{hook_id}", hooks.Delete)
		route("POST "+appsPath+"/{app_id}/webhooks/{hook_id}/rotate-secret", hooks.Rotate)
		route("GET "+appsPath+"/{app_id}/webhooks/{hook_id}/deliveries", hooks.Deliveries)
		route("POST "+appsPath+"/{app_id}/webhooks/{hook_id}/deliveries/{delivery_id}/retry", hooks.Retry)
	}
	// the supervisor's explicit takeover of a conversation an application holds (conversation.takeover_external, reason, confirmation)
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/takeover", authnMiddleware(tenantSession(http.HandlerFunc(takeover.Takeover))))
}

// RegisterExternalWriteHandlers mounts the coordinated write commands of the external API (ADR-0048 H5) when both OMNIRA_HEADLESS_ENABLED and
// OMNIRA_HEADLESS_WRITE_ENABLED are on. Every command reuses the application the Workspace and the Hub use: the control service, the message sender
// (same 24 h window and templates, same delivery job), the attendance finalization and the sectors' eligibility and calendar.
func (s *Server) RegisterExternalWriteHandlers(dbPool *pgxpool.Pool, enabled bool, finalize externaladapters.Finalizer) {
	if !enabled {
		return
	}
	ext := externaladapters.NewMiddleware(externaladapters.NewPostgresLookup(dbPool))
	deps := externaladapters.WriteDeps{
		Sender:    messagesapplication.NewExternalSender(messagesadapters.NewPostgresOutboundStore(dbPool)),
		Note:      messagesapplication.NewExternalNoteWriter(messagesadapters.NewPostgresOutboundStore(dbPool)),
		Finalize:  finalize,
		Eligible:  externaladapters.SectorsEligible,
		QueueOpen: externaladapters.SectorsQueueOpen,
		Starter:   externaladapters.PostgresStartStore{}, // ADR-0060
	}
	if s.outboundAttachments != nil { // files for an application exist only where outbound media is on (a nil pointer in the interface would not be nil)
		deps.Media = s.outboundAttachments
	}
	w := externaladapters.NewWriteHandler(dbPool, deps)
	// ADR-0060: create-or-reuse a conversation by phone. No {id} (nothing may exist yet), so it needs BOTH contact.write and
	// conversation.open — chaining RequireScope twice is the same "this installation lacks scope X" 403 either scope is missing.
	s.mux.Handle("POST /api/v1/external/conversations",
		ext.Authenticated(externaladapters.RequireScope(externaldomain.ScopeContactWrite, externaladapters.RequireScope(externaldomain.ScopeConversationOpen, w.StartConversation()))))
	post := func(path string, scope externaldomain.Scope, h http.Handler) {
		s.mux.Handle("POST /api/v1/external/conversations/{id}/"+path, ext.Authenticated(externaladapters.RequireScope(scope, h)))
	}
	post("claim", externaldomain.ScopeConversationClaim, w.Claim())
	post("release", externaldomain.ScopeConversationClaim, w.Release())
	post("transfer", externaldomain.ScopeConversationTransfer, w.Transfer())
	post("messages", externaldomain.ScopeMessageSend, w.Message())
	post("notes", externaldomain.ScopeMessageNote, w.Note())
	post("finalize", externaldomain.ScopeConversationFinalize, w.Finalize())
	post("heartbeat", externaldomain.ScopeConversationClaim, w.Heartbeat())
	// the route always exists (the contract says so); without outbound media it answers 501 before reading the body. The multipart body is read BEFORE the database
	// is touched (a slow client holds only an upload slot), counted per installation.
	buffer := messagesadapters.UploadBufferRefusing(func() bool { return deps.Media != nil }, func(r *http.Request) (uuid.UUID, bool) {
		p, ok := externaladapters.PrincipalFrom(r.Context())
		if !ok || p == nil {
			return uuid.Nil, false
		}
		return p.InstallationID, true
	}, externaladapters.UploadRefusal)
	post("attachments", externaldomain.ScopeMessageSend, buffer(w.UploadAttachment(func(ctx context.Context) (string, string, []byte, bool) {
		return messagesadapters.UploadedFileFromContext(ctx)
	})))
}

// logins (ADR-0046) is nil unless invitations should prepare the invitee's sign-in account at Keycloak.
func (s *Server) RegisterInvitationHandlers(dbPool *pgxpool.Pool, devExposeInviteURL bool, webBaseURL string, sender tenancyadapters.InvitationSender, logins *tenancyadapters.KeycloakLogins) {
	if s.authenticator == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	authzSvc := tenancyapplication.NewAuthorizationService(
		tenancyadapters.NewPostgresMembershipRepository(dbPool),
		tenancyadapters.NewPostgresTenantRepository(dbPool),
	)
	tenantSession := tenancyadapters.AuthorizationMiddleware(dbPool, authzSvc)
	auditRepo := auditadapters.NewPostgresAuditEventRepository(dbPool)
	h := tenancyadapters.NewInvitationsHandler(dbPool, auditRepo, sender, devExposeInviteURL, webBaseURL)
	if logins != nil {
		h.WithLoginPreparer(logins)
	}
	// the control plane invites a new company's first administrator through this same flow (RegisterHubHandlers runs after this)
	s.invitations = h

	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/team/invitations", authnMiddleware(tenantSession(http.HandlerFunc(h.CreateInvitation))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/team/invitations", authnMiddleware(tenantSession(http.HandlerFunc(h.ListInvitations))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/team/invitations/{invitation_id}/resend", authnMiddleware(tenantSession(http.HandlerFunc(h.ResendInvitation))))
	s.mux.Handle("PATCH /api/v1/tenants/{tenant_id}/team/invitations/{invitation_id}", authnMiddleware(tenantSession(http.HandlerFunc(h.RevokeInvitation))))

	s.mux.Handle("GET /api/v1/invitations/{token}/status", authnMiddleware(http.HandlerFunc(h.InvitationStatus)))
	s.mux.Handle("POST /api/v1/invitations/{token}/accept", authnMiddleware(http.HandlerFunc(h.AcceptInvitation)))
}

// RegisterInboxHandlers exposes tenant-scoped, read-only Inbox queries and realtime SSE.
// Retorna o crmHandler para que possa ser configurado com o K3G CRM client.
func (s *Server) RegisterInboxHandlers(dbPool *pgxpool.Pool, cfg *config.Config) *inboxadapters.CRMHandlers {
	if s.authenticator == nil {
		return nil
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	authzSvc := tenancyapplication.NewAuthorizationService(
		tenancyadapters.NewPostgresMembershipRepository(dbPool),
		tenancyadapters.NewPostgresTenantRepository(dbPool),
	)
	tenantSession := tenancyadapters.AuthorizationMiddleware(dbPool, authzSvc)
	handler := inboxadapters.NewInboxAPIHandler(dbPool).WithGroupConversations(cfg != nil && cfg.GroupConversationsEnabled).WithCommunities(cfg != nil && cfg.OperationalCommunitiesEnabled)
	if cfg != nil {
		handler = handler.WithGroupWindow(time.Duration(cfg.InboxGroupWindowHours) * time.Hour) // group-operations F2: window of "Todos" for groups
	}
	// SSE: authorize once + periodically in short transactions; never hold a tx while streaming.
	streamAuth := sessionStreamAuthorizer{pool: dbPool, authz: authzSvc}
	streamSession := inboxadapters.StreamMiddleware(streamAuth)
	realtimeHandler := inboxadapters.NewRealtimeHandler(s.natsConn, streamAuth, inboxadapters.RealtimeOptions{SessionRecheck: s.streamCredentialRecheck()})
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/conversations", tenancyadapters.Delegable("conversation.read", authnMiddleware(tenantSession(http.HandlerFunc(handler.ListConversations)))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}", tenancyadapters.Delegable("conversation.read", authnMiddleware(tenantSession(http.HandlerFunc(handler.GetConversation)))))
	// ADR-0044: where the conversation is routed and why (read-only; whoever can read the conversation, also a Hub operator serving it)
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/routing", tenancyadapters.Delegable("conversation.read", authnMiddleware(tenantSession(http.HandlerFunc(sectorsadapters.NewHandler(dbPool, nil).GetConversationRouting)))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/messages", tenancyadapters.Delegable("conversation.read", authnMiddleware(tenantSession(http.HandlerFunc(handler.ListMessages)))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/mention-candidates", authnMiddleware(tenantSession(http.HandlerFunc(handler.MentionCandidates))))
	// what happened to the attendance (taken, handed over, protocol opened/closed, finalized): lines between the messages; guarded like the messages
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/timeline", tenancyadapters.Delegable("conversation.read", authnMiddleware(tenantSession(http.HandlerFunc(handler.ListTimeline)))))
	// group-operations F3 (ADR-0062): read cursor per agent, aggregates of the tabs and the manual reply obligations of a group. Each is behind the company's switch
	// (inbox_group_views / group_reply_obligations, default OFF) and runs in the caller's own RLS session, a Hub agent's delegated one included (the real user is recorded).
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/read", tenancyadapters.Delegable("conversation.read", authnMiddleware(tenantSession(http.HandlerFunc(handler.MarkRead)))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/counts", tenancyadapters.Delegable("conversation.read", authnMiddleware(tenantSession(http.HandlerFunc(handler.Counts)))))
	// group-operations F8 (ADR-0061): per-community summary of the groups view. Members only (community.read is not delegable) and behind OMNIRA_OPERATIONAL_COMMUNITIES_ENABLED +
	// the company's group_communities_inbox switch; 403 otherwise.
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/communities/summary", authnMiddleware(tenantSession(http.HandlerFunc(handler.CommunitiesSummary))))
	triage := grouptriageadapters.NewHandler(grouptriageapplication.NewService(grouptriageadapters.NewStore(dbPool), auditadapters.NewPostgresAuditEventRepository(dbPool)))
	const obligations = "/api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/reply-obligations"
	s.mux.Handle("GET "+obligations, tenancyadapters.Delegable("conversation.read", authnMiddleware(tenantSession(http.HandlerFunc(triage.List)))))
	s.mux.Handle("POST "+obligations, tenancyadapters.Delegable("service.create", authnMiddleware(tenantSession(http.HandlerFunc(triage.Create)))))
	s.mux.Handle("POST "+obligations+"/{obligation_id}/resolve", tenancyadapters.Delegable("service.create", authnMiddleware(tenantSession(http.HandlerFunc(triage.Resolve)))))
	s.mux.Handle("POST "+obligations+"/{obligation_id}/dismiss", tenancyadapters.Delegable("service.create", authnMiddleware(tenantSession(http.HandlerFunc(triage.Dismiss)))))
	s.mux.Handle("POST "+obligations+"/{obligation_id}/reopen", tenancyadapters.Delegable("service.create", authnMiddleware(tenantSession(http.HandlerFunc(triage.Reopen)))))
	s.mux.Handle("PATCH "+obligations+"/{obligation_id}", tenancyadapters.Delegable("service.create", authnMiddleware(tenantSession(http.HandlerFunc(triage.Update)))))
	// group-operations F5 (ADR-0062): the subjects (occurrences) of a group: evidence N:N with messages, the SLA indicator per demand. Behind group_case_subjects (default OFF).
	// Opening, assigning, resolving and reopening the occurrence are the service-cases routes, with If-Match as always.
	subjectSvc := grouptriageapplication.NewSubjectService(grouptriageadapters.NewStore(dbPool), auditadapters.NewPostgresAuditEventRepository(dbPool))
	if dbPool != nil && cfg != nil && cfg.ServiceContextEnabled {
		// B1: a new subject is opened tied to the group conversation, without a service session, through the service module with the caller's own permissions
		caseSvc, _, _ := servicectxadapters.Build(dbPool, servicectxadapters.Options{})
		subjectSvc.WithCaseOpener(grouptriageadapters.NewCaseOpener(caseSvc))
	}
	subjects := grouptriageadapters.NewSubjectsHandler(subjectSvc)
	const subjectsBase = "/api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}"
	s.mux.Handle("GET "+subjectsBase+"/subjects", tenancyadapters.Delegable("conversation.read", authnMiddleware(tenantSession(http.HandlerFunc(subjects.List)))))
	s.mux.Handle("POST "+subjectsBase+"/subjects", tenancyadapters.Delegable("service.create", authnMiddleware(tenantSession(http.HandlerFunc(subjects.Create)))))
	s.mux.Handle("GET "+subjectsBase+"/subjects/{case_id}", tenancyadapters.Delegable("conversation.read", authnMiddleware(tenantSession(http.HandlerFunc(subjects.Get)))))
	s.mux.Handle("GET "+subjectsBase+"/subjects/{case_id}/evidence", tenancyadapters.Delegable("conversation.read", authnMiddleware(tenantSession(http.HandlerFunc(subjects.Evidence)))))
	s.mux.Handle("POST "+subjectsBase+"/subjects/{case_id}/evidence", tenancyadapters.Delegable("service.update", authnMiddleware(tenantSession(http.HandlerFunc(subjects.AddEvidence)))))
	s.mux.Handle("DELETE "+subjectsBase+"/subjects/{case_id}/evidence/{message_id}", tenancyadapters.Delegable("service.update", authnMiddleware(tenantSession(http.HandlerFunc(subjects.RemoveEvidence)))))
	s.mux.Handle("GET "+subjectsBase+"/messages/{message_id}/subjects", tenancyadapters.Delegable("conversation.read", authnMiddleware(tenantSession(http.HandlerFunc(subjects.OfMessage)))))
	// group-operations F7 (ADR-0062 / ADR-0060): the suggestions of the contextual copilot of a group. The model only writes SUGGESTIONS (in the worker); accepting one is a person's
	// command that runs the existing services with that person's own permissions (a Hub agent's delegated session included). Behind group_copilot_subjects (default OFF).
	copilotStore := grouptriageadapters.NewStore(dbPool)
	copilotAudit := auditadapters.NewPostgresAuditEventRepository(dbPool)
	copilotSvc := grouptriageapplication.NewCopilotService(copilotStore, grouptriageapplication.NewSubjectService(copilotStore, copilotAudit), grouptriageapplication.NewService(copilotStore, copilotAudit), copilotAudit)
	if dbPool != nil && cfg != nil && cfg.ServiceContextEnabled {
		caseSvc, _, _ := servicectxadapters.Build(dbPool, servicectxadapters.Options{})
		copilotSvc.WithCaseOpener(grouptriageadapters.NewCaseOpener(caseSvc))
	}
	copilot := grouptriageadapters.NewCopilotHandler(copilotSvc)
	const copilotBase = "/api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/copilot/suggestions"
	s.mux.Handle("GET "+copilotBase, tenancyadapters.Delegable("conversation.read", authnMiddleware(tenantSession(http.HandlerFunc(copilot.List)))))
	s.mux.Handle("POST "+copilotBase+"/{suggestion_id}/accept", tenancyadapters.Delegable("service.update", authnMiddleware(tenantSession(http.HandlerFunc(copilot.Accept)))))
	s.mux.Handle("POST "+copilotBase+"/{suggestion_id}/reject", tenancyadapters.Delegable("service.update", authnMiddleware(tenantSession(http.HandlerFunc(copilot.Reject)))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/events", tenancyadapters.Delegable("conversation.read", authnMiddleware(streamSession(http.HandlerFunc(realtimeHandler.StreamInboxEvents)))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/events", tenancyadapters.Delegable("conversation.read", authnMiddleware(streamSession(http.HandlerFunc(realtimeHandler.StreamConversationEvents)))))
	// Media retrieval: GET /api/v1/tenants/{tenant_id}/messages/{message_id}/media
	// Only wired if WAHA is enabled; otherwise media endpoint is not registered.
	// ADR-0016: when a media directory is configured the file comes from the quarantine-and-scan pipeline
	// (only cleared files are ever opened). Without it, the legacy live fetch from WAHA is the fallback.
	if cfg.MediaDir != "" {
		if store, err := mediaadapters.OpenFileStore(cfg.MediaDir); err == nil {
			handler = handler.WithMediaReader(mediaadapters.NewReader(dbPool, store))
			s.mux.Handle("GET /api/v1/tenants/{tenant_id}/messages/{message_id}/media", tenancyadapters.Delegable("media.read", authnMiddleware(tenantSession(http.HandlerFunc(handler.GetMedia)))))
			// the same file for a Hub agent, with the hub named in the path (an <img>/<audio> cannot send the acting header)
			s.mux.Handle("GET /api/v1/hubs/{hub_id}/serve/{tenant_id}/messages/{message_id}/media", tenancyadapters.Delegable("media.read", authnMiddleware(tenancyadapters.DelegatedPath(dbPool)(http.HandlerFunc(handler.GetMedia)))))
		} else {
			log.Printf("media store unavailable, media downloads disabled: %v", err)
		}
	} else if cfg.WahaEnabled && cfg.WahaBaseURL != "" {
		if mediaRetriever, err := inboxadapters.NewMediaRetriever(dbPool, cfg.WahaBaseURL); err == nil {
			handler = handler.WithMediaRetriever(mediaRetriever)
			s.mux.Handle("GET /api/v1/tenants/{tenant_id}/messages/{message_id}/media", tenancyadapters.Delegable("media.read", authnMiddleware(tenantSession(http.HandlerFunc(handler.GetMedia)))))
			// the same file for a Hub agent, with the hub named in the path (an <img>/<audio> cannot send the acting header)
			s.mux.Handle("GET /api/v1/hubs/{hub_id}/serve/{tenant_id}/messages/{message_id}/media", tenancyadapters.Delegable("media.read", authnMiddleware(tenancyadapters.DelegatedPath(dbPool)(http.HandlerFunc(handler.GetMedia)))))
		}
	}

	identityHandler := identityadapters.NewHandler(dbPool, auditadapters.NewPostgresAuditEventRepository(dbPool))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/identities", authnMiddleware(tenantSession(http.HandlerFunc(identityHandler.List))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/identities", authnMiddleware(tenantSession(http.HandlerFunc(identityHandler.Create))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/identities/{identity_id}/verify", authnMiddleware(tenantSession(http.HandlerFunc(identityHandler.Verify))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/identities/{identity_id}/revoke", authnMiddleware(tenantSession(http.HandlerFunc(identityHandler.Revoke))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/identity-conflicts", authnMiddleware(tenantSession(http.HandlerFunc(identityHandler.ListConflicts))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/identity-conflicts/{conflict_id}/resolve", authnMiddleware(tenantSession(http.HandlerFunc(identityHandler.ResolveConflict))))
	// ADR-0018 switches, read once like the rest of OMNIRA's flags (classification and accounts default ON).
	identityFlags := identityapp.FlagsFromEnv(nil)
	accountsHandler := accountsadapters.NewHandler(dbPool, auditadapters.NewPostgresAuditEventRepository(dbPool)).WithEnabled(identityFlags.CustomerAccountsEnabled)
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/accounts", tenancyadapters.Delegable("account.read", authnMiddleware(tenantSession(http.HandlerFunc(accountsHandler.ListAccounts)))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/accounts", authnMiddleware(tenantSession(http.HandlerFunc(accountsHandler.CreateAccount))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/accounts/{account_id}", authnMiddleware(tenantSession(http.HandlerFunc(accountsHandler.GetAccount))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/accounts/{account_id}/tickets", authnMiddleware(tenantSession(http.HandlerFunc(accountsHandler.ListAccountTickets))))
	s.mux.Handle("PATCH /api/v1/tenants/{tenant_id}/accounts/{account_id}", authnMiddleware(tenantSession(http.HandlerFunc(accountsHandler.UpdateAccount))))
	contactsHandler := contactsadapters.NewContactsAPIHandler(dbPool).WithAudit(auditadapters.NewPostgresAuditEventRepository(dbPool))
	s.mux.Handle("PUT /api/v1/tenants/{tenant_id}/contacts/{contact_id}/details", tenancyadapters.Delegable("contact.classify", authnMiddleware(tenantSession(http.HandlerFunc(contactsHandler.UpdateDetails)))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/contacts/{contact_id}/notes", tenancyadapters.Delegable("contact.note", authnMiddleware(tenantSession(http.HandlerFunc(contactsHandler.ListNotes)))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/contacts/{contact_id}/notes", tenancyadapters.Delegable("contact.note", authnMiddleware(tenantSession(http.HandlerFunc(contactsHandler.AddNote)))))
	s.mux.Handle("PUT /api/v1/tenants/{tenant_id}/contacts/{contact_id}/notes/{note_id}", tenancyadapters.Delegable("contact.note", authnMiddleware(tenantSession(http.HandlerFunc(contactsHandler.EditNote)))))
	s.mux.Handle("DELETE /api/v1/tenants/{tenant_id}/contacts/{contact_id}/notes/{note_id}", tenancyadapters.Delegable("contact.note", authnMiddleware(tenantSession(http.HandlerFunc(contactsHandler.DeleteNote)))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/people", authnMiddleware(tenantSession(http.HandlerFunc(contactsHandler.ListPeople))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/contacts", authnMiddleware(tenantSession(http.HandlerFunc(contactsHandler.ListContacts))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/contacts/{contact_id}", tenancyadapters.Delegable("contact.read", authnMiddleware(tenantSession(http.HandlerFunc(contactsHandler.GetContact)))))
	s.mux.Handle("PATCH /api/v1/tenants/{tenant_id}/contacts/{contact_id}", tenancyadapters.Delegable("contact.classify", authnMiddleware(tenantSession(http.HandlerFunc(contactsHandler.SetKind)))))
	classificationHandler := contactsadapters.NewClassificationHandler(dbPool, auditadapters.NewPostgresAuditEventRepository(dbPool)).WithEnabled(identityFlags.ContactClassificationEnabled)
	s.contactClassification = classificationHandler
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/contacts/{contact_id}/classification", tenancyadapters.Delegable("account.read", authnMiddleware(tenantSession(http.HandlerFunc(classificationHandler.GetClassification)))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/contacts/{contact_id}/company-suggestions", tenancyadapters.Delegable("account.read", authnMiddleware(tenantSession(http.HandlerFunc(classificationHandler.ListCompanySuggestions)))))
	s.mux.Handle("PUT /api/v1/tenants/{tenant_id}/contacts/{contact_id}/classification", tenancyadapters.Delegable("contact.classify", authnMiddleware(tenantSession(http.HandlerFunc(classificationHandler.PutClassification)))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/contacts/{contact_id}/accounts", tenancyadapters.Delegable("contact.classify", authnMiddleware(tenantSession(http.HandlerFunc(classificationHandler.LinkAccount)))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/contacts/{contact_id}/accounts/{link_id}/end", tenancyadapters.Delegable("contact.classify", authnMiddleware(tenantSession(http.HandlerFunc(classificationHandler.EndLink)))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/contacts/{contact_id}/accounts/{link_id}/primary", tenancyadapters.Delegable("contact.classify", authnMiddleware(tenantSession(http.HandlerFunc(classificationHandler.SetPrimary)))))
	// CONTACT.360-A: read-only Contact 360 read model. Tickets are gated on
	// ticket.read inside the handler, exactly like GET /tickets.
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/contacts/{contact_id}/conversations", authnMiddleware(tenantSession(http.HandlerFunc(contactsHandler.ListContactConversations))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/contacts/{contact_id}/tickets", authnMiddleware(tenantSession(http.HandlerFunc(contactsHandler.ListContactTickets))))

	ticketsHandler := ticketsadapters.NewHandler(dbPool)
	s.tickets = ticketsHandler
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/tickets", authnMiddleware(tenantSession(http.HandlerFunc(ticketsHandler.List))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/tickets/export.csv", authnMiddleware(tenantSession(http.HandlerFunc(ticketsHandler.ExportCSV))))
	// PRODUCT.7A1: ticket reconciliation/audit surface, gated on ticket.reconcile.
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/ticket-reconciliation/create", authnMiddleware(tenantSession(http.HandlerFunc(ticketsHandler.ListCreateAttempts))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/ticket-reconciliation/status", authnMiddleware(tenantSession(http.HandlerFunc(ticketsHandler.ListStatusAttempts))))
	// The one reconciliation ACTION (ADR-0013 addendum): record what a stuck create attempt really became. Same ticket.reconcile, members
	// only (not Delegable), never a provider write.
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/ticket-reconciliation/create/{attempt_id}/resolve", authnMiddleware(tenantSession(http.HandlerFunc(ticketsHandler.ResolveCreateAttempt))))

	dashboardHandler := dashboardadapters.NewHandler(dbPool)
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/dashboard/snapshot", authnMiddleware(tenantSession(http.HandlerFunc(dashboardHandler.GetSnapshot))))
	// "Pronto para atender?" for the company administrator (tenant.manage): read-only aggregate of the setup that already exists.
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/dashboard/readiness", authnMiddleware(tenantSession(http.HandlerFunc(dashboardHandler.GetReadiness))))

	auditRec := routingadapters.NewAuditRecorder(auditadapters.NewPostgresAuditEventRepository(dbPool))
	assignHandler := routingadapters.NewAssignHandler(routingapplication.NewAssigner(
		routingadapters.NewPostgresConversationAssigner(dbPool),
		auditRec,
	).WithClaimHook(&s.claimHook))
	// ADR-0040 phase 03: a Hub agent attending the instance claims and answers through the Hub's own write path (delegatedWrites); everybody else
	// reaches the original handler untouched. Delegable marks the route and names the key it needs in the delegated context.
	delegatedWrites := hubadapters.NewDelegatedWrites(dbPool).WithClaimHook(&s.claimHook)
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/assign", tenancyadapters.Delegable("conversation.claim", authnMiddleware(tenantSession(delegatedWrites.Claim(http.HandlerFunc(assignHandler.Assign))))))
	// a person sends the conversation to another queue (department); members only for now (not delegable to the Hub)
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/route-queue", authnMiddleware(tenantSession(http.HandlerFunc(assignHandler.RouteToQueue))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/unassign", tenancyadapters.Delegable("conversation.claim", authnMiddleware(tenantSession(delegatedWrites.Release(http.HandlerFunc(assignHandler.Unassign))))))

	// Co-attendance: invite, transfer, accept, reject, leave
	participantHandler := routingadapters.NewParticipantHandler(routingapplication.NewParticipantService(
		routingadapters.NewPostgresParticipantRepository(dbPool),
		routingadapters.NewPostgresConversationAssigner(dbPool),
		auditRec,
	))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/invite", authnMiddleware(tenantSession(http.HandlerFunc(participantHandler.Invite))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/transfer", tenancyadapters.Delegable("conversation.transfer", authnMiddleware(tenantSession(delegatedWrites.Transfer(http.HandlerFunc(participantHandler.Transfer))))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/transfer-candidates", tenancyadapters.Delegable("conversation.transfer", authnMiddleware(tenantSession(delegatedWrites.TransferCandidates()))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/accept-invite", authnMiddleware(tenantSession(http.HandlerFunc(participantHandler.AcceptInvite))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/reject-invite", authnMiddleware(tenantSession(http.HandlerFunc(participantHandler.RejectInvite))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/leave", authnMiddleware(tenantSession(http.HandlerFunc(participantHandler.Leave))))
	sendHandler := messagesadapters.NewSendHandler(messagesapplication.NewSender(
		messagesadapters.NewPostgresOutboundStore(dbPool),
		channeladapters.NewPostgresPermissionChecker(dbPool),
	))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/messages", tenancyadapters.Delegable("conversation.reply", authnMiddleware(tenantSession(delegatedWrites.Reply(http.HandlerFunc(sendHandler.Send))))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/template", authnMiddleware(tenantSession(http.HandlerFunc(sendHandler.SendTemplate))))
	// ADR-0024: operator files to the customer, only through providers this deployment actually delivers with. Off by default; without the antivirus and a writable outbound area nothing is registered.
	mediaProviderReady := func(provider string) bool {
		return (provider == "waha" && cfg.WahaEnabled) || (provider == "meta_cloud" && cfg.MetaEnabled)
	}
	if cfg.OutboundMediaEnabled {
		if files, err := mediaadapters.NewOutboundFiles(cfg.MediaDir); err != nil {
			log.Printf("outbound media disabled: %v", err)
		} else {
			store := messagesadapters.NewPostgresOutboundStore(dbPool)
			sender := messagesapplication.NewSender(store, channeladapters.NewPostgresPermissionChecker(dbPool)).WithMediaProviders(mediaProviderReady).
				WithEntitlements(entitlements.NewChecker(dbPool).Gate)
			// a Hub agent's files go through the same pipeline, in the Hub's write path (ADR-0040): the delegated sender is the one the Hub's routes use
			attachments := messagesapplication.NewAttachments(sender, store, files, mediaadapters.NewVirusScanner(cfg.ClamAVAddr)).WithDelegated(messagesapplication.NewDelegatedSender(store)).WithExternal(store, store) // an external application's files (ADR-0048) use the same pipeline
			sendHandler.WithAttachments(attachments, store)
			delegatedWrites.WithAttachments(attachments)
			s.outboundAttachments, s.uploadBuffer = attachments, sendHandler.BufferUpload
			attachmentsOn := entitlements.NewChecker(dbPool).Require(entitlements.OutboundAttachments) // ADR-0038: per-company switch (the Hub's write path re-asks it in a system session, which can read every company's switch)
			s.mux.Handle("POST /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/attachments", tenancyadapters.Delegable("conversation.reply", authnMiddleware(sendHandler.BufferUpload(tenantSession(attachmentsOn(delegatedWrites.Upload(http.HandlerFunc(sendHandler.Upload))))))))
			s.mux.Handle("DELETE /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/attachments/{attachment_id}", tenancyadapters.Delegable("conversation.reply", authnMiddleware(tenantSession(attachmentsOn(delegatedWrites.RemoveAttachment(http.HandlerFunc(sendHandler.RemoveAttachment)))))))
		}
	}
	linesHandler := inboxadapters.NewChannelLinesHandler(dbPool, channeladapters.NewPostgresPermissionChecker(dbPool)).WithOutboundMedia(cfg.OutboundMediaEnabled, mediaProviderReady)
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/channel", tenancyadapters.Delegable("conversation.read", authnMiddleware(tenantSession(delegatedWrites.Channel(http.HandlerFunc(linesHandler.Channel))))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/inbox/conversations/open", authnMiddleware(tenantSession(http.HandlerFunc(linesHandler.Open))))

	// CRM ticket handlers
	crmHandler := inboxadapters.NewCRMHandlers(dbPool)
	// The customer is told, in the conversation, that the ticket was opened and its number. On by default; off with
	// OMNIRA_TICKET_OPEN_NOTICE_ENABLED=false (the ticket flow itself is then untouched).
	if cfg.TicketOpenNoticeEnabled {
		noticeStore := messagesadapters.NewPostgresOutboundStore(dbPool)
		crmHandler.SetTicketOpenNotifier(messagesapplication.NewTicketOpenedNotice(
			messagesapplication.NewSender(noticeStore, channeladapters.NewPostgresPermissionChecker(dbPool)), noticeStore))
		// A Hub agent attending the instance tells the customer through the Hub's own write path (ADR-0037), never through the member sender.
		crmHandler.SetDelegatedTicketOpenNotifier(delegatedWrites.TicketOpenedNotice(noticeStore))
	}
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/ticket", tenancyadapters.DelegableAny(authnMiddleware(tenantSession(http.HandlerFunc(crmHandler.GetCurrentTicket))), "ticket.read", "ticket.create"))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/ticket", tenancyadapters.Delegable("ticket.create", authnMiddleware(tenantSession(http.HandlerFunc(crmHandler.CreateTicket)))))
	// PRODUCT.6-O1R: explicit provider projection refresh (a command, never
	// a GET). Registered before the {ticket_id} wildcard route below —
	// net/http's ServeMux resolves the more specific literal segment first
	// regardless of registration order, but keeping it adjacent to the
	// other conversation-scoped ticket routes documents intent.
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/ticket/refresh", tenancyadapters.Delegable("ticket.create", authnMiddleware(tenantSession(http.HandlerFunc(crmHandler.RefreshTicket)))))     // a Hub agent too (same key as opening the ticket)
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/ticket/status", tenancyadapters.Delegable("ticket.update", authnMiddleware(tenantSession(http.HandlerFunc(crmHandler.UpdateTicketStatus))))) // a Hub agent too, where the company allows it (switch hub_ticket_status, on by default)
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/ticket/note", tenancyadapters.Delegable("ticket.update", authnMiddleware(tenantSession(http.HandlerFunc(crmHandler.AddTicketNote)))))        // a note on the CRM ticket: same key as the status (ticket.update), a Hub agent only with it in the grant; no new key
	// "Adicionar ao chamado": a follow-up with the conversation's selected files on the CRM ticket. Same key as the note (ticket.update): a Hub agent only with it in the grant, and the file
	// itself only through the media domain (RLS of the file reader). Nothing here is sent to WhatsApp.
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/ticket/followup", tenancyadapters.Delegable("ticket.update", authnMiddleware(tenantSession(http.HandlerFunc(crmHandler.AddTicketFollowup)))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/ticket/followup/{attempt_id}", tenancyadapters.Delegable("ticket.update", authnMiddleware(tenantSession(http.HandlerFunc(crmHandler.GetTicketFollowup)))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/ticket/followup/{attempt_id}/retry-files", tenancyadapters.Delegable("ticket.update", authnMiddleware(tenantSession(http.HandlerFunc(crmHandler.RetryTicketFollowupFiles)))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/ticket/followup/{attempt_id}/reconcile", tenancyadapters.Delegable("ticket.update", authnMiddleware(tenantSession(http.HandlerFunc(crmHandler.ReconcileTicketFollowup)))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/ticket/{ticket_id}", authnMiddleware(tenantSession(http.HandlerFunc(crmHandler.GetTicket))))
	s.mux.Handle("PATCH /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/ticket/{ticket_id}", authnMiddleware(tenantSession(http.HandlerFunc(crmHandler.UpdateTicket))))
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/ticket/{ticket_id}/close", authnMiddleware(tenantSession(http.HandlerFunc(crmHandler.CloseTicket))))
	// R5.2: Create activity (atendimento WHATSAPP) in CRM
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/crm/activity", authnMiddleware(tenantSession(http.HandlerFunc(crmHandler.CreateActivity))))
	// PRODUCT.7B1A: tenant-scoped company directory. Was previously
	// GET /api/v1/integrations/companies with authnMiddleware only (no
	// tenantSession) — a confirmed P0 cross-tenant leak, since every
	// tenant's request resolved through one globally-bootstrapped K3G
	// client. Moved under /tenants/{tenant_id}/ so tenantSession
	// authorizes the path tenant against the caller's membership before
	// the handler ever resolves a K3G credential.
	// ADR-0059 addendum 3: "group.manage" added so an operator of a groups-only tenant (no ticket.create nor
	// contact.classify — e.g. K3G_Grupos) can also read it, to link a group straight to a CRM company. Read-only
	// (names/CNPJ of this tenant's own active companies; the handler never writes), so this never weakens anything.
	// K3G-CRM-INTEGRATION.md: the customer of the conversation, the company's open CRM tickets and the conversation's own tickets. Read-only; a
	// Hub agent too, with the same keys that read/open the ticket.
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/crm/context", tenancyadapters.DelegableAny(authnMiddleware(tenantSession(http.HandlerFunc(crmHandler.GetCRMContext))), "ticket.read", "ticket.create"))
	// The company ticket browser of the Copilot panel: read-only, ticket.read (or ticket.create) checked by the service. A Hub agent reaches it only while the Copilot is
	// delegable (copilotadapters.DelegationGate: off by default, 404 for a delegate), with the same keys that already read the ticket in crm/context above.
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/crm/tickets", tenancyadapters.DelegableAny(authnMiddleware(tenantSession(copilotadapters.DelegationGate(crmHandler.ListCRMTickets))), "ticket.read", "ticket.create"))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/crm/tickets/{external_id}", tenancyadapters.DelegableAny(authnMiddleware(tenantSession(copilotadapters.DelegationGate(crmHandler.GetCRMTicket))), "ticket.read", "ticket.create"))
	// group-operations F6 (ADR-0062 "Central ERP do grupo"): the effective capabilities of the company's ERP adapter, the scoped list (company / group / subject), linking an EXISTING
	// ERP ticket to a subject and the preview + confirmation of a write. All behind group_erp_central (default OFF; 403, the capabilities answer all-disabled). The write itself is the
	// follow-up flow above, behind a one-time token; retry-files and reconcile stay the routes that exist. A Hub agent reaches them with the ticket keys of its grant.
	erpCentral := inboxadapters.NewERPCentralHandlers(dbPool, crmHandler)
	const erpBase = "/api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}"
	s.mux.Handle("GET "+erpBase+"/erp/capabilities", tenancyadapters.DelegableAny(authnMiddleware(tenantSession(http.HandlerFunc(erpCentral.Capabilities))), "ticket.read", "ticket.create", "ticket.update"))
	s.mux.Handle("GET "+erpBase+"/erp/tickets", tenancyadapters.DelegableAny(authnMiddleware(tenantSession(http.HandlerFunc(erpCentral.Tickets))), "ticket.read", "ticket.create"))
	s.mux.Handle("POST "+erpBase+"/subjects/{case_id}/erp-ticket/link", tenancyadapters.Delegable("ticket.create", authnMiddleware(tenantSession(http.HandlerFunc(erpCentral.LinkTicket)))))
	s.mux.Handle("POST "+erpBase+"/erp/preview", tenancyadapters.Delegable("ticket.update", authnMiddleware(tenantSession(http.HandlerFunc(erpCentral.Preview)))))
	s.mux.Handle("POST "+erpBase+"/erp/followup", tenancyadapters.Delegable("ticket.update", authnMiddleware(tenantSession(http.HandlerFunc(erpCentral.Followup)))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/crm/companies", tenancyadapters.DelegableAny(authnMiddleware(tenantSession(http.HandlerFunc(crmHandler.ListCompanies))), "ticket.create", "contact.classify", "group.manage"))

	// PRODUCT.7C1: AI conversation summary. generator is nil whenever AI is
	// disabled or incompletely configured (config.Config.AIReady()) — the
	// route is always registered, but NewSummaryHandler with a nil
	// generator always answers 503 without ever attempting a provider call,
	// so a misconfigured/disabled AI subsystem can never affect anything
	// else this function registers.
	var aiGenerator aiports.TextGenerator
	if cfg.AIReady() {
		if gen, err := platformai.PlatformGenerator(s.aiGuard, cfg.AIProvider, cfg.AIAPIKey, cfg.AIModel, time.Duration(cfg.AITimeoutSeconds)*time.Second); err == nil {
			aiGenerator = gen
		}
	}
	aiHandler := aiadapters.NewSummaryHandler(dbPool, aiGenerator, auditadapters.NewPostgresAuditEventRepository(dbPool), 300)
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/ai/summary", tenancyadapters.Delegable("ai.assist", authnMiddleware(tenantSession(http.HandlerFunc(aiHandler.Summarize)))))

	return crmHandler
}

// RegisterPresenceHandlers wires IAM4.2-A: self-scoped heartbeat, supervisor
// snapshot + SSE. Presence never gates routing here — that is IAM4.2-B, a
// separate, explicitly gated rollout (ADR-0010 §11-12). The reaper (offline
// detection) runs in the worker process, not here — see
// internal/presence/application.Reaper and apps/worker/cmd/omnira-worker.
func (s *Server) RegisterPresenceHandlers(dbPool *pgxpool.Pool) {
	if s.authenticator == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	authzSvc := tenancyapplication.NewAuthorizationService(
		tenancyadapters.NewPostgresMembershipRepository(dbPool),
		tenancyadapters.NewPostgresTenantRepository(dbPool),
	)
	tenantSession := tenancyadapters.AuthorizationMiddleware(dbPool, authzSvc)

	var store *presenceadapters.Store
	if s.valkeyClient != nil {
		store = presenceadapters.NewStore(s.valkeyClient)
	}
	publisher := presenceadapters.NewNatsTransitionPublisher(s.natsConn)
	lastSeenWriter := presenceadapters.NewCoalescedLastSeenWriter(dbPool)
	svc := presenceapplication.NewService(store, publisher, lastSeenWriter)
	handler := presenceadapters.NewHandler(dbPool, svc)

	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/me/presence/heartbeat", authnMiddleware(tenantSession(http.HandlerFunc(handler.Heartbeat))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/agents/presence", authnMiddleware(tenantSession(http.HandlerFunc(handler.Snapshot))))

	streamAuth := presenceadapters.NewStreamAuthorizer(dbPool, authzSvc)
	streamHandler := presenceadapters.NewStreamHandler(s.natsConn, streamAuth, presenceadapters.StreamOptions{})
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/agents/presence/events", authnMiddleware(streamHandler.Middleware(http.HandlerFunc(streamHandler.Stream))))

	// Coalesced flush loop: one instance per API process, stopped when the
	// server shuts down. Never per-heartbeat (ADR-0010 §9-10).
	go func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			<-s.Done()
			cancel()
		}()
		lastSeenWriter.RunFlushLoop(ctx, 2*time.Minute)
	}()
}

// RegisterIntelligenceHandlers exposes the topic API (ADR-0017) behind authn + tenant session. Permissions
// (topic.read / topic.manage) and the "attendant or conversation.manage" rule are checked inside the handler.
func (s *Server) RegisterIntelligenceHandlers(dbPool *pgxpool.Pool, h *intelligenceadapters.TopicHandler) {
	if s.authenticator == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	authzSvc := tenancyapplication.NewAuthorizationService(
		tenancyadapters.NewPostgresMembershipRepository(dbPool),
		tenancyadapters.NewPostgresTenantRepository(dbPool),
	)
	tenantSession := tenancyadapters.AuthorizationMiddleware(dbPool, authzSvc)
	wrap := func(fn http.HandlerFunc) http.Handler { return authnMiddleware(tenantSession(fn)) }
	const t = "/api/v1/tenants/{tenant_id}"
	s.mux.Handle("GET "+t+"/inbox/conversations/{conversation_id}/topics", wrap(h.ListConversationTopics))
	s.mux.Handle("POST "+t+"/inbox/conversations/{conversation_id}/topics", wrap(h.CreateConversationTopic))
	s.mux.Handle("GET "+t+"/topics/{topic_id}", wrap(h.GetTopic))
	s.mux.Handle("PATCH "+t+"/topics/{topic_id}", wrap(h.PatchTopic))
	s.mux.Handle("GET "+t+"/topics/{topic_id}/messages", wrap(h.ListTopicMessages))
	s.mux.Handle("POST "+t+"/topics/{topic_id}/messages", wrap(h.LinkMessage))
	s.mux.Handle("DELETE "+t+"/topics/{topic_id}/messages/{message_id}", wrap(h.UnlinkMessage))
	s.mux.Handle("GET "+t+"/topics/{topic_id}/tickets", wrap(h.ListTopicTickets))
	s.mux.Handle("POST "+t+"/topics/{topic_id}/tickets/link", wrap(h.LinkTicket))
	s.mux.Handle("GET "+t+"/topics/{topic_id}/account-context", wrap(h.GetAccountContext))
	s.mux.Handle("POST "+t+"/topics/{topic_id}/accounts", wrap(h.LinkAccount))
	s.mux.Handle("DELETE "+t+"/topics/{topic_id}/accounts/{account_id}", wrap(h.UnlinkAccount))
	s.mux.Handle("GET "+t+"/contacts/{contact_id}/topics", wrap(h.ListContactTopics))
	s.mux.Handle("GET "+t+"/topics/{topic_id}/summaries", wrap(h.ListSummaries))
	s.mux.Handle("POST "+t+"/topics/{topic_id}/summary/confirm", wrap(h.ConfirmSummary))
	s.mux.Handle("POST "+t+"/topics/{topic_id}/summary/correct", wrap(h.CorrectSummary))
	s.mux.Handle("POST "+t+"/topics/{topic_id}/summary/generate", wrap(h.GenerateSummary))
	s.mux.Handle("GET "+t+"/topics/{topic_id}/ticket-policy", wrap(h.GetTicketPolicy))
	s.mux.Handle("POST "+t+"/topics/{topic_id}/ticket-policy/apply", wrap(h.ApplyTicketPolicy))
	s.mux.Handle("POST "+t+"/inbox/conversations/{conversation_id}/legacy-topic", wrap(h.BackfillLegacyTopic))
	s.mux.Handle("POST "+t+"/topics/{topic_id}/handoffs", wrap(h.CreateHandoff))
	s.mux.Handle("GET "+t+"/topics/{topic_id}/handoffs", wrap(h.ListHandoffs))
	s.mux.Handle("POST "+t+"/topics/{topic_id}/handoffs/{handoff_id}/revoke", wrap(h.RevokeHandoff))
	s.mux.Handle("POST "+t+"/topics/{topic_id}/copilot/suggest-reply", wrap(h.SuggestReply))
	s.mux.Handle("GET "+t+"/topics/{topic_id}/ai/tools", wrap(h.ListAITools))
	s.mux.Handle("POST "+t+"/topics/{topic_id}/ai/tools/invoke", wrap(h.InvokeAITool))
	s.mux.Handle("GET "+t+"/topics/{topic_id}/ai/tool-calls", wrap(h.ListAIToolCalls))
	s.mux.Handle("POST "+t+"/topics/{topic_id}/ai/tool-calls/{call_id}/approve", wrap(h.ApproveAIToolCall))
	s.mux.Handle("POST "+t+"/topics/{topic_id}/ai/tool-calls/{call_id}/reject", wrap(h.RejectAIToolCall))
	s.mux.Handle("POST "+t+"/topics/{topic_id}/merge", wrap(h.MergeTopic))
	s.mux.Handle("POST "+t+"/topics/{topic_id}/split", wrap(h.SplitTopic))
	s.mux.Handle("GET "+t+"/intelligence/evaluation", wrap(h.GetEvaluation))
	s.mux.Handle("GET "+t+"/inbox/conversations/{conversation_id}/ambiguities", wrap(h.ListConversationAmbiguities))
	s.mux.Handle("POST "+t+"/ambiguities/{ambiguity_id}/resolve", wrap(h.ResolveAmbiguity))
	// CONTEXT.2C: read-only, so a Hub-delegated operator's conversation.read grant is honoured the same way the plain
	// inbox endpoints already honour it (ADR-0040) — topic.read is checked again, live, inside the handler itself.
	s.mux.Handle("GET "+t+"/inbox/conversations/{conversation_id}/context-view", tenancyadapters.Delegable("conversation.read", wrap(h.GetContextView)))
	s.mux.Handle("POST "+t+"/inbox/conversations/{conversation_id}/context-analysis/refresh", wrap(h.RefreshContextAnalysis))
}

// RegisterAIIntegrationHandlers exposes the per-tenant external-AI opt-in and key (ADR-0016). Everything is
// gated on tenant.manage inside the handler, and the key is write-only.
func (s *Server) RegisterAIIntegrationHandlers(dbPool *pgxpool.Pool, h *tenancyadapters.AIIntegrationHandler) {
	if s.authenticator == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	authzSvc := tenancyapplication.NewAuthorizationService(
		tenancyadapters.NewPostgresMembershipRepository(dbPool),
		tenancyadapters.NewPostgresTenantRepository(dbPool),
	)
	tenantSession := tenancyadapters.AuthorizationMiddleware(dbPool, authzSvc)
	wrap := func(fn http.HandlerFunc) http.Handler { return authnMiddleware(tenantSession(fn)) }
	const base = "/api/v1/tenants/{tenant_id}/integrations/ai"
	s.mux.Handle("GET "+base, wrap(h.Get))
	s.mux.Handle("PUT "+base, wrap(h.Put))
	s.mux.Handle("DELETE "+base+"/key", wrap(h.DeleteKey))
	s.mux.Handle("POST "+base+"/test", wrap(h.Test))
	s.mux.Handle("GET "+base+"/usage", wrap(h.Usage))
	s.mux.Handle("GET "+base+"/budget", wrap(h.Budget))                // platform AI budget of this organization (simp/ai-cost)
	s.mux.Handle("PUT "+base+"/budget/limits", wrap(h.PutBudgetLimit)) // the organization's own limit, under the operator's ceiling
}

// RegisterAIBudgetOperatorHandlers mounts the admin console's platform AI budget page (simp/ai-cost): platform-wide, never
// tenant-scoped (same shape as RegisterContextIntelligenceV2FeatureFlagHandlers); authority is IsPlatformOperator, checked in
// the handler and again by the store.
func (s *Server) RegisterAIBudgetOperatorHandlers(dbPool *pgxpool.Pool, h *aiusageadapters.OperatorHandler) {
	if s.authenticator == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	userSession := tenancyadapters.UserSessionMiddleware(dbPool)
	wrap := func(fn http.HandlerFunc) http.Handler { return authnMiddleware(userSession(fn)) }
	const base = "/api/v1/platform/ai-budget"
	s.mux.Handle("GET "+base, wrap(h.Get))
	s.mux.Handle("PUT "+base+"/limits", wrap(h.PutLimit))
	s.mux.Handle("PUT "+base+"/prices", wrap(h.PutPrice))
	s.mux.Handle("DELETE "+base+"/prices", wrap(h.DeletePrice))
	s.mux.Handle("PUT "+base+"/billed", wrap(h.PutBilled))
}

// RegisterGroupHandlers exposes the read-only WhatsApp group APIs (ADR-0015) behind authn + tenant
// session. Permissions (group.read / group.manage) are checked by the handler.
func (s *Server) RegisterGroupHandlers(dbPool *pgxpool.Pool, h *groupsadapters.Handler) {
	if s.authenticator == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	authzSvc := tenancyapplication.NewAuthorizationService(
		tenancyadapters.NewPostgresMembershipRepository(dbPool),
		tenancyadapters.NewPostgresTenantRepository(dbPool),
	)
	tenantSession := tenancyadapters.AuthorizationMiddleware(dbPool, authzSvc)
	wrap := func(fn http.HandlerFunc) http.Handler { return authnMiddleware(tenantSession(fn)) }
	const base = "/api/v1/tenants/{tenant_id}/groups"
	s.mux.Handle("GET "+base, wrap(h.List))
	s.mux.Handle("GET "+base+"/available", wrap(h.Available))
	s.mux.Handle("GET "+base+"/accounts-summary", wrap(h.AccountsSummary))
	s.mux.Handle("POST "+base, wrap(h.Enable))
	s.mux.Handle("PATCH "+base+"/{group_id}", wrap(h.SetEnabled))
	s.mux.Handle("GET "+base+"/{group_id}/messages", wrap(h.ListMessages))
	s.mux.Handle("DELETE "+base+"/{group_id}/messages", wrap(h.DeleteHistory))
	// ADR-0015 addendum 2: a group's cleared image/PDF, same security posture as the 1:1 media route.
	s.mux.Handle("GET "+base+"/{group_id}/messages/{message_id}/media", wrap(h.Media))
	s.mux.Handle("PUT "+base+"/{group_id}/account", wrap(h.LinkAccount))
	s.mux.Handle("DELETE "+base+"/{group_id}/account", wrap(h.UnlinkAccount))
	s.mux.Handle("POST "+base+"/{group_id}/accounts", wrap(h.AddAdditionalAccount))
	s.mux.Handle("DELETE "+base+"/{group_id}/accounts/{account_id}", wrap(h.RemoveAdditionalAccount))
	// ADR-0015 addendum: who writes in a group, identified without a phone (channel_participants, never
	// contacts/account_id tied to the group — the same participant spans every group on the connection).
	s.mux.Handle("GET "+base+"/{group_id}/participants", wrap(h.Participants))
	// GROUPCONV.1: open (or return) the group's attendance conversation; 404 while OMNIRA_GROUP_CONVERSATIONS_ENABLED is off.
	s.mux.Handle("POST "+base+"/{group_id}/attendance", wrap(h.OpenAttendance))
	s.mux.Handle("PUT "+base+"/participants/{participant_id}/details", wrap(h.SetParticipantAlias))
	// company/link (not .../participants/{participant_id}/company): Go's ServeMux (1.22+) refuses the shorter
	// shape as an unresolvable conflict with DELETE .../groups/{group_id}/accounts/{account_id} above — both are
	// 3 segments with crossed literal/wildcard positions, so some request path (e.g. .../participants/accounts/
	// company) would match both patterns at once. The extra segment breaks that tie by length, nothing else.
	s.mux.Handle("PUT "+base+"/participants/{participant_id}/company/link", wrap(h.SetParticipantCompany))
	s.mux.Handle("DELETE "+base+"/participants/{participant_id}/company/link", wrap(h.UnlinkParticipantCompany))
}

// RegisterCommunitiesHandlers mounts ADR-0061's Operational Communities routes. enabled mirrors
// OMNIRA_OPERATIONAL_COMMUNITIES_ENABLED (same OFF-by-default shape as RegisterHubHandlers'
// groupOrganizerAPI): with it false, zero routes are mounted — not a 404 stub, the schema just sits
// inert.
func (s *Server) RegisterCommunitiesHandlers(dbPool *pgxpool.Pool, h *communitiesadapters.Handler, enabled bool) {
	if !enabled || s.authenticator == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	authzSvc := tenancyapplication.NewAuthorizationService(
		tenancyadapters.NewPostgresMembershipRepository(dbPool),
		tenancyadapters.NewPostgresTenantRepository(dbPool),
	)
	tenantSession := tenancyadapters.AuthorizationMiddleware(dbPool, authzSvc)
	wrap := func(fn http.HandlerFunc) http.Handler { return authnMiddleware(tenantSession(fn)) }
	const base = "/api/v1/tenants/{tenant_id}/communities"
	s.mux.Handle("POST "+base, wrap(h.Create))
	s.mux.Handle("GET "+base, wrap(h.List))
	s.mux.Handle("GET "+base+"/unclassified", wrap(h.ListUnclassified))
	s.mux.Handle("GET "+base+"/resolve-context", wrap(h.ResolveContext))
	s.mux.Handle("GET "+base+"/preferences", wrap(h.ListPreferences))
	s.mux.Handle("GET "+base+"/{community_id}", wrap(h.Get))
	s.mux.Handle("PATCH "+base+"/{community_id}", wrap(h.Update))
	s.mux.Handle("POST "+base+"/{community_id}/archive", wrap(h.Archive))
	s.mux.Handle("GET "+base+"/{community_id}/indicators", wrap(h.Indicators))
	s.mux.Handle("GET "+base+"/{community_id}/items", wrap(h.ListItems))
	s.mux.Handle("PUT "+base+"/{community_id}/preferences", wrap(h.UpsertPreference))
	s.mux.Handle("POST "+base+"/{community_id}/items", wrap(h.LinkItem))
	s.mux.Handle("PATCH "+base+"/items/{item_link_id}", wrap(h.Reclassify))
	s.mux.Handle("DELETE "+base+"/items/{item_link_id}", wrap(h.Unlink))
	// ADR-0061 Fase 4: classificação determinística (regras) e sugestão de IA.
	s.mux.Handle("POST "+base+"/rules", wrap(h.CreateRule))
	s.mux.Handle("GET "+base+"/rules", wrap(h.ListRules))
	s.mux.Handle("PATCH "+base+"/rules/{rule_id}", wrap(h.UpdateRule))
	s.mux.Handle("DELETE "+base+"/rules/{rule_id}", wrap(h.DeleteRule))
	s.mux.Handle("POST "+base+"/apply-rules", wrap(h.ApplyRules))
	s.mux.Handle("GET "+base+"/suggestions", wrap(h.ListSuggestions))
	s.mux.Handle("POST "+base+"/suggestions/generate", wrap(h.GenerateSuggestions))
	s.mux.Handle("POST "+base+"/suggestions/{suggestion_id}/approve", wrap(h.ApproveSuggestion))
	s.mux.Handle("POST "+base+"/suggestions/{suggestion_id}/reject", wrap(h.RejectSuggestion))
	// ADR-0061 Decision 2: the only way a group gets a queue/SLA — an explicit agent click, never automatic.
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/groups/{group_id}/attendances", wrap(h.OpenAttendanceFromGroup))
}

// RegisterSLAAlertFeatureFlagHandlers mounts the ADR-0058 operator kill switch's admin endpoint:
// platform-wide, never tenant-scoped (same shape as RegisterPlatformReleaseHandlers), authority is
// IsPlatformOperator alone, checked inside the handler.
func (s *Server) RegisterSLAAlertFeatureFlagHandlers(dbPool *pgxpool.Pool, h *groupsadapters.SLAAlertFeatureFlagHandler) {
	if s.authenticator == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	userSession := tenancyadapters.UserSessionMiddleware(dbPool)
	wrap := func(fn http.HandlerFunc) http.Handler { return authnMiddleware(userSession(fn)) }
	const base = "/api/v1/platform/group-sla-alert"
	s.mux.Handle("GET "+base, wrap(h.Get))
	s.mux.Handle("PUT "+base, wrap(h.Set))
}

// RegisterContextIntelligenceV2FeatureFlagHandlers mounts the CONTEXT.2 operator kill switch's admin
// endpoint: platform-wide, never tenant-scoped (same shape as RegisterSLAAlertFeatureFlagHandlers),
// authority is IsPlatformOperator alone, checked inside the handler.
func (s *Server) RegisterContextIntelligenceV2FeatureFlagHandlers(dbPool *pgxpool.Pool, h *intelligenceadapters.ContextIntelligenceV2FeatureFlagHandler) {
	if s.authenticator == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	userSession := tenancyadapters.UserSessionMiddleware(dbPool)
	wrap := func(fn http.HandlerFunc) http.Handler { return authnMiddleware(userSession(fn)) }
	const base = "/api/v1/platform/context-intelligence-v2"
	s.mux.Handle("GET "+base, wrap(h.Get))
	s.mux.Handle("PUT "+base, wrap(h.Set))
}

// RegisterOperatorStatusHandlers mounts the admin console's own "am I a platform operator" probe
// (ADR-0038), independent of every other platform-wide feature's own flag — see
// hubadapters.OperatorStatusHandler's doc comment for why this must never be answered by a
// feature-specific endpoint (e.g. Update Manager's /platform/installation).
func (s *Server) RegisterOperatorStatusHandlers(dbPool *pgxpool.Pool, h *hubadapters.OperatorStatusHandler) {
	if s.authenticator == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	userSession := tenancyadapters.UserSessionMiddleware(dbPool)
	wrap := func(fn http.HandlerFunc) http.Handler { return authnMiddleware(userSession(fn)) }
	s.mux.Handle("GET /api/v1/platform/operator-status", wrap(h.Get))
}

// RegisterPlatformPeopleHandlers mounts the platform operator's "deactivate / reactivate a person on the whole platform" (ADR-0038). Like
// operator-status it depends on no other feature flag; anybody who is not an active platform operator gets the uniform 404.
// logins is nil when OMNIRA does not manage the Keycloak accounts (the answer then says sign_in=not_configured).
func (s *Server) RegisterPlatformPeopleHandlers(dbPool *pgxpool.Pool, logins *tenancyadapters.KeycloakLogins) {
	if s.authenticator == nil {
		return
	}
	var idp provisioning.SignInSwitch
	if logins != nil {
		idp = logins
	}
	h, err := hubadapters.NewPeopleHandler(dbPool, idp)
	if err != nil {
		log.Printf("platform people API disabled: %v", err)
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	userSession := tenancyadapters.UserSessionMiddleware(dbPool)
	wrap := func(fn http.HandlerFunc) http.Handler { return authnMiddleware(userSession(fn)) }
	s.mux.Handle("POST /api/v1/platform/people/deactivate", wrap(h.Deactivate))
	s.mux.Handle("POST /api/v1/platform/people/reactivate", wrap(h.Reactivate))
}

// RegisterGroupAIHandlers exposes the group copilot (ADR-0060): the AI opt-in of a group, its memory, the imports and the proposals. Authorization is the
// group.ai.* / group.import / group.memory.erase keys, checked by the handler on top of RLS. Registered only when the memory flag is on.
func (s *Server) RegisterGroupAIHandlers(dbPool *pgxpool.Pool, h *groupaiadapters.Handler) {
	if s.authenticator == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	authzSvc := tenancyapplication.NewAuthorizationService(
		tenancyadapters.NewPostgresMembershipRepository(dbPool),
		tenancyadapters.NewPostgresTenantRepository(dbPool),
	)
	tenantSession := tenancyadapters.AuthorizationMiddleware(dbPool, authzSvc)
	wrap := func(fn http.HandlerFunc) http.Handler { return authnMiddleware(tenantSession(fn)) }
	h.Routes(s.mux, wrap)
}

// RegisterCopilotHandlers exposes the agent's private assistant (OMNIRA Copilot). Authorization is ai.assist plus a conversation the person can see,
// checked by the handler on top of the tenant session and RLS. The routes are delegable under copilot.use, but a Hub agent is admitted only while
// copilotadapters.EnableDelegation is on (OMNIRA_COPILOT_DELEGATED_ENABLED, default off).
func (s *Server) RegisterCopilotHandlers(dbPool *pgxpool.Pool, h *copilotadapters.Handler) {
	if s.authenticator == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	authzSvc := tenancyapplication.NewAuthorizationService(
		tenancyadapters.NewPostgresMembershipRepository(dbPool),
		tenancyadapters.NewPostgresTenantRepository(dbPool),
	)
	tenantSession := tenancyadapters.AuthorizationMiddleware(dbPool, authzSvc)
	h.Routes(s.mux, func(fn http.HandlerFunc) http.Handler { return authnMiddleware(tenantSession(fn)) })
}

// RegisterRetentionHandlers exposes the per-tenant retention policy, its simulation, legal holds and the erasure of the assistant's derived memory. Gated on
// tenant.manage inside the handler; not delegable.
func (s *Server) RegisterRetentionHandlers(dbPool *pgxpool.Pool, h *retentionadapters.Handler) {
	if s.authenticator == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	authzSvc := tenancyapplication.NewAuthorizationService(
		tenancyadapters.NewPostgresMembershipRepository(dbPool),
		tenancyadapters.NewPostgresTenantRepository(dbPool),
	)
	tenantSession := tenancyadapters.AuthorizationMiddleware(dbPool, authzSvc)
	h.Routes(s.mux, func(fn http.HandlerFunc) http.Handler { return authnMiddleware(tenantSession(fn)) })
}

// RegisterAttendanceHandlers exposes finalizing an attendance and the contact's attendance history (ADR-0020) behind authn +
// the tenant session. Permissions (conversation.claim / conversation.manage) are checked by the service.
func (s *Server) RegisterAttendanceHandlers(dbPool *pgxpool.Pool, h *attendanceadapters.Handler) {
	if s.authenticator == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	authzSvc := tenancyapplication.NewAuthorizationService(
		tenancyadapters.NewPostgresMembershipRepository(dbPool),
		tenancyadapters.NewPostgresTenantRepository(dbPool),
	)
	tenantSession := tenancyadapters.AuthorizationMiddleware(dbPool, authzSvc)
	// ADR-0040 phase 08: the closing notice for the customer is queued inside the finalize transaction (member and Hub agent alike)
	memberNotice, agentNotice := ClosingNoticeSenders(dbPool)
	if svc := h.Service(); svc != nil {
		svc.WithClosingNotice(memberNotice, agentNotice)
	}
	// ADR-0040 phase 05b: a Hub agent finalizes through the Hub's write path (key conversation.finalize); members reach the handler as before.
	h.WithDelegatedFinalize(hubadapters.NewDelegatedWrites(dbPool).WithAttendance(h.Service()).Finalize)
	// ADR-0040 phase 07: the AI closing draft for a Hub agent needs ai.assist on the route and conversation.read proved by the handler
	h.WithDelegatedSuggest(func(ctx context.Context, tenantID, userID uuid.UUID) (bool, error) {
		return tenancyadapters.ActorHasPermission(ctx, platformdb.QuerierFromContext(ctx, dbPool), tenantID, userID, "conversation.read")
	}, 5) // 5 drafts a minute per person, like the AI summary
	h.Routes(s.mux, func(fn http.HandlerFunc) http.Handler { return authnMiddleware(tenantSession(fn)) })
}

// RegisterServiceContextHandlers exposes Service Context & Operations (ADR-0049): service sessions with a protocol, the company's catalogs, and (in later
// phases) cases, tasks and external records, behind authn + the tenant session. Only called when OMNIRA_SERVICE_CONTEXT_ENABLED is true; the permission of
// each operation (service.*) is asked by the service AND again by the database (row guards and policies of migration 000150).
func (s *Server) RegisterServiceContextHandlers(dbPool *pgxpool.Pool, h *servicectxadapters.Handler) {
	if s.authenticator == nil || h == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	authzSvc := tenancyapplication.NewAuthorizationService(
		tenancyadapters.NewPostgresMembershipRepository(dbPool),
		tenancyadapters.NewPostgresTenantRepository(dbPool),
	)
	tenantSession := tenancyadapters.AuthorizationMiddleware(dbPool, authzSvc)
	// ADR-0040: a Hub agent reaches a route only if it is marked with the key that opens it (tenancyadapters.Delegable); the data domain `service` (migration 000154)
	// answers the same question again in the database. Routes that change the company's configuration or ask the ERP for anything are not marked at all.
	h.Routes(s.mux, func(fn http.HandlerFunc) http.Handler { return authnMiddleware(tenantSession(fn)) }, tenancyadapters.Delegable)
}

// RegisterFlowHandlers exposes the Flow Builder control plane (ADR-0019) behind authn + the tenant session. It is only
// called when OMNIRA_FLOWS_ENABLED is true; per-route permissions (flow.*) are checked by the handler.
func (s *Server) RegisterFlowHandlers(dbPool *pgxpool.Pool, h *flowsadapters.Handler) {
	if s.authenticator == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	authzSvc := tenancyapplication.NewAuthorizationService(
		tenancyadapters.NewPostgresMembershipRepository(dbPool),
		tenancyadapters.NewPostgresTenantRepository(dbPool),
	)
	tenantSession := tenancyadapters.AuthorizationMiddleware(dbPool, authzSvc)
	h.Routes(s.mux, func(fn http.HandlerFunc) http.Handler { return authnMiddleware(tenantSession(fn)) })
}

// RegisterWahaConnectionHandlers exposes tenant-scoped WAHA connection/session
// management (admin-only via channel.manage), behind authn + tenant session.
func (s *Server) RegisterWahaConnectionHandlers(dbPool *pgxpool.Pool, h *channeladapters.ConnectionHandler) {
	if s.authenticator == nil || h == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	authzSvc := tenancyapplication.NewAuthorizationService(
		tenancyadapters.NewPostgresMembershipRepository(dbPool),
		tenancyadapters.NewPostgresTenantRepository(dbPool),
	)
	tenantSession := tenancyadapters.AuthorizationMiddleware(dbPool, authzSvc)
	base := "/api/v1/tenants/{tenant_id}/channels/waha/connections"
	wrap := func(fn http.HandlerFunc) http.Handler { return authnMiddleware(tenantSession(fn)) }
	whatsappOn := entitlements.NewChecker(dbPool).Require(entitlements.WhatsAppChannel) // ADR-0038: per-company switch
	s.mux.Handle("POST "+base, authnMiddleware(tenantSession(whatsappOn(http.HandlerFunc(h.Create)))))
	s.mux.Handle("GET "+base, wrap(h.List))
	s.mux.Handle("GET "+base+"/{connection_id}", wrap(h.Get))
	s.mux.Handle("POST "+base+"/{connection_id}/session/start", wrap(h.StartSession))
	s.mux.Handle("POST "+base+"/{connection_id}/session/stop", wrap(h.StopSession))
	s.mux.Handle("GET "+base+"/{connection_id}/qr", wrap(h.QR))
}

// RegisterChannelDirectory exposes the read-only list of the tenant's WhatsApp lines (the Inbox channel selector) to
// any member of the tenant; it carries no secret and no management data.
func (s *Server) RegisterChannelDirectory(dbPool *pgxpool.Pool, h *channeladapters.DirectoryHandler) {
	if s.authenticator == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	authzSvc := tenancyapplication.NewAuthorizationService(
		tenancyadapters.NewPostgresMembershipRepository(dbPool),
		tenancyadapters.NewPostgresTenantRepository(dbPool),
	)
	tenantSession := tenancyadapters.AuthorizationMiddleware(dbPool, authzSvc)
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/channels/lines", authnMiddleware(tenantSession(http.HandlerFunc(h.List))))
}

// RegisterChannelTemplates exposes syncing (channel.manage) and listing (any member) of WhatsApp Cloud API templates.
func (s *Server) RegisterChannelTemplates(dbPool *pgxpool.Pool, h *channeladapters.TemplatesHandler) {
	if s.authenticator == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	authzSvc := tenancyapplication.NewAuthorizationService(
		tenancyadapters.NewPostgresMembershipRepository(dbPool),
		tenancyadapters.NewPostgresTenantRepository(dbPool),
	)
	tenantSession := tenancyadapters.AuthorizationMiddleware(dbPool, authzSvc)
	s.mux.Handle("POST /api/v1/tenants/{tenant_id}/channels/connections/{connection_id}/templates/sync", authnMiddleware(tenantSession(http.HandlerFunc(h.Sync))))
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/channels/lines/{connection_id}/templates", authnMiddleware(tenantSession(http.HandlerFunc(h.List))))
}

// RegisterChannelManagementHandlers exposes the provider-neutral catalog and
// connection routes introduced in I0. Provider-specific paths remain aliases.
func (s *Server) RegisterChannelManagementHandlers(dbPool *pgxpool.Pool, h *channeladapters.ManagementHandler, hubManaged bool) {
	if s.authenticator == nil || h == nil {
		return
	}
	authnMiddleware := authn.WebMiddleware(s.authenticator, s.sessionStore)
	authzSvc := tenancyapplication.NewAuthorizationService(
		tenancyadapters.NewPostgresMembershipRepository(dbPool),
		tenancyadapters.NewPostgresTenantRepository(dbPool),
	)
	tenantSession := tenancyadapters.AuthorizationMiddleware(dbPool, authzSvc)
	base := "/api/v1/tenants/{tenant_id}/channels/connections"
	wrap := func(fn http.HandlerFunc) http.Handler { return authnMiddleware(tenantSession(fn)) }
	s.mux.Handle("GET /api/v1/tenants/{tenant_id}/channels/providers", wrap(h.Providers))
	s.mux.Handle("POST "+base, wrap(h.Create))
	s.mux.Handle("GET "+base, wrap(h.List))
	s.mux.Handle("GET "+base+"/{connection_id}", wrap(h.Get))
	s.mux.Handle("POST "+base+"/{connection_id}/test", wrap(h.TestConnection))
	s.mux.Handle("POST "+base+"/{connection_id}/session/start", wrap(h.StartSession))
	s.mux.Handle("POST "+base+"/{connection_id}/session/stop", wrap(h.StopSession))
	s.mux.Handle("GET "+base+"/{connection_id}/qr", wrap(h.QR))
	s.mux.Handle("DELETE "+base+"/{connection_id}", wrap(h.Remove))
	s.mux.Handle("PATCH "+base+"/{connection_id}", wrap(h.Rename))
	if hubManaged {
		// ADR-0038 phase 3: the SAME handlers, reached by a Hub person the contract delegates channel/integration management to.
		// The middleware proves hub -> contract -> role/grant and builds a `hub_manage` context; each permission is then asked of the
		// database again (scope channels / integrations) and the row-level policies of migration 103 are the second barrier.
		hubBase := "/api/v1/hubs/{hub_id}/instances/{tenant_id}/channels/connections"
		manage := hubadapters.ManageSession(dbPool)
		hubWrap := func(fn http.HandlerFunc) http.Handler { return authnMiddleware(manage(fn)) }
		s.mux.Handle("GET /api/v1/hubs/{hub_id}/instances/{tenant_id}/channels/providers", hubWrap(h.Providers))
		s.mux.Handle("POST "+hubBase, hubWrap(h.Create))
		s.mux.Handle("GET "+hubBase, hubWrap(h.List))
		s.mux.Handle("GET "+hubBase+"/{connection_id}", hubWrap(h.Get))
		s.mux.Handle("POST "+hubBase+"/{connection_id}/test", hubWrap(h.TestConnection))
		s.mux.Handle("POST "+hubBase+"/{connection_id}/session/start", hubWrap(h.StartSession))
		s.mux.Handle("POST "+hubBase+"/{connection_id}/session/stop", hubWrap(h.StopSession))
		s.mux.Handle("GET "+hubBase+"/{connection_id}/qr", hubWrap(h.QR))
		s.mux.Handle("DELETE "+hubBase+"/{connection_id}", hubWrap(h.Remove))
		s.mux.Handle("PATCH "+hubBase+"/{connection_id}", hubWrap(h.Rename))
	}
}

// RegisterWahaWebhook exposes only the connection-scoped WAHA callback.
// Authentication happens inside the handler using the per-connection HMAC
// credential; this route never accepts a tenant_id claim.
func (s *Server) RegisterWahaWebhook(handler http.Handler) {
	if handler == nil {
		return
	}
	s.mux.Handle("POST /webhooks/v1/whatsapp/waha/{connection_token}", handler)
}

// RegisterMetaWebhook exposes Meta Cloud WhatsApp webhook (verification + inbound).
// D3.2: Webhook is tenant-safe — resolution via phone_number_id, never payload tenant_id.
func (s *Server) RegisterMetaWebhook(handler http.Handler) {
	if handler == nil {
		return
	}
	s.mux.Handle("GET /webhooks/v1/whatsapp/meta", handler)
	s.mux.Handle("POST /webhooks/v1/whatsapp/meta", handler)
}

func (s *Server) ListenAndServe(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.addr)
	if err != nil {
		return err
	}
	s.ln = ln

	go func() {
		<-ctx.Done()
		s.Shutdown()
	}()

	return s.srv.Serve(ln)
}

func (s *Server) Shutdown() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if !s.closedOnce {
		s.closedOnce = true
		close(s.closed)
	}
	return s.srv.Shutdown(ctx)
}

func (s *Server) Done() <-chan struct{} {
	return s.closed
}

// sessionStreamAuthorizer authorizes a user for a tenant in a short transaction (SET LOCAL
// app.current_user_id), used by the long-lived SSE endpoints.
type sessionStreamAuthorizer struct {
	pool  *pgxpool.Pool
	authz *tenancyapplication.AuthorizationService
}

func (a sessionStreamAuthorizer) Authorize(ctx context.Context, userID, tenantID uuid.UUID) (*tenancydomain.TenantContext, error) {
	var tc *tenancydomain.TenantContext
	err := platformdb.WithTenantSession(ctx, a.pool, userID, false, func(scoped context.Context) error {
		var authErr error
		tc, authErr = a.authz.AuthorizeAccessToTenant(scoped, tenantID, userID)
		return authErr
	})
	return tc, err
}

// AuthorizeServing / ConversationVisibleServing: the delegated face of the stream authorizer (ADR-0040 phase 05).
func (a sessionStreamAuthorizer) AuthorizeServing(ctx context.Context, userID, tenantID, hubID uuid.UUID, keys []string) (*tenancydomain.TenantContext, error) {
	return tenancyadapters.AuthorizeServing(ctx, a.pool, userID, tenantID, hubID, keys)
}

func (a sessionStreamAuthorizer) ConversationVisibleServing(ctx context.Context, userID, tenantID, hubID, conversationID uuid.UUID) (bool, error) {
	return tenancyadapters.ServingConversationVisible(ctx, a.pool, userID, tenantID, hubID, conversationID)
}

// GroupsReadableServing: the delegated face of GroupsReadable (ADR-0062 G4).
func (a sessionStreamAuthorizer) GroupsReadableServing(ctx context.Context, userID, tenantID, hubID uuid.UUID) (bool, error) {
	return tenancyadapters.ServingGroupsReadable(ctx, a.pool, userID, tenantID, hubID)
}

func (a sessionStreamAuthorizer) ScopeUnrestricted(ctx context.Context, userID, tenantID, hubID uuid.UUID) (bool, error) {
	return tenancyadapters.ServingScopeUnrestricted(ctx, a.pool, userID, tenantID, hubID)
}

// ConversationVisible reports whether the conversation exists in the tenant for the user (RLS applies).
func (a sessionStreamAuthorizer) ConversationVisible(ctx context.Context, userID, tenantID, conversationID uuid.UUID) (bool, error) {
	var visible bool
	err := platformdb.WithTenantSession(ctx, a.pool, userID, false, func(scoped context.Context) error {
		return platformdb.QuerierFromContext(scoped, a.pool).QueryRow(scoped,
			// a conversation of a contact declared internal is visible only with conversation.read_internal (ADR-0018 addendum)
			`SELECT EXISTS(SELECT 1 FROM conversations cv WHERE cv.tenant_id=$1 AND cv.id=$2
			   AND (NOT EXISTS (SELECT 1 FROM contacts co WHERE co.tenant_id=cv.tenant_id AND co.id=cv.contact_id AND co.kind='internal')
			        OR actor_has_permission($1, $3, 'conversation.read_internal'))
			   AND conversation_in_sector_scope($1, $3, cv.id))`, tenantID, conversationID, userID).Scan(&visible) // ADR-0043 S3: the sector scope, same decision as the routes
	})
	return visible, err
}

// GroupsReadable: may this person read WhatsApp group conversations in the tenant (ADR-0062)? The same database rule as the RLS guard on group conversations.
func (a sessionStreamAuthorizer) GroupsReadable(ctx context.Context, userID, tenantID uuid.UUID) (bool, error) {
	var readable bool
	err := platformdb.WithTenantSession(ctx, a.pool, userID, false, func(scoped context.Context) error {
		return platformdb.QuerierFromContext(scoped, a.pool).QueryRow(scoped, `SELECT group_conversation_readable($1)`, tenantID).Scan(&readable)
	})
	return readable, err
}

// SectorRestricted: does the company's sector scope narrow what this person may be told about (ADR-0043 S3)? Same SQL decision as the routes and the lists.
func (a sessionStreamAuthorizer) SectorRestricted(ctx context.Context, userID, tenantID uuid.UUID) (bool, error) {
	var restricted bool
	err := platformdb.WithTenantSession(ctx, a.pool, userID, false, func(scoped context.Context) error {
		return platformdb.QuerierFromContext(scoped, a.pool).QueryRow(scoped, `SELECT sector_scope_restricts($1, $2)`, tenantID, userID).Scan(&restricted)
	})
	return restricted, err
}

// streamCredentialRecheck adapts the optional session checker to the SSE options (nil when none is installed).
func (s *Server) streamCredentialRecheck() func(context.Context, *authn.Principal) error {
	if s.sessionChecker == nil {
		return nil
	}
	return s.sessionChecker.StillValid
}
