package worker

import (
	"context"
	crand "crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"math/big"
	"time"

	"github.com/freema/codeforge/internal/session"
	"github.com/freema/codeforge/internal/tool/runner"
)

// RetryPolicy decides how transient provider failures are retried.
// MaxAttempts 0 disables retries: such runs fail as before.
type RetryPolicy struct {
	MaxAttempts  int
	BaseDelay    time.Duration
	MaxDelay     time.Duration
	PauseSameKey bool
}

func (p RetryPolicy) enabled() bool {
	return p.MaxAttempts > 0
}

// RetryScheduler parks sessions until their next attempt and tracks paused
// AI keys. Implemented by *DelayedQueue.
type RetryScheduler interface {
	Schedule(ctx context.Context, sessionID string, p session.Priority, due time.Time) error
	PauseKey(ctx context.Context, identity string, until time.Time) error
	KeyPausedUntil(ctx context.Context, identity string) (time.Time, error)
}

// backoffDelay is exponential backoff with equal jitter: attempt n waits a
// random duration in [d/2, d] where d = base·2^(n-1), capped at maxDelay.
// jitter(n) returns a value in [0, n).
func backoffDelay(base, maxDelay time.Duration, attempt int, jitter func(int64) int64) time.Duration {
	if base <= 0 {
		base = time.Second
	}
	if maxDelay < base {
		maxDelay = base
	}
	d := base
	for i := 1; i < attempt && d < maxDelay; i++ {
		d *= 2
	}
	if d > maxDelay {
		d = maxDelay
	}
	half := d / 2
	return half + time.Duration(jitter(int64(d-half)+1))
}

// retryDelay honors the reset time the CLI reported, capped at MaxDelay,
// and falls back to exponential backoff.
func retryDelay(p RetryPolicy, f *runner.TransientFailure, attempt int, now time.Time, jitter func(int64) int64) time.Duration {
	if f != nil && !f.RetryAt.IsZero() {
		if d := f.RetryAt.Sub(now); d > 0 {
			if p.MaxDelay > 0 && d > p.MaxDelay {
				return p.MaxDelay
			}
			return d
		}
	}
	return backoffDelay(p.BaseDelay, p.MaxDelay, attempt, jitter)
}

func randomJitter(n int64) int64 {
	if n <= 0 {
		return 0
	}
	v, err := crand.Int(crand.Reader, big.NewInt(n))
	if err != nil {
		return 0
	}
	return v.Int64()
}

// keyIdentity names the AI credential a session runs on without exposing
// it. Sessions without an explicit key share the provider's default
// credential (env key or CLI login).
func keyIdentity(provider, apiKey string) string {
	if provider == "" {
		provider = "unknown"
	}
	if apiKey == "" {
		return provider + ":default"
	}
	sum := sha256.Sum256([]byte(apiKey))
	return provider + ":" + hex.EncodeToString(sum[:8])
}

// shouldResumeAfterRetry decides whether a retried run continues the
// conversation of the run that failed transiently.
func shouldResumeAfterRetry(cli string, retryAttempt int, retryCLISessionID string, freshClone bool) bool {
	if retryAttempt <= 0 || retryCLISessionID == "" || freshClone {
		return false
	}
	return cli == "claude-code" || cli == "claude-agent"
}

const retryContinuePrompt = "Your previous run was interrupted by a temporary provider error (rate limit, overload or usage limit). Continue the task from where you left off."
