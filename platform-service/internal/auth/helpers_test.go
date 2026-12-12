package auth

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/localbizconnect/platform-service/internal/platform/config"
	"github.com/localbizconnect/platform-service/internal/platform/testkit"
)

// Aliases keep the table-driven tests reading the way they always have; the
// fake store and the request harness live in platform/testkit, shared with
// the business module's tests.
type fakeStore = testkit.FakeStore

const (
	testJWTSecret = testkit.TestJWTSecret
	testOTPSecret = testkit.TestOTPSecret
	goodPassword  = testkit.GoodPassword
	newPassword   = testkit.NewPassword
)

var (
	errBoom   = errors.New("boom")
	tokenHash = testkit.TokenHash
	expect    = testkit.Expect
)

type envelope = testkit.Envelope

// tc is one table row. setup seeds the store and returns request headers.
type tc struct {
	name    string
	method  string // default POST
	setup   func(t *testing.T, st *fakeStore) map[string]string
	body    any    // string = raw body, anything else is JSON-encoded
	wantErr string // apierror.ErrorRegistry key; "" means success
	status  int    // expected status for success rows (default 200)
	check   func(t *testing.T, st *fakeStore, data json.RawMessage)
}

func newHandler(st *fakeStore) *Handler {
	return &Handler{
		Config: config.Config{JWTSecret: testJWTSecret, OTPSecret: testOTPSecret},
		Query:  st,
		Clock:  st.Clock,
		Google: testkit.FakeVerifier{St: st},
	}
}

func newTestRouter(st *fakeStore) *gin.Engine {
	s := newHandler(st)
	r := gin.New()
	r.POST("/register", s.Register)
	r.POST("/login", s.Login)
	r.POST("/verify-email", s.VerifyEmail)
	r.POST("/resend-verification-email", s.ResendVerificationEmail)
	r.POST("/refresh", s.Refresh)
	r.POST("/logout", s.Logout)
	r.POST("/forgot-password", s.ForgotPassword)
	r.POST("/reset-password", s.ResetPassword)
	r.POST("/change-password", s.RequireAuth(), s.ChangePassword)
	r.POST("/google", s.GoogleLogin)
	return r
}

func runCases(t *testing.T, path string, cases []tc) {
	t.Helper()
	conv := make([]testkit.Case, len(cases))
	for i, c := range cases {
		conv[i] = testkit.Case{Name: c.name, Method: c.method, Setup: c.setup, Body: c.body, WantErr: c.wantErr, Status: c.status, Check: c.check}
	}
	testkit.RunCases(t, path, conv, newTestRouter)
}

func decodeAuth(t *testing.T, data json.RawMessage) AuthResponse {
	t.Helper()
	var a AuthResponse
	if err := json.Unmarshal(data, &a); err != nil {
		t.Fatalf("decode auth response: %v", err)
	}
	return a
}
