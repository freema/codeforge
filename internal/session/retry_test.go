package session

import (
	"testing"
	"time"
)

func TestQuotaWaitFromHash(t *testing.T) {
	at := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	waiting := map[string]string{
		"retry_at":           at.Format(time.RFC3339Nano),
		"retry_reason":       "rate_limited",
		"retry_max_attempts": "5",
	}

	tests := []struct {
		name    string
		fields  map[string]string
		status  Status
		attempt int
		want    *QuotaWait
	}{
		{"pending with retry_at", waiting, StatusPending, 2, &QuotaWait{Reason: "rate_limited", Attempt: 2, MaxAttempts: 5, NextAttemptAt: at}},
		{"awaiting instruction with retry_at", waiting, StatusAwaitingInstruction, 1, &QuotaWait{Reason: "rate_limited", Attempt: 1, MaxAttempts: 5, NextAttemptAt: at}},
		{"running hides the wait", waiting, StatusRunning, 2, nil},
		{"failed hides the wait", waiting, StatusFailed, 2, nil},
		{"no retry_at", map[string]string{"retry_reason": "overloaded"}, StatusPending, 1, nil},
		{"malformed retry_at", map[string]string{"retry_at": "soon"}, StatusPending, 1, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := quotaWaitFromHash(tt.fields, tt.status, tt.attempt)
			if (got == nil) != (tt.want == nil) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
			if got != nil && (*got != *tt.want) {
				t.Errorf("got %+v, want %+v", *got, *tt.want)
			}
		})
	}
}
