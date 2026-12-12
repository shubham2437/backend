// Package authkit holds the framework-free pieces of authentication: JWT
// issuing/parsing, OTP code hashing, and random token generation. Nothing
// here touches Postgres or Gin — handlers call into this package, not the
// other way around.
package authkit

import (
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const AccessTokenTTL = 15 * time.Minute

var ErrInvalidToken = errors.New("invalid or expired access token")

type AccessClaims struct {
	UserID       string `json:"uid"`
	TokenVersion int32  `json:"tv"`
	jwt.RegisteredClaims
}

// IssueAccessToken signs a short-lived JWT carrying the user's id and their
// current token_version. Bumping token_version in the DB (password change,
// suspected compromise) instantly invalidates every token signed before the
// bump, without needing a token blocklist. Takes a Clock instead of calling
// time.Now() directly, so tests can assert exact exp/iat values.
func IssueAccessToken(clock Clock, secret, userID string, tokenVersion int32) (string, error) {
	now := clock.Now()
	claims := AccessClaims{
		UserID:       userID,
		TokenVersion: tokenVersion,
		RegisteredClaims: jwt.RegisteredClaims{
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(AccessTokenTTL)),
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString([]byte(secret))
}

// ParseAccessToken validates against clock.Now() rather than the real wall
// clock, so a test can assert "expired" without an actual 15-minute wait.
func ParseAccessToken(clock Clock, secret, tokenString string) (*AccessClaims, error) {
	claims := &AccessClaims{}
	token, err := jwt.ParseWithClaims(tokenString, claims, func(t *jwt.Token) (interface{}, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, ErrInvalidToken
		}
		return []byte(secret), nil
	}, jwt.WithTimeFunc(clock.Now))
	if err != nil || !token.Valid {
		return nil, ErrInvalidToken
	}
	return claims, nil
}
