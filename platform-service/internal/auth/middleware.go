package auth

import (
	"errors"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/platform/apierror"
	"github.com/localbizconnect/platform-service/internal/platform/authkit"
	"github.com/localbizconnect/platform-service/internal/platform/db"
)

const ctxUserKey = "auth_user"

// RequireAuth validates the Bearer access token and loads the user it
// belongs to. Besides the signature/expiry, it compares the token's
// token_version to the DB, so a password change/reset kills outstanding
// access tokens immediately instead of after their 15 minutes.
func (s *Handler) RequireAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		header := c.GetHeader("Authorization")
		scheme, token, ok := strings.Cut(header, " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(token) == "" {
			apierror.RespondWithAPIError(c, "ErrUnauthorized")
			c.Abort()
			return
		}

		claims, err := authkit.ParseAccessToken(s.Clock, s.Config.JWTSecret, strings.TrimSpace(token))
		if err != nil {
			apierror.RespondWithAPIError(c, "ErrInvalidToken")
			c.Abort()
			return
		}
		raw, err := authkit.ParseUUID(claims.UserID)
		if err != nil {
			apierror.RespondWithAPIError(c, "ErrInvalidToken")
			c.Abort()
			return
		}

		user, err := s.Query.GetUserByID(c.Request.Context(), pgtype.UUID{Bytes: raw, Valid: true})
		if errors.Is(err, pgx.ErrNoRows) {
			apierror.RespondWithAPIError(c, "ErrInvalidToken")
			c.Abort()
			return
		}
		if err != nil {
			s.Log(c).Error("auth: get user by id", zap.Error(err))
			apierror.RespondWithAPIError(c, "ErrInternalError")
			c.Abort()
			return
		}
		if user.TokenVersion != claims.TokenVersion {
			apierror.RespondWithAPIError(c, "ErrSessionRevoked")
			c.Abort()
			return
		}
		if user.Status != "active" {
			apierror.RespondWithAPIError(c, "ErrAccountDisabled")
			c.Abort()
			return
		}

		c.Set(ctxUserKey, user)
		c.Next()
	}
}

// UserFromContext returns the user RequireAuth stored for this request.
func UserFromContext(c *gin.Context) (db.User, bool) {
	v, ok := c.Get(ctxUserKey)
	if !ok {
		return db.User{}, false
	}
	u, ok := v.(db.User)
	return u, ok
}
