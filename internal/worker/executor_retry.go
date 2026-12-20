package worker

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/freema/codeforge/internal/metrics"
	"github.com/freema/codeforge/internal/session"
	"github.com/freema/codeforge/internal/tool/runner"
)

// reasonKeyBackoff marks a session held back because another session on the
// same AI key is waiting out a provider limit.
const reasonKeyBackoff = "key_backoff"

// resolveAIKey returns the session's own AI key or the one the key registry
// resolves for the provider; empty means the CLI's default credential.
func (e *Executor) resolveAIKey(ctx context.Context, t *session.Session, provider string) string {
	apiKey := ""
	if t.Config != nil {
		apiKey = t.Config.AIApiKey
	}
	if apiKey == "" && e.keyResolver != nil {
		if resolved, err := e.keyResolver.ResolveAIKey(ctx, provider); err == nil {
			apiKey = resolved
		}
	}
	return apiKey
}

func (e *Executor) aiKeyIdentity(ctx context.Context, t *session.Session) string {
	provider := ""
	if e.cliRegistry != nil {
		cliName := ""
		if t.Config != nil {
			cliName = t.Config.CLI
		}
		if _, meta, err := e.cliRegistry.GetWithMeta(cliName); err == nil {
			provider = meta.AIProvider
		}
	}
	return keyIdentity(provider, e.resolveAIKey(ctx, t, provider))
}

// willRetry reports whether a failed run is going to be retried later as a
// transient provider failure.
func (e *Executor) willRetry(result *runner.RunResult) bool {
	return e.retryEnabled() && result != nil && result.Transient != nil
}

// deferForPausedKey parks a session whose AI key is paused by another
// session's backoff. It does not count as an attempt. Returns true when the
// session was parked.
func (e *Executor) deferForPausedKey(ctx context.Context, t *session.Session, log *slog.Logger) bool {
	if !e.retryEnabled() || !e.retry.PauseSameKey || t.Status == session.StatusReviewing {
		return false
	}
	until, err := e.retrySched.KeyPausedUntil(ctx, e.aiKeyIdentity(ctx, t))
	if err != nil {
		log.Warn("reading key pause failed, running anyway", "error", err)
		return false
	}
	if !until.After(time.Now()) {
		return false
	}

	wait := session.QuotaWait{
		Reason:        reasonKeyBackoff,
		Attempt:       t.RetryAttempt,
		MaxAttempts:   e.retry.MaxAttempts,
		NextAttemptAt: until,
	}
	if err := e.sessionService.SetRetryWait(ctx, t.ID, wait, t.RetryCLISessionID); err != nil {
		log.Warn("failed to record key backoff wait", "error", err)
	}
	if err := e.retrySched.Schedule(ctx, t.ID, t.Priority, until); err != nil {
		log.Error("failed to park session behind paused key, running anyway", "error", err)
		return false
	}
	e.emitOrLog(e.streamer.EmitSystem(ctx, t.ID, "session_retry_scheduled", map[string]interface{}{
		"reason":          reasonKeyBackoff,
		"next_attempt_at": until.UTC(),
	}), log, "session_retry_scheduled", t.ID)
	log.Info("session held back: AI key is backing off", "until", until.UTC())
	return true
}

// retryTransient requeues a run that failed on a provider rate limit,
// overload or usage limit with a delay, or fails it with a clear reason once
// the attempts are used up. Returns true when it handled the run.
func (e *Executor) retryTransient(ctx context.Context, t *session.Session, result *runner.RunResult, startTime time.Time, log *slog.Logger) bool {
	if !e.willRetry(result) {
		return false
	}
	f := result.Transient
	attempt := t.RetryAttempt + 1

	if attempt > e.retry.MaxAttempts {
		e.failSession(ctx, t, fmt.Sprintf("provider %s: still failing after %d retries, giving up (last error: %s)",
			humanFailure(f.Class), e.retry.MaxAttempts, f.Message), startTime, log)
		return true
	}

	now := time.Now()
	due := now.Add(retryDelay(e.retry, f, attempt, now, randomJitter))
	finalCtx := context.WithoutCancel(ctx)

	wait := session.QuotaWait{
		Reason:        string(f.Class),
		Attempt:       attempt,
		MaxAttempts:   e.retry.MaxAttempts,
		NextAttemptAt: due,
	}
	if err := e.sessionService.SetRetryWait(finalCtx, t.ID, wait, result.CLISessionID); err != nil {
		log.Error("failed to record retry wait", "error", err)
		return false
	}
	if err := e.sessionService.UpdateStatus(finalCtx, t.ID, session.StatusPending); err != nil {
		log.Error("failed to requeue session for retry", "error", err)
		return false
	}
	if err := e.retrySched.Schedule(finalCtx, t.ID, t.Priority, due); err != nil {
		e.failSession(finalCtx, t, fmt.Sprintf("provider %s and scheduling the retry failed: %v", humanFailure(f.Class), err), startTime, log)
		return true
	}
	if e.retry.PauseSameKey {
		if err := e.retrySched.PauseKey(finalCtx, e.aiKeyIdentity(finalCtx, t), due); err != nil {
			log.Warn("failed to pause AI key", "error", err)
		}
	}
	metrics.TransientRetries.WithLabelValues(string(f.Class)).Inc()

	e.emitOrLog(e.streamer.EmitSystem(finalCtx, t.ID, "session_retry_scheduled", map[string]interface{}{
		"reason":          string(f.Class),
		"attempt":         attempt,
		"max_attempts":    e.retry.MaxAttempts,
		"next_attempt_at": due.UTC(),
		"error":           f.Message,
	}), log, "session_retry_scheduled", t.ID)
	log.Warn("transient provider failure, session requeued",
		"reason", f.Class, "attempt", attempt, "max_attempts", e.retry.MaxAttempts,
		"next_attempt_at", due.UTC(), "error", f.Message)
	return true
}

func humanFailure(c runner.FailureClass) string {
	switch c {
	case runner.FailureRateLimited:
		return "rate limit"
	case runner.FailureOverloaded:
		return "overloaded"
	case runner.FailureUsageLimit:
		return "usage limit reached"
	default:
		return string(c)
	}
}
