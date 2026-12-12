// Package auth owns identity: registration, login, email OTP, sessions,
// Google sign-in, password flows, and the RequireAuth middleware other
// modules use to find the signed-in user. It owns the users, otp_codes,
// user_sessions and oauth_accounts tables.
//
// Persistence goes through the sqlc-generated db.Store (platform/db), which
// is this service's repository layer; background email is never sent from
// here — handlers only enqueue jobs for the notification module's worker.
package auth

import (
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/auth/googleauth"
	"github.com/localbizconnect/platform-service/internal/platform/authkit"
	"github.com/localbizconnect/platform-service/internal/platform/config"
	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/logging"
)

// Handler carries every dependency the auth endpoints need. cmd/api/main.go
// builds exactly one; handlers pick out the fields they use.
type Handler struct {
	Config config.Config
	// Query is the db.Store *interface* (sqlc Querier + transactions), not
	// the concrete *db.SQLStore, so a unit test can hand handlers a fake.
	Query db.Store
	// Clock is injected so expiry/rate-limit logic is testable without
	// sleeping. Production wiring uses authkit.RealClock{}.
	Clock authkit.Clock
	// Google verifies Google Sign-In ID tokens (a fake in tests).
	Google googleauth.Verifier
	// Logger is the base logger; nil in tests that build a bare &Handler{}.
	Logger *zap.Logger
}

// Log returns the request-scoped logger when logging.Middleware attached
// one, else the base logger, else a no-op — never nil.
func (s *Handler) Log(c *gin.Context) *zap.Logger { return logging.ForRequest(c, s.Logger) }
