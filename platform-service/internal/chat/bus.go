package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

const userChannelPrefix = "platform:chat:user:"

// RedisBus is the Publisher for a chat deployment with more than one node.
//
// Publish does not touch the local Hub: it publishes the stored message to a
// Redis channel per recipient, and every node (this one included) is subscribed
// to all of them and hands each message to its own connected sockets. So a user
// connected to node B gets a message sent through node A.
//
// The database stays the source of truth: a message is stored before it is
// published, so anything missed (Redis down, a client offline) is loaded from
// history. If publishing fails the message is delivered to this node's own
// sockets directly, so a single node keeps working without Redis.
type RedisBus struct {
	client *redis.Client
	hub    *Hub
	log    *zap.Logger
}

func NewRedisBus(client *redis.Client, hub *Hub, log *zap.Logger) *RedisBus {
	return &RedisBus{client: client, hub: hub, log: log}
}

// Publish implements Publisher: a stored message goes to both participants.
func (b *RedisBus) Publish(ctx context.Context, userIDs []string, m Message) {
	b.PublishEvent(ctx, userIDs, Event{Type: "message", Message: &m})
}

// PublishEvent publishes any event (a message, a typing change) to each user's channel.
func (b *RedisBus) PublishEvent(ctx context.Context, userIDs []string, e Event) {
	data, err := json.Marshal(e)
	if err != nil {
		b.log.Error("chat bus: marshal event", zap.Error(err))
		return
	}
	seen := map[string]bool{}
	for _, u := range userIDs {
		if seen[u] {
			continue
		}
		seen[u] = true
		if err := b.client.Publish(ctx, userChannelPrefix+u, data).Err(); err != nil {
			b.log.Warn("chat bus: publish failed, delivering locally", zap.Error(err))
			b.hub.PublishEvent(ctx, []string{u}, e)
		}
	}
}

// Start subscribes to every user's channel, waits until Redis has confirmed the
// subscription, then forwards messages to the local Hub until ctx ends. go-redis
// reconnects and re-subscribes on its own if Redis restarts.
func (b *RedisBus) Start(ctx context.Context) error {
	sub := b.client.PSubscribe(ctx, userChannelPrefix+"*")
	if _, err := sub.Receive(ctx); err != nil {
		_ = sub.Close()
		return fmt.Errorf("chat bus: subscribe: %w", err)
	}
	ch := sub.Channel(redis.WithChannelSize(1024))
	go func() {
		defer sub.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case msg, ok := <-ch:
				if !ok {
					return
				}
				user := strings.TrimPrefix(msg.Channel, userChannelPrefix)
				var e Event
				if err := json.Unmarshal([]byte(msg.Payload), &e); err != nil {
					b.log.Warn("chat bus: bad payload", zap.Error(err))
					continue
				}
				b.hub.PublishEvent(ctx, []string{user}, e)
			}
		}
	}()
	return nil
}
