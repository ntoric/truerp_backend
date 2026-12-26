package main

import (
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	"truerp/controllers"
	"truerp/middleware"
	"truerp/routes"
	"truerp/services"
	"truerp/services/audit"
	"truerp/telemetry"
	"truerp/transport"
	"truerp/utils"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
)

func main() {
	if secret := strings.TrimSpace(os.Getenv("JWT_SECRET")); secret != "" {
		utils.SetJWTSecret(secret)
	} else {
		log.Println("WARNING: JWT_SECRET is not set; using insecure default. Set JWT_SECRET in production.")
	}
	utils.ConfigureSessionTokenTTL(24 * time.Hour)

	// Optional OpenTelemetry export (SigNoz). Idle unless configured via
	// OTEL_* env vars or Developer Settings → Observability (applied below,
	// once the DB is up); errors never stop the server.
	telemetry.Setup()

	utils.InitDatabase()

	// Start the async audit pipeline: registers DB change-capture hooks,
	// creates this/next month's audit shard tables, and launches the queue
	// workers that persist log batches off the request path.
	audit.Start(utils.DB)

	// Optional shared cache (REDIS_URL). Catalog writes invalidate cached
	// product-list versions; without Redis both are no-ops.
	utils.InitRedis()
	utils.RegisterCatalogVersionHooks(utils.DB)

	// Flush pending audit entries on termination.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		audit.Shutdown()
		telemetry.Shutdown(5 * time.Second)
		os.Exit(0)
	}()

	// Saved Developer Settings → Observability override the env config.
	controllers.ApplySavedObservabilitySettings()

	controllers.EnsureDefaultSuperAdmin()
	controllers.EnsureStoresMigrated()
	controllers.SeedDefaultOAuthClients(utils.DB)
	_ = services.GetDefaultStorageService()

	// Register all migration importers with the async job framework so the
	// /api/v1/migration/jobs endpoints can dispatch by kind.
	controllers.RegisterMigrationRunners()

	// Start the background scheduler that auto-sends email campaigns when
	// their scheduled date/time arrives.
	controllers.StartEmailCampaignScheduler()
	controllers.StartMarketingCampaignScheduler()
	controllers.StartSubscriptionRenewalScheduler()

	// Start the background scheduler that auto-emails the daily/periodic
	// report PDF to configured recipients at the configured time each day.
	controllers.StartDailyReportEmailScheduler()
	controllers.StartPartyBalanceReportEmailScheduler()
	controllers.StartTelegramLinkPoller()
	// Daily cleanup of inbound webhook logs past their retention period.
	controllers.StartWebhookLogPruner()
	// Scheduled party balance statements (WhatsApp)
	controllers.StartPartyStatementScheduler()
	// Scheduled custom messages / reminders (Settings → Customer Messaging)
	controllers.StartScheduledMessageScheduler()

	// Start the background scheduler that runs the nightly database
	// maintenance (dead-tuple / bloat cleanup) at the configured IST time
	// when enabled in Developer Settings.
	controllers.StartDBMaintenanceScheduler()

	// Start the background scheduler that produces database backups on the
	// configured schedule and uploads them to the configured destination.
	controllers.StartDBBackupScheduler()

	// Start the background scheduler that rolls the daily closing-stock
	// snapshots forward (and catches up days missed while the server was down).
	controllers.StartStockSnapshotScheduler()

	// Start the background cron that recalculates the materialized daily
	// profit rows every 2 minutes for users who enabled asynchronous
	// daily-profit updates in Developer Settings, plus priority refresh jobs.
	controllers.StartDailyProfitScheduler()

	// Start the background cron that records the current stock quantity and
	// value at 1AM IST daily — one daily_stock_summary_log row dated the
	// previous day, opening at the prior row's closing and closing at the
	// current position.
	controllers.StartDailyStockSummaryLogScheduler()

	gin.SetMode(gin.ReleaseMode)
	r := gin.Default()
	r.Use(telemetry.GinMiddleware(), telemetry.ExceptionMiddleware())

	config := cors.DefaultConfig()
	// Desktop Tauri WebView (local UI) and any web clients call this cloud API cross-origin.
	config.AllowOrigins = []string{"*"}
	config.AllowHeaders = []string{"Origin", "Content-Type", "Accept", "Authorization", "X-Store-ID", "Idempotency-Key",
		// MCP (/mcp, /sse, /messages)
		"X-Chat-Identity", "Mcp-Session-Id", "Mcp-Protocol-Version", "Last-Event-ID", "Cache-Control"}
	config.ExposeHeaders = []string{"X-Active-Store-ID", "Content-Disposition", "Mcp-Session-Id", "Mcp-Protocol-Version", "WWW-Authenticate"}
	r.Use(cors.New(config))
	r.Use(middleware.Gzip())

	storageConfig := services.GetStorageConfig()
	if storageConfig.Type == services.StorageTypeLocal {
		r.Static("/uploads", storageConfig.LocalPath)
	}

	routes.SetupRoutes(r)

	log.Printf("Storage type: %s", storageConfig.Type)

	mode := transport.Mode()
	switch mode {
	case transport.ModeREST:
		addr := transport.RESTAddr()
		log.Printf("Server starting (REST) on %s", addr)
		if err := r.Run(addr); err != nil {
			log.Fatal("Failed to start REST server:", err)
		}
	case transport.ModeIPC:
		socketPath := transport.SocketPath()
		ln, err := transport.ListenIPC(socketPath)
		if err != nil {
			log.Fatal(err)
		}
		log.Printf("Server starting (IPC) on unix:%s", socketPath)
		server := &http.Server{Handler: r}
		if err := server.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Fatal("Failed to start IPC server:", err)
		}
	default:
		log.Fatalf("Unknown API_TRANSPORT %q (use %q or %q)", mode, transport.ModeIPC, transport.ModeREST)
	}
}
