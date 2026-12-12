package chat

import (
	"context"
	"sync"
)

const clientBuffer = 32

// Hub tracks the WebSocket connections of this process and fans messages out
// to them. It is the in-process Publisher: correct for a single chat node.
// With several nodes, a user connected to node B would miss messages sent
// through node A — swap in a Redis pub/sub Publisher at that point.
type Hub struct {
	mu      sync.RWMutex
	clients map[string]map[*client]struct{} // user id -> connections
	closed  bool
}

func NewHub() *Hub {
	return &Hub{clients: make(map[string]map[*client]struct{})}
}

type client struct {
	user string
	send chan Event
	// done is closed when the hub shuts down so the connection can drain.
	done chan struct{}
}

func (h *Hub) add(user string) (*client, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, false
	}
	c := &client{user: user, send: make(chan Event, clientBuffer), done: make(chan struct{})}
	if h.clients[user] == nil {
		h.clients[user] = make(map[*client]struct{})
	}
	h.clients[user][c] = struct{}{}
	return c, true
}

func (h *Hub) remove(c *client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if set := h.clients[c.user]; set != nil {
		delete(set, c)
		if len(set) == 0 {
			delete(h.clients, c.user)
		}
	}
}

// Publish queues a message for every live connection of the given users.
func (h *Hub) Publish(ctx context.Context, userIDs []string, m Message) {
	h.PublishEvent(ctx, userIDs, Event{Type: "message", Message: &m})
}

// PublishEvent queues an event for every live connection of the given users. A
// slow client whose buffer is full misses the push (it still has the message in
// history) instead of blocking everyone else.
func (h *Hub) PublishEvent(_ context.Context, userIDs []string, e Event) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, u := range userIDs {
		for c := range h.clients[u] {
			select {
			case c.send <- e:
			default:
			}
		}
	}
}

// Close tells every connection to finish; used on graceful shutdown, because
// http.Server.Shutdown does not wait for hijacked (WebSocket) connections.
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	for _, set := range h.clients {
		for c := range set {
			close(c.done)
		}
	}
}
