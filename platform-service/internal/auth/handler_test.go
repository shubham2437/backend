package auth

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/localbizconnect/platform-service/internal/platform/logging"
)

func TestHandlerLog_PrefersRequestScopedLoggerOverBaseLogger(t *testing.T) {
	gin.SetMode(gin.TestMode)

	reqCore, reqLogs := observer.New(zap.InfoLevel)
	reqLogger := zap.New(reqCore)
	baseCore, baseLogs := observer.New(zap.InfoLevel)

	s := &Handler{Logger: zap.New(baseCore)}

	req := httptest.NewRequest("GET", "/", nil)
	req = req.WithContext(logging.WithLogger(req.Context(), reqLogger))
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req

	s.Log(c).Info("hello")

	if reqLogs.Len() != 1 {
		t.Fatalf("expected the request-scoped logger to receive the line, got %d entries", reqLogs.Len())
	}
	if baseLogs.Len() != 0 {
		t.Fatalf("expected the base logger NOT to receive the line, got %d entries", baseLogs.Len())
	}
}

func TestHandlerLog_FallsBackToBaseLoggerWhenContextUnset(t *testing.T) {
	gin.SetMode(gin.TestMode)

	baseCore, baseLogs := observer.New(zap.InfoLevel)
	s := &Handler{Logger: zap.New(baseCore)}

	req := httptest.NewRequest("GET", "/", nil) // no logging.WithLogger ever called
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req

	s.Log(c).Info("hello")

	if baseLogs.Len() != 1 {
		t.Fatalf("expected the base logger to receive the line, got %d entries", baseLogs.Len())
	}
}

func TestHandlerLog_NeverNilWhenNeitherIsSet(t *testing.T) {
	gin.SetMode(gin.TestMode)

	s := &Handler{} // the shape every existing handler unit test already builds

	req := httptest.NewRequest("GET", "/", nil)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req

	// Must not panic.
	s.Log(c).Info("hello")
}
