package chat

import (
	"context"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/chat/chatdb"
	"github.com/localbizconnect/platform-service/internal/platform/authkit"
	"github.com/localbizconnect/platform-service/internal/platform/redistest"
)

// Fresh ids per test: with a real Redis, keys and channels are shared by name.
func newUser(t *testing.T) string {
	t.Helper()
	raw, err := authkit.NewUUID()
	if err != nil {
		t.Fatal(err)
	}
	return authkit.FormatUUID(raw)
}

// node is one chat process: its own Hub, its own subscription, sharing the
// "database" (repo) and Redis with the other nodes.
type node struct {
	svc *Service
	hub *Hub
}

// newPair connects a fresh seller and buyer. The nodes' hubs are empty at that
// point, so the "connected" line is delivered to nobody and needs no draining.
func newPair(t *testing.T, s *Service) (pair, string) { return connect(t, s) }

func newNode(t *testing.T, client *redis.Client, store chatdb.Store, presence Presence) node {
	t.Helper()
	hub := NewHub()
	bus := NewRedisBus(client, hub, zap.NewNop())
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := bus.Start(ctx); err != nil {
		t.Fatal(err)
	}
	svc := NewService(store, bus)
	svc.Presence = presence
	return node{svc: svc, hub: hub}
}

func next(t *testing.T, c *client) Event {
	t.Helper()
	select {
	case e := <-c.send:
		return e
	case <-time.After(3 * time.Second):
		t.Fatal("no event within 3s")
		return Event{}
	}
}

func none(t *testing.T, c *client) {
	t.Helper()
	select {
	case e := <-c.send:
		t.Fatalf("unexpected event: %+v", e)
	case <-time.After(250 * time.Millisecond):
	}
}

// A message sent through node A reaches a socket connected to node B, and each
// connected socket gets it exactly once.
func TestBusDeliversAcrossNodes(t *testing.T) {
	rc, _ := redistest.New(t)
	store := testStore(t)
	a, b := newNode(t, rc, store, nil), newNode(t, rc, store, nil)

	// Connected before any socket opens, so the "connected" line reaches nobody.
	p, conv := newPair(t, a.svc)
	alice, bob := p.sellerUser, p.buyerUser
	aliceOnA, _ := a.hub.add(alice)
	bobOnB, _ := b.hub.add(bob)

	ctx := context.Background()
	if _, err := a.svc.Send(ctx, alice, conv, SendInput{ClientMsgID: newID(t), Body: "hello from node A"}); err != nil {
		t.Fatal(err)
	}

	if e := next(t, bobOnB); e.Type != "message" || e.Message == nil || *e.Message.Body != "hello from node A" {
		t.Fatalf("bob (node B) got %+v", e)
	}
	if e := next(t, aliceOnA); e.Message == nil || *e.Message.Body != "hello from node A" { // the sender's own socket is the ack
		t.Fatalf("alice (node A) got %+v", e)
	}
	none(t, bobOnB)
	none(t, aliceOnA)

	// ... and the other direction, from node B to a socket on node A.
	if _, err := b.svc.Send(ctx, bob, conv, SendInput{ClientMsgID: newID(t), Body: "reply from node B"}); err != nil {
		t.Fatal(err)
	}
	if e := next(t, aliceOnA); e.Message == nil || *e.Message.Body != "reply from node B" {
		t.Fatalf("alice got %+v", e)
	}
}

// Only the participants' sockets receive anything.
func TestBusDoesNotLeakToOtherUsers(t *testing.T) {
	rc, _ := redistest.New(t)
	store := testStore(t)
	a, b := newNode(t, rc, store, nil), newNode(t, rc, store, nil)
	p, conv := newPair(t, a.svc)
	carolOnB, _ := b.hub.add(newUser(t))
	if _, err := a.svc.Send(context.Background(), p.sellerUser, conv, SendInput{ClientMsgID: newID(t), Body: "private"}); err != nil {
		t.Fatal(err)
	}
	none(t, carolOnB)
}

// If Redis goes away the node keeps delivering to its own sockets.
func TestBusFallsBackToLocalDelivery(t *testing.T) {
	rc, mr := redistest.New(t)
	if mr == nil {
		t.Skip("needs miniredis to shut the server down")
	}
	store := testStore(t)
	a := newNode(t, rc, store, nil)
	p, conv := newPair(t, a.svc)
	bobOnA, _ := a.hub.add(p.buyerUser)

	mr.Close()
	if _, err := a.svc.Send(context.Background(), p.sellerUser, conv, SendInput{ClientMsgID: newID(t), Body: "still arrives"}); err != nil {
		t.Fatalf("sending must not fail because Redis is down: %v", err)
	}
	if e := next(t, bobOnA); e.Message == nil || *e.Message.Body != "still arrives" {
		t.Fatalf("got %+v", e)
	}
}

func TestTypingTravelsAcrossNodesAndLapses(t *testing.T) {
	rc, mr := redistest.New(t)
	store := testStore(t)
	presence := NewRedisPresence(rc)
	a, b := newNode(t, rc, store, presence), newNode(t, rc, store, presence)
	p, conv := newPair(t, a.svc)
	alice, bob := p.sellerUser, p.buyerUser
	bobOnB, _ := b.hub.add(bob)
	ctx := context.Background()

	if on, _ := b.svc.PeerTyping(ctx, bob, conv); on {
		t.Fatal("nobody is typing yet")
	}
	if err := a.svc.SetTyping(ctx, alice, conv, true); err != nil {
		t.Fatal(err)
	}
	if e := next(t, bobOnB); e.Type != "typing" || e.Typing == nil || !e.Typing.Typing || e.Typing.UserID != alice || e.Typing.ConversationID != conv {
		t.Fatalf("bob's live event: %+v", e)
	}
	if on, _ := b.svc.PeerTyping(ctx, bob, conv); !on {
		t.Fatal("bob should see alice typing")
	}
	if on, _ := a.svc.PeerTyping(ctx, alice, conv); on {
		t.Fatal("you do not see yourself typing")
	}

	if err := a.svc.SetTyping(ctx, alice, conv, false); err != nil {
		t.Fatal(err)
	}
	if e := next(t, bobOnB); e.Typing == nil || e.Typing.Typing {
		t.Fatalf("stop event: %+v", e)
	}
	if on, _ := b.svc.PeerTyping(ctx, bob, conv); on {
		t.Fatal("typing should be cleared")
	}

	// A client that vanishes mid-sentence does not type forever.
	_ = a.svc.SetTyping(ctx, alice, conv, true)
	if mr != nil {
		mr.FastForward(TypingTTL + time.Second)
		if on, _ := b.svc.PeerTyping(ctx, bob, conv); on {
			t.Fatal("typing must lapse after TypingTTL")
		}
	}

	// Only participants may use it.
	if err := a.svc.SetTyping(ctx, newUser(t), conv, true); err == nil {
		t.Fatal("an outsider must not set typing")
	}
}

func TestRedisPresence(t *testing.T) {
	rc, _ := redistest.New(t)
	p := NewRedisPresence(rc)
	clock := time.Now()
	p.now = func() time.Time { return clock }
	ctx := context.Background()

	ann, ben := newUser(t), newUser(t)
	online := func(users ...string) map[string]bool {
		t.Helper()
		m, err := p.Online(ctx, users)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}

	if got := online(ann, ben); got[ann] || got[ben] {
		t.Fatalf("nobody has appeared yet: %v", got)
	}
	_ = p.Touch(ctx, ann, "http")
	if got := online(ann, ben); !got[ann] || got[ben] {
		t.Fatalf("ann online, ben not: %v", got)
	}

	// Two devices: leaving one keeps her online; leaving the last does not.
	_ = p.Touch(ctx, ann, "ws:phone")
	_ = p.Leave(ctx, ann, "http")
	if !online(ann)[ann] {
		t.Fatal("still online through the WebSocket")
	}
	_ = p.Leave(ctx, ann, "ws:phone")
	if online(ann)[ann] {
		t.Fatal("no sources left, so offline")
	}

	// A silent disappearance (app killed, node crashed) lapses after the TTL.
	_ = p.Touch(ctx, ben, "ws:tablet")
	clock = clock.Add(PresenceTTL - time.Second)
	if !online(ben)[ben] {
		t.Fatal("still within the TTL")
	}
	clock = clock.Add(2 * time.Second)
	if online(ben)[ben] {
		t.Fatal("must lapse after the TTL without a renewal")
	}
	if got := online(); len(got) != 0 {
		t.Fatalf("empty query: %v", got)
	}
}

func TestInboxCarriesPeerOnline(t *testing.T) {
	rc, _ := redistest.New(t)
	store := testStore(t)
	presence := NewRedisPresence(rc)
	n := newNode(t, rc, store, presence)
	p, conv := newPair(t, n.svc)
	alice, bob := p.sellerUser, p.buyerUser
	ctx := context.Background()
	if _, err := n.svc.Send(ctx, alice, conv, SendInput{ClientMsgID: newID(t), Body: "hi"}); err != nil {
		t.Fatal(err)
	}

	peerOnline := func() bool {
		sums, err := n.svc.ListConversations(ctx, alice, false)
		if err != nil || len(sums) == 0 {
			t.Fatalf("inbox: %v %v", sums, err)
		}
		return sums[0].PeerOnline
	}
	if peerOnline() {
		t.Fatal("bob has not been seen")
	}
	_ = presence.Touch(ctx, bob, httpSource)
	if !peerOnline() {
		t.Fatal("bob was just seen: peer_online should be true")
	}
}

func TestMemPresenceMatchesRedis(t *testing.T) {
	p := NewMemPresence()
	clock := time.Now()
	p.now = func() time.Time { return clock }
	ctx := context.Background()
	ann := newUser(t)
	_ = p.Touch(ctx, ann, "ws:1")
	if m, _ := p.Online(ctx, []string{ann}); !m[ann] {
		t.Fatal("online")
	}
	clock = clock.Add(PresenceTTL + time.Second)
	if m, _ := p.Online(ctx, []string{ann}); m[ann] {
		t.Fatal("lapsed")
	}
	_ = p.SetTyping(ctx, "c", ann, true)
	if on, _ := p.IsTyping(ctx, "c", ann); !on {
		t.Fatal("typing")
	}
	clock = clock.Add(TypingTTL + time.Second)
	if on, _ := p.IsTyping(ctx, "c", ann); on {
		t.Fatal("typing lapsed")
	}
}
