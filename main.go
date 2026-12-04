package main

import (
	"context"
	"log"
	"net"
	"os"
	"path/filepath"
	"pdfnest-backend/config"
	"pdfnest-backend/internal/admin"
	analyzerApi "pdfnest-backend/internal/analyzer/api"
	analyzerWorker "pdfnest-backend/internal/analyzer/worker"
	"pdfnest-backend/internal/auth"
	"pdfnest-backend/internal/billing"
	"pdfnest-backend/internal/contact"
	"pdfnest-backend/internal/content"
	"pdfnest-backend/internal/conversion"
	"pdfnest-backend/internal/edit"
	"pdfnest-backend/internal/health"
	"pdfnest-backend/internal/identity"
	"pdfnest-backend/internal/landing"
	"pdfnest-backend/internal/markup"
	"pdfnest-backend/internal/middleware"
	"pdfnest-backend/internal/ocr"
	ocrv2 "pdfnest-backend/internal/ocrv2"
	"pdfnest-backend/internal/optimize"
	"pdfnest-backend/internal/security"
	"pdfnest-backend/internal/storage"
	"pdfnest-backend/internal/structure"
	"pdfnest-backend/internal/studio"
	"pdfnest-backend/internal/tasks"
	"pdfnest-backend/internal/user"
	workerClient "pdfnest-backend/internal/worker"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/cors"
	"github.com/gofiber/fiber/v2/middleware/logger"
	"github.com/gofiber/fiber/v2/middleware/recover"
	"github.com/joho/godotenv"
)

func main() {
	// The private highlighting worker must run before configuration, databases,
	// background services or HTTP initialization. It never renders in Chromium.
	if handled, err := conversion.RunCodeHighlightWorker(os.Args[1:]); handled {
		if err != nil {
			log.Print(err)
			os.Exit(1)
		}
		return
	}

	dir, err := os.Getwd()
	if err == nil {
		log.Printf("[DEBUG] Current working directory of the process is: %s", dir)
		log.Printf("[DEBUG] Expecting .env file to be here: %s", filepath.Join(dir, ".env"))
	}

	if err := godotenv.Load(); err != nil {
		log.Println("No .env file found; using Render environment variables.")
	}
	if err := config.ValidateRuntimeConfig(); err != nil {
		log.Fatalf("Invalid runtime configuration: %v", err)
	}
	if !storage.RemoteStorageEnabled() {
		log.Printf("[OCR V2 STORAGE] local filesystem storage enabled at %s", storage.GetLocalStorageDir())
	}
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		if err := config.RunManagedMigrations(); err != nil {
			log.Fatalf("Managed schema migration failed: %v", err)
		}
		log.Println("Managed schema migration completed successfully.")
		return
	}

	config.ConnectDB()
	if config.IsManagedEnvironment() {
		if err := config.ValidateBackendDurabilitySchema(config.DB); err != nil {
			log.Fatalf("Backend durability schema requires an approved migration: %v", err)
		}
		// Visibility only: a missing account cleanup ledger denies signed-in task reads (and disables account deletion)
		// without failing startup, so make it loud here.
		config.CheckAccountCleanupLedgerAtStartup(config.DB)
	}
	if err := workerClient.ConfigureDurability(config.DB); err != nil {
		log.Fatalf("Worker result durability unavailable: %v", err)
	}
	content.SeedSiteContent()

	config.ConnectRedis()

	identityStore := identity.NewStore(
		config.Redis,
		90*24*time.Hour,
	)

	billing.Initialize(
		billing.NewGuestQuotaStore(
			config.Redis,
			90*24*time.Hour,
		),
	)

	app := fiber.New(fiber.Config{
		BodyLimit:    config.MaxRequestBodyBytes,
		ReadTimeout:  backendReadTimeout,
		WriteTimeout: 120 * time.Second,
	})
	app.Server().HeaderReceived = requestReadConfig

	app.Use(func(c *fiber.Ctx) error {
		log.Printf(">>> %s %s", c.Method(), c.Path())
		return c.Next()
	})

	app.Use(recover.New())

	tasks.StartCleanupWorker(5*time.Minute, 30*time.Minute)
	billing.StartJanitorSweeper(15 * time.Minute)

	allowedOrigins := os.Getenv("ALLOWED_ORIGINS")
	if allowedOrigins == "" {
		allowedOrigins = "http://localhost:3000"
	}

	app.Use(middleware.BrowserOriginGuard(allowedOrigins))
	app.Use(cors.New(cors.Config{
		AllowOrigins:     allowedOrigins,
		AllowHeaders:     "Origin, Content-Type, Accept, Authorization, X-Platen-Fingerprint,Idempotency-Key,X-Request-ID",
		AllowMethods:     "GET, POST, PUT, PATCH, DELETE, OPTIONS",
		AllowCredentials: true,
	}))

	app.Use(logger.New(logger.Config{
		Format: "[${time}] ${status} - ${method} ${path} (${latency})\n",
	}))

	landing.RegisterRoutes(app)

	apiGroup := app.Group("/api")

	authService := auth.NewService()
	authController := auth.NewController(authService)
	auth.RegisterRoutes(apiGroup, authController, identityStore)

	adminController := admin.NewController()
	admin.RegisterRoutes(apiGroup, adminController)

	billingController := billing.NewController()
	billing.RegisterRoutes(apiGroup, billingController)

	toolGroup := apiGroup.Group("", identity.Resolve(identityStore))

	tasks.RegisterRoutes(toolGroup)

	securityService := security.NewService()
	securityController := security.NewController(securityService)
	security.RegisterRoutes(toolGroup, securityController)

	optimizeService := optimize.NewService()
	optimizeController := optimize.NewController(optimizeService)
	optimize.RegisterRoutes(toolGroup, optimizeController)

	structureService := structure.NewService()
	structureController := structure.NewController(structureService)
	structure.RegisterRoutes(toolGroup, structureController)

	conversionService := conversion.NewService()
	conversionController := conversion.NewController(conversionService)
	conversion.RegisterRoutes(toolGroup, conversionController)

	ocrService := ocr.NewService()
	ocrController := ocr.NewController(ocrService)
	ocr.RegisterRoutes(toolGroup, ocrController)

	ocrV2Service := ocrv2.NewService(ocrv2.NewWorkerClient())
	ocrV2Controller := ocrv2.NewController(ocrV2Service)
	ocrv2.RegisterRoutes(apiGroup, ocrV2Controller, identityStore)

	editService := edit.NewService()
	editController := edit.NewController(editService)
	edit.RegisterRoutes(toolGroup, editController)

	markupService := markup.NewService()
	markupController := markup.NewController(markupService)
	markup.RegisterRoutes(toolGroup, markupController)

	contentController := content.NewController()
	content.RegisterRoutes(apiGroup, contentController)

	healthController := health.NewControllerWithDependencies(config.DB, config.Redis)
	health.RegisterRoutes(apiGroup, healthController)

	userController := user.NewController()
	user.RegisterRoutes(apiGroup, userController)

	storageController := storage.NewController()
	storage.RegisterRoutes(apiGroup, storageController)

	contactController := contact.NewController()
	contact.RegisterRoutes(apiGroup, contactController)

	contactAdminController := contact.NewAdminController()
	contact.RegisterAdminRoutes(apiGroup, contactAdminController)

	analyzerQueueName := os.Getenv("ANALYZER_QUEUE")
	analyzerService := analyzerApi.NewService(config.DB, config.Redis, analyzerQueueName)
	analyzerController := analyzerApi.NewController(analyzerService)
	analyzerApi.RegisterRoutes(toolGroup, analyzerController)

	studioRepo := studio.NewRepository(config.DB)
	studioCleanupWorker := studio.NewStorageCleanupWorker(studioRepo, nil)
	studioService := studio.NewServiceWithMetadataReaderAndCleanup(studioRepo, structureService, studioCleanupWorker)
	studioCleanupWorker.Start(context.Background(), 30*time.Second)
	studioCoordinator := studio.NewOperationCoordinator(studioRepo)
	studioRenderer := studio.NewTileRenderer(studioRepo)
	studioFinalizer := studio.NewFinalizer(studioRepo, structureService)
	studioMaterializer := studio.NewMaterializationCoordinator(studioRepo, studioFinalizer, studio.MaterializationProcessors{
		Merge:     structureService.MergePDFs,
		Split:     structureService.SplitPDF,
		Compress:  optimizeService.OptimizePDF,
		Grayscale: optimize.ConvertToGrayscale,
		Repair:    structure.RepairPdf,
		Redact:    securityService.RedactPageText,
	})
	studioJobs := studio.NewJobCoordinator(studioRepo, studioFinalizer, editService, markupService)
	studioController := studio.NewController(studioService, studioCoordinator, studioRenderer, studioFinalizer, studioMaterializer, studioJobs)
	studioController.SetMarkupAnalysisProvider(studio.NewMarkupAnalysisProvider(studioRepo, structureService))
	studio.RegisterRoutes(toolGroup, studioController)

	// Start background watchdog for stale task reconciliation and worker unavailability monitoring
	watchdogCtx, watchdogCancel := context.WithCancel(context.Background())
	tasks.StartDurableCompletionWorker(watchdogCtx, time.Minute)
	tasks.StartRecoveryCopyCleanupWorker(watchdogCtx, config.DB)
	user.StartAccountCleanupWorker(watchdogCtx, config.DB)
	workerClient.StartDurability(watchdogCtx)
	analyzerService.StartWatchdog(watchdogCtx)
	storage.OnAnalyzerArchivesPresigned = analyzerService.TrackArchives
	analyzerService.StartArchiveSweeper(watchdogCtx, analyzerApi.ArchiveSweepInterval)
	studio.StartJobReconciliationWorker(watchdogCtx, studioJobs, 10*time.Second)

	// Automatic Embedded Analyzer Worker Daemon (default: enabled unless ANALYZER_EMBEDDED_WORKER is false)
	enableEmbedded := os.Getenv("ANALYZER_EMBEDDED_WORKER")
	if enableEmbedded != "false" && enableEmbedded != "0" {
		workerCfg := analyzerWorker.DefaultWorkerConfig()
		if analyzerQueueName != "" {
			workerCfg.QueueName = analyzerQueueName
		}
		if baseDir := os.Getenv("ANALYZER_SANDBOX_BASE_DIR"); baseDir != "" {
			workerCfg.SandboxBaseDir = baseDir
		}
		jobQueue, err := analyzerWorker.NewRedisJobQueueWithClient(config.Redis, workerCfg)
		if err != nil {
			log.Printf("[PDFNest Backend] Failed to initialize embedded analyzer job queue: %v", err)
		} else {
			embeddedWorker, err := analyzerWorker.NewAnalyzerWorker(workerCfg, jobQueue)
			if err != nil {
				log.Printf("[PDFNest Backend] Failed to create embedded analyzer worker: %v", err)
			} else {
				workerCtx, workerCancel := context.WithCancel(context.Background())
				go func() {
					log.Printf("[PDFNest Backend] Starting Embedded Analyzer Worker (worker_id=%s, concurrency=%d, queue=%s)...",
						embeddedWorker.WorkerID(), workerCfg.Concurrency, workerCfg.QueueName)
					if err := embeddedWorker.Start(workerCtx); err != nil && err != context.Canceled {
						log.Printf("[PDFNest Backend] Embedded worker stopped with error: %v", err)
					}
				}()
				app.Hooks().OnShutdown(func() error {
					workerCancel()
					watchdogCancel()
					return embeddedWorker.Stop(5 * time.Second)
				})
			}
		}
	} else {
		log.Println("[PDFNest Backend] Embedded Analyzer Worker disabled (ANALYZER_EMBEDDED_WORKER=false). Relying on external worker daemons.")
		app.Hooks().OnShutdown(func() error {
			watchdogCancel()
			return nil
		})
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	listenHost := strings.TrimSpace(os.Getenv("BACKEND_LISTEN_HOST"))
	listenAddress := ":" + port
	if listenHost != "" {
		listenAddress = net.JoinHostPort(listenHost, port)
	}

	log.Printf("Platen PDF Engine starting securely on %s...", listenAddress)
	if err := app.Listen(listenAddress); err != nil {
		log.Fatalf("Server dynamic socket capture failed: %v", err)
	}
}
