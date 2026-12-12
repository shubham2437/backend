package chat

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/localbizconnect/platform-service/internal/chat/chatdb"
	"github.com/localbizconnect/platform-service/internal/platform/authkit"
	"github.com/localbizconnect/platform-service/internal/platform/db"
)

// Chat's tests run against a real chat_db (the schema has CHECKs, a unique
// idempotency index and row-lock numbering that a fake would not prove). They
// are skipped unless CHAT_TEST_DATABASE_URL is set, e.g. after `make up`:
//
//	CHAT_TEST_DATABASE_URL='postgres://chat_svc:dev-chat-svc@localhost:5438/chat_db?sslmode=disable&search_path=chat' go test ./internal/chat
//
// Every test makes up its own ids, so rows left behind never collide.
func testStore(t *testing.T) chatdb.Store {
	t.Helper()
	url := os.Getenv("CHAT_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("CHAT_TEST_DATABASE_URL not set")
	}
	pool, err := db.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return chatdb.NewStore(pool)
}

func newID(t *testing.T) string {
	t.Helper()
	raw, err := authkit.NewUUID()
	if err != nil {
		t.Fatal(err)
	}
	return authkit.FormatUUID(raw)
}

// capturePub records what the service published.
type capturePub struct {
	mu    sync.Mutex
	users [][]string
	msgs  []Message
}

func (p *capturePub) Publish(_ context.Context, u []string, m Message) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.users, p.msgs = append(p.users, u), append(p.msgs, m)
}

func (p *capturePub) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.msgs)
}

// pair is one connected seller and buyer, each business owned by one account.
type pair struct {
	binding, seller, buyer string // binding and business ids
	sellerUser, buyerUser  string // the accounts that act for them
	at                     time.Time
}

// connect syncs a fresh active binding into chat and returns the pair plus the
// conversation id.
func connect(t *testing.T, s *Service) (pair, string) {
	t.Helper()
	p := pair{
		binding: newID(t), seller: newID(t), buyer: newID(t), sellerUser: newID(t), buyerUser: newID(t),
		at: time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond),
	}
	p.sync(t, s, "active", 0)
	sums, err := s.ListConversations(context.Background(), p.sellerUser, false)
	if err != nil || len(sums) != 1 {
		t.Fatalf("seller inbox after sync: %v %v", sums, err)
	}
	return p, sums[0].ID
}

// sync pushes the binding in the given state, `after` later than the start.
func (p pair) sync(t *testing.T, s *Service, status string, after time.Duration) error {
	t.Helper()
	err := s.SyncBinding(context.Background(), BindingSync{
		BindingID: p.binding, SellerID: p.seller, BuyerID: p.buyer, SellerUserID: p.sellerUser, BuyerUserID: p.buyerUser,
		Status: status, ChangedAt: p.at.Add(after),
	})
	if err != nil && after >= 0 {
		t.Fatalf("sync %s: %v", status, err)
	}
	return err
}

func say(t *testing.T, s *Service, user, conv, body string) Message {
	t.Helper()
	m, err := s.Send(context.Background(), user, conv, SendInput{ClientMsgID: newID(t), Body: body})
	if err != nil {
		t.Fatalf("send %q: %v", body, err)
	}
	return m
}
