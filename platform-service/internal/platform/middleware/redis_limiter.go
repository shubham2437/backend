package middleware

import (
	"context"
	"time"

	"github.com/redis/go-redis/v9"
)

// RedisLimiter is a fixed-window limiter whose counts live in Redis, so the
// limit holds across every API replica instead of being multiplied by them.
//
// If Redis cannot be reached it falls back to a per-process Limiter rather than
// failing closed (locking everyone out of login) or open (no limit at all).
type RedisLimiter struct {
	client *redis.Client
	prefix string
	limit  int
	period time.Duration
	backup *Limiter
}

// NewRedisLimiter allows up to limit hits per key per period. name separates
// one limit from another ("auth-ip", "login-email").
func NewRedisLimiter(client *redis.Client, name string, limit int, period time.Duration) *RedisLimiter {
	return &RedisLimiter{
		client: client, prefix: "platform:ratelimit:" + name + ":", limit: limit, period: period,
		backup: NewLimiter(limit, period),
	}
}

// hit increments the window and sets its expiry in one step, so a window can
// never be left without a TTL (which would block a key forever).
var hit = redis.NewScript(`
local n = redis.call('INCR', KEYS[1])
if n == 1 then redis.call('PEXPIRE', KEYS[1], ARGV[1]) end
return n`)

func (l *RedisLimiter) Allow(key string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	n, err := hit.Run(ctx, l.client, []string{l.prefix + key}, l.period.Milliseconds()).Int64()
	if err != nil {
		return l.backup.Allow(key)
	}
	return n <= int64(l.limit)
}

func (l *RedisLimiter) Reset(key string) {
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	_ = l.client.Del(ctx, l.prefix+key).Err()
	l.backup.Reset(key)
}
