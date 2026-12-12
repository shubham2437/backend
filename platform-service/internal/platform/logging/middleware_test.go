package logging

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/localbizconnect/platform-service/internal/platform/apierror"
)

func init() {
	gin.SetMode(gin.TestMode)
}

func newObservedRouter(core zapcore.Core) *gin.Engine {
	base := zap.New(core)
	router := gin.New()
	router.Use(apierror.RequestIDMiddleware())
	router.Use(Middleware(base))
	router.GET("/ping", func(c *gin.Context) {
		// Exercise the same path a real handler takes: pull the
		// request-scoped logger back out of context.
		FromContext(c.Request.Context()).Info("handler reached")
		c.Status(http.StatusOK)
	})
	router.GET("/healthz", func(c *gin.Context) { c.Status(http.StatusOK) })
	return router
}

func TestMiddleware_RequestIDMatchesResponseHeader(t *testing.T) {
	core, logs := observer.New(zapcore.InfoLevel)
	router := newObservedRouter(core)

	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	headerID := rec.Header().Get(apierror.RequestIDHeader)
	if headerID == "" {
		t.Fatal("expected X-Request-ID response header to be set")
	}

	entries := logs.FilterMessage("handler reached").All()
	if len(entries) != 1 {
		t.Fatalf("expected exactly one 'handler reached' log entry, got %d", len(entries))
	}
	gotID, ok := entries[0].ContextMap()["request_id"].(string)
	if !ok || gotID != headerID {
		t.Fatalf("log request_id = %v, want it to match response header %q", entries[0].ContextMap()["request_id"], headerID)
	}
}

func TestMiddleware_AccessLogEmittedForNonHealthRoute(t *testing.T) {
	core, logs := observer.New(zapcore.InfoLevel)
	router := newObservedRouter(core)

	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	router.ServeHTTP(httptest.NewRecorder(), req)

	accessLines := logs.FilterMessage("request completed").All()
	if len(accessLines) != 1 {
		t.Fatalf("expected exactly one access-log line for /ping, got %d", len(accessLines))
	}
}

func TestMiddleware_HealthzProducesNoAccessLog(t *testing.T) {
	core, logs := observer.New(zapcore.InfoLevel)
	router := newObservedRouter(core)

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	router.ServeHTTP(httptest.NewRecorder(), req)

	if logs.Len() != 0 {
		t.Fatalf("expected zero log lines for /healthz, got %d", logs.Len())
	}
}
