// Connect is the only place the service opens a Postgres pool; modules
// receive the resulting db.Store (store.go) and never see the pool. Every
// binary uses it — only the env file (DATABASE_URL, i.e. which Postgres role
// and search_path) differs between them.
package db

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultMaxConns = 10

// Connect opens a pooled connection to Postgres and verifies it's actually
// reachable before returning — fail fast at startup, not on the first request.
// Pool size comes from DB_MAX_CONNS (default 10): services share the server's
// max_connections, so size each one deliberately.
func Connect(ctx context.Context, databaseURL string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("postgres: parse config: %w", err)
	}
	cfg.MaxConns = maxConnsFromEnv()

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("postgres: open pool: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("postgres: ping: %w", err)
	}

	return pool, nil
}

func maxConnsFromEnv() int32 {
	if n, err := strconv.Atoi(os.Getenv("DB_MAX_CONNS")); err == nil && n > 0 {
		return int32(n)
	}
	return defaultMaxConns
}
