package worker

import (
	"context"
	"sync"

	"github.com/freema/codeforge/internal/metrics"
	"github.com/freema/codeforge/internal/session"
)

// Weights assigns capacity units to sessions by session type and tool name.
// Unlisted types and tools cost one unit.
type Weights struct {
	SessionTypes map[string]int
	Tools        map[string]int
}

// Of returns the capacity units a session needs: the highest weight among its
// session type, its tools and its MCP servers, at least 1.
func (w Weights) Of(t *session.Session) int {
	weight := 1
	raise := func(v int) {
		if v > weight {
			weight = v
		}
	}
	sessionType := t.SessionType
	if sessionType == "" {
		sessionType = "code"
	}
	raise(w.SessionTypes[sessionType])
	if t.Config != nil {
		for _, tool := range t.Config.Tools {
			raise(w.Tools[tool.Name])
		}
		for _, srv := range t.Config.MCPServers {
			raise(w.Tools[srv.Name])
		}
	}
	return weight
}

type capacityWaiter struct {
	n     int
	ready chan struct{}
}

// capacity is a FIFO weighted semaphore. A waiter at the head blocks every
// later one, so a heavy session is not starved by a stream of light ones.
type capacity struct {
	mu      sync.Mutex
	total   int
	used    int
	waiters []*capacityWaiter
}

func newCapacity(total int) *capacity {
	if total < 1 {
		total = 1
	}
	metrics.CapacityTotal.Set(float64(total))
	metrics.CapacityInUse.Set(0)
	return &capacity{total: total}
}

func (c *capacity) clamp(n int) int {
	if n < 1 {
		return 1
	}
	if n > c.total {
		return c.total
	}
	return n
}

// Acquire blocks until n units are free (n is clamped to [1, total]) or ctx
// is done. It returns the number of units actually taken.
func (c *capacity) Acquire(ctx context.Context, n int) (int, error) {
	n = c.clamp(n)

	c.mu.Lock()
	if len(c.waiters) == 0 && c.used+n <= c.total {
		c.used += n
		c.reportLocked()
		c.mu.Unlock()
		return n, nil
	}
	w := &capacityWaiter{n: n, ready: make(chan struct{})}
	c.waiters = append(c.waiters, w)
	c.mu.Unlock()

	select {
	case <-w.ready:
		return n, nil
	case <-ctx.Done():
		c.mu.Lock()
		defer c.mu.Unlock()
		select {
		case <-w.ready:
			c.used -= n
		default:
			for i, x := range c.waiters {
				if x == w {
					c.waiters = append(c.waiters[:i], c.waiters[i+1:]...)
					break
				}
			}
		}
		c.grantLocked()
		c.reportLocked()
		return 0, ctx.Err()
	}
}

// Release returns n units taken by Acquire.
func (c *capacity) Release(n int) {
	if n <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.used -= n
	if c.used < 0 {
		c.used = 0
	}
	c.grantLocked()
	c.reportLocked()
}

// InUse returns the units currently taken.
func (c *capacity) InUse() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.used
}

func (c *capacity) grantLocked() {
	for len(c.waiters) > 0 {
		w := c.waiters[0]
		if c.used+w.n > c.total {
			return
		}
		c.used += w.n
		c.waiters = c.waiters[1:]
		close(w.ready)
	}
}

func (c *capacity) reportLocked() {
	metrics.CapacityInUse.Set(float64(c.used))
}
