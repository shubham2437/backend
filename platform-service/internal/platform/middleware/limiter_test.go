package middleware

import (
	"testing"
	"time"
)

func TestLimiter_BlocksOverLimitAndResetsAfterWindow(t *testing.T) {
	l := NewLimiter(2, time.Minute)
	now := time.Now()
	l.now = func() time.Time { return now }

	if !l.Allow("k") || !l.Allow("k") {
		t.Fatal("first two hits must be allowed")
	}
	if l.Allow("k") {
		t.Fatal("third hit must be blocked")
	}
	if !l.Allow("other") {
		t.Fatal("other keys are independent")
	}

	now = now.Add(time.Minute)
	if !l.Allow("k") {
		t.Fatal("window expired, hit must be allowed")
	}
}

func TestLimiter_Reset(t *testing.T) {
	l := NewLimiter(1, time.Minute)
	l.Allow("k")
	l.Reset("k")
	if !l.Allow("k") {
		t.Fatal("reset must clear the count")
	}
}
