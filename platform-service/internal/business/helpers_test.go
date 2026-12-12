package business

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/localbizconnect/platform-service/internal/auth"
	"github.com/localbizconnect/platform-service/internal/platform/config"
	"github.com/localbizconnect/platform-service/internal/platform/testkit"
)

type fakeStore = testkit.FakeStore

const testJWTSecret = testkit.TestJWTSecret

var (
	uniqueViolation = testkit.UniqueViolation
	expect          = testkit.Expect
	errBoom         = errors.New("boom")
)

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

// newTestRouter wires the business endpoints behind the auth module's real
// RequireAuth, the way internal/api does.
func newTestRouter(st *fakeStore) *gin.Engine {
	authn := &auth.Handler{
		Config: config.Config{JWTSecret: testJWTSecret},
		Query:  st,
		Clock:  st.Clock,
	}
	s := &Handler{Query: st}
	r := gin.New()
	r.GET("/me", authn.RequireAuth(), s.GetMe)
	r.POST("/business", authn.RequireAuth(), s.RegisterBusiness)
	r.GET("/business", authn.RequireAuth(), s.GetBusiness)
	r.PUT("/business", authn.RequireAuth(), s.UpdateBusiness)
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
