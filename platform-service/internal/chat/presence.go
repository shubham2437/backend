package chat

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// PresenceTTL is how long after its last sign of life a user still counts as
// online. A connection renews it with every ping (30s) and every chat request
// (the app polls every few seconds), so it lapses on its own when the app is
// closed or the network drops, with no cleanup job.
const PresenceTTL = 60 * time.Second

// Presence tracks who is online right now.
//
// A user is online while any of their *sources* is fresh: an open WebSocket
// (one source per connection) or recent chat HTTP requests (one shared source).
// Tracking sources, not a counter, is what keeps this right when a user has
// several devices or when a node dies without saying goodbye.
type Presence interface {
	// Touch marks the user online via the given source, refreshing it.
	Touch(ctx context.Context, user, source string) error
	// Leave drops one source immediately (a WebSocket closing).
	Leave(ctx context.Context, user, source string) error
	// Online reports which of the users are online.
	Online(ctx context.Context, users []string) (map[string]bool, error)
	// SetTyping records that user is (or stopped) typing in a conversation. It
	// lapses by itself after TypingTTL, so a client that vanishes mid-sentence
	// does not type forever.
	SetTyping(ctx context.Context, conversation, user string, typing bool) error
	// IsTyping reports whether user is typing in the conversation right now.
	IsTyping(ctx context.Context, conversation, user string) (bool, error)
}

// TypingTTL is how long a "typing" signal lasts without being renewed. Clients
// renew it every couple of seconds while the person types.
const TypingTTL = 5 * time.Second

// ---------------------------------------------------------------------------
// Redis: shared by every chat node
// ---------------------------------------------------------------------------

const presenceKeyPrefix = "platform:chat:presence:"

// RedisPresence keeps one sorted set per user: member = source, score = the
// time that source was last seen (unix ms).
type RedisPresence struct {
	client *redis.Client
	ttl    time.Duration
	now    func() time.Time
}

func NewRedisPresence(client *redis.Client) *RedisPresence {
	return &RedisPresence{client: client, ttl: PresenceTTL, now: time.Now}
}

func (p *RedisPresence) Touch(ctx context.Context, user, source string) error {
	key := presenceKeyPrefix + user
	nowMs := p.now().UnixMilli()
	pipe := p.client.Pipeline()
	pipe.ZAdd(ctx, key, redis.Z{Score: float64(nowMs), Member: source})
	pipe.ZRemRangeByScore(ctx, key, "-inf", strconv.FormatInt(nowMs-p.ttl.Milliseconds(), 10)) // forget stale sources
	pipe.Expire(ctx, key, 2*p.ttl)                                                             // an idle user's key disappears
	_, err := pipe.Exec(ctx)
	return err
}

func (p *RedisPresence) Leave(ctx context.Context, user, source string) error {
	return p.client.ZRem(ctx, presenceKeyPrefix+user, source).Err()
}

func (p *RedisPresence) Online(ctx context.Context, users []string) (map[string]bool, error) {
	out := make(map[string]bool, len(users))
	if len(users) == 0 {
		return out, nil
	}
	min := strconv.FormatInt(p.now().UnixMilli()-p.ttl.Milliseconds(), 10)
	pipe := p.client.Pipeline()
	counts := make([]*redis.IntCmd, len(users))
	for i, u := range users {
		counts[i] = pipe.ZCount(ctx, presenceKeyPrefix+u, "("+min, "+inf")
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, err
	}
	for i, u := range users {
		out[u] = counts[i].Val() > 0
	}
	return out, nil
}

const typingKeyPrefix = "platform:chat:typing:"

func (p *RedisPresence) SetTyping(ctx context.Context, conversation, user string, typing bool) error {
	key := typingKeyPrefix + conversation + ":" + user
	if !typing {
		return p.client.Del(ctx, key).Err()
	}
	return p.client.Set(ctx, key, "1", TypingTTL).Err()
}

func (p *RedisPresence) IsTyping(ctx context.Context, conversation, user string) (bool, error) {
	n, err := p.client.Exists(ctx, typingKeyPrefix+conversation+":"+user).Result()
	return n > 0, err
}

// ---------------------------------------------------------------------------
// In memory: one node, or no Redis
// ---------------------------------------------------------------------------

// MemPresence is the single-process Presence, used when there is no Redis.
type MemPresence struct {
	mu     sync.Mutex
	typing map[string]time.Time
	seen   map[string]map[string]time.Time
	ttl    time.Duration
	now    func() time.Time
}

func NewMemPresence() *MemPresence {
	return &MemPresence{seen: map[string]map[string]time.Time{}, typing: map[string]time.Time{}, ttl: PresenceTTL, now: time.Now}
}

func (p *MemPresence) Touch(_ context.Context, user, source string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.seen[user] == nil {
		p.seen[user] = map[string]time.Time{}
	}
	p.seen[user][source] = p.now()
	return nil
}

func (p *MemPresence) Leave(_ context.Context, user, source string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.seen[user], source)
	return nil
}

func (p *MemPresence) Online(_ context.Context, users []string) (map[string]bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	cutoff := p.now().Add(-p.ttl)
	out := make(map[string]bool, len(users))
	for _, u := range users {
		for src, at := range p.seen[u] {
			if at.After(cutoff) {
				out[u] = true
			} else {
				delete(p.seen[u], src)
			}
		}
	}
	return out, nil
}

func (p *MemPresence) SetTyping(_ context.Context, conversation, user string, typing bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if typing {
		p.typing[conversation+":"+user] = p.now()
	} else {
		delete(p.typing, conversation+":"+user)
	}
	return nil
}

func (p *MemPresence) IsTyping(_ context.Context, conversation, user string) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	at, ok := p.typing[conversation+":"+user]
	return ok && p.now().Sub(at) < TypingTTL, nil
}
