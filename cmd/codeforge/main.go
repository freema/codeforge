package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/freema/codeforge/internal/ai"
	"github.com/freema/codeforge/internal/blueprint"
	"github.com/freema/codeforge/internal/config"
	"github.com/freema/codeforge/internal/crypto"
	"github.com/freema/codeforge/internal/database"
	"github.com/freema/codeforge/internal/keys"
	"github.com/freema/codeforge/internal/logger"
	"github.com/freema/codeforge/internal/notify"
	"github.com/freema/codeforge/internal/redisclient"
	"github.com/freema/codeforge/internal/schedule"
	"github.com/freema/codeforge/internal/server"
	"github.com/freema/codeforge/internal/server/handlers"
	"github.com/freema/codeforge/internal/session"
	"github.com/freema/codeforge/internal/settings"
	"github.com/freema/codeforge/internal/tenant"
	"github.com/freema/codeforge/internal/tool/mcp"
	"github.com/freema/codeforge/internal/tool/runner"
	"github.com/freema/codeforge/internal/tools"
	"github.com/freema/codeforge/internal/tracing"
	"github.com/freema/codeforge/internal/webhook"
	"github.com/freema/codeforge/internal/worker"
	"github.com/freema/codeforge/internal/workspace"
)

var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println("codeforge", version)
		return
	}

	if err := run(); err != nil {
		slog.Error("fatal error", "error", err)
		os.Exit(1)
	}
}

func run() error {
	// Load config
	configPath := os.Getenv("CODEFORGE_CONFIG")
	cfg, err := config.Load(configPath)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}

	// Setup logger
	logger.Setup(cfg.Logging.Level, cfg.Logging.Format)
	slog.Info("starting codeforge", "version", version)

	// Initialize tracing
	tracingShutdown, err := tracing.Setup(context.Background(), tracing.Config{
		Enabled:      cfg.Tracing.Enabled,
		Endpoint:     cfg.Tracing.Endpoint,
		SamplingRate: cfg.Tracing.SamplingRate,
		ServiceName:  "codeforge",
		Version:      version,
	})
	if err != nil {
		return fmt.Errorf("initializing tracing: %w", err)
	}
	defer func() { _ = tracingShutdown(context.Background()) }()

	// Connect to Redis
	rdb, err := redisclient.New(cfg.Redis.URL, cfg.Redis.Prefix)
	if err != nil {
		return fmt.Errorf("connecting to redis: %w", err)
	}
	defer func() { _ = rdb.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx); err != nil {
		return fmt.Errorf("redis ping failed: %w", err)
	}
	slog.Info("redis connected", "url", cfg.Redis.URL)

	// Open SQLite database
	sqliteDB, err := database.Open(cfg.SQLite.Path)
	if err != nil {
		return fmt.Errorf("opening sqlite: %w", err)
	}
	defer func() { _ = sqliteDB.Close() }()

	if err := database.Migrate(context.Background(), sqliteDB.Unwrap()); err != nil {
		return fmt.Errorf("running sqlite migrations: %w", err)
	}
	slog.Info("sqlite connected", "path", cfg.SQLite.Path)

	// Initialize crypto service
	cryptoSvc, err := crypto.NewService(cfg.Encryption.Key)
	if err != nil {
		return fmt.Errorf("initializing crypto: %w", err)
	}

	// Initialize session service
	sessionService := session.NewService(
		rdb,
		cryptoSvc,
		sqliteDB.Unwrap(),
		cfg.Workers.QueueName,
		time.Duration(cfg.Sessions.StateTTL)*time.Second,
		time.Duration(cfg.Sessions.ResultTTL)*time.Second,
	)

	// Initialize webhook sender
	var webhookSender *webhook.Sender
	if cfg.Webhooks.HMACSecret != "" {
		webhookSender = webhook.NewSender(
			cfg.Webhooks.HMACSecret,
			cfg.Webhooks.RetryCount,
			cfg.Webhooks.RetryDelay,
		)
	}

	// Auto-populate provider domains from GITLAB_URL / GITHUB_URL env vars
	// so self-hosted instances are recognized for PR creation without manual config.
	cfg.Git.ProviderDomains = keys.MergeEnvProviderDomains(cfg.Git.ProviderDomains)

	// Initialize key registry and resolver
	sqliteKeyRegistry := keys.NewSQLiteRegistry(sqliteDB.Unwrap(), cryptoSvc)
	keyRegistry := keys.NewEnvAwareRegistry(sqliteKeyRegistry)
	keyResolver := keys.NewResolver(keyRegistry, cfg.Git.ProviderDomains)

	// Dynamic provider-domain detection: static config/env map enriched with
	// hosts derived from stored keys' base_url values at call time, so a key
	// created via the API/UI makes its self-hosted instance work immediately.
	domainSource := keys.NewDomainSource(keyRegistry, cfg.Git.ProviderDomains)

	// Initialize MCP registry and installer
	mcpRegistry := mcp.NewSQLiteRegistry(sqliteDB.Unwrap())
	mcpInstaller := mcp.NewInstaller(mcpRegistry)

	// Initialize tool registry and resolver
	toolRegistry := tools.NewSQLiteRegistry(sqliteDB.Unwrap())
	if err := tools.SeedBuiltins(context.Background(), toolRegistry); err != nil {
		return fmt.Errorf("seeding builtin tools: %w", err)
	}
	toolResolver := tools.NewResolver(toolRegistry, keyRegistry)

	// Initialize workspace manager
	workspaceMgr := workspace.NewManager(
		cfg.Sessions.WorkspaceBase,
		rdb,
		time.Duration(cfg.Sessions.WorkspaceTTL)*time.Second,
	)

	// Initialize CLI registry
	cliRegistry := runner.NewRegistry(cfg.CLI.Default)
	cliRegistry.Register("claude-code", runner.NewClaudeRunner(cfg.CLI.ClaudeCode.Path), runner.RunnerMeta{
		NormalizerFactory: func() runner.StreamNormalizer { return runner.NewClaudeNormalizer() },
		AIProvider:        "anthropic",
	})
	cliRegistry.Register("codex", runner.NewCodexRunner(cfg.CLI.Codex.Path), runner.RunnerMeta{
		NormalizerFactory: func() runner.StreamNormalizer { return runner.NewCodexNormalizer() },
		AIProvider:        "openai",
	})
	cliRegistry.Register("cursor", runner.NewCursorRunner(cfg.CLI.Cursor.Path), runner.RunnerMeta{
		NormalizerFactory: func() runner.StreamNormalizer { return runner.NewCursorNormalizer() },
		AIProvider:        "cursor",
	})
	cliRegistry.Register("claude-agent", runner.NewClaudeAgentRunner(cfg.CLI.ClaudeCode.Path), runner.RunnerMeta{
		NormalizerFactory: func() runner.StreamNormalizer { return runner.NewClaudeNormalizer() },
		AIProvider:        "anthropic",
	})

	// Log availability of registered CLI runners
	for _, name := range []string{cfg.CLI.ClaudeCode.Path, cfg.CLI.Codex.Path, cfg.CLI.Cursor.Path} {
		if _, err := exec.LookPath(name); err != nil {
			slog.Warn("CLI runner not found on PATH — sessions using this CLI will fail", "cli", name)
		}
	}

	// Build CLI info map for HTTP handler
	cliConfigs := map[string]handlers.CLIInfo{
		"claude-code":  {Name: "claude-code", BinaryPath: cfg.CLI.ClaudeCode.Path, DefaultModel: cfg.CLI.ClaudeCode.DefaultModel, Models: cfg.CLI.ClaudeCode.Models},
		"codex":        {Name: "codex", BinaryPath: cfg.CLI.Codex.Path, DefaultModel: cfg.CLI.Codex.DefaultModel, Models: cfg.CLI.Codex.Models},
		"cursor":       {Name: "cursor", BinaryPath: cfg.CLI.Cursor.Path, DefaultModel: cfg.CLI.Cursor.DefaultModel, Models: cfg.CLI.Cursor.Models},
		"claude-agent": {Name: "claude-agent", BinaryPath: cfg.CLI.ClaudeCode.Path, DefaultModel: cfg.CLI.ClaudeCode.DefaultModel, Models: cfg.CLI.ClaudeCode.Models},
	}

	// Initialize streamer
	streamer := worker.NewStreamer(rdb, time.Duration(cfg.Sessions.WorkspaceTTL)*time.Second)

	// Initialize executor
	executor := worker.NewExecutor(
		sessionService,
		cliRegistry,
		streamer,
		webhookSender,
		keyResolver,
		mcpInstaller,
		toolResolver,
		workspaceMgr,
		worker.ExecutorConfig{
			WorkspaceBase:   cfg.Sessions.WorkspaceBase,
			DefaultTimeout:  cfg.Sessions.DefaultTimeout,
			MaxTimeout:      cfg.Sessions.MaxTimeout,
			ProviderDomains: domainSource,
			DefaultModels: map[string]string{
				"claude-code":  cfg.CLI.ClaudeCode.DefaultModel,
				"codex":        cfg.CLI.Codex.DefaultModel,
				"cursor":       cfg.CLI.Cursor.DefaultModel,
				"claude-agent": cfg.CLI.ClaudeCode.DefaultModel,
			},
		},
	)

	executor.SetTransientRetry(worker.RetryPolicy{
		MaxAttempts:  cfg.Sessions.TransientRetry.MaxAttempts,
		BaseDelay:    time.Duration(cfg.Sessions.TransientRetry.BaseDelaySeconds) * time.Second,
		MaxDelay:     time.Duration(cfg.Sessions.TransientRetry.MaxDelaySeconds) * time.Second,
		PauseSameKey: cfg.Sessions.TransientRetry.PauseSameKey,
	}, worker.NewDelayedQueue(rdb, cfg.Workers.QueueName))

	// Initialize worker pool
	pool := worker.NewPool(
		rdb,
		executor,
		sessionService,
		cfg.Workers.QueueName,
		cfg.Workers.Concurrency,
	)
	pool.SetScheduling(worker.SchedulingOptions{
		Capacity: cfg.Workers.EffectiveCapacity(),
		Weights: worker.Weights{
			SessionTypes: cfg.Workers.Weights.SessionTypes,
			Tools:        cfg.Workers.Weights.Tools,
		},
		Admission: worker.AdmissionOptions{
			Enabled:           cfg.Workers.Admission.Enabled,
			MaxLoadPerCPU:     cfg.Workers.Admission.MaxLoadPerCPU,
			MinMemAvailableMB: int64(cfg.Workers.Admission.MinMemAvailableMB),
			CheckInterval:     time.Duration(cfg.Workers.Admission.CheckIntervalSeconds) * time.Second,
		},
	})

	// Initialize AI helper client (for PR metadata, commit messages)
	aiClient := ai.NewClientFromRegistry(context.Background(), keyResolver)

	// Initialize prompt analyzer
	analyzer := runner.NewAnalyzer(aiClient)

	// Initialize PR service
	prService := session.NewPRService(sessionService, analyzer, workspaceMgr, keyResolver, session.PRServiceConfig{
		WorkspaceBase:   cfg.Sessions.WorkspaceBase,
		BranchPrefix:    cfg.Git.BranchPrefix,
		CommitAuthor:    cfg.Git.CommitAuthor,
		CommitEmail:     cfg.Git.CommitEmail,
		ProviderDomains: domainSource,
	}, aiClient)

	// Wire the PR service into the executor for auto-PR-enabled sessions (blueprints).
	executor.SetPRCreator(prService)

	// Initialize workspace cleaner
	wsCleaner := workspace.NewCleaner(workspaceMgr, sessionService, workspace.CleanerConfig{
		Interval:              10 * time.Minute,
		DiskWarningThreshold:  int64(cfg.Sessions.DiskWarningThresholdGB) * 1024 * 1024 * 1024,
		DiskCriticalThreshold: int64(cfg.Sessions.DiskCriticalThresholdGB) * 1024 * 1024 * 1024,
	})

	// Initialize blueprint subsystem: copy legacy presets/workflow definitions/
	// workflow configs into the blueprints table (idempotent, non-destructive),
	// then seed the built-in blueprints.
	blueprintStore := blueprint.NewStore(sqliteDB.Unwrap())
	if err := blueprint.MigrateLegacy(sqliteDB.Unwrap()); err != nil {
		return fmt.Errorf("migrating legacy blueprints: %w", err)
	}
	if err := blueprint.SeedBuiltins(context.Background(), blueprintStore); err != nil {
		return fmt.Errorf("seeding builtin blueprints: %w", err)
	}

	// Initialize webhook receiver handler for PR review. Review defaults
	// (CLI/model) can be overridden at runtime via the settings store.
	var webhookReceiverHandler *handlers.WebhookReceiverHandler
	if cfg.CodeReview.WebhookSecrets.GitHub != "" || cfg.CodeReview.WebhookSecrets.GitLab != "" {
		webhookReceiverHandler = handlers.NewWebhookReceiverHandler(sessionService, rdb, cfg.CodeReview, settings.NewStore(rdb))
		webhookReceiverHandler.SetGitLabMemberLookup(handlers.NewGitLabMemberLookup(keyResolver, cfg.CodeReview.DefaultKeyName))
	}

	// Initialize tenant service and handler
	tenantStore := tenant.NewStore(sqliteDB.Unwrap())
	tenantService := tenant.NewService(tenantStore, cryptoSvc)
	tenantHandler := handlers.NewTenantHandler(tenantService, cryptoSvc)

	// Wire per-tenant usage tracking into the executor — only when the subscription
	// model is enabled, so a stray client-supplied tenant_id can never trigger logging.
	if cfg.Subscription.Enabled {
		executor.SetUsageLogger(tenantStore)
	}

	// Scheduled (cron) sessions
	scheduleStore := schedule.NewStore(sqliteDB.Unwrap())
	scheduler := schedule.NewScheduler(scheduleStore, sessionService, blueprintStore, keyRegistry, time.Minute)
	scheduler.SetSessionGetter(sessionService) // overlap guard: skip while previous session runs
	executor.SetScheduleRecorder(scheduler)    // run history: session outcome feedback
	scheduleHandler := handlers.NewScheduleHandler(scheduleStore, scheduler, blueprintStore)

	// Wire chat notifications for terminal session and schedule events (nil when unconfigured).
	if notifier := notify.New(cfg.Notifications); notifier != nil {
		executor.SetNotifier(notifier)
		scheduler.SetNotifier(notifier)
		slog.Info("notifications enabled",
			"slack", cfg.Notifications.SlackWebhookURL != "",
			"discord", cfg.Notifications.DiscordWebhookURL != "")
	}

	srv := server.New(cfg, rdb, sqliteDB, sessionService, prService, pool, keyRegistry, mcpRegistry, workspaceMgr, blueprintStore, cliRegistry, cliConfigs, webhookReceiverHandler, tenantHandler, tenantService, scheduleHandler, version)

	// Start background services
	appCtx, appCancel := context.WithCancel(context.Background())
	defer appCancel()

	pool.Start(appCtx)
	go wsCleaner.Start(appCtx)

	// Fail sessions stuck in running/cloning far past any possible timeout
	// (lost worker: crash, failed requeue, pre-reliability leftovers).
	stuckAge := time.Duration(cfg.Sessions.MaxTimeout)*time.Second + 30*time.Minute
	go worker.NewStuckSweeper(sessionService, 10*time.Minute, stuckAge).Start(appCtx)

	// Fire recurring (cron) sessions.
	go scheduler.Start(appCtx)

	errCh := make(chan error, 1)
	go func() {
		if err := srv.Start(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	// Wait for shutdown signal
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	select {
	case sig := <-quit:
		slog.Info("shutdown signal received", "signal", sig.String())
	case err := <-errCh:
		return fmt.Errorf("server error: %w", err)
	}

	// Graceful shutdown
	slog.Info("shutting down...")
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer shutdownCancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("server shutdown error", "error", err)
	}

	appCancel() // Signal workers to stop
	pool.Stop() // Wait for workers to drain

	_ = rdb.Close()
	slog.Info("shutdown complete")
	return nil
}
