package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	"github.com/freema/codeforge/internal/keys"
	"github.com/freema/codeforge/internal/metrics"
	"github.com/freema/codeforge/internal/notify"
	"github.com/freema/codeforge/internal/prompt"
	"github.com/freema/codeforge/internal/review"
	"github.com/freema/codeforge/internal/session"
	"github.com/freema/codeforge/internal/tenant"
	gitpkg "github.com/freema/codeforge/internal/tool/git"
	"github.com/freema/codeforge/internal/tool/mcp"
	"github.com/freema/codeforge/internal/tool/runner"
	"github.com/freema/codeforge/internal/tools"
	"github.com/freema/codeforge/internal/tracing"
	"github.com/freema/codeforge/internal/webhook"
	"github.com/freema/codeforge/internal/workspace"
)

const (
	defaultMaxContextChars = 50000
	defaultCLI             = "claude-code"
)

// ExecutorConfig holds executor configuration.
type ExecutorConfig struct {
	WorkspaceBase   string
	DefaultTimeout  int
	MaxTimeout      int
	DefaultModels   map[string]string    // CLI name → default model (e.g. "claude-code" → "claude-sonnet-4-...")
	ProviderDomains gitpkg.DomainsSource // domain → provider mappings, resolved at call time (config + env + stored keys)
}

// PRCreator creates a PR/MR from a completed session's workspace.
// Implemented by *session.PRService; injected via SetPRCreator to avoid a
// constructor cycle (PRService is built after the executor in main.go).
type PRCreator interface {
	CreatePR(ctx context.Context, sessionID string, req session.CreatePRRequest) (*session.CreatePRResponse, error)
}

// UsageLogger records per-tenant resource usage for subscription sessions.
// Implemented by *tenant.Store; optional (nil = no per-tenant usage tracking).
type UsageLogger interface {
	LogUsage(ctx context.Context, log *tenant.UsageLog) error
}

// SessionNotifier posts chat notifications for terminal session events.
// Implemented by *notify.Notifier; optional (nil = notifications disabled).
type SessionNotifier interface {
	Notify(ctx context.Context, ev notify.Event)
}

// ScheduleRecorder feeds terminal outcomes of schedule-fired sessions back to
// the schedule subsystem (run history + consecutive-failure tracking).
// Implemented by *schedule.Scheduler; optional (nil = no recording).
type ScheduleRecorder interface {
	RecordSessionOutcome(ctx context.Context, scheduleID, sessionID string, succeeded bool, errMsg string)
}

// Executor orchestrates the full session lifecycle: clone → run CLI → diff → report.
type Executor struct {
	sessionService *session.Service
	cliRegistry    *runner.Registry
	streamer       *Streamer
	webhook        *webhook.Sender
	keyResolver    *keys.Resolver
	mcpInstaller   *mcp.Installer
	toolResolver   *tools.Resolver
	workspaceMgr   *workspace.Manager
	prCreator      PRCreator        // optional, nil = auto-PR disabled
	usageLogger    UsageLogger      // optional, nil = no per-tenant usage tracking
	notifier       SessionNotifier  // optional, nil = notifications disabled
	scheduleRec    ScheduleRecorder // optional, nil = no schedule outcome feedback
	retry          RetryPolicy
	retrySched     RetryScheduler // optional, nil = transient failures are not retried
	cfg            ExecutorConfig
}

// SetPRCreator wires the PR creator used for auto-PR-enabled sessions (workflows).
// Optional — when unset, AutoCreatePR is a no-op.
func (e *Executor) SetPRCreator(pc PRCreator) {
	e.prCreator = pc
}

// SetUsageLogger wires per-tenant usage tracking. Optional — when unset,
// subscription usage is not recorded.
func (e *Executor) SetUsageLogger(ul UsageLogger) {
	e.usageLogger = ul
}

// SetNotifier wires chat notifications for terminal session events.
// Optional — when unset, no notifications are sent.
func (e *Executor) SetNotifier(n SessionNotifier) {
	e.notifier = n
}

// SetTransientRetry enables delayed retries of runs that failed on a provider
// rate limit, overload or usage limit. Optional — when unset or with
// MaxAttempts 0 such runs fail as any other error.
func (e *Executor) SetTransientRetry(p RetryPolicy, s RetryScheduler) {
	e.retry = p
	e.retrySched = s
}

func (e *Executor) retryEnabled() bool {
	return e.retrySched != nil && e.retry.enabled()
}

// SetScheduleRecorder wires schedule outcome feedback for schedule-fired
// sessions. Optional — when unset, outcomes are not recorded.
func (e *Executor) SetScheduleRecorder(r ScheduleRecorder) {
	e.scheduleRec = r
}

// maybeRecordScheduleOutcome reports the terminal outcome to the schedule
// subsystem when this session was fired by a schedule (best-effort).
func (e *Executor) maybeRecordScheduleOutcome(ctx context.Context, t *session.Session, succeeded bool, errMsg string) {
	if e.scheduleRec == nil {
		return
	}
	scheduleID := t.Metadata["schedule_id"]
	if scheduleID == "" {
		return
	}
	e.scheduleRec.RecordSessionOutcome(ctx, scheduleID, t.ID, succeeded, errMsg)
}

// maybeNotify fills session identity into the event and delivers it (best-effort).
func (e *Executor) maybeNotify(ctx context.Context, t *session.Session, ev notify.Event) {
	if e.notifier == nil {
		return
	}
	ev.SessionID = t.ID
	ev.SessionType = t.SessionType
	ev.RepoURL = t.RepoURL
	e.notifier.Notify(ctx, ev)
}

// NewExecutor creates a new session executor.
func NewExecutor(
	sessionService *session.Service,
	cliRegistry *runner.Registry,
	streamer *Streamer,
	webhook *webhook.Sender,
	keyResolver *keys.Resolver,
	mcpInstaller *mcp.Installer,
	toolResolver *tools.Resolver,
	workspaceMgr *workspace.Manager,
	cfg ExecutorConfig,
) *Executor {
	return &Executor{
		sessionService: sessionService,
		cliRegistry:    cliRegistry,
		streamer:       streamer,
		webhook:        webhook,
		keyResolver:    keyResolver,
		mcpInstaller:   mcpInstaller,
		toolResolver:   toolResolver,
		workspaceMgr:   workspaceMgr,
		cfg:            cfg,
	}
}

// emitOrLog emits a stream event, logging a warning on failure.
// Streaming is best-effort — failures are non-fatal.
func (e *Executor) emitOrLog(err error, log *slog.Logger, event, sessionID string) {
	if err != nil {
		log.Warn("stream emit failed", "event", event, "session_id", sessionID, "error", err)
	}
}

// Execute runs the full session pipeline.
func (e *Executor) Execute(ctx context.Context, t *session.Session) {
	ctx, span := tracing.Tracer().Start(ctx, "task.execute",
		tracing.WithSessionAttributes(t.ID, t.Iteration),
	)
	defer span.End()

	if traceID := tracing.TraceIDFromContext(ctx); traceID != "" {
		t.TraceID = traceID
	}

	// Dispatch review tasks to dedicated flow (enqueued via StartReviewAsync)
	if t.Status == session.StatusReviewing {
		e.executeReview(ctx, t)
		return
	}

	log := slog.With("session_id", t.ID, "iteration", t.Iteration, "trace_id", t.TraceID)
	startTime := time.Now().UTC()

	// A panic in the executor would kill the whole process (chi's Recoverer only
	// guards HTTP handlers) — recover, log, and fail the session instead.
	defer e.recoverPanic(ctx, t, startTime, log)

	if e.deferForPausedKey(ctx, t, log) {
		return
	}
	if t.WaitingForQuota != nil {
		if err := e.sessionService.ClearRetryWait(ctx, t.ID); err != nil {
			log.Warn("failed to clear retry wait", "error", err)
		}
		t.WaitingForQuota = nil
	}

	// Emit user instruction for follow-up iterations so the UI shows what the user asked
	if t.Iteration > 1 && t.CurrentPrompt != "" && t.RetryAttempt == 0 {
		e.emitOrLog(e.streamer.EmitSystem(ctx, t.ID, "user_instruction", map[string]string{
			"prompt":    t.CurrentPrompt,
			"iteration": fmt.Sprintf("%d", t.Iteration),
		}), log, "user_instruction", t.ID)
	}

	metrics.TasksInProgress.Inc()
	defer func() {
		metrics.TasksInProgress.Dec()
		metrics.TaskDuration.WithLabelValues(string(t.Status)).Observe(time.Since(startTime).Seconds())
	}()

	timeout := e.resolveTimeout(t)
	sessionCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()

	// Phase 1: resolve token + prepare workspace
	e.resolveToken(sessionCtx, t, log)
	workDir, freshClone, err := e.setupWorkspace(sessionCtx, ctx, t, startTime, log)
	if err != nil {
		return // failSession already called inside setupWorkspace
	}

	// Phase 2: resolve tools + MCP config
	mcpConfigPath, mcpErr := e.setupMCP(sessionCtx, t, workDir, log)
	if mcpErr != nil {
		e.failSession(ctx, t, fmt.Sprintf("tool/MCP setup failed: %v", mcpErr), startTime, log)
		return
	}

	// Phase 3: run CLI
	result, err := e.runStep(sessionCtx, t, workDir, mcpConfigPath, freshClone, log)
	if sessionCtx.Err() == nil && e.retryTransient(ctx, t, result, startTime, log) {
		return
	}
	if err != nil {
		// Timeout: complete gracefully with partial result instead of failing
		if sessionCtx.Err() == context.DeadlineExceeded {
			e.handleTimeout(ctx, t, result, workDir, timeout, startTime, log)
			return
		}
		e.handleRunError(ctx, t, err, startTime, log)
		return
	}

	// Phase 4: finalize
	e.completeSession(ctx, t, result, workDir, startTime, false, log)
}

// recoverPanic is deferred at the top of Execute and executeReview: it turns a
// panic anywhere in the execution pipeline into a failed session instead of a
// process crash. The detached context ensures the failure state is persisted
// even when the session context is already canceled.
func (e *Executor) recoverPanic(ctx context.Context, t *session.Session, startTime time.Time, log *slog.Logger) {
	r := recover()
	if r == nil {
		return
	}
	log.Error("panic during session execution",
		"panic", fmt.Sprintf("%v", r),
		"stack", string(debug.Stack()),
	)
	e.failSession(context.WithoutCancel(ctx), t, "internal error: panic during execution", startTime, log)
}

// resolveTimeout determines the effective session timeout in seconds.
func (e *Executor) resolveTimeout(t *session.Session) int {
	timeout := e.cfg.DefaultTimeout
	if t.Config != nil && t.Config.TimeoutSeconds > 0 {
		timeout = t.Config.TimeoutSeconds
	}
	if timeout > e.cfg.MaxTimeout {
		timeout = e.cfg.MaxTimeout
	}
	return timeout
}

// resolveToken resolves the access token from the key registry if not already set.
// Tenant sessions keep whatever token they brought (possibly none, for a
// public repository) and never fall back to the operator's credentials.
func (e *Executor) resolveToken(ctx context.Context, t *session.Session, log *slog.Logger) {
	if e.keyResolver == nil || t.AccessToken != "" || !t.UsesOperatorCredentials() {
		return
	}
	token, err := e.keyResolver.ResolveToken(ctx, t.RepoURL, t.AccessToken, t.ProviderKey)
	if err != nil {
		log.Warn("token resolution failed", "error", err)
		return
	}
	t.AccessToken = token
}

// setupWorkspace resolves or clones the workspace directory.
// Returns the workDir path plus freshClone=true when the directory was
// (re-)cloned this iteration — a fresh clone has no prior CLI conversation
// to resume. On failure it calls failSession and returns the error.
func (e *Executor) setupWorkspace(sessionCtx, parentCtx context.Context, t *session.Session, startTime time.Time, log *slog.Logger) (string, bool, error) {
	workDir := filepath.Join(e.cfg.WorkspaceBase, t.ID)
	if e.workspaceMgr != nil {
		if ws := e.workspaceMgr.Get(parentCtx, t.ID); ws != nil && ws.Path != "" {
			workDir = ws.Path
		}
	}

	// Check workspace reuse from a referenced session (e.g. code review step)
	if t.Config != nil && t.Config.WorkspaceSessionID != "" && e.workspaceMgr != nil {
		if refWs := e.workspaceMgr.Get(parentCtx, t.Config.WorkspaceSessionID); refWs != nil {
			if _, statErr := os.Stat(refWs.Path); statErr == nil {
				log.Info("reusing workspace from referenced session",
					"ref_session_id", t.Config.WorkspaceSessionID, "work_dir", refWs.Path)
				e.workspaceMgr.Touch(parentCtx, t.Config.WorkspaceSessionID)
				return refWs.Path, false, nil
			}
		}
	}

	// First iteration: clone, unless this is a retry of a run whose
	// workspace (and the work done in it) is still there.
	retryReuse := false
	if t.Iteration <= 1 && t.RetryAttempt > 0 {
		if _, err := os.Stat(workDir); err == nil {
			retryReuse = true
		}
	}
	if t.Iteration <= 1 && !retryReuse {
		if err := e.cloneStep(sessionCtx, t, workDir, log); err != nil {
			e.terminateOnError(parentCtx, t, fmt.Sprintf("clone failed: %v", err), startTime, log)
			return "", false, err
		}
		// Re-resolve workDir — cloneStep may have created workspace at a slug-based path
		if e.workspaceMgr != nil {
			if ws := e.workspaceMgr.Get(parentCtx, t.ID); ws != nil && ws.Path != "" {
				workDir = ws.Path
			}
		}
		return workDir, true, nil
	}

	// Follow-up iteration: reuse or re-clone
	if _, err := os.Stat(workDir); os.IsNotExist(err) {
		log.Warn("workspace missing for iteration, re-cloning", "work_dir", workDir)
		if err := e.cloneStep(sessionCtx, t, workDir, log); err != nil {
			e.terminateOnError(parentCtx, t, fmt.Sprintf("re-clone failed: %v", err), startTime, log)
			return "", false, err
		}
		return workDir, true, nil
	}

	log.Info("reusing existing workspace", "work_dir", workDir)
	if e.workspaceMgr != nil {
		e.workspaceMgr.Touch(parentCtx, t.ID)
	}
	if t.Branch != "" {
		e.pullBranch(sessionCtx, t, workDir, log)
	}

	return workDir, false, nil
}

// touchWorkspace refreshes the last-access timestamp of the workspace(s) this
// session runs in so an actively used workspace is not TTL-expired. Touch is a
// no-op for ids without a registered workspace.
func (e *Executor) touchWorkspace(ctx context.Context, t *session.Session) {
	if e.workspaceMgr == nil {
		return
	}
	e.workspaceMgr.Touch(ctx, t.ID)
	if t.Config != nil && t.Config.WorkspaceSessionID != "" {
		e.workspaceMgr.Touch(ctx, t.Config.WorkspaceSessionID)
	}
}

// setupMCP resolves tool definitions and MCP server configs, writes .mcp.json.
// Returns an error if the session explicitly requires tools/MCP and setup fails (fail-closed).
func (e *Executor) setupMCP(ctx context.Context, t *session.Session, workDir string, log *slog.Logger) (string, error) {
	// Resolve tool definitions → MCP servers
	var toolMCPServers []mcp.Server
	if e.toolResolver != nil && t.Config != nil && len(t.Config.Tools) > 0 {
		resolve := e.toolResolver.Resolve
		if !t.UsesOperatorCredentials() {
			resolve = e.toolResolver.ResolveOwnConfig
		}
		instances, err := resolve(ctx, t.RepoURL, t.Config.Tools)
		if err != nil {
			// Fail-closed: session explicitly requested tools but resolve failed
			return "", fmt.Errorf("tool resolution failed: %w", err)
		}
		toolMCPServers = tools.ToMCPServers(instances)
	}

	if e.mcpInstaller == nil {
		return "", nil
	}

	// Collect session-level MCP servers
	var taskMCPServers []mcp.Server
	if t.Config != nil {
		for _, s := range t.Config.MCPServers {
			taskMCPServers = append(taskMCPServers, mcp.Server{
				Name:      s.Name,
				Transport: s.Transport,
				Command:   s.Command,
				Package:   s.Package,
				Args:      s.Args,
				Env:       s.Env,
				URL:       s.URL,
				Headers:   s.Headers,
			})
		}
	}
	taskMCPServers = append(taskMCPServers, toolMCPServers...)

	// Resolve the CLI so the installer writes the config where this CLI reads it
	// (Cursor uses .cursor/cli.json, the others use .mcp.json).
	cli := ""
	if t.Config != nil {
		cli = t.Config.CLI
	}

	var err error
	if t.UsesOperatorCredentials() {
		err = e.mcpInstaller.Setup(ctx, workDir, t.RepoURL, cli, taskMCPServers)
	} else if len(taskMCPServers) > 0 {
		// The operator's registered servers carry the operator's credentials;
		// a tenant session gets only the servers it configured itself.
		err = mcp.WriteMCPConfigForCLI(workDir, cli, taskMCPServers)
	}
	if err != nil {
		if len(taskMCPServers) > 0 {
			// Fail-closed: MCP servers were configured but install failed
			return "", fmt.Errorf("MCP setup failed: %w", err)
		}
		log.Warn("MCP setup failed (no servers configured, continuing)", "error", err)
		return "", nil
	}

	cfgPath := mcp.ConfigPath(workDir, cli)
	if _, statErr := os.Stat(cfgPath); statErr == nil {
		log.Info("MCP config written", "path", cfgPath)
		return cfgPath, nil
	}
	return "", nil
}

// handleTimeout gracefully completes a timed-out session instead of failing it.
// The workspace is preserved so the user can create a PR or send a follow-up instruction.
func (e *Executor) handleTimeout(ctx context.Context, t *session.Session, result *runner.RunResult, workDir string, timeout int, startTime time.Time, log *slog.Logger) {
	finalCtx := context.WithoutCancel(ctx)
	log.Warn("session timed out, completing gracefully", "timeout_seconds", timeout)

	e.emitOrLog(e.streamer.EmitSystem(finalCtx, t.ID, "task_timeout", map[string]interface{}{
		"timeout_seconds": timeout,
		"graceful":        true,
	}), log, "task_timeout", t.ID)

	// Build a partial result from whatever CLI produced
	if result == nil {
		result = &runner.RunResult{
			Output:   fmt.Sprintf("[Session timed out after %ds. Work in progress was preserved. You can continue with a follow-up instruction or create a PR from current changes.]", timeout),
			Duration: time.Since(startTime),
		}
	} else if result.Output == "" {
		result.Output = fmt.Sprintf("[Session timed out after %ds with no output captured.]", timeout)
	} else {
		result.Output += fmt.Sprintf("\n\n[Session timed out after %ds. Partial output above.]", timeout)
	}

	// Complete normally — this allows the user to instruct or create PR
	e.completeSession(finalCtx, t, result, workDir, startTime, true, log)
}

// terminateOnError finishes a session whose step failed, routed by cause:
// user cancel → canceled status, pool shutdown → requeue for the next start,
// anything else → failed with errMsg.
func (e *Executor) terminateOnError(ctx context.Context, t *session.Session, errMsg string, startTime time.Time, log *slog.Logger) {
	if errors.Is(context.Cause(ctx), errCanceledByUser) {
		e.cancelSession(ctx, t, startTime, log)
		return
	}
	if ctx.Err() != nil {
		e.requeueForRestart(ctx, t, log)
		return
	}
	e.failSession(ctx, t, errMsg, startTime, log)
}

// cancelSession finalizes a user-canceled session with the canceled status.
func (e *Executor) cancelSession(ctx context.Context, t *session.Session, startTime time.Time, log *slog.Logger) {
	log.Info("session canceled by user")

	// Detached context — the session ctx is already canceled.
	finalCtx := context.WithoutCancel(ctx)

	if err := e.sessionService.UpdateStatus(finalCtx, t.ID, session.StatusCanceled); err != nil {
		log.Warn("failed to update session status to canceled", "error", err)
	}
	metrics.TasksTotal.WithLabelValues(string(session.StatusCanceled)).Inc()

	now := time.Now().UTC()
	prompt := t.CurrentPrompt
	if prompt == "" {
		prompt = t.Prompt
	}
	if err := e.sessionService.SaveIteration(finalCtx, t.ID, session.Iteration{
		Number:    t.Iteration,
		Prompt:    prompt,
		Error:     "canceled by user",
		Status:    session.StatusCanceled,
		StartedAt: startTime,
		EndedAt:   &now,
	}); err != nil {
		log.Warn("failed to save canceled iteration", "error", err)
	}

	e.emitOrLog(e.streamer.EmitSystem(finalCtx, t.ID, "task_canceled", nil), log, "task_canceled", t.ID)
	e.emitOrLog(e.streamer.EmitDone(finalCtx, t.ID, session.StatusCanceled, nil), log, "task_done_canceled", t.ID)

	if t.CallbackURL != "" && e.webhook != nil {
		e.sendWebhookAsync(finalCtx, t.ID, t.CallbackURL, webhook.Payload{
			TaskID:     t.ID,
			Status:     string(session.StatusCanceled),
			TraceID:    t.TraceID,
			FinishedAt: time.Now().UTC(),
		})
	}
}

// requeueForRestart puts a session interrupted by shutdown back into a
// queueable state. The pool leaves its processing-list entry in place, so the
// next server start requeues and re-runs it instead of losing the work.
func (e *Executor) requeueForRestart(ctx context.Context, t *session.Session, log *slog.Logger) {
	finalCtx := context.WithoutCancel(ctx)

	// Reviews stay in reviewing (already queueable); everything mid-execution
	// goes back to pending. Invalid transitions mean the status is already
	// queueable — ignore them.
	if err := e.sessionService.UpdateStatus(finalCtx, t.ID, session.StatusPending); err != nil {
		log.Info("requeue: session status left unchanged", "error", err)
	}

	e.emitOrLog(e.streamer.EmitSystem(finalCtx, t.ID, "session_requeued", map[string]string{
		"reason": "server restart",
	}), log, "session_requeued", t.ID)
	log.Info("session requeued for restart")
}

// handleRunError classifies the CLI run error and finishes the session
// accordingly (canceled / requeued / failed).
func (e *Executor) handleRunError(ctx context.Context, t *session.Session, err error, startTime time.Time, log *slog.Logger) {
	e.terminateOnError(ctx, t, fmt.Sprintf("CLI execution failed: %v", err), startTime, log)
}

// completeSession handles post-CLI success: changes, result storage, status transition,
// iteration record, events, pr_review handling, and webhook delivery.
func (e *Executor) completeSession(ctx context.Context, t *session.Session, result *runner.RunResult, workDir string, startTime time.Time, timedOut bool, log *slog.Logger) {
	changes, err := gitpkg.CalculateChanges(ctx, workDir)
	if err != nil {
		log.Warn("failed to calculate changes", "error", err)
	}

	if e.workspaceMgr != nil {
		if size, err := e.workspaceMgr.UpdateSize(ctx, t.ID); err == nil {
			log.Info("workspace size updated", "size_bytes", size)
		}
	}

	usage := &session.UsageInfo{
		InputTokens:         result.InputTokens,
		OutputTokens:        result.OutputTokens,
		CacheReadTokens:     result.CacheReadInputTokens,
		CacheCreationTokens: result.CacheCreationInputTokens,
		CostUSD:             result.CostUSD,
		DurationSeconds:     int(result.Duration.Seconds()),
	}
	recordUsageMetrics(sessionCLI(t), usage)

	// Persist the CLI-native conversation id so a follow-up instruction can
	// resume the conversation natively (claude --resume). Each run reports a
	// fresh id (resume forks the session), so always store the latest.
	if result.CLISessionID != "" && result.CLISessionID != t.CLISessionID {
		if err := e.sessionService.SetCLISessionID(ctx, t.ID, result.CLISessionID); err != nil {
			log.Warn("failed to store CLI session id", "error", err)
		} else {
			t.CLISessionID = result.CLISessionID
		}
	}

	if err := e.sessionService.SetResult(ctx, t.ID, result.Output, changes, usage); err != nil {
		log.Error("failed to store result", "error", err)
	}

	if err := e.sessionService.UpdateStatus(ctx, t.ID, session.StatusCompleted); err != nil {
		log.Error("failed to update status to completed", "error", err)
		return
	}
	metrics.TasksTotal.WithLabelValues(string(session.StatusCompleted)).Inc()

	if t.RetryAttempt > 0 {
		if err := e.sessionService.ResetRetry(ctx, t.ID); err != nil {
			log.Warn("failed to reset retry state", "error", err)
		}
		t.RetryAttempt = 0
		t.RetryCLISessionID = ""
	}

	// Save iteration record
	now := time.Now().UTC()
	prompt := t.CurrentPrompt
	if prompt == "" {
		prompt = t.Prompt
	}
	if err := e.sessionService.SaveIteration(ctx, t.ID, session.Iteration{
		Number:    t.Iteration,
		Prompt:    prompt,
		Result:    truncate(result.Output, 2000),
		Status:    session.StatusCompleted,
		Changes:   changes,
		Usage:     usage,
		StartedAt: startTime,
		EndedAt:   &now,
	}); err != nil {
		log.Warn("failed to save iteration", "error", err)
	}

	e.emitOrLog(e.streamer.EmitResult(ctx, t.ID, "task_completed", map[string]interface{}{
		"result":          truncate(result.Output, 2000),
		"changes_summary": changes,
		"usage":           usage,
		"iteration":       t.Iteration,
	}), log, "task_completed", t.ID)

	// Review post-processing BEFORE done — client may close stream after done event
	if t.SessionType == "pr_review" || t.SessionType == "review" {
		e.handlePRReviewCompletion(ctx, t, result.Output, log)
	}

	// Auto-review after fix: if configured and this is a follow-up iteration,
	// automatically start a review and post results back to the MR.
	if t.Config != nil && t.Config.AutoReviewAfterFix && t.Iteration > 1 {
		log.Info("auto-review: starting review after fix iteration", "iteration", t.Iteration)
		e.emitOrLog(e.streamer.EmitSystem(ctx, t.ID, "auto_review_starting", nil), log, "auto_review_starting", t.ID)
		cli := defaultCLI
		if t.Config.CLI != "" {
			cli = t.Config.CLI
		}
		if _, err := e.sessionService.StartReviewAsyncAs(ctx, t.ID, cli, "", t.Priority); err != nil {
			log.Error("auto-review: failed to start", "error", err)
		}
	}

	// Record per-tenant usage for subscription sessions (best-effort).
	e.maybeLogUsage(ctx, t, usage, log)

	// Auto-create a PR/MR when the session config requests it (workflow fix→PR pipeline).
	// Done BEFORE the "done" event/webhook so the terminal status they report is the
	// real one (pr_created) — live SSE clients close on "done", so post-done work is
	// invisible to them.
	finalStatus := session.StatusCompleted
	if e.maybeAutoCreatePR(ctx, t, result, changes, timedOut, log) {
		finalStatus = session.StatusPRCreated
	}

	e.emitOrLog(e.streamer.EmitDone(ctx, t.ID, finalStatus, changes), log, "task_done", t.ID)

	evType := notify.EventSessionCompleted
	if finalStatus == session.StatusPRCreated {
		evType = notify.EventPRCreated
	}
	e.maybeNotify(ctx, t, notify.Event{
		Type:            evType,
		DurationSeconds: usage.DurationSeconds,
		InputTokens:     usage.InputTokens,
		OutputTokens:    usage.OutputTokens,
	})

	// Feed the outcome back to the schedule subsystem (schedule-fired sessions).
	e.maybeRecordScheduleOutcome(ctx, t, true, "")

	if t.CallbackURL != "" && e.webhook != nil {
		e.sendWebhook(ctx, t, result.Output, changes, usage)
	}

	log.Info("session completed", "duration", result.Duration, "final_status", finalStatus)
}

// sessionCLI resolves the effective CLI name for a session (config or default).
func sessionCLI(t *session.Session) string {
	if t.Config != nil && t.Config.CLI != "" {
		return t.Config.CLI
	}
	return defaultCLI
}

// recordUsageMetrics increments the token and cost counters for a single CLI run.
func recordUsageMetrics(cli string, usage *session.UsageInfo) {
	if usage == nil {
		return
	}
	metrics.TokensTotal.WithLabelValues(cli, "input").Add(float64(usage.InputTokens))
	metrics.TokensTotal.WithLabelValues(cli, "output").Add(float64(usage.OutputTokens))
	if usage.CostUSD > 0 {
		metrics.CostUSDTotal.WithLabelValues(cli).Add(usage.CostUSD)
	}
}

// maybeLogUsage records a usage_logs row for the tenant that owns this session.
// The tenant id is stamped into session metadata at creation time for subscription
// sessions. Best-effort: failures are logged, never fatal.
func (e *Executor) maybeLogUsage(ctx context.Context, t *session.Session, usage *session.UsageInfo, log *slog.Logger) {
	if e.usageLogger == nil || usage == nil {
		return
	}
	tenantID := t.TenantID
	if tenantID == "" {
		return
	}

	cli := sessionCLI(t)
	model := ""
	if t.Config != nil {
		model = t.Config.AIModel
	}
	if model == "" {
		model = e.cfg.DefaultModels[cli]
	}

	if err := e.usageLogger.LogUsage(ctx, &tenant.UsageLog{
		TenantID:         tenantID,
		SessionID:        t.ID,
		CLI:              cli,
		Model:            model,
		InputTokens:      usage.InputTokens,
		OutputTokens:     usage.OutputTokens,
		EstimatedCostUSD: usage.CostUSD,
	}); err != nil {
		log.Warn("failed to log tenant usage", "tenant_id", tenantID, "error", err)
	}
}

// maybeAutoCreatePR creates a PR/MR for sessions that opted in via Config.AutoCreatePR.
// Used by workflows (e.g. sentry-fixer) to finish the fix→PR pipeline without a manual
// create-pr call. Returns true when a PR was actually created. Best-effort: failures
// are logged and streamed, never fail the session.
func (e *Executor) maybeAutoCreatePR(ctx context.Context, t *session.Session, result *runner.RunResult, changes *gitpkg.ChangesSummary, timedOut bool, log *slog.Logger) bool {
	if e.prCreator == nil || t.Config == nil || !t.Config.AutoCreatePR {
		return false
	}

	// Don't auto-open a PR from partial work left by a timeout — leave the session
	// completed so a human can review, instruct, or create the PR explicitly.
	if timedOut {
		log.Info("auto-pr: session timed out, skipping PR creation")
		e.emitOrLog(e.streamer.EmitSystem(ctx, t.ID, "auto_pr_skipped", map[string]string{
			"reason": "timed out",
		}), log, "auto_pr_skipped", t.ID)
		return false
	}

	// Already has a PR (e.g. follow-up instruct iteration) — don't open a duplicate.
	// The follow-up commits are already on the branch via the workspace; a human can
	// push them with POST /sessions/:id/push.
	if t.PRNumber != 0 || t.Branch != "" {
		log.Info("auto-pr: session already has a PR, skipping duplicate", "pr_number", t.PRNumber, "branch", t.Branch)
		e.emitOrLog(e.streamer.EmitSystem(ctx, t.ID, "auto_pr_skipped", map[string]string{
			"reason": "pr already exists",
		}), log, "auto_pr_skipped", t.ID)
		return false
	}

	if changes == nil || (changes.FilesModified == 0 && changes.FilesCreated == 0 && changes.FilesDeleted == 0) {
		log.Info("auto-pr: no changes produced, skipping PR creation")
		e.emitOrLog(e.streamer.EmitSystem(ctx, t.ID, "auto_pr_skipped", map[string]string{
			"reason": "no changes",
		}), log, "auto_pr_skipped", t.ID)
		return false
	}

	e.emitOrLog(e.streamer.EmitSystem(ctx, t.ID, "auto_pr_starting", nil), log, "auto_pr_starting", t.ID)

	req := session.CreatePRRequest{
		Title:        t.Config.PRTitle,
		Description:  buildAutoPRDescription(result.Output),
		TargetBranch: t.Config.TargetBranch,
	}

	resp, err := e.prCreator.CreatePR(ctx, t.ID, req)
	if err != nil {
		log.Error("auto-pr: PR creation failed", "error", err)
		e.emitOrLog(e.streamer.EmitSystem(ctx, t.ID, "auto_pr_failed", map[string]string{
			"error": err.Error(),
		}), log, "auto_pr_failed", t.ID)
		return false
	}

	log.Info("auto-pr: PR created", "pr_url", resp.PRURL, "branch", resp.Branch)
	e.emitOrLog(e.streamer.EmitSystem(ctx, t.ID, "auto_pr_created", map[string]interface{}{
		"pr_url":    resp.PRURL,
		"pr_number": resp.PRNumber,
		"branch":    resp.Branch,
	}), log, "auto_pr_created", t.ID)
	return true
}

// buildAutoPRDescription turns the CLI's final summary into a human-readable PR body.
// The session prompt already instructs the model to end with a summary of what it
// changed, so the final output is the most useful description — far better than the
// raw prompt or error text. Capped to keep PR bodies reasonable.
func buildAutoPRDescription(summary string) string {
	const maxLen = 6000
	body := strings.TrimSpace(summary)
	if body == "" {
		return "Automated changes by CodeForge."
	}
	if len(body) > maxLen {
		body = body[:maxLen] + "\n\n_(summary truncated)_"
	}
	return body + "\n\n---\n_Created automatically by a CodeForge workflow._"
}

// cloneWithRetry runs git clone with retries for transient failures (network
// blips, provider hiccups). The destination is wiped between attempts because
// git refuses to clone into a non-empty directory.
func (e *Executor) cloneWithRetry(ctx context.Context, sessionID string, opts gitpkg.CloneOptions, log *slog.Logger) error {
	backoffs := []time.Duration{0, 2 * time.Second, 5 * time.Second}
	var err error
	for attempt, delay := range backoffs {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return err // keep the clone error; the caller inspects ctx for routing
			case <-time.After(delay):
			}
			if rmErr := os.RemoveAll(opts.DestDir); rmErr == nil {
				_ = os.MkdirAll(opts.DestDir, 0755)
			}
			log.Warn("retrying clone", "attempt", attempt+1, "error", err)
			e.emitOrLog(e.streamer.EmitGit(ctx, sessionID, "clone_retry", map[string]string{
				"attempt": fmt.Sprintf("%d", attempt+1),
			}), log, "clone_retry", sessionID)
		}
		if err = gitpkg.Clone(ctx, opts); err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return err
		}
	}
	return err
}

func (e *Executor) cloneStep(ctx context.Context, t *session.Session, workDir string, log *slog.Logger) error {
	ctx, span := tracing.Tracer().Start(ctx, "task.clone")
	defer span.End()

	if err := e.sessionService.UpdateStatus(ctx, t.ID, session.StatusCloning); err != nil {
		span.SetStatus(codes.Error, err.Error())
		return err
	}

	e.emitOrLog(e.streamer.EmitGit(ctx, t.ID, "clone_started", map[string]string{
		"repo_url": gitpkg.SanitizeURL(t.RepoURL),
	}), log, "clone_started", t.ID)

	// Create workspace via manager (or fallback to raw mkdir)
	if e.workspaceMgr != nil {
		prompt := t.Prompt
		if t.CurrentPrompt != "" {
			prompt = t.CurrentPrompt
		}
		ws, err := e.workspaceMgr.Create(ctx, t.ID, prompt)
		if err != nil {
			return fmt.Errorf("creating workspace: %w", err)
		}
		workDir = ws.Path
	} else {
		if err := os.MkdirAll(workDir, 0755); err != nil {
			return fmt.Errorf("creating workspace: %w", err)
		}
	}

	// For pr_review tasks: clone the target branch (or default), then fetch the PR ref.
	// This handles fork PRs where the source branch doesn't exist in the origin repo.
	if t.SessionType == "pr_review" && t.Config != nil && t.Config.PRNumber > 0 {
		// An empty TargetBranch (e.g. comment-triggered webhook reviews) clones
		// the repository's default branch — a plain clone without -b. Hardcoding
		// "main" here broke repos whose default branch is e.g. "master".
		err := e.cloneWithRetry(ctx, t.ID, gitpkg.CloneOptions{
			RepoURL: t.RepoURL,
			DestDir: workDir,
			Token:   t.AccessToken,
			Branch:  t.Config.TargetBranch,
			Shallow: false, // need full history for diff
		}, log)
		if err != nil {
			span.SetStatus(codes.Error, "clone failed")
			return err
		}

		// Record the branch the clone checked out so the review prompt diffs
		// against the real base instead of assuming "main".
		if t.Config.TargetBranch == "" {
			if defBranch, dErr := gitpkg.DefaultBranch(ctx, workDir); dErr == nil {
				t.Config.TargetBranch = defBranch
				log.Info("resolved default branch for pr review", "branch", defBranch)
			} else {
				log.Warn("failed to detect default branch, review prompt falls back to main", "error", dErr)
			}
		}

		// Determine the correct PR ref based on provider (GitHub vs GitLab)
		repo, parseErr := gitpkg.ParseRepoURL(t.RepoURL, e.providerDomains(ctx))
		var prRef string
		if parseErr == nil && repo.Provider == gitpkg.ProviderGitLab {
			prRef = fmt.Sprintf("merge-requests/%d/head", t.Config.PRNumber)
		} else {
			prRef = fmt.Sprintf("pull/%d/head", t.Config.PRNumber)
		}
		prBranch := fmt.Sprintf("pr-%d", t.Config.PRNumber)
		if err := e.fetchAndCheckoutPR(ctx, t, workDir, prRef, prBranch, log); err != nil {
			span.SetStatus(codes.Error, "pr fetch failed")
			return err
		}

		// Store the resolved branch name for the prompt template
		t.Config.SourceBranch = prBranch
	} else {
		branch := ""
		if t.Config != nil {
			branch = t.Config.SourceBranch
			if branch == "" {
				branch = t.Config.TargetBranch // backward compat
			}
		}

		err := e.cloneWithRetry(ctx, t.ID, gitpkg.CloneOptions{
			RepoURL: t.RepoURL,
			DestDir: workDir,
			Token:   t.AccessToken,
			Branch:  branch,
			Shallow: false,
		}, log)
		if err != nil {
			span.SetStatus(codes.Error, "clone failed")
			return err
		}
	}

	e.emitOrLog(e.streamer.EmitGit(ctx, t.ID, "clone_completed", map[string]string{
		"work_dir": workDir,
	}), log, "clone_completed", t.ID)

	// If running as root, chown workspace to "codeforge" user so the CLI
	// (which drops privileges) can write to it.
	if os.Getuid() == 0 {
		if u, uErr := user.Lookup("codeforge"); uErr == nil {
			uid, _ := strconv.Atoi(u.Uid)
			gid, _ := strconv.Atoi(u.Gid)
			_ = chownRecursive(workDir, uid, gid)
		}
	}

	log.Info("repository cloned", "work_dir", workDir)
	return nil
}

func (e *Executor) pullBranch(ctx context.Context, t *session.Session, workDir string, log *slog.Logger) {
	log.Info("pulling latest changes", "branch", t.Branch)

	// The workspace was written by the previous iteration's CLI run.
	if err := gitpkg.SanitizeRepoConfig(ctx, workDir, t.RepoURL); err != nil {
		log.Warn("refusing to pull into workspace (continuing with existing workspace)", "error", err)
		return
	}

	askPassEnv, cleanup, err := gitpkg.AskPassEnv(t.AccessToken, t.RepoURL)
	if err != nil {
		log.Warn("failed to create askpass for pull", "error", err)
		return
	}
	defer cleanup()

	cmd := gitpkg.Command(ctx, workDir, askPassEnv, "pull", "--no-verify", "--no-recurse-submodules", "origin", t.Branch)

	if err := cmd.Run(); err != nil {
		log.Warn("git pull failed (continuing with existing workspace)", "error", err)
	}
}

func (e *Executor) runStep(ctx context.Context, t *session.Session, workDir string, mcpConfigPath string, freshClone bool, log *slog.Logger) (*runner.RunResult, error) {
	ctx, span := tracing.Tracer().Start(ctx, "task.run")
	defer span.End()

	// Transition to RUNNING — handle both fresh tasks and follow-up iterations
	if t.Status != session.StatusRunning {
		if err := e.sessionService.UpdateStatus(ctx, t.ID, session.StatusRunning); err != nil {
			span.SetStatus(codes.Error, err.Error())
			return nil, err
		}
	}

	// Resolve CLI runner from registry
	cliName := ""
	if t.Config != nil {
		cliName = t.Config.CLI
	}
	cliRunner, cliMeta, err := e.cliRegistry.GetWithMeta(cliName)
	if err != nil {
		span.SetStatus(codes.Error, err.Error())
		return nil, fmt.Errorf("resolving CLI runner: %w", err)
	}

	// Resolve the effective CLI name for model lookup (registry may have
	// resolved "" to the default CLI).
	resolvedCLI := cliName
	if resolvedCLI == "" {
		resolvedCLI = defaultCLI
	}
	span.SetAttributes(attribute.String("cli.name", resolvedCLI))

	// Select stream normalizer from registry metadata
	var normalizer runner.StreamNormalizer
	if cliMeta.NormalizerFactory != nil {
		normalizer = cliMeta.NormalizerFactory()
	}

	e.emitOrLog(e.streamer.EmitSystem(ctx, t.ID, "cli_started", map[string]string{
		"cli":       resolvedCLI,
		"iteration": fmt.Sprintf("%d", t.Iteration),
	}), log, "cli_started", t.ID)

	// Native multi-turn: resume the CLI's own conversation when possible,
	// passing only the new user instruction. Otherwise rebuild the full
	// conversation context into the prompt (legacy behavior).
	resumeID := ""
	var prompt string
	switch {
	case shouldResumeAfterRetry(resolvedCLI, t.RetryAttempt, t.RetryCLISessionID, freshClone):
		resumeID = t.RetryCLISessionID
		prompt = retryContinuePrompt
		log.Info("resuming CLI session after transient failure", "cli_session_id", resumeID, "attempt", t.RetryAttempt)
	case shouldResumeSession(resolvedCLI, t.CLISessionID, t.Iteration, freshClone):
		resumeID = t.CLISessionID
		prompt = currentPrompt(t)
		log.Info("resuming native CLI session", "cli_session_id", t.CLISessionID)
	default:
		prompt = e.buildPrompt(ctx, t)
	}
	resume := resumeID != ""

	model := e.cfg.DefaultModels[resolvedCLI]
	apiKey := e.resolveAIKey(ctx, t, cliMeta.AIProvider)
	var maxTurns int
	var maxBudget float64

	if t.Config != nil {
		if t.Config.AIModel != "" {
			model = t.Config.AIModel
		}
		maxTurns = t.Config.MaxTurns
		maxBudget = t.Config.MaxBudgetUSD
	}

	opts := runner.RunOptions{
		Prompt:        prompt,
		WorkDir:       workDir,
		Model:         model,
		APIKey:        apiKey,
		MaxTurns:      maxTurns,
		MaxBudgetUSD:  maxBudget,
		MCPConfigPath: mcpConfigPath,
		OnEvent: func(event json.RawMessage) {
			if normalizer != nil {
				if events := normalizer.Normalize(event); len(events) > 0 {
					for _, normalized := range events {
						e.emitOrLog(e.streamer.EmitNormalized(ctx, t.ID, normalized), log, "cli_normalized", t.ID)
					}
					return
				}
			}
			e.emitOrLog(e.streamer.EmitCLIOutput(ctx, t.ID, event), log, "cli_output", t.ID)
		},
	}
	opts.ResumeSessionID = resumeID

	result, err := cliRunner.Run(ctx, opts)

	// A failed --resume run (stale/lost CLI session state) gets one retry with
	// the legacy rebuilt-context prompt before the session is failed. Skipped
	// when the context is done (timeout / cancel / shutdown routing applies)
	// and when a provider limit failure is going to be retried later anyway.
	if err != nil && resume && ctx.Err() == nil && !e.willRetry(result) {
		log.Warn("resume run failed, clearing CLI session id and retrying with rebuilt context",
			"cli_session_id", resumeID, "error", err)
		if clearErr := e.sessionService.SetCLISessionID(ctx, t.ID, ""); clearErr != nil {
			log.Warn("failed to clear CLI session id", "error", clearErr)
		}
		t.CLISessionID = ""
		t.RetryCLISessionID = ""
		e.emitOrLog(e.streamer.EmitSystem(ctx, t.ID, "resume_fallback", map[string]string{
			"reason": err.Error(),
		}), log, "resume_fallback", t.ID)

		opts.ResumeSessionID = ""
		opts.Prompt = e.buildPrompt(ctx, t)
		result, err = cliRunner.Run(ctx, opts)
	}

	if err != nil {
		return result, err
	}

	log.Info("CLI execution completed", "exit_code", result.ExitCode, "duration", result.Duration)
	return result, nil
}

// currentPrompt returns the user instruction for the current iteration:
// the follow-up prompt when set, otherwise the original session prompt.
func currentPrompt(t *session.Session) string {
	if t.CurrentPrompt != "" {
		return t.CurrentPrompt
	}
	return t.Prompt
}

// shouldResumeSession decides whether a follow-up iteration can resume the
// CLI's native conversation (claude --resume) instead of rebuilding the whole
// context into the prompt. Requirements: a follow-up iteration, a CLI with
// native resume support (Claude Code family), a stored CLI session id, and a
// workspace that survived since the last run (a fresh re-clone has no CLI
// conversation state to resume).
func shouldResumeSession(cli, cliSessionID string, iteration int, freshClone bool) bool {
	if iteration <= 1 || cliSessionID == "" || freshClone {
		return false
	}
	switch cli {
	case "claude-code", "claude-agent":
		return true
	default:
		return false
	}
}

// buildPrompt constructs the prompt with conversation context for multi-turn iterations.
func (e *Executor) buildPrompt(ctx context.Context, t *session.Session) string {
	userPrompt := currentPrompt(t)

	// Apply session type template for first iteration only
	if t.Iteration <= 1 && t.SessionType != "" && t.SessionType != "code" {
		var rendered string
		var err error

		if t.SessionType == "pr_review" && t.Config != nil {
			// PR review needs richer context (branches, PR number)
			baseBranch := t.Config.TargetBranch
			if baseBranch == "" {
				baseBranch = "main"
			}
			rendered, err = prompt.RenderPRReviewPrompt(prompt.PRReviewData{
				UserPrompt: userPrompt,
				PRNumber:   t.Config.PRNumber,
				PRBranch:   t.Config.SourceBranch,
				BaseBranch: baseBranch,
			})
		} else {
			rendered, err = prompt.RenderTaskPrompt(t.SessionType, userPrompt)
		}

		if err != nil {
			slog.Warn("failed to render session type template, using raw prompt",
				"session_type", t.SessionType, "error", err)
		} else {
			userPrompt = rendered
		}
	}

	// First iteration — no context needed
	if t.Iteration <= 1 {
		return userPrompt
	}

	// Load previous iterations for context
	iterations, err := e.sessionService.GetIterations(ctx, t.ID)
	if err != nil || len(iterations) == 0 {
		return userPrompt
	}

	var ctx2 strings.Builder
	ctx2.WriteString("## Previous iterations on this codebase:\n\n")

	totalChars := 0
	// Build from oldest to newest, but we may need to truncate oldest first
	for _, iter := range iterations {
		entry := fmt.Sprintf("### Iteration %d\n**Prompt:** %s\n**Result summary:** %s\n**Status:** %s\n\n",
			iter.Number, iter.Prompt, iter.Result, iter.Status)

		if totalChars+len(entry) > defaultMaxContextChars {
			// Truncate — drop this and older entries
			ctx2.WriteString("(earlier iterations truncated for context limits)\n\n")
			break
		}

		ctx2.WriteString(entry)
		totalChars += len(entry)
	}

	ctx2.WriteString("## Current instruction:\n\n")
	ctx2.WriteString(userPrompt)

	return ctx2.String()
}

func (e *Executor) failSession(ctx context.Context, t *session.Session, errMsg string, startTime time.Time, log *slog.Logger) {
	log.Error("session failed", "error", errMsg)

	// Use a detached context for finalization — the original ctx may be canceled
	// (e.g. user-triggered cancel), but we still need to persist the failure state.
	finalCtx := context.WithoutCancel(ctx)

	if err := e.sessionService.SetError(finalCtx, t.ID, errMsg); err != nil {
		log.Warn("failed to set error on session", "error", err)
	}
	if err := e.sessionService.UpdateStatus(finalCtx, t.ID, session.StatusFailed); err != nil {
		log.Warn("failed to update session status to failed", "error", err)
	}
	metrics.TasksTotal.WithLabelValues(string(session.StatusFailed)).Inc()

	// Save failed iteration record
	now := time.Now().UTC()
	prompt := t.CurrentPrompt
	if prompt == "" {
		prompt = t.Prompt
	}
	if err := e.sessionService.SaveIteration(finalCtx, t.ID, session.Iteration{
		Number:    t.Iteration,
		Prompt:    prompt,
		Error:     errMsg,
		Status:    session.StatusFailed,
		StartedAt: startTime,
		EndedAt:   &now,
	}); err != nil {
		log.Warn("failed to save failed iteration", "error", err)
	}

	e.emitOrLog(e.streamer.EmitSystem(finalCtx, t.ID, "task_failed", map[string]string{
		"error": errMsg,
	}), log, "task_failed", t.ID)
	e.emitOrLog(e.streamer.EmitDone(finalCtx, t.ID, session.StatusFailed, nil), log, "task_done_failed", t.ID)

	e.maybeNotify(finalCtx, t, notify.Event{
		Type:            notify.EventSessionFailed,
		Error:           errMsg,
		DurationSeconds: int(time.Since(startTime).Seconds()),
	})

	// Feed the failure back to the schedule subsystem (schedule-fired sessions).
	e.maybeRecordScheduleOutcome(finalCtx, t, false, errMsg)

	if t.CallbackURL != "" && e.webhook != nil {
		e.sendWebhookAsync(finalCtx, t.ID, t.CallbackURL, webhook.Payload{
			TaskID:     t.ID,
			Status:     string(session.StatusFailed),
			Error:      errMsg,
			TraceID:    t.TraceID,
			FinishedAt: time.Now().UTC(),
		})
	}
}

func (e *Executor) sendWebhook(ctx context.Context, t *session.Session, result string, changes *gitpkg.ChangesSummary, usage *session.UsageInfo) {
	e.sendWebhookAsync(ctx, t.ID, t.CallbackURL, webhook.Payload{
		TaskID:         t.ID,
		Status:         string(session.StatusCompleted),
		Result:         result,
		ChangesSummary: changes,
		Usage:          usage,
		TraceID:        t.TraceID,
		FinishedAt:     time.Now().UTC(),
	})
}

// sendWebhookAsync delivers a callback webhook without blocking the worker.
// The sender retries with backoff internally (worst case >150s against a dead
// URL), so delivery runs on its own goroutine, detached from the session
// context and bounded by an overall 5-minute cap. Fire-and-forget: the final
// failure is only logged.
func (e *Executor) sendWebhookAsync(ctx context.Context, sessionID, callbackURL string, payload webhook.Payload) {
	// Defensive copies — the spawned goroutine must not share memory with
	// structs the caller may still touch.
	if payload.ChangesSummary != nil {
		cs := *payload.ChangesSummary
		payload.ChangesSummary = &cs
	}
	if payload.Usage != nil {
		u := *payload.Usage
		payload.Usage = &u
	}

	detached := context.WithoutCancel(ctx)
	go func() {
		sendCtx, cancel := context.WithTimeout(detached, 5*time.Minute)
		defer cancel()
		if err := e.webhook.Send(sendCtx, callbackURL, payload); err != nil {
			slog.Error("webhook delivery failed",
				"session_id", sessionID,
				"status", payload.Status,
				"error", err,
			)
		}
	}()
}

// fetchAndCheckoutPR fetches a PR ref from origin and checks out a local branch.
// This handles both same-repo and fork PRs via the pull/{number}/head ref.
func (e *Executor) fetchAndCheckoutPR(ctx context.Context, t *session.Session, workDir, prRef, localBranch string, log *slog.Logger) error {
	if err := gitpkg.SanitizeRepoConfig(ctx, workDir, t.RepoURL); err != nil {
		return fmt.Errorf("preparing workspace for PR fetch: %w", err)
	}

	askPassEnv, cleanup, err := gitpkg.AskPassEnv(t.AccessToken, t.RepoURL)
	if err != nil {
		return fmt.Errorf("creating askpass for PR fetch: %w", err)
	}
	defer cleanup()

	// git fetch origin pull/N/head:pr-N
	fetchRefSpec := fmt.Sprintf("%s:%s", prRef, localBranch)
	fetchCmd := gitpkg.Command(ctx, workDir, askPassEnv, "fetch", "--no-recurse-submodules", "origin", fetchRefSpec)
	var stderr strings.Builder
	fetchCmd.Stderr = &stderr

	if err := fetchCmd.Run(); err != nil {
		return fmt.Errorf("git fetch %s failed: %s", prRef, stderr.String())
	}

	// git checkout pr-N
	checkoutCmd := gitpkg.Command(ctx, workDir, nil, "checkout", localBranch)
	stderr.Reset()
	checkoutCmd.Stderr = &stderr

	if err := checkoutCmd.Run(); err != nil {
		return fmt.Errorf("git checkout %s failed: %s", localBranch, stderr.String())
	}

	log.Info("PR branch checked out", "pr_ref", prRef, "local_branch", localBranch)
	return nil
}

// handlePRReviewCompletion parses the CLI output as ReviewResult and optionally
// posts review comments to the GitHub PR / GitLab MR.
func (e *Executor) handlePRReviewCompletion(ctx context.Context, t *session.Session, output string, log *slog.Logger) {
	// Parse ReviewResult from CLI output
	reviewResult, err := review.ParseReviewOutput(output)
	if err != nil {
		metrics.ReviewParseFailures.Inc()
		log.Warn("pr_review: failed to parse review result", "error", err)
		return
	}

	// Resolve CLI + model for reviewed_by
	cli := defaultCLI
	model := e.cfg.DefaultModels[cli]
	if t.Config != nil {
		if t.Config.CLI != "" {
			cli = t.Config.CLI
		}
		if t.Config.AIModel != "" {
			model = t.Config.AIModel
		} else if m, ok := e.cfg.DefaultModels[cli]; ok {
			model = m
		}
	}
	if model != "" {
		reviewResult.ReviewedBy = cli + ":" + model
	} else {
		reviewResult.ReviewedBy = cli
	}

	// Store ReviewResult on the session
	if err := e.sessionService.SetReviewResult(ctx, t.ID, reviewResult); err != nil {
		log.Error("pr_review: failed to store review result", "error", err)
	}

	e.emitOrLog(e.streamer.EmitSystem(ctx, t.ID, "review_parsed", map[string]interface{}{
		"verdict":      reviewResult.Verdict,
		"score":        reviewResult.Score,
		"issues_count": len(reviewResult.Issues),
	}), log, "review_parsed", t.ID)

	// Post comments to PR/MR if requested
	if t.Config == nil || t.Config.OutputMode != "post_comments" || t.Config.PRNumber <= 0 {
		return
	}

	// Resolve token from provider key
	token := t.AccessToken
	if token == "" && e.keyResolver != nil && t.UsesOperatorCredentials() {
		resolved, resolveErr := e.keyResolver.ResolveToken(ctx, t.RepoURL, "", t.ProviderKey)
		if resolveErr != nil {
			log.Error("pr_review: failed to resolve token for comment posting", "error", resolveErr)
			return
		}
		token = resolved
	}

	repo, err := gitpkg.ParseRepoURL(t.RepoURL, e.providerDomains(ctx))
	if err != nil {
		log.Error("pr_review: failed to parse repo URL", "error", err)
		return
	}

	log.Info("pr_review: posting review comments",
		"provider", repo.Provider,
		"pr_number", t.Config.PRNumber,
		"issues", len(reviewResult.Issues),
	)

	postResult, err := gitpkg.PostReviewComments(
		ctx, repo, token, t.Config.PRNumber, reviewResult,
		review.FormatSummaryBody, review.FormatIssueComment,
	)
	if err != nil {
		log.Error("pr_review: failed to post review comments", "error", err)
		e.emitOrLog(e.streamer.EmitSystem(ctx, t.ID, "review_post_failed", map[string]string{
			"error": err.Error(),
		}), log, "review_post_failed", t.ID)
		return
	}

	if err := e.sessionService.SetReviewPosted(ctx, t.ID, time.Now()); err != nil {
		log.Warn("pr_review: failed to record review posted", "error", err)
	}

	e.emitOrLog(e.streamer.EmitSystem(ctx, t.ID, "review_posted", map[string]interface{}{
		"review_url":      postResult.ReviewURL,
		"comments_posted": postResult.CommentsPosted,
	}), log, "review_posted", t.ID)

	log.Info("pr_review: review comments posted",
		"review_url", postResult.ReviewURL,
		"comments_posted", postResult.CommentsPosted,
	)
}

// providerDomains resolves the current host → provider mappings at call
// time so provider keys created at runtime are honored without restart.
func (e *Executor) providerDomains(ctx context.Context) map[string]string {
	if e.cfg.ProviderDomains == nil {
		return nil
	}
	return e.cfg.ProviderDomains.ProviderDomains(ctx)
}

// resolveWorkDir finds the workspace directory for a session without cloning.
func (e *Executor) resolveWorkDir(ctx context.Context, t *session.Session) string {
	if e.workspaceMgr != nil {
		if ws := e.workspaceMgr.Get(ctx, t.ID); ws != nil && ws.Path != "" {
			return ws.Path
		}
		if t.Config != nil && t.Config.WorkspaceSessionID != "" {
			if ws := e.workspaceMgr.Get(ctx, t.Config.WorkspaceSessionID); ws != nil && ws.Path != "" {
				return ws.Path
			}
		}
	}
	return filepath.Join(e.cfg.WorkspaceBase, t.ID)
}

// executeReview runs a code review on an existing session workspace.
// Called when a session is dequeued with status=reviewing (enqueued by StartReviewAsync).
func (e *Executor) executeReview(ctx context.Context, t *session.Session) {
	ctx, span := tracing.Tracer().Start(ctx, "task.review",
		tracing.WithSessionAttributes(t.ID, t.Iteration),
	)
	defer span.End()

	log := slog.With("session_id", t.ID, "trace_id", t.TraceID, "review", true)
	startTime := time.Now().UTC()

	// A panic in the review path would kill the whole process — recover, log,
	// and fail the session instead.
	defer e.recoverPanic(ctx, t, startTime, log)

	metrics.TasksInProgress.Inc()
	defer func() {
		metrics.TasksInProgress.Dec()
		metrics.TaskDuration.WithLabelValues("review").Observe(time.Since(startTime).Seconds())
	}()

	timeout := e.resolveTimeout(t)
	sessionCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()

	// Resolve workspace — review runs on existing workspace, no clone needed
	workDir := e.resolveWorkDir(ctx, t)
	if _, err := os.Stat(workDir); os.IsNotExist(err) {
		e.failSession(ctx, t, "workspace not found for review — it may have been cleaned up", startTime, log)
		return
	}
	e.touchWorkspace(ctx, t)

	// Resolve CLI: review param → session config → default
	cli := defaultCLI
	if t.ReviewCLI != "" {
		cli = t.ReviewCLI
	} else if t.Config != nil && t.Config.CLI != "" {
		cli = t.Config.CLI
	}

	cliRunner, cliMeta, err := e.cliRegistry.GetWithMeta(cli)
	if err != nil {
		e.failSession(ctx, t, fmt.Sprintf("failed to resolve CLI %q for review: %v", cli, err), startTime, log)
		return
	}

	// Resolve model: review param → session config → default for CLI
	model := e.cfg.DefaultModels[cli]
	if t.ReviewModel != "" {
		model = t.ReviewModel
	} else if t.Config != nil && t.Config.AIModel != "" {
		model = t.Config.AIModel
	}

	// Build review prompt from code_review template
	reviewPrompt, err := prompt.Render("code_review", prompt.CodeReviewData{
		OriginalPrompt: t.Prompt,
	})
	if err != nil {
		e.failSession(ctx, t, fmt.Sprintf("failed to render review prompt: %v", err), startTime, log)
		return
	}

	e.emitOrLog(e.streamer.EmitSystem(ctx, t.ID, "review_started", map[string]string{
		"cli":   cli,
		"model": model,
	}), log, "review_started", t.ID)

	// Select stream normalizer from registry metadata
	var normalizer runner.StreamNormalizer
	if cliMeta.NormalizerFactory != nil {
		normalizer = cliMeta.NormalizerFactory()
	}

	apiKey := ""
	if t.Config != nil {
		apiKey = t.Config.AIApiKey
	}

	// If no per-session AI key, try to resolve from key registry.
	if apiKey == "" && e.keyResolver != nil {
		if resolved, resolveErr := e.keyResolver.ResolveAIKey(ctx, cliMeta.AIProvider); resolveErr == nil {
			apiKey = resolved
		}
	}

	// Run CLI with streaming
	result, err := cliRunner.Run(sessionCtx, runner.RunOptions{
		Prompt:  reviewPrompt,
		WorkDir: workDir,
		Model:   model,
		APIKey:  apiKey,
		OnEvent: func(event json.RawMessage) {
			if normalizer != nil {
				if events := normalizer.Normalize(event); len(events) > 0 {
					for _, normalized := range events {
						e.emitOrLog(e.streamer.EmitNormalized(ctx, t.ID, normalized), log, "review_normalized", t.ID)
					}
					return
				}
			}
			e.emitOrLog(e.streamer.EmitCLIOutput(ctx, t.ID, event), log, "review_cli_output", t.ID)
		},
	})
	if err != nil {
		if sessionCtx.Err() == context.DeadlineExceeded {
			e.emitOrLog(e.streamer.EmitSystem(ctx, t.ID, "review_timeout", map[string]interface{}{
				"timeout_seconds": timeout,
			}), log, "review_timeout", t.ID)
			e.failSession(ctx, t, fmt.Sprintf("review timed out after %ds", timeout), startTime, log)
		} else {
			// User cancel → canceled, shutdown → requeued (status stays
			// reviewing, which is queueable), other errors → failed.
			e.terminateOnError(ctx, t, fmt.Sprintf("review CLI execution failed: %v", err), startTime, log)
		}
		return
	}

	// Parse ReviewResult from CLI output
	reviewResult, parseErr := review.ParseReviewOutput(result.Output)
	if parseErr != nil {
		metrics.ReviewParseFailures.Inc()
		log.Warn("failed to parse review output", "error", parseErr)
		output := result.Output
		if len(output) > 500 {
			output = output[:500]
		}
		reviewResult = &review.ReviewResult{
			Verdict: review.VerdictComment,
			Summary: output,
		}
	}

	if model != "" {
		reviewResult.ReviewedBy = cli + ":" + model
	} else {
		reviewResult.ReviewedBy = cli
	}
	reviewResult.DurationSeconds = time.Since(startTime).Seconds()

	// Store raw result + usage
	usage := &session.UsageInfo{
		InputTokens:         result.InputTokens,
		OutputTokens:        result.OutputTokens,
		CacheReadTokens:     result.CacheReadInputTokens,
		CacheCreationTokens: result.CacheCreationInputTokens,
		CostUSD:             result.CostUSD,
		DurationSeconds:     int(result.Duration.Seconds()),
	}
	recordUsageMetrics(cli, usage)
	if err := e.sessionService.SetResult(ctx, t.ID, result.Output, nil, usage); err != nil {
		log.Error("failed to store review result", "error", err)
	}

	// Complete review: store ReviewResult + transition reviewing → completed
	if err := e.sessionService.CompleteReview(ctx, t.ID, reviewResult); err != nil {
		log.Error("failed to complete review", "error", err)
		e.failSession(ctx, t, fmt.Sprintf("failed to complete review: %v", err), startTime, log)
		return
	}

	metrics.TasksTotal.WithLabelValues(string(session.StatusCompleted)).Inc()

	e.emitOrLog(e.streamer.EmitSystem(ctx, t.ID, "review_completed", map[string]interface{}{
		"verdict":      reviewResult.Verdict,
		"score":        reviewResult.Score,
		"issues_count": len(reviewResult.Issues),
		"duration":     reviewResult.DurationSeconds,
	}), log, "review_completed", t.ID)

	// Auto-post review to MR if configured
	if t.Config != nil && t.Config.AutoPostReview && t.PRNumber > 0 {
		e.autoPostReview(ctx, t, reviewResult, log)
	} else if t.Config != nil && t.Config.AutoPostReview && t.Config.PRNumber > 0 {
		// Use config PR number (for pr_review tasks)
		e.autoPostReviewToPR(ctx, t, t.Config.PRNumber, reviewResult, log)
	}

	e.emitOrLog(e.streamer.EmitDone(ctx, t.ID, session.StatusCompleted, nil), log, "review_done", t.ID)

	e.maybeNotify(ctx, t, notify.Event{
		Type:            notify.EventReviewCompleted,
		ReviewScore:     reviewResult.Score,
		DurationSeconds: usage.DurationSeconds,
		InputTokens:     usage.InputTokens,
		OutputTokens:    usage.OutputTokens,
	})

	if t.CallbackURL != "" && e.webhook != nil {
		e.sendWebhookAsync(ctx, t.ID, t.CallbackURL, webhook.Payload{
			TaskID:     t.ID,
			Status:     string(session.StatusCompleted),
			Result:     result.Output,
			Usage:      usage,
			TraceID:    t.TraceID,
			FinishedAt: time.Now().UTC(),
		})
	}

	log.Info("review completed",
		"verdict", reviewResult.Verdict,
		"score", reviewResult.Score,
		"duration", result.Duration,
	)
}

// autoPostReview posts review results to the session's own PR (created via create-pr).
func (e *Executor) autoPostReview(ctx context.Context, t *session.Session, reviewResult *review.ReviewResult, log *slog.Logger) {
	e.autoPostReviewToPR(ctx, t, t.PRNumber, reviewResult, log)
}

// autoPostReviewToPR posts review results to a specific PR number.
func (e *Executor) autoPostReviewToPR(ctx context.Context, t *session.Session, prNumber int, reviewResult *review.ReviewResult, log *slog.Logger) {
	token := t.AccessToken
	if token == "" && e.keyResolver != nil && t.UsesOperatorCredentials() {
		resolved, err := e.keyResolver.ResolveToken(ctx, t.RepoURL, "", t.ProviderKey)
		if err != nil {
			log.Error("auto-post: failed to resolve token", "error", err)
			return
		}
		token = resolved
	}

	repo, err := gitpkg.ParseRepoURL(t.RepoURL, e.providerDomains(ctx))
	if err != nil {
		log.Error("auto-post: failed to parse repo URL", "error", err)
		return
	}

	log.Info("auto-post: posting review to MR",
		"provider", repo.Provider,
		"pr_number", prNumber,
		"verdict", reviewResult.Verdict,
	)

	postResult, err := gitpkg.PostReviewComments(
		ctx, repo, token, prNumber, reviewResult,
		review.FormatSummaryBody, review.FormatIssueComment,
	)
	if err != nil {
		log.Error("auto-post: failed to post review", "error", err)
		e.emitOrLog(e.streamer.EmitSystem(ctx, t.ID, "auto_review_post_failed", map[string]string{
			"error": err.Error(),
		}), log, "auto_review_post_failed", t.ID)
		return
	}

	if err := e.sessionService.SetReviewPosted(ctx, t.ID, time.Now()); err != nil {
		log.Warn("auto-post: failed to record review posted", "error", err)
	}

	e.emitOrLog(e.streamer.EmitSystem(ctx, t.ID, "auto_review_posted", map[string]interface{}{
		"review_url":      postResult.ReviewURL,
		"comments_posted": postResult.CommentsPosted,
	}), log, "auto_review_posted", t.ID)

	log.Info("auto-post: review posted",
		"review_url", postResult.ReviewURL,
		"comments_posted", postResult.CommentsPosted,
	)
}

func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}

// chownRecursive changes ownership of a directory tree.
func chownRecursive(root string, uid, gid int) error {
	return filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chown(path, uid, gid)
	})
}
