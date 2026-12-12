package cache

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/localbizconnect/platform-service/internal/platform/redistest"
)

type item struct {
	Name string `json:"name"`
	N    int    `json:"n"`
}

func TestRememberLoadsOnceThenHits(t *testing.T) {
	client, _ := redistest.New(t)
	c := NewRedis(client)
	ctx := context.Background()
	key := fmt.Sprintf("test:%d", time.Now().UnixNano())

	loads := 0
	load := func() (item, error) { loads++; return item{Name: "sugar", N: 3}, nil }

	for i := 0; i < 3; i++ {
		got, err := Remember(ctx, c, key, time.Minute, load)
		if err != nil || got != (item{Name: "sugar", N: 3}) {
			t.Fatalf("call %d: %+v %v", i, got, err)
		}
	}
	if loads != 1 {
		t.Fatalf("loaded %d times, want 1 (the rest must be cache hits)", loads)
	}

	c.Delete(ctx, key)
	if _, err := Remember(ctx, c, key, time.Minute, load); err != nil || loads != 2 {
		t.Fatalf("after Delete the next call must reload: loads=%d err=%v", loads, err)
	}
}

func TestRememberDoesNotCacheErrors(t *testing.T) {
	client, _ := redistest.New(t)
	c := NewRedis(client)
	ctx := context.Background()
	key := fmt.Sprintf("test:err:%d", time.Now().UnixNano())

	boom := errors.New("db down")
	if _, err := Remember(ctx, c, key, time.Minute, func() (item, error) { return item{}, boom }); !errors.Is(err, boom) {
		t.Fatalf("want the loader's error, got %v", err)
	}
	got, err := Remember(ctx, c, key, time.Minute, func() (item, error) { return item{Name: "ok"}, nil })
	if err != nil || got.Name != "ok" {
		t.Fatalf("a failed load must not poison the key: %+v %v", got, err)
	}
}

func TestExpires(t *testing.T) {
	client, mr := redistest.New(t)
	if mr == nil {
		t.Skip("needs miniredis to fast-forward time")
	}
	c := NewRedis(client)
	ctx := context.Background()
	c.Set(ctx, "k", []byte("v"), 10*time.Second)
	if _, ok := c.Get(ctx, "k"); !ok {
		t.Fatal("want a hit")
	}
	mr.FastForward(11 * time.Second)
	if _, ok := c.Get(ctx, "k"); ok {
		t.Fatal("want a miss after the TTL")
	}
}

// Redis being down is never an error for the caller: it just loads.
func TestRedisDownFallsThrough(t *testing.T) {
	client, mr := redistest.New(t)
	if mr == nil {
		t.Skip("needs miniredis to shut the server down")
	}
	c := NewRedis(client)
	mr.Close()
	got, err := Remember(context.Background(), c, "k", time.Minute, func() (item, error) { return item{Name: "from db"}, nil })
	if err != nil || got.Name != "from db" {
		t.Fatalf("with Redis down: %+v %v", got, err)
	}
}

func TestNopAndNilNeverCache(t *testing.T) {
	loads := 0
	load := func() (item, error) { loads++; return item{}, nil }
	for _, c := range []Cache{Nop{}, nil} {
		for i := 0; i < 2; i++ {
			if _, err := Remember(context.Background(), c, "k", time.Minute, load); err != nil {
				t.Fatal(err)
			}
		}
	}
	if loads != 4 {
		t.Fatalf("loads = %d, want 4", loads)
	}
}

func TestJitterStaysWithinTenPercent(t *testing.T) {
	const ttl = 10 * time.Minute
	lo, hi := time.Duration(float64(ttl)*0.9), time.Duration(float64(ttl)*1.1)
	var min, max time.Duration = ttl, ttl
	for i := 0; i < 2000; i++ {
		d := Jitter(ttl)
		if d < lo || d > hi {
			t.Fatalf("Jitter(%v) = %v, outside [%v, %v]", ttl, d, lo, hi)
		}
		if d < min {
			min = d
		}
		if d > max {
			max = d
		}
	}
	if max-min < ttl/20 {
		t.Fatalf("jitter barely varies (%v..%v): keys written together would still expire together", min, max)
	}
}

// Every key a Set writes carries a TTL near the one asked for: that is what makes
// volatile-lru eviction safe, and jitter keeps a batch from expiring together.
func TestSetWritesAJitteredTTL(t *testing.T) {
	client, mr := redistest.New(t)
	if mr == nil {
		t.Skip("reads the TTL back from miniredis")
	}
	c := NewRedis(client)
	for i := 0; i < 50; i++ {
		c.Set(context.Background(), fmt.Sprintf("k%d", i), []byte("v"), 10*time.Minute)
	}
	distinct := map[time.Duration]bool{}
	for i := 0; i < 50; i++ {
		ttl := mr.TTL("cache:" + fmt.Sprintf("k%d", i))
		if ttl < 9*time.Minute || ttl > 11*time.Minute {
			t.Fatalf("k%d TTL = %v, want 10m +-10%%", i, ttl)
		}
		distinct[ttl.Round(time.Second)] = true
	}
	if len(distinct) < 10 {
		t.Fatalf("only %d distinct TTLs across 50 keys: no real jitter", len(distinct))
	}
}

func TestVersionCounter(t *testing.T) {
	client, _ := redistest.New(t)
	c := NewRedis(client)
	ctx := context.Background()
	key := fmt.Sprintf("test:ver:%d", time.Now().UnixNano())

	v1 := c.Version(ctx, key)
	if v1 <= time.Now().Add(-time.Minute).UnixMilli() {
		t.Fatalf("a new counter starts at the current time in ms, got %d", v1)
	}
	if v := c.Version(ctx, key); v != v1 {
		t.Fatalf("reading must not change it: %d then %d", v1, v)
	}
	c.Bump(ctx, key)
	v2 := c.Version(ctx, key)
	if v2 != v1+1 {
		t.Fatalf("Bump = +1: %d -> %d", v1, v2)
	}
	c.Bump(ctx, key)
	if v := c.Version(ctx, key); v != v2+1 {
		t.Fatalf("second bump: %d -> %d", v2, v)
	}

	// A counter that vanished (evicted) restarts AHEAD of any number it had, so a
	// page cached under an older number can never be mistaken for a current one.
	c.Delete(ctx, key)
	if v := c.Version(ctx, key); v < v2 {
		t.Fatalf("recreated counter %d is behind its old value %d", v, v2)
	}
	c.Delete(ctx, key)
	c.Bump(ctx, key) // bumping a missing counter also lands ahead
	if v := c.Version(ctx, key); v < v2 {
		t.Fatalf("bump of a missing counter %d is behind %d", v, v2)
	}
}

func TestGetMany(t *testing.T) {
	client, _ := redistest.New(t)
	c := NewRedis(client)
	ctx := context.Background()
	p := fmt.Sprintf("test:many:%d:", time.Now().UnixNano())
	c.Set(ctx, p+"a", []byte("1"), time.Minute)
	c.Set(ctx, p+"c", []byte("3"), time.Minute)
	got := c.GetMany(ctx, []string{p + "a", p + "b", p + "c"})
	if len(got) != 2 || string(got[p+"a"]) != "1" || string(got[p+"c"]) != "3" {
		t.Fatalf("GetMany = %v", got)
	}
	if got := c.GetMany(ctx, nil); len(got) != 0 {
		t.Fatalf("no keys: %v", got)
	}
}

// Concurrent misses of one key share a single load.
func TestConcurrentMissesShareOneLoad(t *testing.T) {
	client, _ := redistest.New(t)
	c := NewRedis(client)
	key := fmt.Sprintf("test:flight:%d", time.Now().UnixNano())
	var loads atomic.Int32
	release := make(chan struct{})

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := Remember(context.Background(), c, key, time.Minute, func() (item, error) {
				loads.Add(1)
				<-release // hold the load open so the others pile up behind it
				return item{Name: "shared"}, nil
			})
			if err != nil || got.Name != "shared" {
				t.Errorf("got %+v %v", got, err)
			}
		}()
	}
	time.Sleep(150 * time.Millisecond)
	close(release)
	wg.Wait()
	if n := loads.Load(); n != 1 {
		t.Fatalf("loader ran %d times for 20 concurrent misses, want 1", n)
	}
}

// With Redis down, one failure opens the breaker and every later call is an
// instant miss: a request makes a dozen cache calls and must not pay a timeout for each.
func TestBreakerKeepsRequestsFastWhenRedisIsDown(t *testing.T) {
	client, mr := redistest.New(t)
	if mr == nil {
		t.Skip("needs miniredis to shut the server down")
	}
	c := NewRedis(client)
	c.downFor = 150 * time.Millisecond
	ctx := context.Background()
	c.Set(ctx, "k", []byte("v"), time.Minute)
	if _, ok := c.Get(ctx, "k"); !ok {
		t.Fatal("want a hit while Redis is up")
	}

	mr.Close()
	c.Get(ctx, "k") // the one call that finds out
	start := time.Now()
	for i := 0; i < 200; i++ {
		c.Get(ctx, "k")
		c.Set(ctx, "k", []byte("v"), time.Minute)
		c.Delete(ctx, "k")
		c.Version(ctx, "ver")
		c.Bump(ctx, "ver")
		c.GetMany(ctx, []string{"a", "b"})
	}
	if took := time.Since(start); took > 100*time.Millisecond {
		t.Fatalf("1200 calls with Redis down took %v: the breaker is not skipping Redis", took)
	}

	// Redis comes back; after the pause the cache works again.
	if err := mr.Restart(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	c.Set(ctx, "k2", []byte("again"), time.Minute)
	if v, ok := c.Get(ctx, "k2"); !ok || string(v) != "again" {
		t.Fatalf("after Redis recovers the cache must work again: %q %v", v, ok)
	}
}
