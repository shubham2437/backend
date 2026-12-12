// Limiter is a small in-memory fixed-window limiter for the auth endpoints. It
// is per-process: with several replicas each keeps its own counts, so the
// effective limit is limit x replicas. RedisLimiter (redis_limiter.go) shares
// the counts across replicas and falls back to this one if Redis is down.
package middleware

import (
	"sync"
	"time"
)

// RateLimiter is what the rate-limit middleware needs; both the in-memory
// Limiter and RedisLimiter satisfy it.
type RateLimiter interface {
	// Allow records one hit for key and reports whether it is within the limit.
	Allow(key string) bool
	// Reset forgets key, e.g. after a successful login clears the failure count.
	Reset(key string)
}

type window struct {
	count   int
	resetAt time.Time
}

type Limiter struct {
	limit  int
	period time.Duration
	now    func() time.Time

	mu      sync.Mutex
	windows map[string]*window
}

// NewLimiter allows up to limit hits per key per period.
func NewLimiter(limit int, period time.Duration) *Limiter {
	return &Limiter{limit: limit, period: period, now: time.Now, windows: map[string]*window{}}
}

// Allow records one hit for key and reports whether it is within the limit.
func (l *Limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	if len(l.windows) > 10000 { // opportunistic cleanup, bounds memory
		for k, w := range l.windows {
			if !now.Before(w.resetAt) {
				delete(l.windows, k)
			}
		}
	}

	w, ok := l.windows[key]
	if !ok || !now.Before(w.resetAt) {
		w = &window{resetAt: now.Add(l.period)}
		l.windows[key] = w
	}
	w.count++
	return w.count <= l.limit
}

// Reset forgets key, e.g. after a successful login clears the failure count.
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.windows, key)
}
