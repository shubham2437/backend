// Command api is the HTTP API: auth, business-profile and seller-side store,
// catalog and inventory endpoints. It never sends email — it enqueues jobs that
// cmd/worker delivers.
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

	"github.com/localbizconnect/platform-service/internal/analytics"
	"github.com/localbizconnect/platform-service/internal/api"
	"github.com/localbizconnect/platform-service/internal/auth"
	"github.com/localbizconnect/platform-service/internal/auth/googleauth"
	"github.com/localbizconnect/platform-service/internal/business"
	"github.com/localbizconnect/platform-service/internal/catalog"
	"github.com/localbizconnect/platform-service/internal/chatsync"
	"github.com/localbizconnect/platform-service/internal/inventory"
	"github.com/localbizconnect/platform-service/internal/network"
	"github.com/localbizconnect/platform-service/internal/platform/authkit"
	"github.com/localbizconnect/platform-service/internal/platform/cache"
	"github.com/localbizconnect/platform-service/internal/platform/config"
	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/health"
	"github.com/localbizconnect/platform-service/internal/platform/logging"
	"github.com/localbizconnect/platform-service/internal/platform/middleware"
	"github.com/localbizconnect/platform-service/internal/platform/redisx"
	storemod "github.com/localbizconnect/platform-service/internal/store"
	"github.com/localbizconnect/platform-service/internal/storecache"
	"github.com/localbizconnect/platform-service/internal/storefront"
)

func main() {
	// Logger is constructed first, before config: it needs nothing but an
	// optional LOG_LEVEL env var, so every later failure — including a bad
	// config — can be logged structured instead of falling back to stdlib.
	logger, err := logging.New(getLogLevel())
	if err != nil {
		panic(err) // logger itself is broken; nothing can log this
	}
	defer logger.Sync()

	cfg, err := config.Load()
	if err != nil {
		logger.Fatal("config load failed", zap.Error(err))
	}

	// A failed connection exits: the API has nothing useful to do without a
	// database, so failing fast beats serving requests that would 503 anyway.
	pool, err := db.Connect(context.Background(), cfg.DatabaseURL)
	if err != nil {
		logger.Fatal("postgres connect failed", zap.Error(err))
	}
	defer pool.Close()
	store := db.NewStore(pool)
	clock := authkit.RealClock{}

	// The API's own Redis client: cache (categories, store profile) and rate
	// limits shared across replicas. Optional: without Redis everything still
	// works, from Postgres and per-process counters.
	var (
		rawCache   cache.Cache = cache.Nop{}
		newLimiter func(name string, limit int, window time.Duration) middleware.RateLimiter
	)
	if cfg.RedisURL != "" {
		if rc, err := redisx.Connect(context.Background(), cfg.RedisURL, redisx.ClientAPI); err != nil {
			logger.Warn("redis unavailable; running without cache and with per-process rate limits", zap.Error(err))
		} else {
			defer rc.Close()
			rawCache = cache.NewRedis(rc)
			newLimiter = func(name string, limit int, window time.Duration) middleware.RateLimiter {
				return middleware.NewRedisLimiter(rc, name, limit, window)
			}
			logger.Info("redis connected", zap.String("client", redisx.ClientAPI))
		}
	}

	// The marketplace cache plan (what is cached, for how long, what clears it):
	// see internal/storecache. Every handler that reads or writes cached data shares it.
	marketCache := storecache.New(rawCache)

	router := api.NewRouter(api.Handlers{
		Health: &health.Handler{DB: pool},
		Auth: &auth.Handler{
			Config: cfg,
			Query:  store,
			Clock:  clock,
			Google: googleauth.New(cfg.GoogleClientIDs, clock),
			Logger: logger,
		},
		Business: &business.Handler{Query: store, Logger: logger, Cache: marketCache},

		Store:      &storemod.Handler{Query: store, Logger: logger, Cache: marketCache},
		Catalog:    &catalog.Handler{Query: store, Logger: logger, Cache: marketCache},
		Inventory:  &inventory.Handler{Query: store, Logger: logger},
		Analytics:  &analytics.Handler{Query: store, Logger: logger},
		Network:    &network.Handler{Query: store, Logger: logger, Cache: marketCache, Chat: chatsync.New(cfg.ChatInternalURL, cfg.InternalToken, logger)},
		Storefront: &storefront.Handler{Query: store, Logger: logger, Cache: marketCache},

		NewLimiter: newLimiter,
	}, logger)

	srv := &http.Server{Addr: ":" + cfg.Port, Handler: router}

	// SIGTERM is what a compose/Kubernetes rollout sends: stop accepting new
	// connections and let in-flight requests finish instead of cutting them off.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	go func() {
		logger.Info("api starting", zap.String("port", cfg.Port))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Fatal("api exited", zap.Error(err))
		}
	}()

	<-ctx.Done()
	logger.Info("api shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("api shutdown", zap.Error(err))
	}
}

// getLogLevel reads LOG_LEVEL directly, independent of config.Load() —
// the logger must exist before config does, so it can report a bad config.
func getLogLevel() string {
	if v := os.Getenv("LOG_LEVEL"); v != "" {
		return v
	}
	return "info"
}
