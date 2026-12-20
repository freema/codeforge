package worker

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/freema/codeforge/internal/redisclient"
	"github.com/freema/codeforge/internal/session"
)

// DelayedQueue holds sessions waiting for a retry in one sorted set per
// queue, scored by due time in unix milliseconds. A promoter moves due
// entries back to their queue. It also keeps per-key pauses so other
// sessions on a rate-limited key wait instead of hitting the same limit.
type DelayedQueue struct {
	redis     *redisclient.Client
	queueName string
}

// NewDelayedQueue creates a delayed queue next to the session queues.
func NewDelayedQueue(rdb *redisclient.Client, queueName string) *DelayedQueue {
	return &DelayedQueue{redis: rdb, queueName: queueName}
}

var priorities = []session.Priority{session.PriorityInteractive, session.PriorityBackground}

func (d *DelayedQueue) queueKey(p session.Priority) string {
	return d.redis.Key(session.QueueName(d.queueName, p))
}

func (d *DelayedQueue) delayedKey(p session.Priority) string {
	return d.redis.Key(session.QueueName(d.queueName, p) + ":delayed")
}

func (d *DelayedQueue) pauseKey(identity string) string {
	return d.redis.Key("keypause", identity)
}

// Schedule queues sessionID to return to its priority's queue at due.
func (d *DelayedQueue) Schedule(ctx context.Context, sessionID string, p session.Priority, due time.Time) error {
	if p != session.PriorityBackground {
		p = session.PriorityInteractive
	}
	err := d.redis.Unwrap().ZAdd(ctx, d.delayedKey(p), redis.Z{
		Score:  float64(due.UnixMilli()),
		Member: sessionID,
	}).Err()
	if err != nil {
		return fmt.Errorf("scheduling delayed session: %w", err)
	}
	return nil
}

// Contains reports whether sessionID waits in any delayed set.
func (d *DelayedQueue) Contains(ctx context.Context, sessionID string) (bool, error) {
	for _, p := range priorities {
		_, err := d.redis.Unwrap().ZScore(ctx, d.delayedKey(p), sessionID).Result()
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, redis.Nil) {
			return false, err
		}
	}
	return false, nil
}

var promoteScript = redis.NewScript(`
local ids = redis.call('ZRANGEBYSCORE', KEYS[1], '-inf', ARGV[1], 'LIMIT', 0, 100)
for _, id in ipairs(ids) do
  redis.call('ZREM', KEYS[1], id)
  redis.call('RPUSH', KEYS[2], id)
end
return #ids
`)

// PromoteDue moves every entry due at now back to its queue and returns how
// many moved. Each move is atomic, so a crash never loses or duplicates one.
func (d *DelayedQueue) PromoteDue(ctx context.Context, now time.Time) (int, error) {
	total := 0
	for _, p := range priorities {
		n, err := promoteScript.Run(ctx, d.redis.Unwrap(),
			[]string{d.delayedKey(p), d.queueKey(p)}, now.UnixMilli()).Int()
		if err != nil {
			return total, fmt.Errorf("promoting delayed sessions: %w", err)
		}
		total += n
	}
	return total, nil
}

var pauseScript = redis.NewScript(`
local cur = tonumber(redis.call('GET', KEYS[1]) or '0')
if cur >= tonumber(ARGV[1]) then return 0 end
redis.call('SET', KEYS[1], ARGV[1], 'PXAT', ARGV[1])
return 1
`)

// PauseKey holds back sessions using the key identity until the given time.
// An existing longer pause is kept.
func (d *DelayedQueue) PauseKey(ctx context.Context, identity string, until time.Time) error {
	if !until.After(time.Now()) {
		return nil
	}
	if err := pauseScript.Run(ctx, d.redis.Unwrap(), []string{d.pauseKey(identity)}, until.UnixMilli()).Err(); err != nil {
		return fmt.Errorf("pausing key: %w", err)
	}
	return nil
}

// KeyPausedUntil returns when the pause on identity ends, or the zero time.
func (d *DelayedQueue) KeyPausedUntil(ctx context.Context, identity string) (time.Time, error) {
	v, err := d.redis.Unwrap().Get(ctx, d.pauseKey(identity)).Result()
	if errors.Is(err, redis.Nil) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	ms, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return time.Time{}, nil
	}
	return time.UnixMilli(ms), nil
}
