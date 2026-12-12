// Command chat is the realtime service: seller-buyer conversations (one per connection) over
// WebSocket, with messages persisted in chat_db. It never issues tokens — it
// only verifies the JWTs cmd/api issues — and it cannot read main_db.
package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/chat"
	"github.com/localbizconnect/platform-service/internal/chat/chatdb"
	"github.com/localbizconnect/platform-service/internal/platform/authkit"
	"github.com/localbizconnect/platform-service/internal/platform/config"
	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/health"
	"github.com/localbizconnect/platform-service/internal/platform/logging"
	"github.com/localbizconnect/platform-service/internal/platform/middleware"
	"github.com/localbizconnect/platform-service/internal/platform/redisx"
)

func main() {
	logger, err := logging.New(getLogLevel())
	if err != nil {
		panic(err)
	}
	defer logger.Sync()
	logger = logger.With(zap.String("component", "chat"))

	cfg, err := config.LoadChat()
	if err != nil {
		logger.Fatal("config load failed", zap.Error(err))
	}

	pool, err := db.Connect(context.Background(), cfg.DatabaseURL)
	if err != nil {
		logger.Fatal("postgres connect failed", zap.Error(err))
	}
	defer pool.Close()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	// The chat process's own Redis client: events fan out between chat nodes over
	// ONE subscription per process, presence and typing are shared between nodes.
	// Without Redis (or if it is down) chat still works on this node: messages go
	// straight to its own sockets and presence is kept in memory.
	hub := chat.NewHub()
	var (
		publisher chat.Publisher = hub
		presence  chat.Presence  = chat.NewMemPresence()
	)
	if cfg.RedisURL != "" {
		rc, err := redisx.Connect(ctx, cfg.RedisURL, redisx.ClientChat)
		if err != nil {
			logger.Warn("redis unavailable; chat is single-node and presence is in memory", zap.Error(err))
		} else {
			defer rc.Close()
			bus := chat.NewRedisBus(rc, hub, logger)
			if err := bus.Start(ctx); err != nil {
				logger.Warn("chat pub/sub unavailable; delivering on this node only", zap.Error(err))
			} else {
				publisher = bus
				presence = chat.NewRedisPresence(rc)
				logger.Info("redis connected", zap.String("client", redisx.ClientChat))
			}
		}
	}

	svc := chat.NewService(chatdb.NewStore(pool), publisher)
	svc.Presence = presence
	handler := &chat.Handler{Service: svc, Hub: hub, Logger: logger, InternalToken: cfg.InternalToken}

	mux := http.NewServeMux()
	probes := &health.Handler{DB: pool}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if err := probes.DB.Ping(r.Context()); err != nil {
			http.Error(w, `{"error":"database unreachable"}`, http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	handler.Routes(mux, middleware.JWTAuth(authkit.RealClock{}, cfg.JWTSecret))

	srv := &http.Server{Addr: ":" + cfg.Port, Handler: mux, ReadHeaderTimeout: 10 * time.Second}

	go func() {
		logger.Info("chat starting", zap.String("port", cfg.Port))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Fatal("chat exited", zap.Error(err))
		}
	}()

	<-ctx.Done()
	logger.Info("chat shutting down")
	// Shutdown does not wait for hijacked WebSocket connections: tell them to
	// close first, then stop the listener. Clients reconnect with backoff.
	hub.Close()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("chat shutdown", zap.Error(err))
	}
}

func getLogLevel() string {
	if v := os.Getenv("LOG_LEVEL"); v != "" {
		return v
	}
	return "info"
}
