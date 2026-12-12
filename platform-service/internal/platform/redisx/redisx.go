// Package redisx opens the platform's Redis connection. Redis is optional
// everywhere it is used: Postgres stays the source of truth (jobs, messages),
// and Redis only moves signals around (queue wake-ups, chat pub/sub, presence).
// A service started without REDIS_URL, or with Redis down, therefore still
// works; it just falls back to Postgres polling and in-process delivery.
package redisx

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// Client names, one per process. Each process holds its own client, and the name
// shows in `CLIENT LIST`, so it is clear which process a connection belongs to.
const (
	ClientAPI    = "platform-api"
	ClientChat   = "platform-chat"
	ClientWorker = "platform-worker"
)

// Connect parses a redis:// URL (password and database included), names the
// connection after its process, and pings it. The client reconnects on its own,
// and a pub/sub subscription re-subscribes itself when Redis restarts.
func Connect(ctx context.Context, url, name string) (*redis.Client, error) {
	opts, err := redis.ParseURL(url)
	if err != nil {
		return nil, fmt.Errorf("redis: parse REDIS_URL: %w", err)
	}
	opts.DialTimeout = 3 * time.Second
	opts.WriteTimeout = 2 * time.Second
	opts.MaxRetries = 2
	opts.ClientName = name
	client := redis.NewClient(opts)

	pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := client.Ping(pingCtx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("redis: ping: %w", err)
	}
	return client, nil
}
