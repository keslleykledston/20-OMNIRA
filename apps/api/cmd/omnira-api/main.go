package main

import (
	"context"
	"errors"
	"flag"
	"github.com/omnira/omnira/internal/aiusage"
	aiusageadapters "github.com/omnira/omnira/internal/aiusage/adapters"
	metachannel "github.com/omnira/omnira/internal/channels/meta"
	ports "github.com/omnira/omnira/internal/channels/ports"
	externaladapters "github.com/omnira/omnira/internal/external/adapters"
	mediaadapters "github.com/omnira/omnira/internal/media/adapters"
	mediaports "github.com/omnira/omnira/internal/media/ports"
	toolconnectors "github.com/omnira/omnira/internal/tool/connectors"
	"log"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	accountsadapters "github.com/omnira/omnira/internal/accounts/adapters"
	aiports "github.com/omnira/omnira/internal/ai/ports"
	"github.com/omnira/omnira/internal/aiusage/platformai"
	attendanceadapters "github.com/omnira/omnira/internal/attendance/adapters"
	attendanceapplication "github.com/omnira/omnira/internal/attendance/application"
	attendancedomain "github.com/omnira/omnira/internal/attendance/domain"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	channelcrypto "github.com/omnira/omnira/internal/channels/adapters/crypto"
	"github.com/omnira/omnira/internal/channels/adapters/waha"
	channelapplication "github.com/omnira/omnira/internal/channels/application"
	communitiesadapters "github.com/omnira/omnira/internal/communities/adapters"
	communitiesapp "github.com/omnira/omnira/internal/communities/application"
	copilotadapters "github.com/omnira/omnira/internal/copilot/adapters"
	copilotapp "github.com/omnira/omnira/internal/copilot/application"
	crmevidenceadapters "github.com/omnira/omnira/internal/crmevidence/adapters"
	"github.com/omnira/omnira/internal/entitlements"
	flowsadapters "github.com/omnira/omnira/internal/flows/adapters"
	flowsapplication "github.com/omnira/omnira/internal/flows/application"
	flowstemplates "github.com/omnira/omnira/internal/flows/templates"
	groupaiadapters "github.com/omnira/omnira/internal/groupai/adapters"
	groupaiapp "github.com/omnira/omnira/internal/groupai/application"
	groupsadapters "github.com/omnira/omnira/internal/groups/adapters"
	hubaccess "github.com/omnira/omnira/internal/hub/access"
	hubadapters "github.com/omnira/omnira/internal/hub/adapters"
	identityadapters "github.com/omnira/omnira/internal/identity/adapters"
	identityapp "github.com/omnira/omnira/internal/identity/application"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	inboxapplication "github.com/omnira/omnira/internal/inbox/application"
	intelligenceadapters "github.com/omnira/omnira/internal/intelligence/adapters"
	intelligenceapp "github.com/omnira/omnira/internal/intelligence/application"
	intelligencedomain "github.com/omnira/omnira/internal/intelligence/domain"
	"github.com/omnira/omnira/internal/platform/authn"
	"github.com/omnira/omnira/internal/platform/config"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/platform/httpserver"
	"github.com/omnira/omnira/internal/platformrelease/updatemgr"
	retentionadapters "github.com/omnira/omnira/internal/retention/adapters"
	retentionapp "github.com/omnira/omnira/internal/retention/application"
	servicectxadapters "github.com/omnira/omnira/internal/servicectx/adapters"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
	"github.com/redis/go-redis/v9"
)

func main() {
	checkConfig := flag.Bool("check-config", false, "validate the configuration from the environment and exit (0 = would start); connects to nothing")
	checkDB := flag.Bool("check-db", false, "validate the configuration, connect with OMNIRA_DATABASE_URL and refuse a superuser/BYPASSRLS role, then exit (deploy preflight)")
	flag.Parse()

	cfg := config.Load()
	if err := cfg.Validate(); err != nil {
		log.Fatalf("config error: %v", err)
	}
	if *checkConfig {
		log.Printf("config OK: OMNIRA_ENV=%s OMNIRA_AUTH_MODE=%s", cfg.Env, cfg.AuthMode)
		return
	}
	if *checkDB {
		// fail closed, and OMNIRA_ALLOW_PRIVILEGED_DB does not apply here: the preflight answers "is this the application role?"
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
		if err == nil {
			err = platformdb.RequireUnprivilegedRole(ctx, pool)
			pool.Close()
		}
		cancel()
		if err != nil {
			log.Fatalf("database role check failed: %v", err)
		}
		log.Printf("database role OK: not superuser, no BYPASSRLS (OMNIRA_ENV=%s)", cfg.Env)
		return
	}
	// Where a tenant's CRM token may be sent (K3G-CRM-INTEGRATION.md §4.5): https to a public address, or a private CIDR the operator released for
	// that tenant in OMNIRA_CRM_PRIVATE_ALLOW ("<tenant>=<cidr>,..."). OMNIRA_CRM_ALLOW_HTTP=true is for development only (refused in staging/production).
	crmNet, err := toolconnectors.NewCRMNet(cfg.Env, cfg.CRMAllowHTTP, cfg.CRMPrivateAllow)
	if err != nil {
		log.Fatalf("config error: %v", err)
	}

	// Database
	dbPool, err := pgxpool.New(context.Background(), cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("failed to connect to database: %v", err)
	}
	defer dbPool.Close()

	if err := platformdb.RequireUnprivilegedRole(context.Background(), dbPool); err != nil {
		if !cfg.AllowPrivilegedDB {
			log.Fatalf("refusing to start: %v (set OMNIRA_ALLOW_PRIVILEGED_DB=true only for a deliberate, non-production exception)", err)
		}
		log.Printf("WARNING: %v -- RLS is NOT enforced for this process", err)
	}
	if _, err := platformdb.CheckSessionContext(context.Background(), dbPool, cfg.SessionCtxRequireEnforce); err != nil {
		log.Fatalf("refusing to start: %v", err)
	}

	// NATS (optional for API)
	var nc *nats.Conn
	if cfg.NatsURL != "" {
		nc, err = nats.Connect(cfg.NatsURL)
		if err != nil {
			log.Printf("warning: failed to connect to NATS: %v\n", err)
		}
		if nc != nil {
			defer nc.Close()
		}
	}

	srv := httpserver.New(cfg.HTTPAddr)
	// ADR-0018 switches (classification, accounts, verified internal identities, conversation kind): read once.
	identityFlags := identityapp.FlagsFromEnv(nil)
	// Flow Builder (ADR-0019): nil unless OMNIRA_FLOWS_ENABLED=true, in which case ingestion lets a published flow take new
	// conversations. A nil gate leaves the inbound pipeline exactly as it was.
	var flowGate *flowsadapters.Gate
	if cfg.FlowsEnabled {
		flowGate = flowsadapters.NewGate(dbPool, flowsadapters.NewPostgresFlowRepository(dbPool))
	}
	srv.SetupHealth(dbPool, nc)
	// Platform AI budget guard (simp/ai-cost): every call to the platform's AI key reserves budget first; limits and prices are set in
	// the admin console / Settings. Built here so the summary endpoint, the intelligence routes and the group copilot share it.
	aiCounters := aiusage.NewCounters()
	aiGuard := aiusage.NewGuard(aiusageadapters.NewPostgresBudget(dbPool).WithRequireBudget(cfg.AIRequireBudget), aiCounters)
	srv.SetAIGuard(aiGuard, aiCounters.Render)

	// Valkey (presence, IAM4.2-A): optional at boot like NATS above — a
	// heartbeat fails closed (503) rather than the API refusing to start.
	if cfg.ValkeyURL != "" {
		opts, valkeyErr := redis.ParseURL(cfg.ValkeyURL)
		if valkeyErr != nil {
			log.Printf("warning: invalid OMNIRA_VALKEY_URL: %v\n", valkeyErr)
		} else {
			valkeyClient := redis.NewClient(opts)
			defer valkeyClient.Close()
			if pingErr := valkeyClient.Ping(context.Background()).Err(); pingErr != nil {
				log.Printf("warning: failed to connect to Valkey: %v\n", pingErr)
			}
			srv.SetupPresence(valkeyClient)
		}
	}
	tenancyadapters.EnableDelegatedServing(cfg.HubServeEnabled) // ADR-0040 phase 02; off by default
	srv.ConfigureRateLimits(cfg.RateLimitUserPerMin, cfg.RateLimitTenantPerMin)
	srv.SetupRateLimiting()
	srv.SetupRequestMeta() // outermost: request id on every response, opt-in error envelope (see httpserver/requestmeta.go)
	srv.RegisterHealthHandlers()
	// omnira_session sempre carrega um session id opaco (auth_sessions),
	// nunca um JWT/ID Token — dev e OIDC usam o mesmo SessionStore.
	// a state-changing request authenticated by the session cookie must come from this application (defense in depth next to SameSite=Lax; see authn/origin.go)
	if cfg.OriginCheck {
		authn.EnableOriginCheck(append([]string{cfg.AuthRedirectURL, cfg.WebBaseURL}, cfg.AllowedOrigins...)...)
		log.Printf("origin check: cookie-authenticated writes must come from this application")
	}
	// The browser session ends after OMNIRA_SESSION_IDLE_TIMEOUT without use and never after OMNIRA_SESSION_MAX_LIFETIME from sign-in.
	sessionIdle, sessionMax := time.Duration(cfg.SessionIdleTimeout)*time.Second, time.Duration(cfg.SessionMaxLifetime)*time.Second
	sessionStore := authn.NewPostgresSessionStore(dbPool).WithLifetime(sessionIdle, sessionMax)
	// ADR-0046: with real sign-in, invitations create (or refresh) the invitee's Keycloak account so the e-mailed password works.
	// The same adapter puts administrators in the two-step group (OMNIRA_AUTH_ADMIN_MFA, docs/ops/KEYCLOAK-2FA.md).
	var invitationLogins *tenancyadapters.KeycloakLogins
	// config.Validate already refused to boot an incomplete setup; the realm check is the last guard before the adapter exists.
	if cfg.InviteProvisionLogin {
		realm := tenancyadapters.RealmFromIssuer(cfg.AuthIssuer)
		if realm == "" {
			log.Fatalf("invitations: OMNIRA_INVITE_PROVISION_LOGIN=true but no realm in OMNIRA_AUTH_ISSUER")
		}
		invitationLogins = tenancyadapters.NewKeycloakLogins(cfg.KeycloakAdminURL, realm, cfg.KeycloakProvisionerClientID, cfg.KeycloakProvisionerSecret)
		log.Printf("invitations: sign-in accounts are prepared at Keycloak realm %s by client %s", realm, cfg.KeycloakProvisionerClientID)
	}
	if cfg.AuthMode == "oidc" {
		resolver := authn.NewPostgresIdentityResolver(dbPool)
		if cfg.HubAPIEnabled && cfg.HubAccessAPIEnabled {
			// ADR-0039 §3.10: a Hub administrator may have authorized this person's e-mail before the account existed;
			// it takes effect at their first verified sign-in. A failure here never blocks the sign-in.
			if accessSvc, accessErr := hubaccess.New(dbPool); accessErr != nil {
				log.Printf("hub access: authorizations by e-mail are disabled: %v", accessErr)
			} else {
				resolver.WithAfterProvision(func(ctx context.Context, userID uuid.UUID) {
					// bounded: a sign-in never waits long for this (it is one short transaction)
					ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
					defer cancel()
					if n, err := accessSvc.ApplyPreauthorizations(ctx, userID); err != nil {
						log.Printf("hub access: applying the authorizations waiting for a new sign-in: %v", err)
					} else if n > 0 {
						log.Printf("hub access: %d authorization(s) took effect at sign-in", n)
					}
				})
			}
		}
		oidcAuth, discovery, oidcErr := authn.NewOIDCAuthenticator(context.Background(), cfg.AuthIssuer, cfg.AuthAudience, nil, resolver)
		if oidcErr != nil {
			log.Fatalf("OIDC configuration error: %v", oidcErr)
		}
		// Two-step verification for administrators (docs/ops/KEYCLOAK-2FA.md): ONE rule on every door - browser callback, Bearer token,
		// app login, each use and refresh of an app session. config.Validate guarantees the provisioner (invitationLogins) for sync/enforce.
		mfaMode, mfaErr := authn.ParseAdminMFAMode(cfg.AuthAdminMFA)
		if mfaErr != nil {
			log.Fatalf("OIDC configuration error: %v", mfaErr)
		}
		if mfaMode != authn.AdminMFAOff {
			oidcAuth.WithAdminMFA(mfaMode, resolver)
		}
		if warn := authn.ReportAdminMFAMode(cfg.Env, mfaMode); warn != "" {
			log.Print(warn)
		}
		var apiAuthenticator authn.Authenticator = oidcAuth
		var mobile *authn.MobileHandler
		var devices authn.DeviceStore
		if cfg.MobileAuthEnabled {
			// ADR-0022: native apps are a second OIDC client (own audience, public, Code+PKCE); the app gets an opaque, revocable device session.
			devices = authn.NewPostgresDeviceStore(dbPool)
			mobileAuth, _, mobileErr := authn.NewOIDCAuthenticator(context.Background(), cfg.AuthIssuer, cfg.MobileClientID, nil, resolver)
			if mobileErr != nil {
				log.Fatalf("OIDC (mobile) configuration error: %v", mobileErr)
			}
			mobile = authn.NewMobileHandler(mobileAuth, discovery, resolver, devices, cfg.AuthIssuer,
				authn.MobileConfig{ClientID: cfg.MobileClientID, RedirectURIs: cfg.MobileRedirectURIs})
			deviceAuth := authn.NewDeviceAuthenticator(oidcAuth, devices)
			if mfaMode != authn.AdminMFAOff {
				mobile.WithAdminMFA(mfaMode, resolver, invitationLogins)
				deviceAuth.WithAdminMFA(mfaMode, resolver)
			}
			apiAuthenticator = deviceAuth
			log.Printf("Native app credentials enabled (client %s, %d redirect URI(s))", cfg.MobileClientID, len(cfg.MobileRedirectURIs))
		}
		oidcHandler := authn.NewOIDCHandler(oidcAuth, discovery, resolver, sessionStore, cfg.AuthIssuer,
			cfg.AuthClientID, cfg.AuthClientSecret, cfg.AuthRedirectURL, cfg.AuthPostLoginURL, cfg.AuthCookieSecure).WithSessionLifetime(sessionIdle, sessionMax)
		if mfaMode != authn.AdminMFAOff {
			oidcHandler.WithAdminMFA(mfaMode, resolver, invitationLogins)
			log.Printf("admin two-step verification: %s (Keycloak group omnira-mfa-required)", mfaMode)
		}
		srv.RegisterOIDCAuthHandlers(apiAuthenticator, sessionStore, oidcHandler)
		srv.SetSessionChecker(authn.NewSessionChecker(sessionStore, devices).WithAdminMFA(mfaMode, resolver))
		if mobile != nil {
			srv.RegisterMobileAuthHandlers(mobile)
		}
	} else {
		srv.RegisterAuthHandlers(dbPool, cfg.DevAuthActive(), sessionStore, cfg.SessionIdleTimeout, cfg.AuthCookieSecure)
		srv.SetSessionChecker(authn.NewSessionChecker(sessionStore, nil))
		if warn := authn.ReportAdminMFAMode(cfg.Env, authn.AdminMFAOff); warn != "" {
			log.Print(warn) // production always runs oidc (config.Validate); kept so the metric exists in every mode
		}
	}
	// Convites por e-mail: com OMNIRA_SMTP_HOST há um sender SMTP real; sem ele a capability
	// de entrega é só o dev auth (o admin copia o link). Ver InvitationsHandler.deliveryAvailable.
	var invitationSender tenancyadapters.InvitationSender
	if cfg.SMTPHost != "" {
		smtpSender, smtpErr := tenancyadapters.NewSMTPInvitationSender(tenancyadapters.SMTPConfig{
			Host: cfg.SMTPHost, Port: cfg.SMTPPort, Username: cfg.SMTPUsername, Password: cfg.SMTPPassword,
			From: cfg.SMTPFrom, ReplyTo: cfg.SMTPReplyTo, TLSMode: cfg.SMTPTLS,
		})
		if smtpErr != nil {
			log.Fatalf("SMTP configuration error: %v", smtpErr)
		}
		invitationSender = smtpSender
	}
	invitationDeliveryAvailable := cfg.DevAuthActive() || invitationSender != nil
	srv.RegisterTenancyHandlers(dbPool, invitationDeliveryAvailable)
	if cfg.MobileAuthEnabled {
		srv.RegisterDeviceAdminHandlers(dbPool, tenancyadapters.NewDeviceAdminHandler(dbPool, authn.NewPostgresDeviceStore(dbPool), auditadapters.NewPostgresAuditEventRepository(dbPool)))
	}
	srv.RegisterPresenceHandlers(dbPool)
	srv.RegisterInvitationHandlers(dbPool, cfg.DevAuthActive(), cfg.WebBaseURL, invitationSender, invitationLogins)
	// ADR-0038: a platform operator deactivates / reactivates a person on the whole platform (with the Keycloak account when OMNIRA manages it)
	srv.RegisterPlatformPeopleHandlers(dbPool, invitationLogins)
	crmHandler := srv.RegisterInboxHandlers(dbPool, cfg)
	if cfg.WorkspaceOpsEnabled {
		srv.RegisterWorkspaceHandlers(dbPool)
	}
	if cfg.HubAPIEnabled {
		srv.RegisterHubHandlers(dbPool, cfg.HubAdminAPIEnabled, cfg.HubAccessAPIEnabled, cfg.GroupOrganizerAPIEnabled, cfg.HubLegacyInboxEnabled)
	}
	// F6 (ADR-0054 §2.1): Update Manager API. holder "omnira-api" distingue este processo do
	// daemon no lock do ledger local (nunca retido entre chamadas — ver updatemgr.Service.writeLedgerRun).
	var updateMgrSvc *updatemgr.Service
	if cfg.PlatformReleaseAPIEnabled {
		if cfg.PlatformReleaseInstallationID == "" {
			log.Printf("platform release API: OMNIRA_PLATFORM_RELEASE_API_ENABLED=true mas OMNIRA_AGENT_INSTALLATION_ID está vazio — rotas não montadas")
		} else {
			updateMgrSvc = updatemgr.New(dbPool, cfg.PlatformReleaseLedgerPath, cfg.PlatformReleaseInstallationID, "omnira-api", cfg.PlatformReleaseLease)
			srv.RegisterPlatformReleaseHandlers(dbPool, true, updateMgrSvc)
		}
	}
	// ADR-0048: the external (CRM) API and its administration. Off by default; the features reported by /external/me say what this build serves.
	var externalMedia mediaports.MediaReader // the same cleared-files-only reader the workspace uses (ADR-0016); without a media directory the media route answers 404
	if cfg.MediaDir != "" {
		if store, err := mediaadapters.OpenFileStore(cfg.MediaDir); err == nil {
			externalMedia = mediaadapters.NewReader(dbPool, store)
		} else {
			log.Printf("external API: media store unavailable, media downloads disabled: %v", err)
		}
	}
	var externalSealer externaladapters.Sealer // the signing secrets of webhook subscriptions are sealed with the platform key (ADR-0009)
	if sealer, serr := channelcrypto.NewAESGCM(cfg.CredentialsKey); serr == nil {
		externalSealer = sealer
	} else if cfg.HeadlessEnabled {
		log.Printf("external API: the webhook administration is off, the credentials key is unusable: %v", serr)
	}
	srv.RegisterExternalHandlers(dbPool, cfg.HeadlessEnabled, httpserver.ExternalOptions{
		Features: externaladapters.Features{Read: true, Events: true, Write: cfg.HeadlessWriteEnabled}, Media: externalMedia, Sealer: externalSealer, RetentionDays: cfg.HeadlessEventRetentionDays})
	providerRegistry := channelapplication.NewMapProviderRegistry()
	permissions := channeladapters.NewPostgresPermissionChecker(dbPool)
	management := channelapplication.NewConnectionManagementService(providerRegistry, permissions).
		WithEntitlements(entitlements.NewChecker(dbPool).Gate) // ADR-0038: per-company switches
	metaDescriptor := metachannel.Descriptor(cfg.MetaEnabled, "A integração com o WhatsApp oficial (Meta) não está habilitada neste ambiente.")
	if err := providerRegistry.RegisterDescriptor(metaDescriptor, nil); err != nil {
		log.Fatalf("Meta provider descriptor error: %v", err)
	}
	// Sistemas de retaguarda (CRM/ERP) aparecem na mesma aba de Integrações.
	// Guardam credencial cifrada por tenant e não têm sessão nem pareamento.
	erpCipher, erpCipherErr := channelcrypto.NewAESGCM(cfg.CredentialsKey)
	if erpCipherErr != nil {
		log.Fatalf("ERP credential cipher error: %v", erpCipherErr)
	}
	erpCredentials := channeladapters.NewPostgresCredentialStore(dbPool, erpCipher)
	erpConnections := channeladapters.NewPostgresChannelConnectionRepository(dbPool)
	erpAudit := channeladapters.NewChannelAuditRecorder(auditadapters.NewPostgresAuditEventRepository(dbPool))
	if cfg.MetaEnabled {
		metaClient, metaErr := metachannel.NewClient("", "", nil)
		if metaErr != nil {
			log.Fatalf("Meta client config error: %v", metaErr)
		}
		metaProvider, metaProviderErr := metachannel.NewProvider(metaClient, erpCredentials)
		if metaProviderErr != nil {
			log.Fatalf("Meta provider config error: %v", metaProviderErr)
		}
		srv.RegisterChannelTemplates(dbPool, channeladapters.NewTemplatesHandler(dbPool, erpConnections, metaProvider, permissions))
		management.Register(metaDescriptor.ID, channelapplication.NewMetaConnectionService(
			metaDescriptor, erpConnections, erpCredentials, permissions, erpAudit, metachannel.NewAccountProbe(metaClient), cfg.WebBaseURL))
	}
	erpProviders := []struct {
		descriptor ports.ProviderDescriptor
		probe      channelapplication.CredentialProbe
	}{
		{toolconnectors.K3GCRMDescriptor(true, ""), toolconnectors.K3GCRMProbe{Net: crmNet}},
		// IXC: the connector exists but no action uses it yet (inbox/adapters/crm_handlers.go) and it was never validated against a
		// real IXC. Listed as unavailable so nobody configures an integration that does nothing; existing connections are untouched.
		{toolconnectors.IXCDescriptor(false, "Ainda não disponível: a integração com o IXC não foi validada e nenhuma ação a usa."), toolconnectors.IXCProbe{}},
	}
	for _, erp := range erpProviders {
		if err := providerRegistry.RegisterDescriptor(erp.descriptor, nil); err != nil {
			log.Fatalf("ERP descriptor error (%s): %v", erp.descriptor.ID, err)
		}
		svc := channelapplication.NewERPConnectionService(
			erp.descriptor, erpConnections, erpCredentials, permissions, erpAudit, erp.probe,
		)
		if erp.descriptor.ID == "k3g_crm" { // the K3G CRM token only goes where the network policy allows (K3G-CRM-INTEGRATION.md §4.5)
			svc.WithBaseURLPolicy(func(tenant uuid.UUID, baseURL string) error { return crmNet.ValidateBaseURL(tenant.String(), baseURL) })
		}
		management.Register(erp.descriptor.ID, svc)
	}
	wahaReason := ""
	if !cfg.WahaEnabled {
		wahaReason = "WAHA está desabilitado na configuração do servidor."
	}

	// ADR-0015: the directory only exists when WAHA is enabled; without it the group APIs still serve
	// what is stored and report "no WhatsApp connection" for the picker.
	var groupDirectory groupsadapters.Directory
	if cfg.WahaEnabled {
		cipher, cipherErr := channelcrypto.NewAESGCM(cfg.CredentialsKey)
		if cipherErr != nil {
			log.Fatalf("WAHA credential cipher error: %v", cipherErr)
		}
		credentialStore := channeladapters.NewPostgresCredentialStore(dbPool, cipher)
		connectionRepo := channeladapters.NewPostgresChannelConnectionRepository(dbPool)
		eventStore := channeladapters.NewPostgresWebhookEventStore(dbPool)
		client, clientErr := waha.NewClient(cfg.WahaBaseURL, cfg.WahaAPIKey, nil)
		if clientErr != nil {
			log.Fatalf("WAHA client config error: %v", clientErr)
		}
		provider, providerErr := waha.NewProvider(client, credentialStore)
		if providerErr != nil {
			log.Fatalf("WAHA provider config error: %v", providerErr)
		}
		if err := providerRegistry.RegisterDescriptor(waha.Descriptor(true, ""), provider); err != nil {
			log.Fatalf("WAHA provider descriptor error: %v", err)
		}
		resolver := channeladapters.NewWahaWebhookConnectionResolver(dbPool, connectionRepo)
		inboundStore := inboxadapters.NewPostgresInboundStore(dbPool).WithConversationKind(identityFlags.ConversationKindEnabled)
		inboundService := inboxapplication.NewInboundService(inboundStore, inboundStore, inboundStore, inboxadapters.TicketStore{PostgresInboundStore: inboundStore}, inboundStore).
			WithParticipants(inboxadapters.NewPostgresParticipantRecorder(dbPool)).
			// ADR-0018: only VERIFIED internal identities make a sender "staff" (nothing matches until one is verified).
			WithIdentity(identityadapters.NewSenderResolver(dbPool, identityFlags.InternalChannelIdentityEnabled), inboundStore)
		if flowGate != nil {
			inboundService.WithFlows(flowGate)
		}

		intake := inboxadapters.NewWebhookIntake(dbPool, eventStore, inboundService)
		srv.RegisterWahaWebhook(waha.NewWebhookHandler(provider, resolver, eventStore).
			UseSession(func(ctx context.Context, tenantID uuid.UUID, fn func(context.Context) error) error {
				return platformdb.WithSystemTenantSession(ctx, dbPool, tenantID, fn)
			}).
			UseIntake(intake).
			UseGroups(groupsadapters.NewIntake(dbPool, eventStore).WithMaxBytes(groupsMaxBytes()).WithConversations(cfg.GroupConversationsEnabled)))
		groupDirectory = groupsadapters.NewWahaDirectory(connectionRepo, provider)
		wahaConnections := channelapplication.NewWahaConnectionService(
			connectionRepo, credentialStore, waha.NewSessionController(provider),
			permissions,
			channeladapters.NewChannelAuditRecorder(auditadapters.NewPostgresAuditEventRepository(dbPool)),
			cfg.PublicBaseURL,
		)
		management.Register("waha", wahaConnections)
		srv.RegisterWahaConnectionHandlers(dbPool, channeladapters.NewConnectionHandler(wahaConnections))
	} else if err := providerRegistry.RegisterDescriptor(waha.Descriptor(false, wahaReason), nil); err != nil {
		log.Fatalf("WAHA provider descriptor error: %v", err)
	}
	srv.RegisterChannelManagementHandlers(dbPool, channeladapters.NewManagementHandler(management).WithShortSessions(dbPool), cfg.HubAPIEnabled && cfg.HubAdminAPIEnabled)
	srv.RegisterChannelDirectory(dbPool, channeladapters.NewDirectoryHandler(erpConnections, erpCredentials).WithDeliveryReady(func(provider string) bool {
		return (provider == "waha" && cfg.WahaEnabled) || (provider == "meta_cloud" && cfg.MetaEnabled)
	}))
	// ADR-0020: finalize an attendance, and the contact's attendance history and pending items. Always on: it is an explicit
	// action behind the existing conversation.claim / conversation.manage permissions. Built first because the copilot's
	// contact memory (flagged off by default) reads from it.
	attendanceService := attendanceapplication.NewService(attendanceadapters.NewPostgresRepository(dbPool), attendanceadapters.NewAuthorizer(dbPool),
		attendanceadapters.NewAuditor(auditadapters.NewPostgresAuditEventRepository(dbPool)))
	intelligenceFlags := intelligenceapp.FlagsFromEnv(nil)
	if intelligenceFlags.TopicThreadsEnabled {
		topicRepo := intelligenceadapters.NewPostgresTopicRepository(dbPool)
		routingRepo := intelligenceadapters.NewPostgresRoutingRepository(dbPool)
		routingSvc := intelligenceapp.NewRoutingService(routingRepo, topicRepo, intelligenceFlags, intelligencedomain.DefaultRoutingConfig(), nil)
		summaryRepo := intelligenceadapters.NewPostgresSummaryRepository(dbPool)
		summarySvc := intelligenceapp.NewSummaryService(topicRepo, summaryRepo, intelligenceadapters.NewPostgresContextRepository(dbPool), routingRepo,
			intelligenceadapters.NewTopicSummarizerFromConfig(cfg, aiGuard), intelligenceFlags).WithLedger(aiusageadapters.NewPostgresLedger(dbPool))
		ticketPolicySvc := intelligenceapp.NewTopicTicketService(topicRepo, intelligenceadapters.NewPostgresTicketPolicyRepository(dbPool), routingRepo,
			inboxadapters.TicketStore{PostgresInboundStore: inboxadapters.NewPostgresInboundStore(dbPool)}, intelligenceapp.NewTopicService(topicRepo), intelligenceFlags)
		contactMemory := intelligenceadapters.NewContactMemory(dbPool, attendanceService)
		// ADR-0020: the AI closing suggestion (a draft only; runs on the copilot flag and the model router)
		attendanceService.WithSuggester(intelligenceadapters.NewClosingSuggestAdapter(
			intelligenceapp.NewClosingSuggester(intelligenceadapters.NewPostgresClosingReader(dbPool), intelligenceadapters.NewModelRouterFromConfig(cfg, aiGuard), intelligenceFlags).
				WithLedger(aiusageadapters.NewPostgresLedger(dbPool))))
		copilotSvc := intelligenceapp.NewCopilotService(intelligenceapp.NewContextBuilder(topicRepo, intelligenceadapters.NewPostgresContextRepository(dbPool), summaryRepo).
			WithContactMemory(contactMemory, intelligenceFlags.CopilotContactMemoryEnabled),
			intelligenceadapters.NewPostgresContextRepository(dbPool), intelligenceadapters.NewModelRouterFromConfig(cfg, aiGuard), intelligenceFlags).WithLedger(aiusageadapters.NewPostgresLedger(dbPool))
		handoffSvc := intelligenceapp.NewHandoffService(intelligenceadapters.NewPostgresHandoffRepository(dbPool), routingRepo, intelligenceFlags, nil)
		topicSvc := intelligenceapp.NewTopicService(topicRepo).WithRouting(routingRepo)
		topicHandler := intelligenceadapters.NewTopicHandler(dbPool, topicSvc, topicRepo).
			WithRouting(routingSvc, routingRepo).WithSummaries(summarySvc).WithTickets(ticketPolicySvc).WithHandoffs(handoffSvc).WithCopilot(copilotSvc).
			WithRestructure(intelligenceapp.NewRestructureService(topicRepo, intelligenceadapters.NewPostgresRestructureRepository(dbPool), routingRepo)).
			WithEvaluation(intelligenceadapters.NewPostgresEvaluationRepository(dbPool))
		// the AI tool gateway: a closed registry of real tools, run with the requesting user's own permissions
		toolExecutors := intelligenceapp.NewToolExecutors(topicSvc, summarySvc, ticketPolicySvc)
		for name, run := range intelligenceapp.NewContactMemoryExecutors(contactMemory) { // ADR-0020: read-only memory of the topic's contact
			toolExecutors[name] = run
		}
		if cfg.ServiceContextEnabled { // ADR-0049: the AI reads the service session and only PROPOSES a task / a classification (a person approves it)
			bridgeSvc, _, _ := servicectxadapters.Build(dbPool, servicectxadapters.Options{})
			for name, run := range intelligenceapp.NewServiceExecutors(topicRepo, servicectxadapters.NewAIBridge(bridgeSvc)) {
				toolExecutors[name] = run
			}
		}
		topicHandler.WithTools(intelligenceapp.NewToolGateway(intelligenceadapters.NewPostgresToolCallRepository(dbPool), topicRepo, topicHandler.ToolAuthorizer(),
			toolExecutors, intelligenceFlags))
		if intelligenceFlags.ContextIntelligenceV2Enabled { // CONTEXT.2C: read model over CONTEXT.2B's analyses + the manual refresh trigger
			contextWindowStore := intelligenceadapters.NewPostgresContextWindowStore(dbPool)
			topicHandler.WithContextView(
				intelligenceapp.NewContextViewService(intelligenceadapters.NewPostgresContextAnalysisRepository(dbPool)),
				intelligenceapp.NewContextRefreshService(contextWindowStore))
		}
		srv.RegisterIntelligenceHandlers(dbPool, topicHandler)
	}
	if erpCipherErr == nil && erpCipher != nil {
		srv.RegisterAIIntegrationHandlers(dbPool, tenancyadapters.NewAIIntegrationHandler(dbPool, auditadapters.NewPostgresAuditEventRepository(dbPool), erpCipher).WithUsage(aiusageadapters.NewPostgresLedger(dbPool)).
			WithPlatformBudget(aiusageadapters.NewPostgresBudget(dbPool).WithRequireBudget(cfg.AIRequireBudget)))
	} else {
		log.Printf("AI integration settings disabled: credential cipher unavailable")
	}
	groupsHandler := groupsadapters.NewHandler(dbPool, auditadapters.NewPostgresAuditEventRepository(dbPool), groupDirectory).
		WithConversations(cfg.GroupConversationsEnabled) // GROUPCONV.1, off by default
	// ADR-0015 addendum 2: the SAME cleared-files-only reader shape 1:1 media already uses (mediaadapters.Reader),
	// against wa_group_message_media instead. Without a media directory a group's media route answers 503, same
	// as the 1:1 one answers 404 without it.
	if cfg.MediaDir != "" {
		if store, err := mediaadapters.OpenFileStore(cfg.MediaDir); err == nil {
			groupsHandler.WithMediaReader(groupsadapters.NewGroupMediaReader(dbPool, store))
		} else {
			log.Printf("groups: media store unavailable, group image/PDF downloads disabled: %v", err)
		}
	}
	// ADR-0060: the group copilot. "Delete history" always purges what was derived from it (even with the copilot off: the tables exist);
	// the copilot's own API only exists when its flag is on.
	groupAIFlags := groupaiapp.FlagsFromEnv(nil)
	groupAIService := groupaiapp.NewService(groupaiadapters.NewStore(dbPool), groupAIFlags)
	groupsHandler.WithHistoryPurger(func(ctx context.Context, tenantID, groupID, actor uuid.UUID) error {
		_, _, err := groupAIService.PurgeHistory(ctx, tenantID, groupID, actor)
		return err
	})
	srv.RegisterGroupHandlers(dbPool, groupsHandler)
	// ADR-0061: Operational Communities. OFF by default (OMNIRA_OPERATIONAL_COMMUNITIES_ENABLED); the
	// attendance-opening handler uses the same inbound store as the webhook path (the routing engine is always on since the legacy
	// round-robin was retired), never a second, drifting copy of that decision.
	communitiesHandler := communitiesadapters.NewHandler(dbPool, auditadapters.NewPostgresAuditEventRepository(dbPool))
	// ADR-0061 Fase 4: AI classification is its OWN sub-flag — rules/manual classification work with it
	// off. Platform-funded (same router group memory/copilot already use), never the tenant's own key.
	if cfg.OperationalCommunitiesAIClassifyEnabled {
		communitiesHandler.WithClassifier(communitiesapp.NewModelClassifier(
			intelligenceadapters.NewModelRouterFromConfig(cfg, aiGuard), aiusageadapters.NewPostgresLedger(dbPool)))
	}
	srv.RegisterCommunitiesHandlers(dbPool, communitiesHandler, cfg.OperationalCommunitiesEnabled)
	if groupAIFlags.MemoryEnabled {
		groupAIService.WithModels(intelligenceadapters.NewModelRouterFromConfig(cfg, aiGuard)).WithLedger(aiusageadapters.NewPostgresLedger(dbPool))
		if groupAIFlags.ImportEnabled {
			if c, err := groupaiadapters.NewImportCipher(cfg.CredentialsKey); err != nil {
				log.Printf("group copilot: imports disabled, no cipher: %v", err)
			} else {
				groupAIService.WithCipher(c)
			}
			if cfg.ClamAVAddr != "" {
				groupAIService.WithScanner(groupaiadapters.NewAVScanner(mediaadapters.NewClamAV(cfg.ClamAVAddr)))
			}
		}
		if groupAIFlags.ProposalsEnabled && cfg.ServiceContextEnabled {
			proposalSvc, _, _ := servicectxadapters.Build(dbPool, servicectxadapters.Options{})
			groupAIService.WithBridge(groupaiadapters.NewServiceBridge(proposalSvc))
		}
		srv.RegisterGroupAIHandlers(dbPool, groupaiadapters.NewHandler(dbPool, groupAIService, auditadapters.NewPostgresAuditEventRepository(dbPool)))
	}
	srv.RegisterSLAAlertFeatureFlagHandlers(dbPool, groupsadapters.NewSLAAlertFeatureFlagHandler(dbPool))
	srv.RegisterContextIntelligenceV2FeatureFlagHandlers(dbPool, intelligenceadapters.NewContextIntelligenceV2FeatureFlagHandler(dbPool))
	// simp/ai-cost: the operator's platform AI budget page (limits, prices, billed amounts) in the admin console
	srv.RegisterAIBudgetOperatorHandlers(dbPool, aiusageadapters.NewOperatorHandler(dbPool, aiusageadapters.NewPostgresBudget(dbPool).WithRequireBudget(cfg.AIRequireBudget)))
	// Platform operator authority (ADR-0038) does not depend on Hub, Update Manager, or any other
	// feature's own flag — registered unconditionally so the admin console's nav guard never goes
	// dark just because an unrelated platform feature happens to be disabled on this host.
	srv.RegisterOperatorStatusHandlers(dbPool, hubadapters.NewOperatorStatusHandler(dbPool))
	if cfg.ServiceContextEnabled {
		serviceSvc, _, serviceHandler := servicectxadapters.Build(dbPool, servicectxadapters.Options{})
		if cfg.ServiceFinalizeHookEnabled {
			attendanceService.WithSessionCloser(servicectxadapters.FinalizeHook(dbPool, serviceSvc)) // ADR-0049: finalizing also closes the service session
		}
		if cfg.ServiceAutoOpenOnClaimEnabled {
			srv.ClaimHook().Set(servicectxadapters.ClaimHook(dbPool, serviceSvc)) // ADR-0049: assuming a conversation opens its protocol
		}
		if cfg.ServiceProtocolNoticeEnabled {
			// ADR-0049 addendum: the customer is told, in the conversation, when the protocol opens and when it ends - for the companies whose switch is on
			// (Hub > Instâncias > Capacidades > "Aviso de protocolo ao cliente", off by default)
			notice := servicectxadapters.NewNotice(dbPool)
			serviceSvc.WithAnnouncer(notice)
			attendanceService.WithSessionNotice(servicectxadapters.FinalizeNotice(dbPool, notice, serviceSvc))
			attendanceService.WithExternalSessionNotice(servicectxadapters.ExternalFinalizeNotice(dbPool, notice, serviceSvc)) // a CRM's finalize tells the protocol too (unless it opts out)
			log.Printf("Service protocol notice installed (each company's own switch decides; off by default)\n")
		}
		srv.RegisterServiceContextHandlers(dbPool, serviceHandler)
		log.Printf("Service Context & Operations API enabled (OMNIRA_SERVICE_CONTEXT_ENABLED=true, finalize hook=%v, auto-open on claim=%v)\n", cfg.ServiceFinalizeHookEnabled, cfg.ServiceAutoOpenOnClaimEnabled)
	}
	srv.RegisterAttendanceHandlers(dbPool, attendanceadapters.NewHandler(attendanceService))
	srv.RegisterExternalWriteHandlers(dbPool, cfg.HeadlessEnabled && cfg.HeadlessWriteEnabled, func(ctx context.Context, installation, conversation uuid.UUID, reason, note string, controlVersion int64, notifyProtocol *bool) (externaladapters.FinalizeOutcome, error) {
		res, err := attendanceService.FinalizeByExternalApp(ctx, installation, conversation, attendancedomain.CloseReason(reason), note, controlVersion, notifyProtocol)
		if err != nil {
			return externaladapters.FinalizeOutcome{}, err
		}
		out := externaladapters.FinalizeOutcome{Reason: reason}
		if res.Closure != nil {
			out.ClosureID, out.Reason = res.Closure.ID, string(res.Closure.Reason)
		}
		return out, nil
	})
	if cfg.FlowsEnabled {
		flowRepo := flowsadapters.NewPostgresFlowRepository(dbPool)
		controlPlane := flowsapplication.NewControlPlane(flowRepo, flowRepo, flowsadapters.NewAuditor(auditadapters.NewPostgresAuditEventRepository(dbPool)))
		templateRegistry, err := flowstemplates.Default()
		if err != nil {
			log.Fatalf("flow template library error: %v", err)
		}
		flowAuditor := flowsadapters.NewAuditor(auditadapters.NewPostgresAuditEventRepository(dbPool))
		templateService := flowsapplication.NewTemplateService(templateRegistry, flowRepo, controlPlane, flowRepo, flowsadapters.NewSavepointAtomic(dbPool), flowAuditor)
		flowHandler := flowsadapters.NewHandler(dbPool, controlPlane).WithTemplates(templateService).WithRuns(flowRepo)
		if destCipher, derr := channelcrypto.NewAESGCM(cfg.CredentialsKey); derr == nil {
			flowHandler.WithHTTPDestinations(destCipher, flowAuditor) // HTTP node destinations: secrets sealed with the platform key
		} else {
			flowHandler.WithHTTPDestinations(nil, flowAuditor)
		}
		srv.RegisterFlowHandlers(dbPool, flowHandler)
		log.Printf("Flow Builder API enabled (OMNIRA_FLOWS_ENABLED=true)\n")
	}
	if cfg.MetaEnabled {
		connectionRepo := channeladapters.NewPostgresChannelConnectionRepository(dbPool)
		eventStore := channeladapters.NewPostgresWebhookEventStore(dbPool)
		inboundStore := inboxadapters.NewPostgresInboundStore(dbPool).WithConversationKind(identityFlags.ConversationKindEnabled)
		inboundService := inboxapplication.NewInboundService(inboundStore, inboundStore, inboundStore, inboxadapters.TicketStore{PostgresInboundStore: inboundStore}, inboundStore).
			WithParticipants(inboxadapters.NewPostgresParticipantRecorder(dbPool)).
			WithIdentity(identityadapters.NewSenderResolver(dbPool, identityFlags.InternalChannelIdentityEnabled), inboundStore)
		if flowGate != nil {
			inboundService.WithFlows(flowGate)
		}

		srv.RegisterMetaWebhook(metachannel.Handler{
			Resolver: channeladapters.NewMetaWebhookConnectionResolver(dbPool, connectionRepo),
			Secrets:  channeladapters.NewMetaWebhookSecrets(dbPool, connectionRepo, erpCredentials),
			Intake:   inboxadapters.NewWebhookIntake(dbPool, eventStore, inboundService),
		})
	}

	// PRODUCT.6-M: ativa o caminho real de criação de ticket externo.
	// Reaproveita exatamente os mesmos erpConnections/erpCredentials já
	// construídos acima para a aba de Integrações (REUSE — nenhuma
	// credencial duplicada, nenhum registro de ERP genérico). O resolver é
	// tenant-scoped e resolvido a cada chamada (PRODUCT.6-L) — nenhum
	// conector/credencial global é compartilhado entre tenants aqui.
	if crmHandler != nil {
		// PRODUCT.7B1A: ListCompanies (GET /tenants/{tenant_id}/crm/companies)
		// resolves through the SAME tenant-scoped K3GTicketingRuntimeResolver
		// as ticket creation below — REUSE, not a second resolver/credential.
		// Nothing in crmHandler reads a global K3G client.
		companyResolver := ticketsadapters.NewK3GTicketingRuntimeResolver(dbPool, erpConnections, erpCredentials).WithNet(crmNet)
		crmHandler.SetCompanyDirectoryResolver(companyResolver)
		// ADR-0018: the contact classification API validates provider companies in the SAME directory, server-side.
		if ch := srv.ContactClassification(); ch != nil {
			ch.SetCompanyDirectoryResolver(companyResolver)
		}
		// ADR-0059 addendum 3: linking a group straight to a CRM company (groups-only tenants, customer_accounts
		// starts empty) validates against the SAME directory, no second K3G credential/client.
		groupsHandler.WithCompanyDirectoryResolver(companyResolver)
		// PRODUCT.7B1B: CreateActivity's authorization ("assignee or
		// conversation.manage") and canonical crm_contact_id lookup — reusing
		// the SAME permissions checker already constructed above for
		// ticketing/messaging, and a small Postgres reader scoped to this one
		// narrow need (REUSE → EXTEND → CREATE). CreateActivity does NOT use
		// companyDirectoryResolver: a security review found CompanyDirectory
		// membership insufficient authorization for an external write (it
		// proves a company exists for the tenant, never that it belongs to
		// this conversation's CRM contact), so the route is contained to
		// never call a K3G provider until PRODUCT.7B2 establishes a real
		// Contact/Conversation→Company linkage.
		crmHandler.SetActivityPermissionChecker(permissions)
		crmHandler.SetActivityConversationReader(inboxadapters.NewPostgresActivityConversations(dbPool))
		// PRODUCT.7B2B: durable Contact<->Company evidence, captured
		// best-effort after a successful external ticket create/replay
		// (see CreateTicket's recordTicketSelectionEvidence). Never a CRM
		// contact binding, never able to influence the ticket Result/HTTP
		// response.
		crmHandler.SetConversationContactReader(inboxadapters.NewPostgresConversationContacts(dbPool))
		crmHandler.SetEvidenceStore(crmevidenceadapters.NewPostgresEvidenceStore(dbPool))

		externalTicketService := ticketsapplication.NewService(
			channeladapters.NewPostgresPermissionChecker(dbPool),
			ticketsadapters.NewConversationAuthorizer(dbPool),
			ticketsadapters.NewAttemptStore(dbPool),
			ticketsadapters.NewLocalTicketStore(dbPool),
			ticketsadapters.NewK3GTicketingRuntimeResolver(dbPool, erpConnections, erpCredentials).WithNet(crmNet),
		).WithCompanyScope(ticketsadapters.NewLocalTicketStore(dbPool)) // K3G-CRM-INTEGRATION.md: a group's ticket targets the group's company
		// ADR-0018: the ticket targets the OMNIRA account of the company the directory validated.
		if identityFlags.CustomerAccountsEnabled {
			externalTicketService = externalTicketService.WithAccounts(accountsadapters.NewTicketAccountResolver(dbPool))
		}
		crmHandler.SetExternalTicketService(externalTicketService)
		crmHandler.SetCRMContextService(ticketsapplication.NewCRMContextService(
			channeladapters.NewPostgresPermissionChecker(dbPool),
			ticketsadapters.NewConversationAuthorizer(dbPool),
			ticketsadapters.NewLocalTicketStore(dbPool),
			ticketsadapters.NewK3GTicketingRuntimeResolver(dbPool, erpConnections, erpCredentials).WithNet(crmNet),
		))
		crmHandler.SetCRMBrowseService(ticketsapplication.NewCRMBrowseService(
			channeladapters.NewPostgresPermissionChecker(dbPool),
			ticketsadapters.NewConversationAuthorizer(dbPool),
			ticketsadapters.NewLocalTicketStore(dbPool),
			ticketsadapters.NewK3GTicketingRuntimeResolver(dbPool, erpConnections, erpCredentials).WithNet(crmNet),
		))
		// ADR-0013 addendum: the reconciliation action of a stuck create attempt names the provider from the SAME tenant-scoped
		// resolver (and may verify with one GetTicket read). Never CreateTicket.
		if th := srv.Tickets(); th != nil {
			th.WithReconciliation(ticketsadapters.NewK3GTicketingRuntimeResolver(dbPool, erpConnections, erpCredentials).WithNet(crmNet), auditadapters.NewPostgresAuditEventRepository(dbPool))
		}

		// PRODUCT.6-O1: ativa o caminho real de leitura de ticket
		// escopado por conversa — LOCAL apenas, nunca chama o provider
		// (PRODUCT.6-O0: READ STRATEGY = LOCAL + EXPLICIT REFRESH).
		// Reaproveita exatamente os mesmos ConversationAuthorizer/
		// LocalTicketStore já construídos acima.
		readTicketService := ticketsapplication.NewReadConversationTicketService(
			channeladapters.NewPostgresPermissionChecker(dbPool),
			ticketsadapters.NewConversationAuthorizer(dbPool),
			ticketsadapters.NewLocalTicketStore(dbPool),
		)
		crmHandler.SetReadTicketService(readTicketService)

		// PRODUCT.6-O1R: ativa o caminho real de refresh explícito da
		// projeção a partir do provider. Reaproveita exatamente os mesmos
		// erpConnections/erpCredentials/ConversationAuthorizer/
		// LocalTicketStore já construídos acima — nenhuma credencial
		// duplicada, nenhum resolver global.
		refreshTicketService := ticketsapplication.NewRefreshTicketProjectionService(
			channeladapters.NewPostgresPermissionChecker(dbPool),
			ticketsadapters.NewConversationAuthorizer(dbPool),
			ticketsadapters.NewLocalTicketStore(dbPool),
			ticketsadapters.NewK3GTicketingRuntimeResolver(dbPool, erpConnections, erpCredentials).WithNet(crmNet),
		)
		crmHandler.SetRefreshTicketService(refreshTicketService)

		updateExternalTicketStatusService := ticketsapplication.NewUpdateExternalTicketStatusService(
			channeladapters.NewPostgresPermissionChecker(dbPool),
			ticketsadapters.NewConversationAuthorizer(dbPool),
			ticketsadapters.NewStatusMutationAttemptStore(dbPool),
			ticketsadapters.NewLocalTicketStore(dbPool),
			ticketsadapters.NewK3GTicketingRuntimeResolver(dbPool, erpConnections, erpCredentials).WithNet(crmNet),
		).WithHubGate(func(ctx context.Context, tenant uuid.UUID) error { // the company's own switch (ADR-0038), on by default
			err := entitlements.NewChecker(dbPool).Gate(ctx, tenant, entitlements.HubTicketStatus)
			if errors.Is(err, entitlements.ErrDisabled) {
				return ticketsapplication.ErrHubStatusDisabled
			}
			return err
		})
		crmHandler.SetUpdateExternalTicketStatusService(updateExternalTicketStatusService)

		// A note on the CRM ticket of the conversation (ticket.update, like the status): one attempt record, one request, never repeated; uncertain results ask the person to check the CRM.
		crmHandler.SetAddTicketNoteService(ticketsapplication.NewAddExternalTicketNoteService(
			channeladapters.NewPostgresPermissionChecker(dbPool),
			ticketsadapters.NewConversationAuthorizer(dbPool),
			ticketsadapters.NewNoteAttemptStore(dbPool),
			ticketsadapters.NewLocalTicketStore(dbPool),
			ticketsadapters.NewK3GTicketingRuntimeResolver(dbPool, erpConnections, erpCredentials).WithNet(crmNet),
			auditadapters.NewPostgresAuditEventRepository(dbPool),
		))

		// "Adicionar ao chamado": a follow-up with the conversation's selected files (same door as the note). The files are read by the SAME cleared-files-only reader that serves them to
		// the agent (ADR-0016), so without a media directory the route stays unwired (503), never a second way to reach the bytes.
		var copilotFollowup *ticketsapplication.AddExternalTicketFollowupService
		if externalMedia != nil {
			copilotFollowup = ticketsapplication.NewAddExternalTicketFollowupService(
				channeladapters.NewPostgresPermissionChecker(dbPool),
				ticketsadapters.NewConversationAuthorizer(dbPool),
				ticketsadapters.NewNoteAttemptStore(dbPool),
				ticketsadapters.NewFollowupFileStore(dbPool),
				ticketsadapters.NewFollowupMedia(dbPool, externalMedia),
				ticketsadapters.NewLocalTicketStore(dbPool),
				ticketsadapters.NewK3GTicketingRuntimeResolver(dbPool, erpConnections, erpCredentials).WithNet(crmNet),
				auditadapters.NewPostgresAuditEventRepository(dbPool),
			)
			crmHandler.SetAddTicketFollowupService(copilotFollowup)
		}
		// OMNIRA Copilot: the agent's private assistant. Routes always exist (the panel asks for the status); without the flag, the platform AI or a provider
		// with tool calling, the status says disabled/unavailable and nothing is ever sent to a model.
		{
			var chat aiports.ChatGenerator
			if cfg.CopilotWorkspaceEnabled && cfg.AIReady() && aiGuard != nil {
				model := cfg.CopilotModel
				if model == "" {
					model = cfg.AIModel
				}
				if g, err := platformai.PlatformChat(aiGuard, cfg.AIProvider, cfg.AIAPIKey, model, time.Duration(cfg.CopilotTimeoutSeconds)*time.Second); err != nil {
					log.Printf("copilot: assistant unavailable: %v", err)
				} else {
					chat = g
				}
			}
			browse := ticketsapplication.NewCRMBrowseService(
				channeladapters.NewPostgresPermissionChecker(dbPool),
				ticketsadapters.NewConversationAuthorizer(dbPool),
				ticketsadapters.NewLocalTicketStore(dbPool),
				ticketsadapters.NewK3GTicketingRuntimeResolver(dbPool, erpConnections, erpCredentials).WithNet(crmNet),
			)
			copilotBackend := copilotadapters.NewBackend(dbPool, browse)
			copilotMediaReady := false // true only once the reader exists: the model is offered inspect_media and the status announces file modalities from THIS, not from the flag alone
			if cfg.CopilotMediaEnabled && cfg.MediaDir != "" {
				if mstore, merr := mediaadapters.OpenFileStore(cfg.MediaDir); merr == nil {
					copilotBackend = copilotBackend.WithMediaReader(mediaadapters.NewReader(dbPool, mstore))
					copilotMediaReady = true
				} else {
					log.Printf("copilot media disabled: %v", merr)
				}
			}
			if err := copilotapp.SetMediaLimits(copilotapp.MediaLimits{
				ImageBytes: int64(cfg.CopilotMediaImageMB) << 20, PDFBytes: int64(cfg.CopilotMediaPDFMB) << 20, AudioBytes: int64(cfg.CopilotMediaAudioMB) << 20, VideoBytes: int64(cfg.CopilotMediaVideoMB) << 20,
				AnswerBytes: int64(cfg.CopilotMediaAnswerMB) << 20, Files: cfg.CopilotMediaFilesPerAnswer}); err != nil {
				log.Fatalf("copilot media limits: %v", err)
			}
			if err := copilotapp.SetAskBudget(time.Duration(cfg.CopilotAskTimeoutSeconds) * time.Second); err != nil {
				log.Fatalf("copilot ask timeout: %v", err)
			}
			copilotSvc := copilotapp.NewService(copilotadapters.NewStore(dbPool), copilotBackend, chat, cfg.CopilotWorkspaceEnabled, 900).WithMedia(copilotMediaReady).WithCRMConcurrency(cfg.CopilotCRMConcurrency)
			// Confirmed proposals run through the same services the Workspace buttons use. A nil follow-up service (no media directory) must stay a nil INTERFACE.
			var followupExec interface {
				AddExternalTicketFollowup(ctx context.Context, cmd ticketsapplication.AddFollowupCommand) (*ticketsapplication.FollowupResult, error)
			}
			if copilotFollowup != nil {
				followupExec = copilotFollowup
			}
			copilotSvc = copilotSvc.WithExecutor(copilotadapters.NewExecutor(dbPool, ticketsadapters.NewLocalTicketStore(dbPool), externalTicketService, updateExternalTicketStatusService, followupExec).WithCompanyResolver(browse.ResolveCompany))
			copilotadapters.EnableDelegation(cfg.CopilotDelegatedEnabled)
			srv.RegisterCopilotHandlers(dbPool, copilotadapters.NewHandler(dbPool, copilotSvc, auditadapters.NewPostgresAuditEventRepository(dbPool)))
		}
		// Retention policy: configuration, simulation, legal holds, and the erasure of the assistant's derived memory (off unless the server switch is on).
		{
			auditRepo := auditadapters.NewPostgresAuditEventRepository(dbPool)
			retentionSvc := retentionapp.NewService(retentionadapters.NewStore(dbPool), retentionadapters.NewAuditor(auditRepo), cfg.RetentionExecuteEnabled).WithMediaSweep(cfg.RetentionMediaFromPolicy, 0)
			srv.RegisterRetentionHandlers(dbPool, retentionadapters.NewHandler(dbPool, retentionSvc, auditRepo))
		}
	}

	errChan := make(chan error, 1)
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// F9 (ADR-0054 §2.1/§2.2, achado Codex [P1] rodada 4): reentrega periódica de revogações
	// pendentes ao ledger local do agente — INDEPENDENTE de qualquer tráfego de operador (sem
	// isto, um ambiente sem chamadas de operador nunca veria uma revogação cuja escrita
	// síncrona ao ledger falhou, até o shutdown normal deste ctx via cancel() acima).
	if updateMgrSvc != nil {
		stopRevocationDelivery := updateMgrSvc.StartRevocationDeliveryLoop(ctx, 30*time.Second)
		defer stopRevocationDelivery()
	}

	go func() {
		log.Printf("API starting on %s (env: %s)\n", cfg.HTTPAddr, cfg.Env)
		errChan <- srv.ListenAndServe(ctx)
	}()

	select {
	case err := <-errChan:
		if err != nil {
			log.Fatalf("server error: %v", err)
		}
	case sig := <-sigChan:
		log.Printf("signal received: %v, graceful shutdown in %d seconds...\n", sig, cfg.GracefulShutdown)
		cancel()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), time.Duration(cfg.GracefulShutdown)*time.Second)
		defer shutdownCancel()

		if err := srv.Shutdown(); err != nil {
			log.Printf("shutdown error: %v\n", err)
			os.Exit(1)
		}

		select {
		case <-srv.Done():
			log.Println("API shutdown complete")
		case <-shutdownCtx.Done():
			log.Println("shutdown timeout exceeded")
			os.Exit(1)
		}
	}
}

// groupsMaxBytes is the cap for the WhatsApp group tables on the local disk (ADR-0015 G6):
// OMNIRA_GROUPS_MAX_BYTES, default 1 GiB; 0 disables it.
func groupsMaxBytes() int64 {
	if v := os.Getenv("OMNIRA_GROUPS_MAX_BYTES"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n
		}
		log.Printf("OMNIRA_GROUPS_MAX_BYTES=%q is not a number; using the default", v)
	}
	return groupsadapters.DefaultMaxBytes
}
