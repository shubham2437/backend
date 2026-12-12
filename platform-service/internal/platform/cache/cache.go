// Package cache is a best-effort cache-aside layer on Redis.
//
// The rules it keeps, so callers cannot get them wrong:
//
//   - Cache-aside. Read Redis; on a miss read Postgres, then set the key with a TTL.
//   - On write, update Postgres first and then DELETE the key. Never overwrite it
//     with the new value: two writers racing can leave the stale one behind.
//   - Every key has a TTL, jittered by +-10% so a batch of keys written together
//     does not expire in the same second. (This is also what makes it safe to run
//     Redis with maxmemory-policy volatile-lru: only keys with a TTL can be evicted.)
//   - Redis down, slow or absent is never an error: it is a miss, and the caller
//     reads Postgres. A cache failure must not fail a request.
//   - Concurrent misses for one key share a single load (no stampede).
package cache

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/singleflight"
)

const (
	// keyPrefix is the namespace of everything this package stores: cache:<key>.
	keyPrefix = "cache:"
	// opTimeout bounds every cache call: a slow Redis must not slow a request
	// down more than a database read would.
	opTimeout = 250 * time.Millisecond
	// versionTTL is how long a version counter lives; it is renewed on every read.
	versionTTL = 30 * 24 * time.Hour
)

// Cache stores byte values by key with a TTL, and version counters.
type Cache interface {
	Get(ctx context.Context, key string) ([]byte, bool)
	// GetMany fetches several keys at once; missing keys are absent from the result.
	GetMany(ctx context.Context, keys []string) map[string][]byte
	Set(ctx context.Context, key string, value []byte, ttl time.Duration)
	Delete(ctx context.Context, keys ...string)

	// Version returns the current value of a counter, creating it if needed. A
	// new counter starts at the current time in milliseconds, so one that was
	// evicted and recreated can never reuse a number an older cached page was
	// stored under.
	Version(ctx context.Context, key string) int64
	// Bump increments the counter. Every key built with the old number is now
	// unreachable (it expires on its own TTL): one write invalidates a whole family.
	Bump(ctx context.Context, key string)
}

// Nop is the cache used when there is no Redis: it never hits.
type Nop struct{}

func (Nop) Get(context.Context, string) ([]byte, bool)          { return nil, false }
func (Nop) GetMany(context.Context, []string) map[string][]byte { return nil }
func (Nop) Set(context.Context, string, []byte, time.Duration)  {}
func (Nop) Delete(context.Context, ...string)                   {}
func (Nop) Version(context.Context, string) int64               { return 0 }
func (Nop) Bump(context.Context, string)                        {}

// Jitter spreads ttl by up to +-10%.
func Jitter(ttl time.Duration) time.Duration {
	return time.Duration(float64(ttl) * (0.9 + 0.2*rand.Float64()))
}

// downFor is how long Redis is left alone after a failure.
const downFor = 5 * time.Second

// Redis is the Redis-backed Cache.
//
// It carries a small circuit breaker. Without one, a Redis that is down (or hung)
// would cost every cache call its full timeout, and a single request makes a
// dozen of them: the API would not fail, but it would crawl. After one failure
// the breaker opens for a few seconds and every call is an instant miss, so the
// request goes straight to Postgres at full speed; then it tries Redis again.
type Redis struct {
	client    *redis.Client
	downFor   time.Duration
	downUntil atomic.Int64 // unix nanos; zero means closed
}

func NewRedis(client *redis.Client) *Redis { return &Redis{client: client, downFor: downFor} }

// usable reports whether Redis should be tried at all right now.
func (r *Redis) usable() bool { return time.Now().UnixNano() >= r.downUntil.Load() }

// note records the outcome of a call: a real failure opens the breaker. A miss
// (redis.Nil) is an ordinary answer, not a failure.
func (r *Redis) note(err error) {
	if err != nil && !errors.Is(err, redis.Nil) {
		r.downUntil.Store(time.Now().Add(r.downFor).UnixNano())
	}
}

func (r *Redis) Get(ctx context.Context, key string) ([]byte, bool) {
	if !r.usable() {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	b, err := r.client.Get(ctx, keyPrefix+key).Bytes()
	r.note(err)
	if err != nil { // redis.Nil is an ordinary miss; anything else is also treated as one
		return nil, false
	}
	return b, true
}

func (r *Redis) GetMany(ctx context.Context, keys []string) map[string][]byte {
	out := map[string][]byte{}
	if len(keys) == 0 || !r.usable() {
		return out
	}
	full := make([]string, len(keys))
	for i, k := range keys {
		full[i] = keyPrefix + k
	}
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	vals, err := r.client.MGet(ctx, full...).Result()
	r.note(err)
	if err != nil {
		return out
	}
	for i, v := range vals {
		if s, ok := v.(string); ok {
			out[keys[i]] = []byte(s)
		}
	}
	return out
}

func (r *Redis) Set(ctx context.Context, key string, value []byte, ttl time.Duration) {
	if !r.usable() {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), opTimeout)
	defer cancel()
	r.note(r.client.Set(ctx, keyPrefix+key, value, Jitter(ttl)).Err())
}

func (r *Redis) Delete(ctx context.Context, keys ...string) {
	if len(keys) == 0 || !r.usable() {
		return
	}
	full := make([]string, len(keys))
	for i, k := range keys {
		full[i] = keyPrefix + k
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), opTimeout)
	defer cancel()
	r.note(r.client.Del(ctx, full...).Err())
}

// versionRead returns the counter, creating it at "now in ms" if absent, and renews its TTL.
var versionRead = redis.NewScript(`
local v = redis.call('GET', KEYS[1])
if not v then
  v = ARGV[1]
  redis.call('SET', KEYS[1], v)
end
redis.call('PEXPIRE', KEYS[1], ARGV[2])
return tonumber(v)`)

// versionBump increments the counter; a missing one starts at now+1, past anything it could have been.
var versionBump = redis.NewScript(`
local v
if redis.call('EXISTS', KEYS[1]) == 1 then
  v = redis.call('INCR', KEYS[1])
else
  v = tonumber(ARGV[1]) + 1
  redis.call('SET', KEYS[1], v)
end
redis.call('PEXPIRE', KEYS[1], ARGV[2])
return v`)

func (r *Redis) Version(ctx context.Context, key string) int64 {
	if !r.usable() {
		return 0
	}
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	n, err := versionRead.Run(ctx, r.client, []string{keyPrefix + key}, time.Now().UnixMilli(), versionTTL.Milliseconds()).Int64()
	r.note(err)
	if err != nil {
		return 0 // Redis trouble: the caller's keys are then simply unlikely to hit
	}
	return n
}

func (r *Redis) Bump(ctx context.Context, key string) {
	if !r.usable() {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), opTimeout)
	defer cancel()
	r.note(versionBump.Run(ctx, r.client, []string{keyPrefix + key}, time.Now().UnixMilli(), versionTTL.Milliseconds()).Err())
}

// flights shares one load between concurrent misses of the same key.
var flights singleflight.Group

// Remember returns the cached JSON value under key, or calls load, caches its
// result for ttl and returns it. Concurrent misses share one load. A value that
// cannot be encoded or decoded is never an error: it is simply loaded.
func Remember[T any](ctx context.Context, c Cache, key string, ttl time.Duration, load func() (T, error)) (T, error) {
	if c != nil {
		if raw, ok := c.Get(ctx, key); ok {
			var v T
			if err := json.Unmarshal(raw, &v); err == nil {
				return v, nil
			}
		}
	}
	res, err, _ := flights.Do(key, func() (any, error) {
		v, err := load()
		if err != nil {
			return v, err
		}
		if c != nil {
			if raw, err := json.Marshal(v); err == nil {
				c.Set(ctx, key, raw, ttl)
			}
		}
		return v, nil
	})
	v, _ := res.(T)
	return v, err
}
