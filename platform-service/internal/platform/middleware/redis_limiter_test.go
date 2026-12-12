package middleware

import (
	"fmt"
	"testing"
	"time"

	"github.com/localbizconnect/platform-service/internal/platform/redistest"
)

func uniqueName(t *testing.T) string { return fmt.Sprintf("%s-%d", t.Name(), time.Now().UnixNano()) }

// Two API replicas share one count: the limit is the limit, not limit x replicas.
func TestRedisLimiterIsSharedAcrossReplicas(t *testing.T) {
	client, _ := redistest.New(t)
	name := uniqueName(t)
	replicaA := NewRedisLimiter(client, name, 3, time.Minute)
	replicaB := NewRedisLimiter(client, name, 3, time.Minute)

	allowed := 0
	for i := 0; i < 6; i++ {
		l := replicaA
		if i%2 == 1 {
			l = replicaB
		}
		if l.Allow("1.2.3.4") {
			allowed++
		}
	}
	if allowed != 3 {
		t.Fatalf("%d of 6 hits allowed across two replicas, want exactly 3", allowed)
	}
	if !replicaA.Allow("5.6.7.8") {
		t.Fatal("another key has its own allowance")
	}
}

func TestRedisLimiterResetAndWindow(t *testing.T) {
	client, mr := redistest.New(t)
	l := NewRedisLimiter(client, uniqueName(t), 2, time.Minute)

	l.Allow("a@x.com")
	l.Allow("a@x.com")
	if l.Allow("a@x.com") {
		t.Fatal("third hit must be refused")
	}
	l.Reset("a@x.com") // a successful login clears the failures
	if !l.Allow("a@x.com") {
		t.Fatal("after Reset the key is fresh")
	}
	if mr != nil {
		l.Allow("a@x.com")
		if l.Allow("a@x.com") {
			t.Fatal("limit reached again")
		}
		mr.FastForward(61 * time.Second)
		if !l.Allow("a@x.com") {
			t.Fatal("a new window starts after the period")
		}
	}
}

// With Redis down it neither locks everyone out nor lets everyone through: it
// falls back to the per-process limiter.
func TestRedisLimiterFallsBackWhenRedisIsDown(t *testing.T) {
	client, mr := redistest.New(t)
	if mr == nil {
		t.Skip("needs miniredis to shut the server down")
	}
	l := NewRedisLimiter(client, uniqueName(t), 2, time.Minute)
	mr.Close()
	if !l.Allow("k") || !l.Allow("k") {
		t.Fatal("the first two hits are within the limit even with Redis down")
	}
	if l.Allow("k") {
		t.Fatal("the fallback limiter must still enforce the limit")
	}
}

var _ RateLimiter = (*Limiter)(nil)
var _ RateLimiter = (*RedisLimiter)(nil)
