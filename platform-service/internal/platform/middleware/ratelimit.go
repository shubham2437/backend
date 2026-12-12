// Package middleware holds Gin middleware shared across routes.
package middleware

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/localbizconnect/platform-service/internal/platform/apierror"
)

// RateLimitByIP rejects a request with 429 once its client IP exceeds the
// limiter's allowance.
func RateLimitByIP(l RateLimiter) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !l.Allow(c.ClientIP()) {
			apierror.RespondWithAPIError(c, "ErrRateLimited")
			c.Abort()
			return
		}
		c.Next()
	}
}

const maxRateLimitBody = 1 << 20

// RateLimitByEmail throttles per account email (any IP), read from the JSON
// body's "email" field; the body is restored for the handler. A successful
// response (status < 400) clears the count, so it works as a failed-attempt
// lockout. Requests without a readable email are passed through: the handler
// rejects them with a 400 before doing any password work, and the IP limiter
// still applies.
func RateLimitByEmail(l RateLimiter) gin.HandlerFunc {
	return func(c *gin.Context) {
		body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxRateLimitBody))
		if err != nil {
			apierror.RespondWithAPIError(c, "ErrInvalidInput")
			c.Abort()
			return
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(body))

		var req struct {
			Email string `json:"email"`
		}
		_ = json.Unmarshal(body, &req)
		key := strings.ToLower(strings.TrimSpace(req.Email))
		if key == "" {
			c.Next()
			return
		}

		if !l.Allow(key) {
			apierror.RespondWithAPIError(c, "ErrRateLimited", "too many login attempts, try again later")
			c.Abort()
			return
		}
		c.Next()
		if c.Writer.Status() < http.StatusBadRequest {
			l.Reset(key)
		}
	}
}
