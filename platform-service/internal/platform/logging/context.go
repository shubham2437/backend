package logging

import (
	"context"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

type loggerKey struct{}

// WithLogger returns a copy of ctx carrying lg as the request-scoped logger.
func WithLogger(ctx context.Context, lg *zap.Logger) context.Context {
	return context.WithValue(ctx, loggerKey{}, lg)
}

// Lookup reads the logger set by WithLogger, reporting whether one was
// actually set — unlike FromContext, it lets a caller distinguish "never
// went through Middleware" from "explicitly got a logger" (see
// server.Server.Log, which falls back to its own base Logger field in that
// first case rather than silently going quiet).
func Lookup(ctx context.Context) (*zap.Logger, bool) {
	lg, ok := ctx.Value(loggerKey{}).(*zap.Logger)
	return lg, ok
}

// FromContext reads the logger set by WithLogger. It never returns nil —
// code that never went through Middleware (e.g. a handler unit test
// calling s.SendOTP directly, see internal/server/otp_refresh_test.go) gets
// a no-op logger instead of a nil-pointer panic.
func FromContext(ctx context.Context) *zap.Logger {
	if lg, ok := Lookup(ctx); ok {
		return lg
	}
	return zap.NewNop()
}

// ForRequest returns the logger a handler should use for this request: the
// request-scoped one Middleware attached (carries request_id) when present,
// else base, else a no-op logger — never nil, so a handler unit test that
// builds a bare handler never needs to wire one up.
//
// It reads via c.Request.Context(), never c directly: *gin.Context only
// delegates Value() to the request context when the engine sets
// ContextWithFallback, which this service's router does not.
func ForRequest(c *gin.Context, base *zap.Logger) *zap.Logger {
	if lg, ok := Lookup(c.Request.Context()); ok {
		return lg
	}
	if base != nil {
		return base
	}
	return zap.NewNop()
}
