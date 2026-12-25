package main

import (
	"context"
	"errors"
	"flag"
	"github.com/omnira/omnira/internal/aiusage"
	aiusageadapters "github.com/omnira/omnira/internal/aiusage/adapters"
	"github.com/omnira/omnira/internal/aiusage/platformai"
	attendanceadapters "github.com/omnira/omnira/internal/attendance/adapters"
	attendanceapplication "github.com/omnira/omnira/internal/attendance/application"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	headlessdelivery "github.com/omnira/omnira/internal/external/delivery"
	"github.com/omnira/omnira/internal/external/netpolicy"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	servicectxadapters "github.com/omnira/omnira/internal/servicectx/adapters"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
	toolconnectors "github.com/omnira/omnira/internal/tool/connectors"
	headlessworker "github.com/omnira/omnira/internal/worker/headless"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	channelcrypto "github.com/omnira/omnira/internal/channels/adapters/crypto"
	"github.com/omnira/omnira/internal/channels/adapters/waha"
	channelapp "github.com/omnira/omnira/internal/channels/application"
	"github.com/omnira/omnira/internal/channels/domain"
	metachannel "github.com/omnira/omnira/internal/channels/meta"
	flowsadapters "github.com/omnira/omnira/internal/flows/adapters"
	flowsapplication "github.com/omnira/omnira/internal/flows/application"
	flowsports "github.com/omnira/omnira/internal/flows/ports"
	groupaiadapters "github.com/omnira/omnira/internal/groupai/adapters"
	groupaiapp "github.com/omnira/omnira/internal/groupai/application"
	groupsadapters "github.com/omnira/omnira/internal/groups/adapters"
	groupsapp "github.com/omnira/omnira/internal/groups/application"
	intelligenceadapters "github.com/omnira/omnira/internal/intelligence/adapters"
	intelligenceapp "github.com/omnira/omnira/internal/intelligence/application"
	"github.com/omnira/omnira/internal/intelligence/contextwindow"
	intelligencedomain "github.com/omnira/omnira/internal/intelligence/domain"
	intelligenceports "github.com/omnira/omnira/internal/intelligence/ports"
	mediaadapters "github.com/omnira/omnira/internal/media/adapters"
	mediaapp "github.com/omnira/omnira/internal/media/application"
	mediaports "github.com/omnira/omnira/internal/media/ports"
	messagesadapters "github.com/omnira/omnira/internal/messages/adapters"
	messagesapplication "github.com/omnira/omnira/internal/messages/application"
	"github.com/omnira/omnira/internal/outbox/adapters"
	"github.com/omnira/omnira/internal/outbox/application"
	"github.com/omnira/omnira/internal/platform/config"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/platform/health"
	presenceadapters "github.com/omnira/omnira/internal/presence/adapters"
	presenceapplication "github.com/omnira/omnira/internal/presence/application"
	routingadapters "github.com/omnira/omnira/internal/routing/adapters"
	routingapp "github.com/omnira/omnira/internal/routing/application"
	routingengine "github.com/omnira/omnira/internal/routing/engine"
	routingports "github.com/omnira/omnira/internal/routing/ports"
	contextwindowworker "github.com/omnira/omnira/internal/worker/contextwindow"
	"github.com/omnira/omnira/internal/worker/delivery"
	flowsworker "github.com/omnira/omnira/internal/worker/flows"
	"github.com/omnira/omnira/internal/worker/groupalert"
	"github.com/omnira/omnira/internal/worker/hubdistributor"
	"github.com/omnira/omnira/internal/worker/hubgroupdiscovery"
	"github.com/omnira/omnira/internal/worker/hubprojector"
	intelligenceworker "github.com/omnira/omnira/internal/worker/intelligence"
	"github.com/omnira/omnira/internal/worker/jobsstream"
	"github.com/omnira/omnira/internal/worker/publisher"
	"github.com/omnira/omnira/internal/worker/realtime"
	routingworker "github.com/omnira/omnira/internal/worker/routing"
	"github.com/redis/go-redis/v9"
)

func main() {
	checkConfig := flag.Bool("check-config", false, "validate the configuration from the environment and exit (0 = would start); connects to nothing")
	flag.Parse()

	cfg := config.Load()
	if err := cfg.Validate(); err != nil {
		log.Fatalf("config error: %v", err)
	}
	if *checkConfig {
		log.Printf("config OK: OMNIRA_ENV=%s OMNIRA_AUTH_MODE=%s", cfg.Env, cfg.AuthMode)
		return
	}
	// Where a tenant's CRM token may be sent (K3G-CRM-INTEGRATION.md §4.5): https to a public address, or a private CIDR the operator released for
	// that tenant in OMNIRA_CRM_PRIVATE_ALLOW ("<tenant>=<cidr>,..."). OMNIRA_CRM_ALLOW_HTTP=true is for development only (refused in staging/production).
	crmNet, err := toolconnectors.NewCRMNet(cfg.Env, cfg.CRMAllowHTTP, cfg.CRMPrivateAllow)
	if err != nil {
		log.Fatalf("config error: %v", err)
	}

	// PostgreSQL connection
	poolCfg, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("invalid OMNIRA_DATABASE_URL: %v", err)
	}
	// Publisher + routing + realtime bridge (1 permanent) + up to delivery.MaxInFlight deliveries that
	// each hold a connection during the provider call: never rely on the tiny library default.
	if poolCfg.MaxConns < 24 {
		poolCfg.MaxConns = 24
	}
	dbPool, err := pgxpool.NewWithConfig(context.Background(), poolCfg)
	if err != nil {
		log.Fatalf("failed to connect to database: %v", err)
	}
	defer dbPool.Close()

	// Validate database connection
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := dbPool.Ping(ctx); err != nil {
		cancel()
		log.Fatalf("database ping failed: %v", err)
	}
	cancel()

	if err := platformdb.RequireUnprivilegedRole(context.Background(), dbPool); err != nil {
		if !cfg.AllowPrivilegedDB {
			log.Fatalf("refusing to start: %v (set OMNIRA_ALLOW_PRIVILEGED_DB=true only for a deliberate, non-production exception)", err)
		}
		log.Printf("WARNING: %v -- RLS is NOT enforced for this process", err)
	}
	if _, err := platformdb.CheckSessionContext(context.Background(), dbPool, cfg.SessionCtxRequireEnforce); err != nil {
		log.Fatalf("refusing to start: %v", err)
	}

	// NATS connection
	nc, err := nats.Connect(cfg.NatsURL)
	if err != nil {
		log.Fatalf("failed to connect to NATS: %v", err)
	}
	defer nc.Close()

	// JetStream context
	js, err := jetstream.New(nc)
	if err != nil {
		log.Fatalf("failed to create JetStream context: %v", err)
	}

	// PILOT.4D3-C1: OMNIRA_JOBS' stream policy (retention, MaxAge, MaxBytes,
	// Discard, ...) is ensured exactly once, here, before ANY consumer,
	// publisher, or reconciler starts. jobsstream.Ensure applies the
	// canonical policy, reads it back, and verifies the server actually
	// accepted it — routing/delivery consumers below only ever
	// CreateOrUpdateConsumer their own durable consumer on the stream this
	// returns; neither may configure stream policy anymore. Fail closed: if
	// the stream can't be brought to the canonical policy, nothing that
	// depends on its retention semantics (the reconciler, in particular) may
	// start against a stream in an unknown state.
	if _, err := jobsstream.Ensure(context.Background(), js); err != nil {
		log.Fatalf("failed to ensure OMNIRA_JOBS stream policy: %v", err)
	}

	// Valkey (presence, IAM4.2-A/B1): optional at boot like NATS/WAHA — a
	// misconfigured/unreachable Valkey means presence stays unobserved (and,
	// for any tenant with routing_require_presence=true, automated routing
	// fails closed with ports.ErrPresenceUnavailable), never that the worker
	// refuses to start. presenceChecker is declared as the interface type
	// itself and left as a true nil interface unless Valkey is actually
	// configured — assigning a nil *presenceadapters.Store to it directly
	// would produce a non-nil interface wrapping a nil pointer, defeating
	// PostgresAssignmentRepository's nil-safety check. The reaper/last-seen
	// goroutines that also use this store are started further down, once
	// workerCtx exists.
	var presenceStore *presenceadapters.Store
	var presenceChecker routingports.PresenceChecker
	if cfg.ValkeyURL != "" {
		if valkeyOpts, valkeyErr := redis.ParseURL(cfg.ValkeyURL); valkeyErr != nil {
			log.Printf("warning: invalid OMNIRA_VALKEY_URL: %v\n", valkeyErr)
		} else {
			valkeyClient := redis.NewClient(valkeyOpts)
			defer valkeyClient.Close()
			if pingErr := valkeyClient.Ping(context.Background()).Err(); pingErr != nil {
				log.Printf("warning: failed to connect to Valkey: %v\n", pingErr)
			}
			presenceStore = presenceadapters.NewStore(valkeyClient)
			presenceChecker = presenceStore
		}
	}

	// Repositories
	outboxRepo := adapters.NewPostgresOutboxRepository(dbPool)
	outboxSvc := application.NewOutboxService(outboxRepo)

	// Publisher
	pub := publisher.NewPublisher(outboxSvc, js, 10, 3)
	pub.SetSessionRunner(func(ctx context.Context, fn func(context.Context) error) error {
		return platformdb.WithTenantSession(ctx, dbPool, uuid.Nil, true, fn)
	})
	// ADR-0044: the central routing engine is the only automatic distributor (the legacy round-robin and its flag were retired)
	assignRepo := routingengine.NewRepository(dbPool, presenceChecker)
	routingEngine := assignRepo.Engine()
	// customer notices (queues.closed_notice): best effort, idempotent by key, sent through the same system sender the Flow Builder uses
	noticeSender := messagesapplication.NewSystemSender(messagesadapters.NewPostgresOutboundStore(dbPool))
	routingEngine.WithNotifier(routingNotifier{sender: noticeSender}, log.Printf)
	routingHandler, err := routingworker.NewHandler(
		routingworker.NewPostgresConversationRunner(dbPool),
		routingapp.NewService(assignRepo),
	)
	if err != nil {
		log.Fatalf("failed to configure routing worker: %v", err)
	}

	// Health check
	hc := health.NewHealthCheck(dbPool, nc)
	// Platform AI budget guard (simp/ai-cost): every call to the platform's AI key in this process goes through it.
	aiCounters := aiusage.NewCounters()
	aiGuard := aiusage.NewGuard(aiusageadapters.NewPostgresBudget(dbPool).WithRequireBudget(cfg.AIRequireBudget), aiCounters)
	hc.ExtraMetrics = aiCounters.Render

	// HTTP handlers for metrics/health
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", hc.HealthHandler)
	mux.HandleFunc("GET /metrics", hc.MetricsHandler)

	metricsServer := &http.Server{
		Addr:         "0.0.0.0:9090",
		Handler:      mux,
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 5 * time.Second,
	}

	// Signal handling
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	workerCtx, workerCancel := context.WithCancel(context.Background())
	defer workerCancel()
	routingConsumer, err := routingworker.StartConsumer(workerCtx, js, routingHandler)
	if err != nil {
		log.Fatalf("failed to start routing consumer: %v", err)
	}
	defer routingConsumer.Stop()

	// durable timers (a sector that was closed, a chain wait, SLA): the due time is a row, a restart loses nothing
	go routingEngine.RunTimers(workerCtx, 15*time.Second)

	// Realtime: Postgres NOTIFY (row triggers) -> NATS -> SSE. Best effort, ephemeral.
	go realtime.NewBridge(dbPool, nc).Run(workerCtx)

	// Routing liveness (IAM4.2-B0): re-enqueues job.routing.assign.v1 for
	// conversations still durably unassigned after JetStream redelivery gave
	// up — never assigns anything itself, and does not gate on presence
	// (IAM4.2-B1 is separate and not implemented). Safety sweep is
	// unconditional; the presence wakeup only needs NATS, already required.
	// Service Hub inbox projection (read model), only when OMNIRA_HUB_PROJECTOR_ENABLED=true and the Hub migrations
	// are applied. The (hub, tenant) pairs come from persisted contracts only; see internal/worker/hubprojector.
	if cfg.HubProjectorEnabled {
		interval := time.Duration(cfg.HubProjectorIntervalSeconds) * time.Second
		go hubprojector.New(dbPool).Run(workerCtx, interval)
		log.Printf("Hub inbox projector started (every %s)\n", interval)
	}
	// ADR-0048 H4: the external API's background work — numbering the journal, fanning facts out to webhook subscriptions, delivering them at least once, expiring
	// old facts. Only when OMNIRA_HEADLESS_ENABLED=true and the Headless migrations (137+) are applied.
	if cfg.HeadlessEnabled {
		hookCipher, herr := channelcrypto.NewAESGCM(cfg.CredentialsKey)
		if herr != nil {
			log.Fatalf("headless: the credentials key is unusable (webhook secrets cannot be opened): %v", herr)
		}
		hookClient := netpolicy.NewClient(netpolicy.Options{})
		hookWorker := headlessdelivery.NewWorker(dbPool, hookCipher, hookClient)
		hookWorker.Window = time.Duration(cfg.HeadlessWebhookRetryHours) * time.Hour
		go headlessworker.New(dbPool, hookWorker, cfg.HeadlessEventRetentionDays).Run(workerCtx)
		log.Printf("Headless worker started (journal sequencer, webhook delivery, retention %dd, retry window %dh)\n", cfg.HeadlessEventRetentionDays, cfg.HeadlessWebhookRetryHours)
	}
	// ADR-0013 addendum: stuck external ticket create attempts (outcome_unknown / stale in_flight), as counts, for the alert in
	// docs/ops/TICKET-RECONCILIATION.md. Read-only, every 60s.
	go ticketsadapters.RunStuckCreateAttemptsReporter(workerCtx, dbPool, time.Minute)
	// ADR-0038 phase 4: distribute new conversations among the members of round-robin work pools (needs migration 104).
	if cfg.HubDistributorEnabled {
		every := time.Duration(cfg.HubDistributorIntervalSeconds) * time.Second
		go hubdistributor.New(dbPool).Run(workerCtx, every)
		log.Printf("Hub work-pool distributor started (every %s)\n", every)
	}
	// ADR-0059 addendum: register a tenant's live WhatsApp groups into the Hub's group organizer catalog by
	// itself, for every (hub, tenant, connection) a live contract delegates 'groups' management to — without
	// anyone clicking "Ativar" first. Needs migrations 183/185/187 and OMNIRA_WAHA_ENABLED (the directory this
	// reads groups from only exists when WAHA is on, same rule as the API's own groupDirectory). It NEVER sets
	// wa_groups.enabled: see internal/worker/hubgroupdiscovery's own doc comment for why.
	if cfg.HubGroupAutodiscoveryEnabled {
		if !cfg.WahaEnabled {
			log.Printf("Hub group autodiscovery disabled: needs OMNIRA_WAHA_ENABLED=true")
		} else {
			discoveryCipher, err := channelcrypto.NewAESGCM(cfg.CredentialsKey)
			if err != nil {
				log.Fatalf("hub group autodiscovery: channel credential cipher error: %v", err)
			}
			discoveryCredentialStore := channeladapters.NewPostgresCredentialStore(dbPool, discoveryCipher)
			discoveryConnections := channeladapters.NewPostgresChannelConnectionRepository(dbPool)
			discoveryClient, err := waha.NewClient(cfg.WahaBaseURL, cfg.WahaAPIKey, nil)
			if err != nil {
				log.Fatalf("hub group autodiscovery: WAHA client config error: %v", err)
			}
			discoveryProvider, err := waha.NewProvider(discoveryClient, discoveryCredentialStore)
			if err != nil {
				log.Fatalf("hub group autodiscovery: WAHA provider config error: %v", err)
			}
			groupDirectory := groupsadapters.NewWahaDirectory(discoveryConnections, discoveryProvider)
			interval := time.Duration(cfg.HubGroupAutodiscoveryIntervalSeconds) * time.Second
			go hubgroupdiscovery.New(dbPool, hubGroupDiscoveryDirectory{groupDirectory}).Run(workerCtx, interval)
			log.Printf("Hub group autodiscovery started (every %s)\n", interval)
		}
	}
	livenessRepo := routingadapters.NewPostgresLivenessRepository(dbPool)
	go routingworker.NewSweep(livenessRepo).Run(workerCtx)
	presenceWakeup := routingworker.NewPresenceWakeup(livenessRepo, nc)
	if err := presenceWakeup.Start(workerCtx); err != nil {
		log.Printf("warning: failed to start routing liveness presence wakeup: %v", err)
	} else {
		defer presenceWakeup.Stop()
	}

	// Presence reaper (IAM4.2-A, ADR-0010): the deterministic expiry loop that
	// detects online->offline. Never depends on Valkey keyspace notifications.
	// Reuses the presenceStore connected above; nil when Valkey is not
	// configured or unreachable, in which case presence simply stays
	// unobserved rather than the worker refusing to start.
	if presenceStore != nil {
		presencePublisher := presenceadapters.NewNatsTransitionPublisher(nc)
		presenceLastSeen := presenceadapters.NewCoalescedLastSeenWriter(dbPool)
		go presenceLastSeen.RunFlushLoop(workerCtx, 2*time.Minute)
		go presenceapplication.NewReaper(presenceStore, presencePublisher, presenceLastSeen).Run(workerCtx)
	}

	// Outbound channel delivery (unofficial WhatsApp via WAHA).
	if cfg.WahaEnabled || cfg.MetaEnabled {
		cipher, err := channelcrypto.NewAESGCM(cfg.CredentialsKey)
		if err != nil {
			log.Fatalf("channel credential cipher error: %v", err)
		}
		credentialStore := channeladapters.NewPostgresCredentialStore(dbPool, cipher)
		registry := channelapp.NewMapProviderRegistry()
		if cfg.WahaEnabled {
			client, err := waha.NewClient(cfg.WahaBaseURL, cfg.WahaAPIKey, nil)
			if err != nil {
				log.Fatalf("WAHA client config error: %v", err)
			}
			provider, err := waha.NewProvider(client, credentialStore)
			if err != nil {
				log.Fatalf("WAHA provider config error: %v", err)
			}
			registry.Register(domain.ProviderWAHA, provider)
		}
		if cfg.MetaEnabled {
			metaClient, err := metachannel.NewClient("", "", nil)
			if err != nil {
				log.Fatalf("Meta client config error: %v", err)
			}
			metaProvider, err := metachannel.NewProvider(metaClient, credentialStore)
			if err != nil {
				log.Fatalf("Meta provider config error: %v", err)
			}
			registry.Register(domain.ProviderMetaCloud, metaProvider)
		}
		channelSvc := channelapp.NewChannelService(channeladapters.NewPostgresChannelConnectionRepository(dbPool), registry)
		// Homologation recipient guard: every send below (delivery, group SLA alert) goes through channelSvc. Invalid list = refuse to start.
		recipientAllowlist, err := channelapp.ParseRecipientAllowlist(cfg.OutboundRecipientAllowlist)
		if err != nil {
			log.Fatalf("%v", err)
		}
		if recipientAllowlist != nil {
			channelSvc.WithRecipientAllowlist(recipientAllowlist)
			log.Printf("Outbound recipient allowlist ACTIVE (homologation): %d entries; every other recipient is refused before the provider\n", recipientAllowlist.Len())
		}
		deliveryHandler, err := delivery.NewHandler(delivery.NewPostgresOutboundStore(dbPool), channelSvc, delivery.MaxAttempts)
		if err != nil {
			log.Fatalf("failed to configure delivery worker: %v", err)
		}
		// ADR-0024: operator files. The worker reads them back verified against their recorded size and SHA-256.
		if cfg.MediaDir != "" {
			if outFiles, ferr := mediaadapters.NewOutboundFiles(cfg.MediaDir); ferr != nil {
				log.Printf("outbound media delivery disabled: %v", ferr)
			} else {
				deliveryHandler.WithMediaFiles(outFiles)
				log.Printf("Outbound media delivery enabled (dir=%s/outbound)\n", cfg.MediaDir)
			}
		}
		deliveryConsumer, err := delivery.StartConsumer(workerCtx, js, deliveryHandler)
		if err != nil {
			log.Fatalf("failed to start delivery consumer: %v", err)
		}
		defer deliveryConsumer.Stop()
		log.Printf("Outbound delivery consumer started (waha=%t meta=%t)\n", cfg.WahaEnabled, cfg.MetaEnabled)

		// Stranded-send reconciliation (PILOT.4D3-B2, activated PILOT.4D3-C1):
		// recreates durable send intent for a queued message whose
		// job.channel.send_text.v1 envelope is old enough that OMNIRA_JOBS'
		// own MaxAge guarantees it is no longer retained. Sourced from the
		// SAME jobsstream.MaxAge/ReconciliationGrace values jobsstream.Ensure
		// applied to the stream above — never a separately-tracked value, so
		// drift between "what the stream actually keeps" and "what the
		// reconciler thinks it can rely on" is impossible by construction.
		// PILOT.4D3-C1 only builds/tests this binary; deploying it (and so
		// actually activating bounded retention live) is PILOT.4D3-C2.
		reconciler := delivery.NewReconciler(delivery.NewPostgresReconciliationStore(dbPool), jobsstream.MaxAge, jobsstream.ReconciliationGrace)
		if reconciler.ShouldRun() {
			go reconciler.Run(workerCtx)
		} else {
			log.Printf("channel-send reconciliation: disabled (OMNIRA_JOBS MaxAge<=0, nothing to reconcile against)")
		}

		// Group SLA alert (ADR-0058): the ONE exception to "nothing is sent to a group". Consumes the SAME
		// job.routing.sla_breached.v1 the toast of ADR-0057 reacts to client-side — a second, independent
		// consumer of an event that already exists, not a new producer. Needs a configured channel provider
		// to have anything to send through, which is why this lives inside this WAHA/Meta block. The consumer
		// always starts; whether it actually sends is the group_sla_alert_feature kill switch (migration
		// 000184), checked by SLAAlertService on EVERY event — a platform operator's button in the admin
		// console, not an env var + worker restart.
		alertSvc := groupsapp.NewSLAAlertService(
			groupsadapters.NewPostgresAlertChannelRepository(dbPool),
			groupsadapters.NewPostgresSLAAlertFeatureFlagRepository(dbPool),
			channelSvc, nil)
		alertConsumer, err := groupalert.StartConsumer(workerCtx, js, groupalert.NewHandler(alertSvc))
		if err != nil {
			log.Fatalf("failed to start group alert consumer: %v", err)
		}
		defer alertConsumer.Stop()
		log.Printf("Group SLA alert consumer started (suggest-and-send exception, ADR-0058; live only when the admin console's switch is on)\n")
	} else {
		log.Printf("Outbound delivery disabled (OMNIRA_WAHA_ENABLED != true)\n")
	}

	// K3G-CRM-INTEGRATION.md: the CRM has no webhook, so the status of linked, still-open tickets is read back by polling (read-only, each tenant with
	// its own credential, in a system session of that tenant). Off unless OMNIRA_TICKET_STATUS_POLL_ENABLED=true.
	if cfg.TicketStatusPollEnabled {
		if pollCipher, perr := channelcrypto.NewAESGCM(cfg.CredentialsKey); perr != nil {
			log.Printf("ticket status poll disabled: %v", perr)
		} else {
			store := ticketsadapters.NewLocalTicketStore(dbPool)
			resolver := ticketsadapters.NewK3GTicketingRuntimeResolver(dbPool, channeladapters.NewPostgresChannelConnectionRepository(dbPool),
				channeladapters.NewPostgresCredentialStore(dbPool, pollCipher)).WithNet(crmNet)
			poller := ticketsapplication.NewStatusPoller(store, resolver,
				func(ctx context.Context, fn func(context.Context) error) error {
					return platformdb.WithTenantSession(ctx, dbPool, uuid.Nil, true, fn)
				},
				func(ctx context.Context, tenant uuid.UUID, fn func(context.Context) error) error {
					return platformdb.WithSystemTenantSession(ctx, dbPool, tenant, fn)
				})
			go poller.Run(workerCtx, 5*time.Minute)
			log.Printf("ticket status poll enabled (every 5 min)")
		}
	}

	// Outbound media housekeeping (ADR-0024): independent of which providers deliver, so uploads expire and files are purged either way.
	if cfg.MediaDir != "" {
		if outFiles, ferr := mediaadapters.NewOutboundFiles(cfg.MediaDir); ferr != nil {
			log.Printf("outbound media sweeper disabled: %v", ferr)
		} else {
			go mediaadapters.NewOutboundSweeper(dbPool, outFiles, 60*24*time.Hour).WithRetentionPolicy(cfg.RetentionMediaFromPolicy).Run(workerCtx, 15*time.Minute)
		}
	}

	// Inbound media (ADR-0016 M1): fetch from WAHA right away (it deletes its copy within minutes), check the real
	// type, quarantine, scan with ClamAV, and only then publish. Fails closed: without the antivirus nothing is
	// ever published, it just waits in quarantine.
	if (cfg.WahaEnabled || cfg.MetaEnabled) && cfg.MediaDir != "" {
		store, err := mediaadapters.NewFileStore(cfg.MediaDir)
		if err != nil {
			log.Fatalf("media store error: %v", err)
		}
		var wahaFetcher mediaports.Fetcher
		if cfg.WahaEnabled {
			wahaClient, err := waha.NewClient(cfg.WahaBaseURL, cfg.WahaAPIKey, nil)
			if err != nil {
				log.Fatalf("media: WAHA client config error: %v", err)
			}
			wf, err := mediaadapters.NewWahaFetcher(wahaClient, cfg.WahaBaseURL)
			if err != nil {
				log.Fatalf("media fetcher error: %v", err)
			}
			wahaFetcher = wf
		}
		var metaMediaClient *metachannel.Client
		if cfg.MetaEnabled {
			if metaMediaClient, err = metachannel.NewClient("", "", nil); err != nil {
				log.Fatalf("media: Meta client config error: %v", err)
			}
		}
		mediaCipher, err := channelcrypto.NewAESGCM(cfg.CredentialsKey)
		if err != nil {
			log.Fatalf("media: credential cipher error: %v", err)
		}
		fetcher := mediaadapters.NewRoutingFetcher(dbPool, channeladapters.NewPostgresCredentialStore(dbPool, mediaCipher), wahaFetcher, metaMediaClient)
		av := mediaadapters.NewClamAV(cfg.ClamAVAddr)
		mediaCounters := mediaapp.NewCounters()
		if prev := hc.ExtraMetrics; prev != nil {
			hc.ExtraMetrics = func() string { return prev() + mediaCounters.Render() }
		} else {
			hc.ExtraMetrics = mediaCounters.Render
		}
		mediaProc, err := mediaapp.NewProcessor(mediaadapters.NewPostgresRepository(dbPool).WithRetentionPolicy(cfg.RetentionMediaFromPolicy), store, fetcher, av, mediaapp.DefaultConfig(), mediaCounters)
		if err != nil {
			log.Fatalf("media processor error: %v", err)
		}
		go mediaProc.Run(workerCtx, 2*time.Second)
		// Audio transcription with the TENANT'S OWN Gemini key (ADR-0016, emenda de 2026-12-22): only the audio of tenants that accepted
		// that term is ever claimed here; everybody else's stays with the local engine below.
		if gemini, gerr := mediaadapters.NewGemini(""); gerr != nil {
			log.Fatalf("gemini config error: %v", gerr)
		} else {
			repo := mediaadapters.NewPostgresRepository(dbPool)
			external, eerr := mediaapp.NewExternalTranscriptionProcessor(repo, repo, store, mediaadapters.NewTenantAIResolver(dbPool, mediaCipher), gemini, aiusageadapters.NewPostgresLedger(dbPool), mediaCounters)
			if eerr != nil {
				log.Fatalf("external transcription processor error: %v", eerr)
			}
			go external.Run(workerCtx, 3*time.Second)
			log.Printf("External audio transcription started (only tenants that accepted it)\n")
		}
		// Audio transcription (ADR-0016 M2) of everybody else: local engine only, the audio never leaves this machine.
		if cfg.WhisperURL != "" {
			engine, err := mediaadapters.NewWhisper(cfg.WhisperURL, "whisper-large-v3-turbo-q5_0")
			if err != nil {
				log.Fatalf("whisper config error: %v", err)
			}
			transcriber, err := mediaapp.NewTranscriptionProcessor(mediaadapters.NewPostgresRepository(dbPool), store, engine, mediaCounters)
			if err != nil {
				log.Fatalf("transcription processor error: %v", err)
			}
			go transcriber.Run(workerCtx, 3*time.Second)
			log.Printf("Audio transcription started (local engine at %s)\n", cfg.WhisperURL)
		} else {
			log.Printf("Local audio transcription disabled (OMNIRA_WHISPER_URL empty)\n")
		}
		// Image / PDF reading with the TENANT'S OWN Gemini key (ADR-0017 Wave 9/10): off unless the flag is on, and even
		// then only tenants that opted in are ever touched. It cannot start without the usage ledger and the budget.
		if intelligenceapp.FlagsFromEnv(nil).MultimodalAnalysisEnabled {
			credCipher, cerr := channelcrypto.NewAESGCM(cfg.CredentialsKey)
			gemini, gerr := mediaadapters.NewGemini("")
			if cerr != nil || gerr != nil {
				log.Printf("Image/PDF analysis disabled (credential cipher: %v, gemini adapter: %v)\n", cerr, gerr)
			} else {
				repo := mediaadapters.NewPostgresRepository(dbPool)
				vision, verr := mediaapp.NewVisionProcessor(repo, repo, store, mediaadapters.NewTenantAIResolver(dbPool, credCipher), gemini, aiusageadapters.NewPostgresLedger(dbPool), mediaCounters)
				if verr != nil {
					log.Fatalf("vision processor error: %v", verr)
				}
				go vision.Run(workerCtx, 5*time.Second)
				log.Printf("Image/PDF analysis started (per-tenant Gemini opt-in, monthly budget enforced)\n")
			}
		} else {
			log.Printf("Image/PDF analysis disabled (OMNIRA_MULTIMODAL_ANALYSIS_ENABLED is not true)\n")
		}
		// Group chat images (ADR-0015 addendum 2): fetch + antivirus-clear a group's image/PDF attachments the
		// SAME way 1:1 media already does — the same Fetcher/Scanner/Store, a second Processor against its own
		// table (wa_group_message_media), never message_media. Runs whenever the inbound media pipeline itself
		// runs: receiving and clearing a file is not an AI call, so it is not behind the AI opt-in below.
		groupMediaRepo := groupsadapters.NewGroupMediaRepository(dbPool).WithRetentionPolicy(cfg.RetentionMediaFromPolicy)
		groupMediaProc, err := mediaapp.NewProcessor(groupMediaRepo, store, fetcher, av, mediaapp.DefaultConfig(), mediaCounters)
		if err != nil {
			log.Fatalf("group media processor error: %v", err)
		}
		go groupMediaProc.Run(workerCtx, 2*time.Second)
		// Image/PDF reading of group attachments with the TENANT'S OWN Gemini key (ADR-0016, same opt-in and
		// budget enforcement 1:1 vision already uses) — its own flag, separate from
		// OMNIRA_MULTIMODAL_ANALYSIS_ENABLED: turning 1:1 vision on must never silently also start reading a
		// tenant's group images, and vice versa.
		if os.Getenv("OMNIRA_GROUP_MEDIA_ANALYSIS_ENABLED") == "true" {
			groupCredCipher, cerr := channelcrypto.NewAESGCM(cfg.CredentialsKey)
			groupGemini, gerr := mediaadapters.NewGemini("")
			if cerr != nil || gerr != nil {
				log.Printf("Group image/PDF analysis disabled (credential cipher: %v, gemini adapter: %v)\n", cerr, gerr)
			} else {
				groupVision, verr := mediaapp.NewVisionProcessor(groupMediaRepo, groupMediaRepo, store, mediaadapters.NewTenantAIResolver(dbPool, groupCredCipher), groupGemini, aiusageadapters.NewPostgresLedger(dbPool), mediaCounters)
				if verr != nil {
					log.Fatalf("group vision processor error: %v", verr)
				}
				go groupVision.Run(workerCtx, 5*time.Second)
				log.Printf("Group image/PDF analysis started (per-tenant Gemini opt-in, monthly budget enforced)\n")
			}
		} else {
			log.Printf("Group image/PDF analysis disabled (OMNIRA_GROUP_MEDIA_ANALYSIS_ENABLED != true)\n")
		}
		go func() {
			probe := func() {
				pctx, cancel := context.WithTimeout(workerCtx, 8*time.Second)
				defer cancel()
				err := av.Ping(pctx)
				mediaCounters.SetAntivirusUp(err == nil)
				if err != nil {
					log.Printf("media: antivirus not answering (%v); files wait in quarantine and are NOT published", err)
				}
			}
			probe()
			t := time.NewTicker(time.Minute)
			defer t.Stop()
			for {
				select {
				case <-workerCtx.Done():
					return
				case <-t.C:
					probe()
				}
			}
		}()
		log.Printf("Inbound media pipeline started (dir=%s, clamd=%s)\n", cfg.MediaDir, cfg.ClamAVAddr)
	} else {
		log.Printf("Inbound media pipeline disabled (needs OMNIRA_WAHA_ENABLED=true and OMNIRA_MEDIA_DIR)\n")
	}

	// Conversation Intelligence (ADR-0017): event -> durable job -> runner. Off with topic_threads_enabled=false. It is never
	// a single point of failure: with this worker stopped, messages are still ingested, read and answered; jobs wait.
	intelligenceFlags := intelligenceapp.FlagsFromEnv(nil)
	if intelligenceFlags.TopicThreadsEnabled {
		intelligenceCounters := intelligenceapp.NewCounters()
		prev := hc.ExtraMetrics
		hc.ExtraMetrics = func() string {
			out := intelligenceCounters.Render()
			if prev != nil {
				out = prev() + out
			}
			return out
		}
		jobStore := intelligenceadapters.NewPostgresJobStore(dbPool)
		topicRepo := intelligenceadapters.NewPostgresTopicRepository(dbPool)
		routingSvc := intelligenceapp.NewRoutingService(intelligenceadapters.NewPostgresRoutingRepository(dbPool), topicRepo, intelligenceFlags, intelligencedomain.DefaultRoutingConfig(), intelligenceCounters)
		session := func(ctx context.Context, tenantID uuid.UUID, fn func(context.Context) error) error {
			return platformdb.WithSystemTenantSession(ctx, dbPool, tenantID, func(c context.Context) error {
				// ADR-0038: a company suspended after its job was claimed is not processed (the claim already skips
				// suspended companies); the job is retried later like any transient condition.
				if active, err := platformdb.LockTenantActive(c, platformdb.QuerierFromContext(c, dbPool), tenantID); err != nil {
					return err
				} else if !active {
					return errors.New("company is suspended")
				}
				return fn(c)
			})
		}
		var pipeline intelligenceapp.Pipeline = intelligenceapp.RoutingPipeline{Routing: routingSvc}
		if intelligenceFlags.TopicSummariesEnabled {
			// best-effort extra step: a summary problem never fails or delays message processing
			summarySvc := intelligenceapp.NewSummaryService(topicRepo, intelligenceadapters.NewPostgresSummaryRepository(dbPool), intelligenceadapters.NewPostgresContextRepository(dbPool),
				intelligenceadapters.NewPostgresRoutingRepository(dbPool), intelligenceadapters.NewTopicSummarizerFromConfig(cfg, aiGuard), intelligenceFlags).WithLedger(aiusageadapters.NewPostgresLedger(dbPool))
			pipeline = intelligenceapp.SummaryPipeline{Next: pipeline, Summaries: summarySvc}
		}
		if intelligenceFlags.TopicAIRoutingEnabled {
			// shadow only: the proposal is recorded, never applied; a failure never touches the routing
			pipeline = intelligenceapp.ShadowPipeline{Next: pipeline, Classifier: intelligenceapp.NewTopicClassifier(intelligenceadapters.NewPostgresRoutingRepository(dbPool),
				intelligenceadapters.NewPostgresContextRepository(dbPool), intelligenceadapters.NewPostgresSummaryRepository(dbPool), intelligenceadapters.NewModelRouterFromConfig(cfg, aiGuard), intelligenceFlags, intelligenceCounters).WithLedger(aiusageadapters.NewPostgresLedger(dbPool))}
		}
		if intelligenceFlags.AutoTicketPolicyEnabled {
			// only the unambiguous policy actions, and a problem here never fails the job
			pipeline = intelligenceapp.TicketPolicyPipeline{Next: pipeline, Tickets: intelligenceapp.NewTopicTicketService(topicRepo, intelligenceadapters.NewPostgresTicketPolicyRepository(dbPool),
				intelligenceadapters.NewPostgresRoutingRepository(dbPool), inboxadapters.TicketStore{PostgresInboundStore: inboxadapters.NewPostgresInboundStore(dbPool)}, intelligenceapp.NewTopicService(topicRepo), intelligenceFlags)}
		}
		if intelligenceFlags.PrivateHandoffEnabled {
			// before routing: a valid token places the message with the strongest evidence
			pipeline = intelligenceapp.HandoffPipeline{Next: pipeline, Handoffs: intelligenceapp.NewHandoffService(intelligenceadapters.NewPostgresHandoffRepository(dbPool),
				intelligenceadapters.NewPostgresRoutingRepository(dbPool), intelligenceFlags, intelligenceCounters)}
		}
		runner := intelligenceapp.NewJobRunner(jobStore, pipeline, session, intelligenceapp.DefaultJobRunnerConfig(), intelligenceCounters)
		go runner.Run(workerCtx, 2*time.Second)
		handler, err := intelligenceworker.NewHandler(jobStore)
		if err != nil {
			log.Fatalf("intelligence handler error: %v", err)
		}
		intelligenceConsumer, err := intelligenceworker.StartConsumer(workerCtx, js, handler)
		if err != nil {
			log.Fatalf("failed to start intelligence consumer: %v", err)
		}
		defer intelligenceConsumer.Stop()
		log.Printf("Conversation Intelligence pipeline started (auto routing=%v)\n", intelligenceFlags.TopicAutoRoutingEnabled)
	}

	// Group AI observer (ADR-0055): suggest-only classification of WhatsApp group messages, never applied,
	// never sent anywhere. Deliberately its own flag and its own small poller, NOT a branch of the
	// Conversation Intelligence pipeline above — that pipeline's AI step (TopicAIRoutingEnabled) is a single
	// global switch that would also turn AI classification on for every tenant's 1:1 conversations, not just
	// the one group an administrator opted in (wa_groups.ai_observer_enabled). Off unless BOTH this flag and
	// a group's own opt-in are true, so no AI call ever happens for a tenant that never asked for it.
	if os.Getenv("OMNIRA_GROUP_AI_OBSERVER_ENABLED") == "true" {
		if !cfg.AIReady() {
			log.Printf("Group AI observer disabled: OMNIRA_AI_* is not configured\n")
		} else if gen, gerr := platformai.PlatformGenerator(aiGuard, cfg.AIProvider, cfg.AIAPIKey, cfg.AIModel, time.Duration(cfg.AITimeoutSeconds)*time.Second); gerr != nil {
			log.Printf("Group AI observer disabled: %v\n", gerr)
		} else {
			observerCfg := groupsapp.Config{Provider: cfg.AIProvider, Model: cfg.AIModel, MaxOutputTokens: 200, Timeout: time.Duration(cfg.AITimeoutSeconds) * time.Second}
			observer := groupsapp.NewService(groupsadapters.NewPostgresObserverRepository(dbPool), gen, observerCfg, nil)
			go observer.Run(workerCtx, 5*time.Second)
			log.Printf("Group AI observer started (provider=%s, suggest-only, per-group opt-in)\n", cfg.AIProvider)
		}
	} else {
		log.Printf("Group AI observer disabled (OMNIRA_GROUP_AI_OBSERVER_ENABLED != true)\n")
	}

	// Group copilot (ADR-0060): keeps the memory of the groups an administrator enabled the AI for, extracts imported exports and consolidates old items.
	// Off unless OMNIRA_GROUP_MEMORY_ENABLED=true. A model call is never made inside a transaction. The retention sweep of the encrypted raw imports runs
	// ALWAYS, even with the copilot off and for a suspended company: switching the feature off (the rollback) must not make raw files outlive their retention.
	{
		groupAIFlags := groupaiapp.FlagsFromEnv(nil)
		groupAISession := func(ctx context.Context, tenantID uuid.UUID, fn func(context.Context) error) error {
			return platformdb.WithSystemTenantSession(ctx, dbPool, tenantID, func(c context.Context) error {
				if active, err := platformdb.LockTenantActive(c, platformdb.QuerierFromContext(c, dbPool), tenantID); err != nil {
					return err
				} else if !active {
					return errors.New("company is suspended")
				}
				return fn(c)
			})
		}
		sweepSession := func(ctx context.Context, tenantID uuid.UUID, fn func(context.Context) error) error {
			return platformdb.WithSystemTenantSession(ctx, dbPool, tenantID, fn)
		}
		groupAIModels := intelligenceadapters.NewModelRouterFromConfig(cfg, aiGuard)
		groupAIEngine := groupaiapp.NewEngine(groupaiadapters.NewStore(dbPool), groupAISession, groupAIModels, groupAIFlags).
			WithLedger(aiusageadapters.NewPostgresLedger(dbPool)).WithSweepSessions(sweepSession)
		go groupAIEngine.RunSweep(workerCtx, time.Minute)
		if groupAIFlags.MemoryEnabled {
			if groupAIFlags.ImportEnabled {
				if c, err := groupaiadapters.NewImportCipher(cfg.CredentialsKey); err != nil {
					log.Printf("group copilot: imports disabled, no cipher: %v", err)
				} else {
					groupAIEngine.WithCipher(c)
				}
			}
			go groupAIEngine.Run(workerCtx, time.Minute)
			log.Printf("Group copilot started (imports=%v, auto analyze=%v)\n", groupAIFlags.ImportEnabled, groupAIFlags.AutoAnalyze)
			// group-operations F7: the contextual copilot of a group (suggestions only). It starts with the group AI's own switch, but a job exists only for a company with
			// group_copilot_subjects ON (default OFF) and a group with its AI consent ON; with neither, the queue is empty and nothing is read.
			go groupaiapp.NewCopilotEngine(groupaiadapters.NewCopilotStore(dbPool), groupAIModels).WithLedger(aiusageadapters.NewPostgresLedger(dbPool)).
				WithConfig(groupaiapp.CopilotConfigFromEnv(nil)).Run(workerCtx, 10*time.Second)
		}
	}

	// CONTEXT.2 (Context Intelligence v2): event -> context window -> runner -> structured analysis. FOUNDATION
	// CODE, not cleared for production (docs/implementation/CONTEXT-INTELLIGENCE-V2.md). Independent of
	// OMNIRA_TOPIC_THREADS_ENABLED on purpose: windowing is orthogonal to topic classification. Without a model
	// configured for TaskContextWindowAnalyze, WindowAnalyzerService itself degrades to a no-op (same rule as the
	// topic classifier) — the scheduling plumbing still runs and is provable end-to-end either way.
	if intelligenceFlags.ContextIntelligenceV2Enabled {
		windowStore := intelligenceadapters.NewPostgresContextWindowStore(dbPool)
		windowSession := func(ctx context.Context, tenantID uuid.UUID, fn func(context.Context) error) error {
			return platformdb.WithSystemTenantSession(ctx, dbPool, tenantID, func(c context.Context) error {
				if active, err := platformdb.LockTenantActive(c, platformdb.QuerierFromContext(c, dbPool), tenantID); err != nil {
					return err
				} else if !active {
					return errors.New("company is suspended")
				}
				return fn(c)
			})
		}
		windowModels := intelligenceadapters.NewModelRouterFromConfig(cfg, aiGuard)
		windowLedger := aiusageadapters.NewPostgresLedger(dbPool)
		// WithMediaPipelines: whether each media pipeline can ever actually settle a "pending" row right now —
		// without this, a tenant that never opted into vision (or a deployment with transcription off) would
		// retry, and eventually dead-letter, every window containing that kind of attachment (Codex review
		// round 7). Matches the exact flags gating VisionProcessor/TranscriptionProcessor further up.
		windowAnalyzer := intelligenceapp.NewWindowAnalyzerService(windowStore, intelligenceadapters.NewPostgresContextAnalysisRepository(dbPool),
			intelligenceadapters.NewPostgresTopicRepository(dbPool), intelligenceadapters.NewPostgresSummaryRepository(dbPool),
			windowModels).WithLedger(windowLedger).WithMediaPipelines(intelligenceports.MediaPipelines{
			TranscriptionEnabled: cfg.WhisperURL != "", VisionEnabled: intelligenceFlags.MultimodalAnalysisEnabled,
		})
		// WithUsageFlush: the runner collects each analysis' ledger writes instead of letting them open their own
		// nested session while still holding this window's own (Codex review round 5) — it performs them itself,
		// right after releasing that connection, on a context with no session of its own.
		contextFeatureFlags := intelligenceadapters.NewPostgresContextIntelligenceV2FeatureFlagRepository(dbPool)
		windowRunner := intelligenceapp.NewContextWindowRunner(windowStore, windowAnalyzer, windowSession, intelligenceapp.DefaultContextWindowRunnerConfig(), nil).
			WithUsageFlush(func(ctx context.Context, items []aiusage.Record) error {
				for _, rec := range items {
					if err := windowLedger.Record(ctx, rec); err != nil {
						return err
					}
				}
				return nil
			}).
			WithLiveGate(contextFeatureFlags.Enabled)
		go windowRunner.Run(workerCtx, 2*time.Second)
		windowHandler, err := contextwindowworker.NewHandler(windowStore, contextwindow.DefaultPolicy())
		if err != nil {
			log.Fatalf("context window handler error: %v", err)
		}
		windowConsumer, err := contextwindowworker.StartConsumer(workerCtx, js, windowHandler)
		if err != nil {
			log.Fatalf("failed to start context window consumer: %v", err)
		}
		defer windowConsumer.Stop()
		_, modelReady := windowModels.Route(intelligenceapp.TaskContextWindowAnalyze)
		log.Printf("Context Intelligence v2 window scheduling + analysis started (CONTEXT.2A/2B; model configured=%v; paused until the admin-console switch is turned on)\n", modelReady == nil)
	}

	// Flow Builder runtime (ADR-0019), only when OMNIRA_FLOWS_ENABLED=true: the inbound-message consumer and the sweeper for
	// timeouts, stranded conversations and runs of closed conversations.
	if cfg.FlowsEnabled {
		flowRepo := flowsadapters.NewPostgresFlowRepository(dbPool)
		// The contact's "end this attendance" command closes through the same use case as an agent's finalize (source "system").
		attendanceForFlows := attendanceapplication.NewService(attendanceadapters.NewPostgresRepository(dbPool), attendanceadapters.NewAuthorizer(dbPool),
			attendanceadapters.NewAuditor(auditadapters.NewPostgresAuditEventRepository(dbPool)))
		var serviceFlow *servicectxadapters.FlowEffects
		if cfg.ServiceContextEnabled {
			serviceSvc, _, _ := servicectxadapters.Build(dbPool, servicectxadapters.Options{})
			// ADR-0049 phase 6: the service-session nodes of the Flow Builder (without the module they take their error port)
			serviceFlow = servicectxadapters.NewFlowEffects(dbPool, serviceSvc)
			if cfg.ServiceFinalizeHookEnabled {
				// a flow that ends the attendance also closes its service session (source "flow"), in the same transaction
				attendanceForFlows.WithSessionCloser(servicectxadapters.FinalizeHook(dbPool, serviceSvc))
			}
		}
		flowEffects := flowsadapters.NewPostgresEffects(dbPool, messagesapplication.NewSystemSender(messagesadapters.NewPostgresOutboundStore(dbPool))).WithCloser(attendanceForFlows)
		if serviceFlow != nil {
			flowEffects.WithService(serviceFlow)
		}
		flowCounters := flowsapplication.NewCounters()
		prevMetrics := hc.ExtraMetrics
		hc.ExtraMetrics = func() string {
			out := flowCounters.Render()
			if prevMetrics != nil {
				out = prevMetrics() + out
			}
			return out
		}
		// AI nodes (ADR-0019): only with OMNIRA_FLOWS_AI_ENABLED=true AND a ready platform model; otherwise they take their error port.
		var flowAI flowsports.AIGateway
		if cfg.FlowsAIEnabled && cfg.AIReady() {
			gen, gerr := platformai.PlatformGenerator(aiGuard, cfg.AIProvider, cfg.AIAPIKey, cfg.AIModel, time.Duration(cfg.AITimeoutSeconds)*time.Second)
			if gerr != nil {
				log.Printf("Flow AI nodes disabled: %v\n", gerr)
			} else {
				flowAI = flowsapplication.NewAIService(gen, aiusageadapters.NewPostgresLedger(dbPool), flowRepo, cfg.AIProvider, cfg.AIModel)
				log.Printf("Flow AI nodes enabled (provider=%s)\n", cfg.AIProvider)
			}
		}
		// HTTP node (ADR-0019 addendum): only with OMNIRA_FLOWS_HTTP_ENABLED=true and the credentials key; otherwise it takes its error port.
		if cfg.FlowsHTTPEnabled {
			private, perr := flowsadapters.ParsePrivateAllow(cfg.FlowsHTTPPrivateAllow)
			if perr != nil {
				log.Printf("Flow HTTP node: OMNIRA_FLOWS_HTTP_PRIVATE_ALLOW ignored (no private range opened): %v\n", perr)
				private = nil
			}
			if httpCipher, cerr := channelcrypto.NewAESGCM(cfg.CredentialsKey); cerr != nil {
				log.Printf("Flow HTTP node disabled: %v\n", cerr)
			} else {
				flowEffects.WithHTTP(flowsadapters.NewHTTPGateway(dbPool, httpCipher, flowsadapters.HTTPGatewayOptions{PerMinute: cfg.FlowsHTTPPerMinute, Private: private}))
				log.Printf("Flow HTTP node enabled (%d companies with private ranges opened)\n", len(private))
			}
		}
		flowEngine := flowsapplication.NewEngine(flowRepo, flowRepo, flowEffects.WithRouting(routingEngine, presenceChecker), flowsapplication.AllExecutorsWith(flowAI)).WithMetrics(flowCounters)
		routingEngine.WithFlowStarter(flowEngine) // the overflow chain may start a published flow on a conversation (destination "flow")
		flowHandler, err := flowsworker.NewHandler(flowsworker.NewPostgresConversationRunner(dbPool), flowEngine)
		if err != nil {
			log.Fatalf("flows handler error: %v", err)
		}
		flowConsumer, err := flowsworker.StartConsumer(workerCtx, js, flowHandler)
		if err != nil {
			log.Fatalf("failed to start flows consumer: %v", err)
		}
		defer flowConsumer.Stop()
		go flowsworker.NewSweeper(dbPool, flowRepo, flowEngine).WithMetrics(flowCounters).Run(workerCtx, 15*time.Second)
		log.Printf("Flow Builder runtime started\n")
	}

	log.Printf("Worker starting (env: %s)\n", cfg.Env)
	log.Printf("Publish interval: 1 second\n")
	log.Printf("Metrics server: http://0.0.0.0:9090/metrics\n")

	// Metrics server
	go func() {
		if err := metricsServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Printf("metrics server error: %v\n", err)
		}
	}()

	// Worker loop (publisher)
	go func() {
		if err := pub.Start(workerCtx, 1*time.Second); err != nil {
			log.Printf("publisher error: %v", err)
		}
	}()

	// Wait for signal
	sig := <-sigChan
	log.Printf("signal received: %v, graceful shutdown...\n", sig)
	workerCancel()

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), time.Duration(cfg.GracefulShutdown)*time.Second)
	defer shutdownCancel()

	// Shutdown metrics server
	metricsServer.Shutdown(shutdownCtx)

	select {
	case <-shutdownCtx.Done():
		log.Println("Worker shutdown timeout exceeded")
		os.Exit(1)
	default:
		log.Println("Worker shutdown complete")
	}
}

// hubGroupDiscoveryDirectory adapts groups/adapters.Directory (which picks a connection among the
// tenant's active ones when given a hint, or uuid.Nil to let it decide) to hubgroupdiscovery.Directory
// (always called with the EXACT connection id the eligible-triple query already resolved) — so the Hub
// worker package only ever imports its own small Directory interface, never groups/adapters internals.
type hubGroupDiscoveryDirectory struct{ dir groupsadapters.Directory }

func (a hubGroupDiscoveryDirectory) List(ctx context.Context, tenantID, connectionID uuid.UUID) ([]hubgroupdiscovery.Group, error) {
	_, groups, err := a.dir.List(ctx, tenantID, connectionID)
	if err != nil {
		return nil, err
	}
	out := make([]hubgroupdiscovery.Group, 0, len(groups))
	for _, g := range groups {
		out = append(out, hubgroupdiscovery.Group{ProviderGroupID: g.JID, Name: g.Name})
	}
	return out, nil
}

// routingNotifier adapts the system sender to the routing engine's Notifier: the message goes out like any system text (outbox, window rules
// and idempotency key included); a closed 24h window or a missing channel is not an error of routing.
type routingNotifier struct {
	sender interface {
		Send(ctx context.Context, conversationID uuid.UUID, text, idempotencyKey string) (messagesapplication.SystemSendStatus, error)
	}
}

func (n routingNotifier) Send(ctx context.Context, conversationID uuid.UUID, text, key string) error {
	_, err := n.sender.Send(ctx, conversationID, text, key)
	return err
}
