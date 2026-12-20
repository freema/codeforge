//go:build integration

package worker

import (
	"context"
	"encoding/base64"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freema/codeforge/internal/crypto"
	"github.com/freema/codeforge/internal/notify"
	"github.com/freema/codeforge/internal/redisclient"
	"github.com/freema/codeforge/internal/session"
	"github.com/freema/codeforge/internal/tool/runner"
)

type recordingNotifier struct {
	mu     sync.Mutex
	events []notify.Event
}

func (r *recordingNotifier) Notify(_ context.Context, ev notify.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
}

type recordingScheduleRec struct {
	mu       sync.Mutex
	outcomes []bool
}

func (r *recordingScheduleRec) RecordSessionOutcome(_ context.Context, _, _ string, succeeded bool, _ string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.outcomes = append(r.outcomes, succeeded)
}

type retryHarness struct {
	rdb      *redisclient.Client
	svc      *session.Service
	delayed  *DelayedQueue
	exec     *Executor
	notifier *recordingNotifier
	schedRec *recordingScheduleRec
}

func newRetryHarness(t *testing.T, policy RetryPolicy) *retryHarness {
	t.Helper()
	rdb := setupQueueRedis(t)
	key := base64.StdEncoding.EncodeToString([]byte("test-encryption-key-32-bytes!xxx"))
	cryptoSvc, err := crypto.NewService(key)
	if err != nil {
		t.Fatal(err)
	}
	svc := session.NewService(rdb, cryptoSvc, nil, "queue:sessions", time.Hour, time.Hour)
	delayed := NewDelayedQueue(rdb, "queue:sessions")
	exec := NewExecutor(svc, nil, NewStreamer(rdb, time.Hour), nil, nil, nil, nil, nil, ExecutorConfig{})
	exec.SetTransientRetry(policy, delayed)
	h := &retryHarness{rdb: rdb, svc: svc, delayed: delayed, exec: exec,
		notifier: &recordingNotifier{}, schedRec: &recordingScheduleRec{}}
	exec.SetNotifier(h.notifier)
	exec.SetScheduleRecorder(h.schedRec)
	return h
}

func (h *retryHarness) runningSession(t *testing.T, priority session.Priority, attempt int) *session.Session {
	t.Helper()
	ctx := context.Background()
	s, err := h.svc.Create(ctx, session.CreateSessionRequest{
		RepoURL:  "https://example.com/acme/widget.git",
		Prompt:   "nightly maintenance",
		Priority: priority,
		Metadata: map[string]string{"schedule_id": "sch-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.rdb.Unwrap().LRem(ctx, h.rdb.Key(session.QueueName("queue:sessions", priority)), 0, s.ID)
	if err := h.svc.UpdateStatus(ctx, s.ID, session.StatusRunning); err != nil {
		t.Fatal(err)
	}
	if attempt > 0 {
		if err := h.svc.SetRetryWait(ctx, s.ID, session.QuotaWait{Attempt: attempt, NextAttemptAt: time.Now()}, ""); err != nil {
			t.Fatal(err)
		}
		if err := h.svc.ClearRetryWait(ctx, s.ID); err != nil {
			t.Fatal(err)
		}
	}
	got, err := h.svc.Get(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (h *retryHarness) delayedScore(t *testing.T, id string, p session.Priority) (time.Time, bool) {
	t.Helper()
	score, err := h.rdb.Unwrap().ZScore(context.Background(), h.delayed.delayedKey(p), id).Result()
	if err != nil {
		return time.Time{}, false
	}
	return time.UnixMilli(int64(score)), true
}

func TestRetryTransient(t *testing.T) {
	policy := RetryPolicy{MaxAttempts: 2, BaseDelay: time.Minute, MaxDelay: time.Hour, PauseSameKey: true}
	resetAt := time.Now().Add(20 * time.Minute).Truncate(time.Millisecond)

	tests := []struct {
		name        string
		priority    session.Priority
		attempt     int
		failure     *runner.TransientFailure
		wantStatus  session.Status
		wantReason  string
		wantDueMin  time.Duration
		wantDueMax  time.Duration
		wantDueAt   time.Time
		wantErrPart string
	}{
		{
			name:       "rate limit is requeued with backoff",
			priority:   session.PriorityBackground,
			failure:    &runner.TransientFailure{Class: runner.FailureRateLimited, Message: "API Error: 429"},
			wantStatus: session.StatusPending,
			wantReason: "rate_limited",
			wantDueMin: 30 * time.Second,
			wantDueMax: time.Minute + time.Second,
		},
		{
			name:       "usage limit waits for the advertised reset",
			priority:   session.PriorityInteractive,
			failure:    &runner.TransientFailure{Class: runner.FailureUsageLimit, RetryAt: resetAt, Message: "usage limit reached"},
			wantStatus: session.StatusPending,
			wantReason: "usage_limit",
			wantDueAt:  resetAt,
		},
		{
			name:        "attempts used up fails with a clear reason",
			priority:    session.PriorityBackground,
			attempt:     2,
			failure:     &runner.TransientFailure{Class: runner.FailureOverloaded, Message: "API Error: 529 Overloaded"},
			wantStatus:  session.StatusFailed,
			wantErrPart: "provider overloaded: still failing after 2 retries, giving up (last error: API Error: 529 Overloaded)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newRetryHarness(t, policy)
			ctx := context.Background()
			s := h.runningSession(t, tt.priority, tt.attempt)

			before := time.Now()
			result := &runner.RunResult{Transient: tt.failure, CLISessionID: "cli-failed-run"}
			if !h.exec.retryTransient(ctx, s, result, time.Now(), slog.Default()) {
				t.Fatal("retryTransient() = false, want handled")
			}

			got, err := h.svc.Get(ctx, s.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != tt.wantStatus {
				t.Fatalf("status = %s, want %s", got.Status, tt.wantStatus)
			}

			if tt.wantStatus == session.StatusFailed {
				if !strings.Contains(got.Error, tt.wantErrPart) {
					t.Errorf("error = %q, want it to contain %q", got.Error, tt.wantErrPart)
				}
				if got.WaitingForQuota != nil {
					t.Errorf("failed session still reports waiting_for_quota: %+v", got.WaitingForQuota)
				}
				if _, ok := h.delayedScore(t, s.ID, tt.priority); ok {
					t.Error("failed session was parked for another retry")
				}
				if len(h.notifier.events) != 1 || h.notifier.events[0].Type != notify.EventSessionFailed {
					t.Errorf("notifications = %+v, want one session_failed", h.notifier.events)
				}
				if len(h.schedRec.outcomes) != 1 || h.schedRec.outcomes[0] {
					t.Errorf("schedule outcomes = %v, want one failure", h.schedRec.outcomes)
				}
				return
			}

			if len(h.notifier.events) != 0 {
				t.Errorf("retry sent notifications: %+v", h.notifier.events)
			}
			if len(h.schedRec.outcomes) != 0 {
				t.Errorf("retry recorded a schedule outcome: %v", h.schedRec.outcomes)
			}
			w := got.WaitingForQuota
			if w == nil {
				t.Fatal("waiting_for_quota missing")
			}
			if w.Reason != tt.wantReason || w.Attempt != tt.attempt+1 || w.MaxAttempts != policy.MaxAttempts {
				t.Errorf("waiting_for_quota = %+v", w)
			}
			if got.RetryCLISessionID != "cli-failed-run" {
				t.Errorf("retry conversation id = %q, want cli-failed-run", got.RetryCLISessionID)
			}

			due, ok := h.delayedScore(t, s.ID, tt.priority)
			if !ok {
				t.Fatal("session not in its delayed set")
			}
			if !due.Equal(w.NextAttemptAt.Truncate(time.Millisecond)) {
				t.Errorf("delayed due %v != next_attempt_at %v", due, w.NextAttemptAt)
			}
			if !tt.wantDueAt.IsZero() && !due.Equal(tt.wantDueAt) {
				t.Errorf("due = %v, want advertised %v", due, tt.wantDueAt)
			}
			if tt.wantDueMax > 0 {
				if d := due.Sub(before); d < tt.wantDueMin || d > tt.wantDueMax {
					t.Errorf("due in %v, want within [%v, %v]", d, tt.wantDueMin, tt.wantDueMax)
				}
			}

			pausedUntil, err := h.delayed.KeyPausedUntil(ctx, keyIdentity("", ""))
			if err != nil {
				t.Fatal(err)
			}
			if !pausedUntil.Equal(due) {
				t.Errorf("key paused until %v, want %v", pausedUntil, due)
			}
		})
	}
}

func TestRetryTransientDisabled(t *testing.T) {
	h := newRetryHarness(t, RetryPolicy{})
	s := h.runningSession(t, session.PriorityInteractive, 0)
	result := &runner.RunResult{Transient: &runner.TransientFailure{Class: runner.FailureRateLimited}}
	if h.exec.retryTransient(context.Background(), s, result, time.Now(), slog.Default()) {
		t.Fatal("retryTransient() handled a run with retries disabled")
	}
}

func TestDeferForPausedKey(t *testing.T) {
	policy := RetryPolicy{MaxAttempts: 3, BaseDelay: time.Minute, MaxDelay: time.Hour, PauseSameKey: true}

	tests := []struct {
		name       string
		pauseFor   time.Duration
		pauseOn    bool
		wantParked bool
	}{
		{"paused key parks the session", 10 * time.Minute, true, true},
		{"expired pause runs the session", -time.Minute, true, false},
		{"no pause runs the session", 0, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newRetryHarness(t, policy)
			ctx := context.Background()
			s, err := h.svc.Create(ctx, session.CreateSessionRequest{RepoURL: "https://example.com/a/b.git", Prompt: "x"})
			if err != nil {
				t.Fatal(err)
			}
			until := time.Now().Add(tt.pauseFor).Truncate(time.Millisecond)
			if tt.pauseOn {
				if err := h.delayed.PauseKey(ctx, keyIdentity("", ""), until); err != nil {
					t.Fatal(err)
				}
			}

			parked := h.exec.deferForPausedKey(ctx, s, slog.Default())
			if parked != tt.wantParked {
				t.Fatalf("deferForPausedKey() = %v, want %v", parked, tt.wantParked)
			}
			got, _ := h.svc.Get(ctx, s.ID)
			if !tt.wantParked {
				if got.WaitingForQuota != nil {
					t.Errorf("unexpected waiting_for_quota: %+v", got.WaitingForQuota)
				}
				return
			}
			if got.Status != session.StatusPending {
				t.Errorf("status = %s, want pending", got.Status)
			}
			if got.WaitingForQuota == nil || got.WaitingForQuota.Reason != reasonKeyBackoff || got.WaitingForQuota.Attempt != 0 {
				t.Errorf("waiting_for_quota = %+v, want key_backoff without an attempt", got.WaitingForQuota)
			}
			due, ok := h.delayedScore(t, s.ID, session.PriorityInteractive)
			if !ok || !due.Equal(until) {
				t.Errorf("delayed due = %v (present %v), want %v", due, ok, until)
			}
		})
	}
}

func TestDelayedQueuePromote(t *testing.T) {
	rdb := setupQueueRedis(t)
	ctx := context.Background()
	d := NewDelayedQueue(rdb, "queue:sessions")
	now := time.Now()

	entries := []struct {
		id       string
		priority session.Priority
		due      time.Time
	}{
		{"due-interactive", session.PriorityInteractive, now.Add(-time.Second)},
		{"due-background", session.PriorityBackground, now.Add(-time.Minute)},
		{"later", session.PriorityInteractive, now.Add(time.Hour)},
	}
	for _, e := range entries {
		if err := d.Schedule(ctx, e.id, e.priority, e.due); err != nil {
			t.Fatal(err)
		}
	}

	tests := []struct {
		id           string
		wantContains bool
		wantQueue    string
	}{
		{"due-interactive", false, "test:worker:queue:sessions"},
		{"due-background", false, "test:worker:queue:sessions:background"},
		{"later", true, ""},
	}

	n, err := d.PromoteDue(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("PromoteDue() moved %d, want 2", n)
	}
	for _, tt := range tests {
		t.Run(tt.id, func(t *testing.T) {
			contains, err := d.Contains(ctx, tt.id)
			if err != nil {
				t.Fatal(err)
			}
			if contains != tt.wantContains {
				t.Errorf("Contains() = %v, want %v", contains, tt.wantContains)
			}
			if tt.wantQueue == "" {
				return
			}
			ids, _ := rdb.Unwrap().LRange(ctx, tt.wantQueue, 0, -1).Result()
			if len(ids) != 1 || ids[0] != tt.id {
				t.Errorf("queue %s = %v, want [%s]", tt.wantQueue, ids, tt.id)
			}
		})
	}

	if n, _ := d.PromoteDue(ctx, now); n != 0 {
		t.Errorf("second PromoteDue() moved %d, want 0", n)
	}
}

func TestDelayedQueuePauseKeepsLongest(t *testing.T) {
	rdb := setupQueueRedis(t)
	ctx := context.Background()
	d := NewDelayedQueue(rdb, "queue:sessions")
	long := time.Now().Add(time.Hour).Truncate(time.Millisecond)
	short := time.Now().Add(time.Minute).Truncate(time.Millisecond)

	steps := []struct {
		until time.Time
		want  time.Time
	}{
		{short, short},
		{long, long},
		{short, long},
	}
	for i, s := range steps {
		if err := d.PauseKey(ctx, "anthropic:default", s.until); err != nil {
			t.Fatal(err)
		}
		got, err := d.KeyPausedUntil(ctx, "anthropic:default")
		if err != nil {
			t.Fatal(err)
		}
		if !got.Equal(s.want) {
			t.Errorf("step %d: paused until %v, want %v", i, got, s.want)
		}
	}
	ttl, _ := rdb.Unwrap().PTTL(ctx, d.pauseKey("anthropic:default")).Result()
	if ttl <= 0 || ttl > time.Hour {
		t.Errorf("pause TTL = %v, want it to expire with the pause", ttl)
	}
}

func TestRecoverSkipsParkedSession(t *testing.T) {
	h := newRetryHarness(t, RetryPolicy{MaxAttempts: 3})
	ctx := context.Background()
	p := NewPool(h.rdb, h.exec, h.svc, "queue:sessions", 1)

	tests := []struct {
		name        string
		parked      bool
		wantInQueue bool
	}{
		{"parked session is left to the promoter", true, false},
		{"unparked pending session is requeued", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := h.svc.Create(ctx, session.CreateSessionRequest{RepoURL: "https://example.com/a/b.git", Prompt: "x"})
			if err != nil {
				t.Fatal(err)
			}
			h.rdb.Unwrap().LRem(ctx, p.queueKey(), 0, s.ID)
			h.rdb.Unwrap().RPush(ctx, p.processingKey(), s.ID)
			if tt.parked {
				if err := h.delayed.Schedule(ctx, s.ID, session.PriorityInteractive, time.Now().Add(time.Hour)); err != nil {
					t.Fatal(err)
				}
			}

			p.recoverOne(ctx, s.ID)

			processing, _ := h.rdb.Unwrap().LRange(ctx, p.processingKey(), 0, -1).Result()
			for _, id := range processing {
				if id == s.ID {
					t.Error("entry left in processing list")
				}
			}
			queued, _ := h.rdb.Unwrap().LRange(ctx, p.queueKey(), 0, -1).Result()
			inQueue := false
			for _, id := range queued {
				if id == s.ID {
					inQueue = true
				}
			}
			if inQueue != tt.wantInQueue {
				t.Errorf("in queue = %v, want %v", inQueue, tt.wantInQueue)
			}
		})
	}
}
