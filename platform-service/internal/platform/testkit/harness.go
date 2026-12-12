package testkit

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/localbizconnect/platform-service/internal/platform/apierror"
)

// Envelope is the JSON shape every endpoint answers with.
type Envelope struct {
	Status string          `json:"status"`
	Data   json.RawMessage `json:"data"`
	Error  struct {
		External string `json:"external"`
		Code     string `json:"code"`
	} `json:"error"`
}

// Case is one table row. Setup seeds the store and returns request headers.
type Case struct {
	Name    string
	Method  string // default POST
	Setup   func(t *testing.T, st *FakeStore) map[string]string
	Body    any    // string = raw body, anything else is JSON-encoded
	WantErr string // apierror.ErrorRegistry key; "" means success
	Status  int    // expected status for success rows (default 200)
	Check   func(t *testing.T, st *FakeStore, data json.RawMessage)
}

// RunCases runs each case against a fresh FakeStore and the router that
// newRouter builds around it.
func RunCases(t *testing.T, path string, cases []Case, newRouter func(st *FakeStore) *gin.Engine) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	for _, c := range cases {
		c := c
		t.Run(c.Name, func(t *testing.T) {
			st := NewFakeStore()
			var headers map[string]string
			if c.Setup != nil {
				headers = c.Setup(t, st)
			}

			var raw []byte
			if str, ok := c.Body.(string); ok {
				raw = []byte(str)
			} else {
				raw, _ = json.Marshal(c.Body)
			}
			method := c.Method
			if method == "" {
				method = http.MethodPost
			}
			req := httptest.NewRequest(method, path, bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			for k, v := range headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			newRouter(st).ServeHTTP(rec, req)

			var env Envelope
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("response is not JSON: %v\n%s", err, rec.Body.String())
			}

			if c.WantErr != "" {
				def, ok := apierror.ErrorRegistry[c.WantErr]
				if !ok {
					t.Fatalf("unknown error key %q", c.WantErr)
				}
				if rec.Code != def.HTTPStatus || env.Status != "error" || env.Error.Code != def.Code {
					t.Fatalf("want %s (%d %s), got %d status=%q code=%q msg=%q",
						c.WantErr, def.HTTPStatus, def.Code, rec.Code, env.Status, env.Error.Code, env.Error.External)
				}
				if !def.AllowCustom && env.Error.External != def.DefaultMsg {
					t.Fatalf("want message %q, got %q", def.DefaultMsg, env.Error.External)
				}
			} else {
				want := c.Status
				if want == 0 {
					want = http.StatusOK
				}
				if rec.Code != want || env.Status != "success" {
					t.Fatalf("want %d success, got %d status=%q body=%s", want, rec.Code, env.Status, rec.Body.String())
				}
			}

			if c.Check != nil {
				c.Check(t, st, env.Data)
			}
		})
	}
}

// Expect fails the test with the formatted message when ok is false.
func Expect(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}
