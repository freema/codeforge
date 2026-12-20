package worker

import (
	"strings"
	"testing"
	"time"

	"github.com/freema/codeforge/internal/tool/runner"
)

func noJitter(int64) int64 { return 0 }

func fullJitter(n int64) int64 { return n - 1 }

func TestBackoffDelay(t *testing.T) {
	tests := []struct {
		name    string
		base    time.Duration
		max     time.Duration
		attempt int
		jitter  func(int64) int64
		want    time.Duration
	}{
		{"first attempt, lowest jitter", time.Minute, time.Hour, 1, noJitter, 30 * time.Second},
		{"first attempt, highest jitter", time.Minute, time.Hour, 1, fullJitter, time.Minute},
		{"second attempt doubles", time.Minute, time.Hour, 2, fullJitter, 2 * time.Minute},
		{"third attempt doubles again", time.Minute, time.Hour, 3, noJitter, 2 * time.Minute},
		{"capped at max delay", time.Minute, 5 * time.Minute, 10, fullJitter, 5 * time.Minute},
		{"cap holds for huge attempts", time.Minute, time.Hour, 500, fullJitter, time.Hour},
		{"zero base falls back to a second", 0, time.Hour, 1, fullJitter, time.Second},
		{"max below base is raised to base", time.Minute, time.Second, 3, fullJitter, time.Minute},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := backoffDelay(tt.base, tt.max, tt.attempt, tt.jitter); got != tt.want {
				t.Errorf("backoffDelay() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBackoffDelayJitterRange(t *testing.T) {
	for attempt := 1; attempt <= 8; attempt++ {
		for i := 0; i < 50; i++ {
			d := backoffDelay(time.Minute, 10*time.Minute, attempt, randomJitter)
			upper := time.Minute << (attempt - 1)
			if upper > 10*time.Minute {
				upper = 10 * time.Minute
			}
			if d < upper/2 || d > upper {
				t.Fatalf("attempt %d: delay %v outside [%v, %v]", attempt, d, upper/2, upper)
			}
		}
	}
}

func TestRetryDelay(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	policy := RetryPolicy{MaxAttempts: 3, BaseDelay: time.Minute, MaxDelay: time.Hour}

	tests := []struct {
		name    string
		failure *runner.TransientFailure
		attempt int
		want    time.Duration
	}{
		{"advertised reset time is honored", &runner.TransientFailure{Class: runner.FailureUsageLimit, RetryAt: now.Add(20 * time.Minute)}, 1, 20 * time.Minute},
		{"advertised reset beyond max delay is capped", &runner.TransientFailure{Class: runner.FailureUsageLimit, RetryAt: now.Add(5 * time.Hour)}, 1, time.Hour},
		{"reset time in the past falls back to backoff", &runner.TransientFailure{Class: runner.FailureUsageLimit, RetryAt: now.Add(-time.Minute)}, 1, time.Minute},
		{"no reset time uses backoff", &runner.TransientFailure{Class: runner.FailureOverloaded}, 2, 2 * time.Minute},
		{"nil failure uses backoff", nil, 1, time.Minute},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := retryDelay(policy, tt.failure, tt.attempt, now, fullJitter); got != tt.want {
				t.Errorf("retryDelay() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestKeyIdentity(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		key      string
		want     string
	}{
		{"ambient credential", "anthropic", "", "anthropic:default"},
		{"unknown provider", "", "", "unknown:default"},
		{"explicit key is hashed", "anthropic", "sk-ant-secret", "anthropic:"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := keyIdentity(tt.provider, tt.key)
			if !strings.HasPrefix(got, tt.want) {
				t.Errorf("keyIdentity() = %q, want prefix %q", got, tt.want)
			}
			if tt.key != "" && strings.Contains(got, tt.key) {
				t.Errorf("keyIdentity() leaks the key: %q", got)
			}
		})
	}
	if keyIdentity("anthropic", "a") == keyIdentity("anthropic", "b") {
		t.Error("different keys share an identity")
	}
	first, second := keyIdentity("anthropic", "a"), keyIdentity("anthropic", "a")
	if first != second {
		t.Error("same key yields different identities")
	}
}

func TestShouldResumeAfterRetry(t *testing.T) {
	tests := []struct {
		name       string
		cli        string
		attempt    int
		retryID    string
		freshClone bool
		want       bool
	}{
		{"claude-code retry with failed run id resumes", "claude-code", 1, "s-1", false, true},
		{"claude-agent retry resumes", "claude-agent", 2, "s-1", false, true},
		{"first run never resumes", "claude-code", 0, "s-1", false, false},
		{"retry without a conversation id starts over", "claude-code", 1, "", false, false},
		{"re-cloned workspace starts over", "claude-code", 1, "s-1", true, false},
		{"codex has no native resume", "codex", 1, "s-1", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldResumeAfterRetry(tt.cli, tt.attempt, tt.retryID, tt.freshClone); got != tt.want {
				t.Errorf("shouldResumeAfterRetry() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRetryPolicyEnabled(t *testing.T) {
	if (RetryPolicy{}).enabled() {
		t.Error("zero policy must be disabled (default config keeps today's behavior)")
	}
	if !(RetryPolicy{MaxAttempts: 1}).enabled() {
		t.Error("MaxAttempts 1 must enable retries")
	}
	e := &Executor{retry: RetryPolicy{MaxAttempts: 3}}
	if e.willRetry(&runner.RunResult{Transient: &runner.TransientFailure{Class: runner.FailureRateLimited}}) {
		t.Error("executor without a retry scheduler must not retry")
	}
}
