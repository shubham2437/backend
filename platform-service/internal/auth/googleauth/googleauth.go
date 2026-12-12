// Package googleauth verifies Google Sign-In ID tokens: RS256 signature
// against Google's published keys, issuer, audience (our OAuth client ids),
// expiry and the claims we depend on. Nothing here touches Postgres or Gin.
package googleauth

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/localbizconnect/platform-service/internal/platform/authkit"
)

const (
	// DefaultCertsURL is Google's JWKS endpoint for ID-token signing keys.
	DefaultCertsURL = "https://www.googleapis.com/oauth2/v3/certs"

	defaultKeyTTL = time.Hour
	maxCertsBody  = 1 << 20
)

// ErrInvalidToken means the token itself is bad (forged, expired, wrong
// audience, ...): answer 401. Any other error is infrastructure (Google
// unreachable) and should be a 5xx.
var ErrInvalidToken = errors.New("invalid google id token")

// Claims is the verified subset of an ID token the service uses.
type Claims struct {
	Subject       string // Google's stable account id ("sub")
	Email         string // lower-cased
	EmailVerified bool
	Name          string
	Picture       string
}

// Verifier is what handlers depend on, so tests can fake it.
type Verifier interface {
	Verify(ctx context.Context, idToken string) (Claims, error)
}

type verifier struct {
	audiences map[string]struct{}
	clock     authkit.Clock
	certsURL  string
	client    *http.Client

	mu      sync.Mutex
	keys    map[string]*rsa.PublicKey
	expires time.Time
}

// New returns a Verifier that accepts tokens issued to any of clientIDs (one
// per platform: web, iOS, Android). With no client ids it rejects everything.
func New(clientIDs []string, clock authkit.Clock) Verifier {
	return NewWithCertsURL(clientIDs, clock, DefaultCertsURL, &http.Client{Timeout: 10 * time.Second})
}

// NewWithCertsURL is New with an injectable key endpoint/client (tests).
func NewWithCertsURL(clientIDs []string, clock authkit.Clock, certsURL string, client *http.Client) Verifier {
	aud := make(map[string]struct{}, len(clientIDs))
	for _, id := range clientIDs {
		if id = strings.TrimSpace(id); id != "" {
			aud[id] = struct{}{}
		}
	}
	return &verifier{audiences: aud, clock: clock, certsURL: certsURL, client: client}
}

type idClaims struct {
	Email         string `json:"email"`
	EmailVerified any    `json:"email_verified"` // bool, or "true" in some tokens
	Name          string `json:"name"`
	Picture       string `json:"picture"`
	jwt.RegisteredClaims
}

func (v *verifier) Verify(ctx context.Context, idToken string) (Claims, error) {
	if len(v.audiences) == 0 || idToken == "" {
		return Claims{}, ErrInvalidToken
	}

	var keyErr error
	claims := &idClaims{}
	_, err := jwt.ParseWithClaims(idToken, claims, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		key, err := v.key(ctx, kid)
		if err != nil {
			keyErr = err
			return nil, err
		}
		return key, nil
	},
		jwt.WithValidMethods([]string{"RS256"}),
		jwt.WithTimeFunc(v.clock.Now),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
	)
	if keyErr != nil && !errors.Is(keyErr, errUnknownKey) {
		return Claims{}, keyErr // Google unreachable etc.: not the caller's fault
	}
	if err != nil {
		return Claims{}, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}

	if claims.Issuer != "https://accounts.google.com" && claims.Issuer != "accounts.google.com" {
		return Claims{}, fmt.Errorf("%w: issuer %q", ErrInvalidToken, claims.Issuer)
	}
	audOK := false
	for _, a := range claims.Audience {
		if _, ok := v.audiences[a]; ok {
			audOK = true
			break
		}
	}
	if !audOK {
		return Claims{}, fmt.Errorf("%w: audience not allowed", ErrInvalidToken)
	}
	if claims.Subject == "" || claims.Email == "" {
		return Claims{}, fmt.Errorf("%w: missing sub or email", ErrInvalidToken)
	}

	return Claims{
		Subject:       claims.Subject,
		Email:         strings.ToLower(strings.TrimSpace(claims.Email)),
		EmailVerified: claims.EmailVerified == true || claims.EmailVerified == "true",
		Name:          claims.Name,
		Picture:       claims.Picture,
	}, nil
}

var errUnknownKey = errors.New("unknown signing key id")

// key returns the public key for kid, refreshing Google's key set when the
// cache is stale or doesn't contain kid (Google rotates keys).
func (v *verifier) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()

	now := v.clock.Now()
	if k, ok := v.keys[kid]; ok && now.Before(v.expires) {
		return k, nil
	}
	if err := v.refresh(ctx, now); err != nil {
		return nil, err
	}
	if k, ok := v.keys[kid]; ok {
		return k, nil
	}
	return nil, errUnknownKey
}

func (v *verifier) refresh(ctx context.Context, now time.Time) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.certsURL, nil)
	if err != nil {
		return err
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return fmt.Errorf("googleauth: fetch keys: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("googleauth: fetch keys: status %d", resp.StatusCode)
	}

	var set struct {
		Keys []struct {
			Kid string `json:"kid"`
			Kty string `json:"kty"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxCertsBody)).Decode(&set); err != nil {
		return fmt.Errorf("googleauth: decode keys: %w", err)
	}

	keys := make(map[string]*rsa.PublicKey, len(set.Keys))
	for _, k := range set.Keys {
		if k.Kty != "RSA" {
			continue
		}
		n, err1 := base64.RawURLEncoding.DecodeString(k.N)
		e, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if err1 != nil || err2 != nil {
			continue
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	if len(keys) == 0 {
		return errors.New("googleauth: no usable keys in response")
	}

	ttl := defaultKeyTTL
	if cc := resp.Header.Get("Cache-Control"); cc != "" {
		for _, part := range strings.Split(cc, ",") {
			if s, ok := strings.CutPrefix(strings.TrimSpace(part), "max-age="); ok {
				var secs int
				if _, err := fmt.Sscanf(s, "%d", &secs); err == nil && secs > 0 {
					ttl = time.Duration(secs) * time.Second
				}
			}
		}
	}
	v.keys, v.expires = keys, now.Add(ttl)
	return nil
}
