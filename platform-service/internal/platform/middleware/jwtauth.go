package middleware

import (
	"context"
	"net/http"
	"strings"

	"github.com/localbizconnect/platform-service/internal/platform/authkit"
)

type userIDKey struct{}

// JWTAuth is the net/http counterpart of the API's RequireAuth for services
// that only *verify* tokens (the API issues them). It checks the signature
// and expiry and puts the user id in the request context.
//
// It cannot check token_version: that lives in the API's database, which this
// service must not read. A revoked-but-unexpired token therefore stays valid
// here until it expires (authkit.AccessTokenTTL, 15 minutes).
//
// Browsers cannot set headers on a WebSocket handshake, so ?access_token= is
// accepted as a fallback when there is no Authorization header.
func JWTAuth(clock authkit.Clock, secret string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := bearerToken(r)
			if token == "" {
				http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
				return
			}
			claims, err := authkit.ParseAccessToken(clock, secret, token)
			if err != nil {
				http.Error(w, `{"error":"invalid token"}`, http.StatusUnauthorized)
				return
			}
			if _, err := authkit.ParseUUID(claims.UserID); err != nil {
				http.Error(w, `{"error":"invalid token"}`, http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userIDKey{}, claims.UserID)))
		})
	}
}

// UserID returns the authenticated user id JWTAuth stored, if any.
func UserID(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(userIDKey{}).(string)
	return id, ok
}

func bearerToken(r *http.Request) string {
	if scheme, tok, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok && strings.EqualFold(scheme, "Bearer") {
		return strings.TrimSpace(tok)
	}
	return r.URL.Query().Get("access_token")
}
