package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestRateLimitByIP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(RateLimitByIP(NewLimiter(2, time.Minute)))
	r.POST("/", func(c *gin.Context) { c.Status(http.StatusOK) })

	codes := []int{}
	for i := 0; i < 3; i++ {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.RemoteAddr = "1.2.3.4:5555"
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		codes = append(codes, rec.Code)
	}
	if codes[0] != 200 || codes[1] != 200 || codes[2] != http.StatusTooManyRequests {
		t.Fatalf("got %v, want [200 200 429]", codes)
	}
}

func TestRateLimitByEmail_LocksAfterFailuresAndResetsOnSuccess(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(RateLimitByEmail(NewLimiter(2, time.Minute)))
	r.POST("/", func(c *gin.Context) {
		var b struct{ Email, Password string }
		_ = c.ShouldBindJSON(&b) // proves the body was restored
		if b.Password == "ok" {
			c.Status(http.StatusOK)
			return
		}
		c.Status(http.StatusUnauthorized)
	})
	do := func(email, pw string) int {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"email":"`+email+`","password":"`+pw+`"}`))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec.Code
	}

	if do("A@x.com", "bad") != 401 || do("a@x.com", "ok") != 200 { // success resets
		t.Fatal("first two attempts must reach the handler")
	}
	if do("a@x.com", "bad") != 401 || do("a@x.com", "bad") != 401 {
		t.Fatal("count must have been reset by the success")
	}
	if got := do(" A@X.com ", "bad"); got != http.StatusTooManyRequests {
		t.Fatalf("third failure for same email = %d, want 429", got)
	}
	if do("other@x.com", "bad") != 401 {
		t.Fatal("other emails are unaffected")
	}
}
