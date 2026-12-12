package googleauth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/localbizconnect/platform-service/internal/platform/authkit"
)

const testAud = "web-client-id.apps.googleusercontent.com"

var now = time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)

func newKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// certsServer serves a JWKS containing the given keys (kid -> key) and counts hits.
func certsServer(t *testing.T, keys map[string]*rsa.PrivateKey, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var list []map[string]string
		for kid, k := range keys {
			list = append(list, map[string]string{
				"kid": kid, "kty": "RSA",
				"n": base64.RawURLEncoding.EncodeToString(k.N.Bytes()),
				"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(k.E)).Bytes()),
			})
		}
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": list})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func sign(t *testing.T, key *rsa.PrivateKey, kid string, claims jwt.MapClaims) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	tok.Header["kid"] = kid
	s, err := tok.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func goodClaims() jwt.MapClaims {
	return jwt.MapClaims{
		"iss": "https://accounts.google.com", "aud": testAud, "sub": "1234567890",
		"email": "User@Example.com", "email_verified": true, "name": "Test User",
		"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(time.Hour).Unix(),
	}
}

func TestVerify(t *testing.T) {
	key := newKey(t)
	other := newKey(t)

	with := func(mod func(jwt.MapClaims)) jwt.MapClaims {
		c := goodClaims()
		mod(c)
		return c
	}

	cases := []struct {
		name    string
		token   func() string
		wantErr bool
		check   func(t *testing.T, c Claims)
	}{
		{
			name:  "valid token",
			token: func() string { return sign(t, key, "k1", goodClaims()) },
			check: func(t *testing.T, c Claims) {
				if c.Subject != "1234567890" || c.Email != "user@example.com" || !c.EmailVerified || c.Name != "Test User" {
					t.Fatalf("unexpected claims %+v", c)
				}
			},
		},
		{
			name: "issuer without scheme is accepted",
			token: func() string {
				return sign(t, key, "k1", with(func(c jwt.MapClaims) { c["iss"] = "accounts.google.com" }))
			},
		},
		{
			name:  "email_verified as string true",
			token: func() string { return sign(t, key, "k1", with(func(c jwt.MapClaims) { c["email_verified"] = "true" })) },
			check: func(t *testing.T, c Claims) {
				if !c.EmailVerified {
					t.Fatal("string \"true\" should count as verified")
				}
			},
		},
		{
			name:  "unverified email is reported, not rejected",
			token: func() string { return sign(t, key, "k1", with(func(c jwt.MapClaims) { c["email_verified"] = false })) },
			check: func(t *testing.T, c Claims) {
				if c.EmailVerified {
					t.Fatal("should not be verified")
				}
			},
		},
		{name: "empty token", token: func() string { return "" }, wantErr: true},
		{name: "garbage", token: func() string { return "not.a.jwt" }, wantErr: true},
		{name: "signed by an unknown key", token: func() string { return sign(t, other, "k1", goodClaims()) }, wantErr: true},
		{name: "unknown kid", token: func() string { return sign(t, key, "nope", goodClaims()) }, wantErr: true},
		{name: "expired", token: func() string {
			return sign(t, key, "k1", with(func(c jwt.MapClaims) { c["exp"] = now.Add(-time.Minute).Unix() }))
		}, wantErr: true},
		{name: "no exp", token: func() string { return sign(t, key, "k1", with(func(c jwt.MapClaims) { delete(c, "exp") })) }, wantErr: true},
		{name: "wrong audience", token: func() string { return sign(t, key, "k1", with(func(c jwt.MapClaims) { c["aud"] = "someone-else" })) }, wantErr: true},
		{name: "wrong issuer", token: func() string {
			return sign(t, key, "k1", with(func(c jwt.MapClaims) { c["iss"] = "https://evil.example" }))
		}, wantErr: true},
		{name: "missing sub", token: func() string { return sign(t, key, "k1", with(func(c jwt.MapClaims) { delete(c, "sub") })) }, wantErr: true},
		{name: "missing email", token: func() string { return sign(t, key, "k1", with(func(c jwt.MapClaims) { delete(c, "email") })) }, wantErr: true},
		{
			name: "alg none is refused",
			token: func() string {
				s, _ := jwt.NewWithClaims(jwt.SigningMethodNone, goodClaims()).SignedString(jwt.UnsafeAllowNoneSignatureType)
				return s
			},
			wantErr: true,
		},
	}

	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := certsServer(t, map[string]*rsa.PrivateKey{"k1": key}, &hits)
			v := NewWithCertsURL([]string{testAud}, authkit.FixedClock{T: now}, srv.URL, srv.Client())

			got, err := v.Verify(context.Background(), c.token())
			if c.wantErr {
				if !errors.Is(err, ErrInvalidToken) {
					t.Fatalf("want ErrInvalidToken, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if c.check != nil {
				c.check(t, got)
			}
		})
	}
}

func TestVerify_NoConfiguredAudiencesRejectsEverything(t *testing.T) {
	key := newKey(t)
	var hits atomic.Int32
	srv := certsServer(t, map[string]*rsa.PrivateKey{"k1": key}, &hits)
	v := NewWithCertsURL(nil, authkit.FixedClock{T: now}, srv.URL, srv.Client())
	if _, err := v.Verify(context.Background(), sign(t, key, "k1", goodClaims())); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("want ErrInvalidToken, got %v", err)
	}
}

func TestVerify_KeysAreCachedAndRefreshedOnRotation(t *testing.T) {
	k1, k2 := newKey(t), newKey(t)
	var hits atomic.Int32
	keys := map[string]*rsa.PrivateKey{"k1": k1}
	srv := certsServer(t, keys, &hits)
	v := NewWithCertsURL([]string{testAud}, authkit.FixedClock{T: now}, srv.URL, srv.Client())

	for i := 0; i < 3; i++ {
		if _, err := v.Verify(context.Background(), sign(t, k1, "k1", goodClaims())); err != nil {
			t.Fatal(err)
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("keys fetched %d times, want 1 (cached)", hits.Load())
	}

	keys["k2"] = k2 // Google rotates: a token with an unseen kid triggers one refetch
	if _, err := v.Verify(context.Background(), sign(t, k2, "k2", goodClaims())); err != nil {
		t.Fatalf("rotated key not picked up: %v", err)
	}
	if hits.Load() != 2 {
		t.Fatalf("keys fetched %d times, want 2", hits.Load())
	}
}

func TestVerify_GoogleUnreachableIsNotAnInvalidToken(t *testing.T) {
	key := newKey(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	v := NewWithCertsURL([]string{testAud}, authkit.FixedClock{T: now}, srv.URL, srv.Client())

	_, err := v.Verify(context.Background(), sign(t, key, "k1", goodClaims()))
	if err == nil || errors.Is(err, ErrInvalidToken) {
		t.Fatalf("want an infrastructure error, got %v", err)
	}
}
