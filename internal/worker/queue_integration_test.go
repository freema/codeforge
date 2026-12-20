//go:build integration

package worker

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/freema/codeforge/internal/redisclient"
)

func setupQueueRedis(t *testing.T) *redisclient.Client {
	t.Helper()
	url := os.Getenv("CODEFORGE_REDIS__URL")
	if url == "" {
		url = "redis://localhost:6379"
	}
	rdb, err := redisclient.New(url, "test:worker:")
	if err != nil {
		t.Skipf("skipping: redis not available: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx); err != nil {
		_ = rdb.Close()
		t.Skipf("skipping: redis not reachable: %v", err)
	}
	t.Cleanup(func() {
		keys, _ := rdb.Unwrap().Keys(context.Background(), "test:worker:*").Result()
		if len(keys) > 0 {
			rdb.Unwrap().Del(context.Background(), keys...)
		}
		_ = rdb.Close()
	})
	return rdb
}

func TestDequeuePriorityOrder(t *testing.T) {
	tests := []struct {
		name        string
		interactive []string
		background  []string
		want        []string
	}{
		{"interactive queued after background starts first", []string{"i1"}, []string{"b1"}, []string{"i1", "b1"}},
		{"all interactive before any background", []string{"i1", "i2"}, []string{"b1", "b2"}, []string{"i1", "i2", "b1", "b2"}},
		{"background runs when interactive is empty", nil, []string{"b1", "b2"}, []string{"b1", "b2"}},
		{"legacy queue entries are interactive", []string{"old"}, nil, []string{"old"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rdb := setupQueueRedis(t)
			ctx := context.Background()
			p := NewPool(rdb, nil, nil, "queue:sessions", 1)

			for _, id := range tt.background {
				rdb.Unwrap().RPush(ctx, p.backgroundQueueKey(), id)
			}
			for _, id := range tt.interactive {
				rdb.Unwrap().RPush(ctx, p.queueKey(), id)
			}

			for _, want := range tt.want {
				got, err := p.dequeue(ctx)
				if err != nil {
					t.Fatalf("dequeue: %v", err)
				}
				if got != want {
					t.Fatalf("dequeue() = %q, want %q", got, want)
				}
			}
			processing, _ := rdb.Unwrap().LRange(ctx, p.processingKey(), 0, -1).Result()
			if len(processing) != len(tt.want) {
				t.Errorf("processing list = %v, want %d entries", processing, len(tt.want))
			}
		})
	}
}
