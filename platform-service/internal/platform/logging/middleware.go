package logging

import (
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/platform/apierror"
)

// Middleware injects a request-scoped child logger (base + request_id)
// into the request context, then emits one access-log line per request —
// level by status (5xx -> Error, 4xx -> Warn, else Info). Register after
// apierror.RequestIDMiddleware() so GetRequestID already has a value.
//
// /healthz and /readyz are skipped: orchestrators poll these every few
// seconds, and logging every hit is pure noise with no debugging value.
func Middleware(base *zap.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.URL.Path == "/healthz" || c.Request.URL.Path == "/readyz" {
			c.Next()
			return
		}

		start := time.Now()
		reqLogger := base.With(zap.String("request_id", apierror.GetRequestID(c)))
		c.Request = c.Request.WithContext(WithLogger(c.Request.Context(), reqLogger))

		c.Next()

		status := c.Writer.Status()
		fields := []zap.Field{
			zap.String("method", c.Request.Method),
			zap.String("path", c.FullPath()),
			zap.Int("status", status),
			zap.Duration("latency", time.Since(start)),
		}
		switch {
		case status >= 500:
			reqLogger.Error("request completed", fields...)
		case status >= 400:
			reqLogger.Warn("request completed", fields...)
		default:
			reqLogger.Info("request completed", fields...)
		}
	}
}
