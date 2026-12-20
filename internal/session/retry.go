package session

import (
	"context"
	"fmt"
	"strconv"
	"time"
)

// quotaWaitFromHash rebuilds the waiting state from the Redis hash. It is
// only reported while the session is queued and a next attempt is set.
func quotaWaitFromHash(fields map[string]string, status Status, attempt int) *QuotaWait {
	if status != StatusPending && status != StatusAwaitingInstruction {
		return nil
	}
	v := fields["retry_at"]
	if v == "" {
		return nil
	}
	at, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return nil
	}
	w := &QuotaWait{
		Reason:        fields["retry_reason"],
		Attempt:       attempt,
		NextAttemptAt: at,
	}
	if m := fields["retry_max_attempts"]; m != "" {
		w.MaxAttempts, _ = strconv.Atoi(m)
	}
	return w
}

// SetRetryWait records that the session waits for a transient-failure retry.
func (s *Service) SetRetryWait(ctx context.Context, sessionID string, w QuotaWait, cliSessionID string) error {
	stateKey := s.redis.Key("session", sessionID, "state")
	fields := map[string]interface{}{
		"retry_attempt":        w.Attempt,
		"retry_at":             w.NextAttemptAt.UTC().Format(time.RFC3339Nano),
		"retry_reason":         w.Reason,
		"retry_max_attempts":   w.MaxAttempts,
		"retry_cli_session_id": cliSessionID,
		"updated_at":           time.Now().UTC().Format(time.RFC3339Nano),
	}
	if err := s.redis.Unwrap().HSet(ctx, stateKey, fields).Err(); err != nil {
		return fmt.Errorf("setting retry wait: %w", err)
	}
	return nil
}

// ClearRetryWait drops the waiting state but keeps the attempt count, so a
// run that fails again continues the same retry budget.
func (s *Service) ClearRetryWait(ctx context.Context, sessionID string) error {
	stateKey := s.redis.Key("session", sessionID, "state")
	if err := s.redis.Unwrap().HDel(ctx, stateKey, "retry_at", "retry_reason", "retry_max_attempts").Err(); err != nil {
		return fmt.Errorf("clearing retry wait: %w", err)
	}
	return nil
}

// ResetRetry forgets all retry state once an iteration finished.
func (s *Service) ResetRetry(ctx context.Context, sessionID string) error {
	stateKey := s.redis.Key("session", sessionID, "state")
	if err := s.redis.Unwrap().HDel(ctx, stateKey, "retry_attempt", "retry_at", "retry_reason", "retry_max_attempts", "retry_cli_session_id").Err(); err != nil {
		return fmt.Errorf("resetting retry: %w", err)
	}
	return nil
}
