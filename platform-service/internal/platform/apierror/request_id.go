package apierror

import (
	"context"
	"unicode"

	"github.com/gin-gonic/gin"

	"github.com/localbizconnect/platform-service/internal/platform/authkit"
)

const RequestIDHeader = "X-Request-ID"

// requestIDKey is used both as the Gin context key (c.Set/c.Get) and the
// context.Context key (context.WithValue) — a single constant so the two
// never drift apart.
const requestIDKey = "request_id"

// requestIDCtxKey is a distinct unexported type for the context.Context
// value, per Go's "don't use a plain string as a context key" convention
// (avoids collisions with another package's context.WithValue(ctx, "request_id", ...)).
type requestIDCtxKey struct{}

// RequestIDMiddleware assigns every request an ID (reusing an inbound
// X-Request-ID if it looks reasonable), stores it in both the Gin context
// and the underlying http.Request's context.Context (so code holding only
// ctx, not *gin.Context, can still read it), and echoes it back as a
// response header. Register this first, before any route group, so every
// response — success or error — has one.
func RequestIDMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.GetHeader(RequestIDHeader)
		if id == "" || !isAcceptableRequestID(id) {
			id = newRequestID()
		}

		c.Set(requestIDKey, id)
		ctx := context.WithValue(c.Request.Context(), requestIDCtxKey{}, id)
		c.Request = c.Request.WithContext(ctx)
		c.Header(RequestIDHeader, id)
		c.Next()
	}
}

func newRequestID() string {
	bytes, err := authkit.NewUUID()
	if err != nil {
		// crypto/rand failing is a fatal platform problem, not a
		// request-ID-specific one; fall back to a fixed placeholder rather
		// than 500ing every request over a tracing header.
		return "unavailable"
	}
	return authkit.FormatUUID(bytes)
}

// GetRequestID reads the request ID set by RequestIDMiddleware, or "" if
// the middleware hasn't run (e.g. a unit test constructing its own
// gin.Context directly without it).
func GetRequestID(c *gin.Context) string {
	if v, ok := c.Get(requestIDKey); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// GetRequestIDFromContext is GetRequestID's counterpart for code that only
// has a context.Context (e.g. a function called from a handler that took
// c.Request.Context() rather than *gin.Context).
func GetRequestIDFromContext(ctx context.Context) string {
	if s, ok := ctx.Value(requestIDCtxKey{}).(string); ok {
		return s
	}
	return ""
}

// isAcceptableRequestID rejects control characters and absurd lengths (a
// header-injection/log-injection defense) but otherwise accepts any
// reasonable inbound ID shape — not just a UUID — so a future upstream
// proxy using a different ID convention still gets its ID propagated
// end-to-end instead of silently replaced.
func isAcceptableRequestID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for _, r := range id {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
