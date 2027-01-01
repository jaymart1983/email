package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jaymart1983/email/internal/domain"
	"github.com/jaymart1983/email/web"
	"github.com/jaymart1983/homelab-ops/platform/pkg/aithread"
	"github.com/jaymart1983/homelab-ops/platform/pkg/auth"
	"github.com/jaymart1983/homelab-ops/platform/pkg/config"
	"github.com/jaymart1983/homelab-ops/platform/pkg/db"
	"github.com/jaymart1983/homelab-ops/platform/pkg/jobs"
	"github.com/jaymart1983/homelab-ops/platform/pkg/mcp"
	"github.com/jaymart1983/homelab-ops/platform/pkg/media"
	"github.com/jaymart1983/homelab-ops/platform/pkg/notify"
	"github.com/jaymart1983/homelab-ops/platform/pkg/server"
	"github.com/jaymart1983/homelab-ops/platform/pkg/sse"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cfg, err := config.LoadFromEnv()
	if err != nil {
		logger.Error("invalid configuration", "err", err)
		os.Exit(1)
	}

	var authStore auth.Store
	var mcpStore mcp.Store
	var mailStore domain.Store

	if cfg.DatabaseURL != "" {
		pool, err := db.Open(ctx, cfg.DatabaseURL)
		if err != nil {
			logger.Error("failed to open database", "err", err)
			os.Exit(1)
		}
		defer pool.Close()
		authStore = auth.NewPostgresStore(pool)
		mcpStore = mcp.NewPostgresStore(pool)
		mailStore = domain.NewPostgresStore(pool)
	} else {
		logger.Warn("DATABASE_URL unset; running with ephemeral in-memory stores")
		authStore = auth.NewMemoryStore()
		mcpStore = mcp.NewMemoryStore()
		mailStore = domain.NewMemoryStore()
	}

	authSvc := auth.NewService(cfg, authStore, nil)
	mcpSrv := mcp.NewServer(cfg, mcpStore, authSvc, authStore)
	mcpSrv.SetServerInfo(mcp.ServerInfo{
		Name:        cfg.AppSlug,
		Title:       cfg.AppName,
		Version:     "1.0.0",
		Description: "Self-hosted household email server with Telnyx delivery, full-text search, labels, snooze, and AI summaries.",
		WebsiteURL:  cfg.PublicOrigin,
	})

	mux := http.NewServeMux()
	authSvc.RegisterRoutes(mux)
	mcpSrv.RegisterRoutes(mux)

	broker := sse.NewBroker()
	broker.RegisterRoutes(mux, authSvc)

	var aiProvider aithread.Provider = &aithread.EchoProvider{}
	if cfg.GeminiAPIKey != "" {
		aiProvider = aithread.NewGeminiProvider(cfg.GeminiAPIKey, cfg.GeminiModel)
	}
	aiSvc := aithread.NewService(aiProvider, broker, "You are the AI email assistant for "+cfg.AppName+". Help users summarize threads, draft polite and concise replies, and organize their inbox.")
	aiSvc.RegisterRoutes(mux, authSvc)

	notifySvc := notify.NewService(broker, cfg.VAPIDPublicKey)
	notifySvc.RegisterRoutes(mux, authSvc)

	mediaStore, err := media.NewStoreFromConfig(cfg, 25<<20)
	if err != nil {
		logger.Error("failed to initialize media store", "err", err)
		os.Exit(1)
	}
	mediaStore.RegisterRoutes(mux, authSvc)

	emailDomain := strings.TrimSpace(os.Getenv("EMAIL_DOMAIN"))
	if emailDomain == "" && cfg.TelnyxFromEmail != "" {
		if at := strings.Index(cfg.TelnyxFromEmail, "@"); at > 0 {
			emailDomain = strings.TrimSpace(cfg.TelnyxFromEmail[at+1:])
		}
	}
	telnyxDomainID := strings.TrimSpace(os.Getenv("TELNYX_DOMAIN_ID"))
	telnyxClient := domain.NewTelnyxClient(cfg.TelnyxAPIKey, cfg.TelnyxPublicKey, telnyxDomainID)
	cfWebhookSecret := strings.TrimSpace(os.Getenv("CLOUDFLARE_EMAIL_WEBHOOK_SECRET"))
	if cfWebhookSecret == "" {
		cfWebhookSecret = strings.TrimSpace(os.Getenv("EMAIL_CLOUDFLARE_WEBHOOK_SECRET"))
	}

	// Wire transactional EmailSender via Telnyx so Email OTP and Admin Invite Links work automatically when configured.
	if cfg.TelnyxAPIKey != "" && emailDomain != "" {
		fromAddr := strings.TrimSpace(cfg.TelnyxFromEmail)
		if fromAddr == "" {
			fromAddr = "noreply@" + emailDomain
		}
		authSvc.SetEmailSender(func(sendCtx context.Context, to, subject, body string) error {
			_, err := telnyxClient.Send(sendCtx, domain.OutboundMailRequest{
				From:     domain.Address{Email: fromAddr, Name: cfg.AppName},
				To:       []domain.Address{{Email: to}},
				Subject:  subject,
				TextBody: body,
			})
			return err
		})
	}

	mailSvc := domain.NewService(domain.Options{
		EmailDomain:             emailDomain,
		TelnyxDomainID:          telnyxDomainID,
		CloudflareWebhookSecret: cfWebhookSecret,
		Store:                   mailStore,
		AuthStore:               authStore,
		Transport:               telnyxClient,
		MediaStore:              mediaStore,
		Broker:                  broker,
		NotifySvc:               notifySvc,
		AI:                      domain.NewAIHelper(cfg.GeminiAPIKey, cfg.GeminiModel),
		Logger:                  logger,
	})

	// Register custom email HTTP routes, Telnyx webhook (/webhooks/comms/email), and MCP tools.
	domain.Register(mux, authSvc, authStore, mcpSrv, mailSvc, cfg.TelnyxPublicKey, cfg.DevLogin)

	// Background job scheduler (supports both always-on Unraid ticker and cloud cron webhook).
	sched := jobs.NewScheduler(logger)
	sched.SetCronSecret(cfg.JobCronSecret)
	sched.Register(jobs.Job{
		Name:     "mail_dispatch_and_snooze",
		Interval: 30 * time.Second,
		Run:      mailSvc.ProcessBackgroundTicks,
	})
	sched.RegisterRoutes(mux, authSvc)
	if !cfg.DisableInternalJobSchedule {
		sched.Start(ctx)
		// Fast 1-second loop for responsive Undo-Send countdown dispatch.
		go func() {
			ticker := time.NewTicker(1 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					_ = mailSvc.ProcessBackgroundTicks(ctx)
				}
			}
		}()
	}

	if err := server.ListenAndServe(ctx, server.Options{
		Config: cfg,
		Mux:    mux,
		WebFS:  web.StaticFS(),
		Logger: logger,
	}); err != nil {
		logger.Error("server exited with error", "err", err)
		os.Exit(1)
	}
}
