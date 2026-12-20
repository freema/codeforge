package worker

import (
	"testing"

	"github.com/freema/codeforge/internal/redisclient"
	"github.com/freema/codeforge/internal/session"
)

func TestShouldProcess(t *testing.T) {
	tests := []struct {
		status session.Status
		want   bool
	}{
		{session.StatusPending, true},
		{session.StatusAwaitingInstruction, true},
		{session.StatusReviewing, true},
		{session.StatusCompleted, false},
		{session.StatusFailed, false},
		{session.StatusRunning, false},
		{session.StatusCloning, false},
		{session.StatusCreatingPR, false},
		{session.StatusPRCreated, false},
	}

	for _, tt := range tests {
		t.Run(string(tt.status), func(t *testing.T) {
			got := shouldProcess(tt.status)
			if got != tt.want {
				t.Errorf("shouldProcess(%s) = %v, want %v", tt.status, got, tt.want)
			}
		})
	}
}

func TestDequeueOrder(t *testing.T) {
	rdb, err := redisclient.New("redis://localhost:6379", "codeforge:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rdb.Close() }()
	p := NewPool(rdb, nil, nil, "queue:sessions", 1)

	want := []string{"codeforge:queue:sessions", "codeforge:queue:sessions:background"}
	got := p.dequeueOrder()
	if len(got) != len(want) {
		t.Fatalf("dequeueOrder() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("dequeueOrder()[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if k := p.queueKeyFor(session.PriorityBackground); k != want[1] {
		t.Errorf("queueKeyFor(background) = %q, want %q", k, want[1])
	}
	if k := p.queueKeyFor(""); k != want[0] {
		t.Errorf("queueKeyFor(\"\") = %q, want %q", k, want[0])
	}
}
