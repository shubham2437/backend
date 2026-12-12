package logging

import (
	"context"
	"testing"

	"go.uber.org/zap"
)

func TestFromContext_NilSafeWhenUnset(t *testing.T) {
	lg := FromContext(context.Background())
	if lg == nil {
		t.Fatal("FromContext returned nil on a context with no logger set")
	}
	// Must not panic — proves it's safe for a handler test that never
	// wired a logger (see internal/server/otp_refresh_test.go).
	lg.Info("no-op logger should not panic")
}

func TestWithLogger_RoundTrips(t *testing.T) {
	want := zap.NewNop()
	ctx := WithLogger(context.Background(), want)
	if got := FromContext(ctx); got != want {
		t.Fatal("FromContext did not return the logger set by WithLogger")
	}
}
