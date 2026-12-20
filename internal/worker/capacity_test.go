package worker

import (
	"context"
	"testing"
	"time"

	"github.com/freema/codeforge/internal/session"
	"github.com/freema/codeforge/internal/tools"
)

func TestWeightsOf(t *testing.T) {
	browser := Weights{
		SessionTypes: map[string]int{"pr_review": 1, "code": 1, "knowledge": 3},
		Tools:        map[string]int{"playwright": 2},
	}

	tests := []struct {
		name    string
		weights Weights
		session *session.Session
		want    int
	}{
		{"zero config weighs 1", Weights{}, &session.Session{SessionType: "code"}, 1},
		{"zero config with browser tool weighs 1", Weights{}, &session.Session{Config: &session.Config{Tools: []tools.SessionTool{{Name: "playwright"}}}}, 1},
		{"pr_review weighs 1", browser, &session.Session{SessionType: "pr_review"}, 1},
		{"browser session uses 2 units", browser, &session.Session{SessionType: "code", Config: &session.Config{Tools: []tools.SessionTool{{Name: "sentry"}, {Name: "playwright"}}}}, 2},
		{"browser as MCP server uses 2 units", browser, &session.Session{SessionType: "code", Config: &session.Config{MCPServers: []session.MCPServer{{Name: "playwright"}}}}, 2},
		{"empty type counts as code", Weights{SessionTypes: map[string]int{"code": 2}}, &session.Session{}, 2},
		{"highest weight wins, not the sum", browser, &session.Session{SessionType: "knowledge", Config: &session.Config{Tools: []tools.SessionTool{{Name: "playwright"}}}}, 3},
		{"weights below 1 are ignored", Weights{SessionTypes: map[string]int{"code": 0}, Tools: map[string]int{"git": -2}}, &session.Session{SessionType: "code", Config: &session.Config{Tools: []tools.SessionTool{{Name: "git"}}}}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.weights.Of(tt.session); got != tt.want {
				t.Errorf("Of() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestCapacityAccounting(t *testing.T) {
	tests := []struct {
		name     string
		total    int
		acquire  []int
		release  []int
		wantUsed int
		wantGot  []int
	}{
		{"default capacity equals worker slots", 3, []int{1, 1, 1}, nil, 3, []int{1, 1, 1}},
		{"browser session takes 2 units", 3, []int{2, 1}, nil, 3, []int{2, 1}},
		{"weight above budget is clamped", 2, []int{5}, nil, 2, []int{2}},
		{"weight below 1 takes 1", 2, []int{0}, nil, 1, []int{1}},
		{"release returns units", 3, []int{2, 1}, []int{2}, 1, []int{2, 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newCapacity(tt.total)
			for i, n := range tt.acquire {
				got, err := c.Acquire(context.Background(), n)
				if err != nil {
					t.Fatalf("Acquire(%d): %v", n, err)
				}
				if got != tt.wantGot[i] {
					t.Errorf("Acquire(%d) took %d, want %d", n, got, tt.wantGot[i])
				}
			}
			for _, n := range tt.release {
				c.Release(n)
			}
			if got := c.InUse(); got != tt.wantUsed {
				t.Errorf("InUse() = %d, want %d", got, tt.wantUsed)
			}
		})
	}
}

func acquireAsync(c *capacity, ctx context.Context, n int) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := c.Acquire(ctx, n)
		done <- err
	}()
	return done
}

func waitForWaiters(t *testing.T, c *capacity, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		got := len(c.waiters)
		c.mu.Unlock()
		if got == n {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("expected %d waiters", n)
}

func TestCapacityHeavyWaiterIsNotStarved(t *testing.T) {
	c := newCapacity(2)
	if _, err := c.Acquire(context.Background(), 1); err != nil {
		t.Fatal(err)
	}

	heavy := acquireAsync(c, context.Background(), 2)
	waitForWaiters(t, c, 1)
	light := acquireAsync(c, context.Background(), 1)
	waitForWaiters(t, c, 2)

	select {
	case <-light:
		t.Fatal("light session jumped ahead of the waiting heavy one")
	case <-time.After(20 * time.Millisecond):
	}

	c.Release(1)
	if err := <-heavy; err != nil {
		t.Fatalf("heavy acquire: %v", err)
	}
	if got := c.InUse(); got != 2 {
		t.Fatalf("InUse() = %d, want 2", got)
	}

	c.Release(2)
	if err := <-light; err != nil {
		t.Fatalf("light acquire: %v", err)
	}
	if got := c.InUse(); got != 1 {
		t.Errorf("InUse() = %d, want 1", got)
	}
}

func TestCapacityAcquireCanceled(t *testing.T) {
	c := newCapacity(1)
	if _, err := c.Acquire(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	blocked := acquireAsync(c, ctx, 1)
	waitForWaiters(t, c, 1)
	cancel()
	if err := <-blocked; err == nil {
		t.Fatal("expected context error")
	}
	waitForWaiters(t, c, 0)

	c.Release(1)
	if got := c.InUse(); got != 0 {
		t.Errorf("InUse() = %d, want 0 after cancel and release", got)
	}
}
