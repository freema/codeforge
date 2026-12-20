package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/freema/codeforge/internal/metrics"
	"github.com/freema/codeforge/internal/redisclient"
	"github.com/freema/codeforge/internal/session"
)

// errCanceledByUser marks a session context canceled via the cancel API,
// as opposed to a pool-wide shutdown. The executor uses the distinction to
// pick between the canceled status (user intent) and a restart requeue.
var errCanceledByUser = errors.New("canceled by user")

// Pool is a worker pool that consumes sessions from a Redis queue.
//
// Reliability: sessions are moved atomically from the queue into a processing
// list (BLMOVE) while being worked on and removed only after the executor
// returns. Entries left behind by a crash or shutdown are recovered on the
// next Start — non-terminal sessions are requeued, terminal ones dropped.
type Pool struct {
	redis          *redisclient.Client
	executor       *Executor
	sessionService *session.Service
	queueName      string
	concurrency    int
	wg             sync.WaitGroup
	cancel         context.CancelFunc
	activeCount    atomic.Int32
	cancels        map[string]context.CancelCauseFunc
	cancelsMu      sync.RWMutex

	capacity      *capacity
	weights       Weights
	admission     AdmissionOptions
	hostReader    HostReader
	hostReadError sync.Once
	delayed       *DelayedQueue
}

// NewPool creates a new worker pool.
func NewPool(
	redis *redisclient.Client,
	executor *Executor,
	sessionService *session.Service,
	queueName string,
	concurrency int,
) *Pool {
	return &Pool{
		redis:          redis,
		executor:       executor,
		sessionService: sessionService,
		queueName:      queueName,
		concurrency:    concurrency,
		cancels:        make(map[string]context.CancelCauseFunc),
		delayed:        NewDelayedQueue(redis, queueName),
	}
}

// SchedulingOptions tune dequeue beyond the plain worker count. The zero
// value keeps one capacity unit per worker, every session weighing 1 and no
// admission check.
type SchedulingOptions struct {
	Capacity   int
	Weights    Weights
	Admission  AdmissionOptions
	HostReader HostReader
}

// SetScheduling configures capacity, weights and admission. Call before Start.
func (p *Pool) SetScheduling(opts SchedulingOptions) {
	p.weights = opts.Weights
	p.admission = opts.Admission
	if p.admission.CheckInterval <= 0 {
		p.admission.CheckInterval = 5 * time.Second
	}
	p.hostReader = opts.HostReader
	if p.hostReader == nil && p.admission.Enabled {
		p.hostReader = NewProcHostReader()
	}
	if opts.Capacity > 0 {
		p.capacity = newCapacity(opts.Capacity)
	}
}

func (p *Pool) queueKey() string {
	return p.redis.Key(session.QueueName(p.queueName, session.PriorityInteractive))
}

func (p *Pool) backgroundQueueKey() string {
	return p.redis.Key(session.QueueName(p.queueName, session.PriorityBackground))
}

func (p *Pool) queueKeyFor(priority session.Priority) string {
	return p.redis.Key(session.QueueName(p.queueName, priority))
}

// dequeueOrder lists the queues in the order a worker polls them.
func (p *Pool) dequeueOrder() []string {
	return []string{p.queueKey(), p.backgroundQueueKey()}
}

// dequeue moves the next session into the processing list, interactive
// before background. When both are empty it blocks briefly on the
// interactive queue; a background session therefore waits at most one poll.
func (p *Pool) dequeue(ctx context.Context) (string, error) {
	rdb := p.redis.Unwrap()
	for _, key := range p.dequeueOrder() {
		id, err := rdb.LMove(ctx, key, p.processingKey(), "LEFT", "RIGHT").Result()
		if err == nil {
			return id, nil
		}
		if !errors.Is(err, redis.Nil) {
			return "", err
		}
	}
	return rdb.BLMove(ctx, p.queueKey(), p.processingKey(), "LEFT", "RIGHT", dequeuePoll).Result()
}

const dequeuePoll = time.Second

func (p *Pool) queuedCount(ctx context.Context) int64 {
	var total int64
	for _, key := range p.dequeueOrder() {
		if n, err := p.redis.Unwrap().LLen(ctx, key).Result(); err == nil {
			total += n
		}
	}
	return total
}

// admitNext reports whether the host has room for another session. Read
// errors count as no pressure and are logged once.
func (p *Pool) admitNext(ctx context.Context, log *slog.Logger) bool {
	if !p.admission.Enabled || p.hostReader == nil {
		return true
	}
	stats, err := p.hostReader.Read()
	if err != nil {
		p.hostReadError.Do(func() {
			log.Warn("admission: host stats unavailable, admitting without checks", "error", err)
		})
		return true
	}
	ok, reason := admit(stats, p.admission)
	if ok {
		return true
	}
	if p.queuedCount(ctx) > 0 {
		metrics.AdmissionDeferred.WithLabelValues(reason).Inc()
		log.Debug("admission: deferring dequeue", "reason", reason,
			"load1", stats.Load1, "cpus", stats.CPUs, "mem_available_mb", stats.MemAvailableMB)
	}
	return false
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (p *Pool) processingKey() string {
	return p.redis.Key(p.queueName + ":processing")
}

// Start recovers sessions orphaned by the previous run, then launches workers.
func (p *Pool) Start(ctx context.Context) {
	ctx, p.cancel = context.WithCancel(ctx)

	if p.capacity == nil {
		p.capacity = newCapacity(p.concurrency)
	}

	slog.Info("starting worker pool", "concurrency", p.concurrency, "queue", p.queueName,
		"capacity", p.capacity.total, "admission", p.admission.Enabled)

	p.recoverProcessing(ctx)

	metrics.WorkersTotal.Set(float64(p.concurrency))

	p.wg.Add(1)
	go p.promoteDelayed(ctx)

	for i := 0; i < p.concurrency; i++ {
		p.wg.Add(1)
		go p.worker(ctx, i)
	}
}

// recoverProcessing requeues sessions that were mid-flight when the previous
// process died (crash or shutdown). Interrupted running/cloning sessions are
// reset to pending; terminal or unknown entries are dropped from the list.
func (p *Pool) recoverProcessing(ctx context.Context) {
	ids, err := p.redis.Unwrap().LRange(ctx, p.processingKey(), 0, -1).Result()
	if err != nil {
		slog.Error("queue recovery: reading processing list failed", "error", err)
		return
	}
	if len(ids) == 0 {
		return
	}

	slog.Info("queue recovery: found in-flight sessions from previous run", "count", len(ids))

	for _, id := range ids {
		p.recoverOne(ctx, id)
	}
}

func (p *Pool) recoverOne(ctx context.Context, sessionID string) {
	log := slog.With("session_id", sessionID)
	dropEntry := func() {
		if err := p.redis.Unwrap().LRem(ctx, p.processingKey(), 1, sessionID).Err(); err != nil {
			log.Warn("queue recovery: dropping processing entry failed", "error", err)
		}
	}

	t, err := p.sessionService.Get(ctx, sessionID)
	if err != nil {
		log.Warn("queue recovery: session not found, dropping entry", "error", err)
		dropEntry()
		return
	}

	switch t.Status {
	case session.StatusRunning, session.StatusCloning:
		// Interrupted mid-execution — back to pending so shouldProcess accepts it.
		if err := p.sessionService.UpdateStatus(ctx, sessionID, session.StatusPending); err != nil {
			log.Error("queue recovery: resetting session to pending failed, dropping", "error", err)
			dropEntry()
			return
		}
	case session.StatusPending, session.StatusAwaitingInstruction, session.StatusReviewing:
		// Dequeued but not started (or an interrupted review) — requeue as is.
		if waiting, err := p.delayed.Contains(ctx, sessionID); err == nil && waiting {
			// Parked for a retry before the crash; the promoter requeues it when due.
			dropEntry()
			return
		}
	default:
		// Terminal — nothing to do.
		dropEntry()
		return
	}

	// Move back to the FRONT of its queue so interrupted work resumes first.
	pipe := p.redis.Unwrap().Pipeline()
	pipe.LRem(ctx, p.processingKey(), 1, sessionID)
	pipe.LPush(ctx, p.queueKeyFor(t.Priority), sessionID)
	if _, err := pipe.Exec(ctx); err != nil {
		log.Error("queue recovery: requeue failed", "error", err)
		return
	}
	log.Info("queue recovery: session requeued", "status", t.Status)
}

// Stop signals workers to stop and waits for them to finish. In-flight
// sessions are interrupted; the executor resets them to pending and their
// processing-list entries make the next Start requeue them.
func (p *Pool) Stop() {
	slog.Info("stopping worker pool...")
	if p.cancel != nil {
		p.cancel()
	}
	p.wg.Wait()
	slog.Info("worker pool stopped")
}

// Cancel cancels a running session by its ID (user-initiated).
func (p *Pool) Cancel(sessionID string) error {
	p.cancelsMu.RLock()
	cancelFn, ok := p.cancels[sessionID]
	p.cancelsMu.RUnlock()
	if !ok {
		return fmt.Errorf("session %s is not currently running", sessionID)
	}
	cancelFn(errCanceledByUser)
	return nil
}

// shouldProcess returns true if a session status is actionable by the worker pool.
// Sessions in other states are stale queue entries that should be skipped.
func shouldProcess(s session.Status) bool {
	switch s {
	case session.StatusPending, session.StatusAwaitingInstruction, session.StatusReviewing:
		return true
	}
	return false
}

func (p *Pool) worker(ctx context.Context, id int) {
	defer p.wg.Done()
	log := slog.With("worker", id)
	log.Info("worker started")

	for {
		// One unit is held while waiting for work so a worker only dequeues
		// when the capacity budget has room.
		held, err := p.capacity.Acquire(ctx, 1)
		if err != nil {
			log.Info("worker shutting down")
			return
		}

		if !p.admitNext(ctx, log) {
			p.capacity.Release(held)
			if !sleepCtx(ctx, p.admission.CheckInterval) {
				log.Info("worker shutting down")
				return
			}
			continue
		}

		// Atomically move the next session into the processing list so it
		// survives a crash between dequeue and completion.
		sessionID, err := p.dequeue(ctx)
		if err != nil {
			p.capacity.Release(held)
			if errors.Is(err, redis.Nil) {
				continue // timeout, try again
			}
			if ctx.Err() != nil {
				log.Info("worker shutting down")
				return
			}
			log.Error("queue pop failed", "error", err)
			time.Sleep(1 * time.Second) // backoff on error
			continue
		}

		log.Info("picked up session", "session_id", sessionID)
		p.activeCount.Add(1)
		metrics.WorkersActive.Set(float64(p.activeCount.Load()))

		// Update queue depth (approximate)
		metrics.QueueDepth.Set(float64(p.queuedCount(ctx)))

		held = p.processOne(ctx, sessionID, held, log)
		p.capacity.Release(held)

		p.activeCount.Add(-1)
		metrics.WorkersActive.Set(float64(p.activeCount.Load()))
	}
}

// processOne runs one dequeued session. held is the capacity the worker
// already took; the return value is what it holds afterwards and must release.
func (p *Pool) processOne(ctx context.Context, sessionID string, held int, log *slog.Logger) int {
	// Load session from Redis
	t, err := p.sessionService.Get(ctx, sessionID)
	if err != nil {
		log.Warn("failed to load session, skipping", "session_id", sessionID, "error", err)
		p.finishProcessing(sessionID, log)
		return held
	}

	// Guard against stale/duplicate queue entries — only actionable states proceed
	if !shouldProcess(t.Status) {
		log.Warn("skipping stale queue entry", "session_id", sessionID, "status", t.Status)
		p.finishProcessing(sessionID, log)
		return held
	}

	if weight := p.weights.Of(t); weight > held {
		// Give the slot back and wait for the full weight in one step, so two
		// heavy sessions never each hold part of what the other needs.
		p.capacity.Release(held)
		held, err = p.capacity.Acquire(ctx, weight)
		if err != nil {
			log.Info("shutdown while waiting for capacity, leaving in processing list", "session_id", sessionID)
			return 0
		}
		log.Info("session acquired capacity", "session_id", sessionID, "weight", held)
	}

	// Session-specific context, cancellable with a cause so the executor can
	// tell a user cancel apart from a pool shutdown.
	sessionCtx, sessionCancel := context.WithCancelCause(ctx)

	p.cancelsMu.Lock()
	p.cancels[sessionID] = sessionCancel
	p.cancelsMu.Unlock()

	p.executor.Execute(sessionCtx, t)

	p.cancelsMu.Lock()
	delete(p.cancels, sessionID)
	p.cancelsMu.Unlock()
	sessionCancel(nil) // clean up context resources

	if ctx.Err() != nil {
		// Shutdown interrupted this session: keep the processing-list entry so
		// the next start requeues it (the executor has reset it to pending).
		log.Info("session interrupted by shutdown, leaving in processing list", "session_id", sessionID)
		return held
	}
	p.finishProcessing(sessionID, log)
	return held
}

// finishProcessing acknowledges a dequeued session by removing it from the
// processing list. Uses a detached context — this must succeed even mid-shutdown.
func (p *Pool) finishProcessing(sessionID string, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.redis.Unwrap().LRem(ctx, p.processingKey(), 1, sessionID).Err(); err != nil {
		log.Warn("failed to ack processing entry", "session_id", sessionID, "error", err)
	}
}

// promoteDelayed moves sessions whose retry is due back to their queue.
func (p *Pool) promoteDelayed(ctx context.Context) {
	defer p.wg.Done()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			n, err := p.delayed.PromoteDue(ctx, now)
			if err != nil {
				if ctx.Err() == nil {
					slog.Warn("delayed queue: promoting due sessions failed", "error", err)
				}
				continue
			}
			if n > 0 {
				slog.Info("delayed queue: sessions requeued for retry", "count", n)
			}
		}
	}
}
