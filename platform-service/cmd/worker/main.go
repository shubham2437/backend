package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/notification"
	"github.com/localbizconnect/platform-service/internal/notification/mailer"
	"github.com/localbizconnect/platform-service/internal/platform/config"
	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/logging"
	"github.com/localbizconnect/platform-service/internal/platform/redisx"
)

// This is a separate binary/container from cmd/api — it never accepts HTTP
// connections. It shares nothing with the API pod except the same
// Postgres database: the API enqueues rows into the jobs table and this
// process polls that table, per internal/notification's package doc.
func main() {
	logger, err := logging.New(getLogLevel())
	if err != nil {
		panic(err)
	}
	defer logger.Sync()

	cfg, err := config.LoadWorker()
	if err != nil {
		logger.Fatal("config load failed", zap.Error(err))
	}

	pool := initDB(logger, cfg.DatabaseURL)
	defer pool.Close()
	query := db.New(pool)

	sender := mailer.NewGmailSender(mailer.GmailSMTPConfig{
		Host:     cfg.SMTPHost,
		Port:     cfg.SMTPPort,
		Username: cfg.SMTPUsername,
		Password: cfg.SMTPPassword,
		From:     cfg.SMTPFrom,
	})

	w := notification.New(query, logger)
	notification.RegisterDefaultHandlers(w, sender)

	// The worker's own Redis client. Its uses (push throttling, cache
	// invalidation) belong to the notification work, which is still to come, so
	// for now it only proves the connection and is held for those.
	if cfg.RedisURL != "" {
		rc, err := redisx.Connect(context.Background(), cfg.RedisURL, redisx.ClientWorker)
		if err != nil {
			logger.Warn("redis unavailable; the worker does not need it yet", zap.Error(err))
		} else {
			defer rc.Close()
			logger.Info("redis connected", zap.String("client", redisx.ClientWorker))
		}
	}

	// Periodic ("cron") tasks run by the worker itself.
	w.Every("expire_invites", 15*time.Minute, func(ctx context.Context) error {
		n, err := query.ExpireInvites(ctx)
		if err == nil && n > 0 {
			logger.Info("expired old invites", zap.Int64("count", n))
		}
		return err
	})

	// SIGTERM is what a Kubernetes/compose pod sends on shutdown/rollout;
	// cancelling ctx lets Run() finish its current batch and return
	// instead of being killed mid-job.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	logger.Info("worker starting", zap.Duration("poll_interval", w.PollInterval))
	if err := w.Run(ctx); err != nil {
		logger.Fatal("worker exited", zap.Error(err))
	}
	logger.Info("worker stopped")
}

func getLogLevel() string {
	if v := os.Getenv("LOG_LEVEL"); v != "" {
		return v
	}
	return "info"
}

func initDB(logger *zap.Logger, databaseURL string) *pgxpool.Pool {
	pool, err := db.Connect(context.Background(), databaseURL)
	if err != nil {
		logger.Fatal("postgres connect failed", zap.Error(err))
	}
	return pool
}
