// Package redistest gives tests a Redis client. By default it is an in-memory
// miniredis, so `go test ./...` needs nothing running. Set REDIS_TEST_URL
// (e.g. redis://:<password>@localhost:6380/0) to run the same tests against the
// real container. Tests use unique keys, user ids and limiter names, so they do
// not collide with each other or with real data.
package redistest

import (
	"os"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// New returns a client and, when it is backed by miniredis, the server (so a
// test can fast-forward time or shut it down); the server is nil for a real Redis.
func New(t *testing.T) (*redis.Client, *miniredis.Miniredis) {
	t.Helper()
	if url := os.Getenv("REDIS_TEST_URL"); url != "" {
		opts, err := redis.ParseURL(url)
		if err != nil {
			t.Fatal(err)
		}
		c := redis.NewClient(opts)
		t.Cleanup(func() { _ = c.Close() })
		return c, nil
	}
	mr := miniredis.RunT(t)
	c := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = c.Close() })
	return c, mr
}
