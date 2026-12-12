package chat

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/platform/authkit"
	"github.com/localbizconnect/platform-service/internal/platform/middleware"
)

const secret = "test-secret"

func TestSyncBinding_LifecycleAndOrdering(t *testing.T) {
	pub := &capturePub{}
	s := NewService(testStore(t), pub)
	ctx := context.Background()
	p, conv := connect(t, s)

	// First sight: conversation + both participants + a "connected" system line.
	sum, err := s.OpenConversation(ctx, p.buyerUser, p.binding)
	if err != nil || sum.ID != conv || sum.MyRole != "buyer" || sum.MyBusinessID != p.buyer || sum.PeerBusinessID != p.seller ||
		sum.Status != StatusActive || sum.LastSeq != 1 || len(sum.PeerUserIDs) != 1 || sum.PeerUserIDs[0] != p.sellerUser {
		t.Fatalf("buyer's view: %+v err=%v", sum, err)
	}
	msgs, _ := s.History(ctx, p.sellerUser, conv, 0, 0, 10)
	if len(msgs) != 1 || msgs[0].Kind != KindSystem || msgs[0].Seq != 1 || msgs[0].SenderBusinessID != nil || !strings.Contains(string(msgs[0].Payload), "connected") {
		t.Fatalf("opening message: %+v", msgs)
	}
	if pub.count() != 1 {
		t.Fatalf("the system line should be pushed live, got %d", pub.count())
	}

	// Syncing the same state again changes nothing.
	p.sync(t, s, "active", 0)
	p.sync(t, s, "active", time.Minute)
	if got, _ := s.OpenConversation(ctx, p.sellerUser, p.binding); got.LastSeq != 1 {
		t.Fatalf("repeat sync must not add messages: %+v", got)
	}

	// Disconnect: read-only, history stays readable, nobody can write.
	p.sync(t, s, "disconnected", 2*time.Minute)
	if got, _ := s.OpenConversation(ctx, p.sellerUser, p.binding); got.Status != StatusReadOnly || got.LastSeq != 2 {
		t.Fatalf("after disconnect: %+v", got)
	}
	if _, err := s.Send(ctx, p.sellerUser, conv, SendInput{ClientMsgID: newID(t), Body: "hello?"}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("send when read-only: want ErrReadOnly, got %v", err)
	}
	if h, err := s.History(ctx, p.buyerUser, conv, 0, 0, 10); err != nil || len(h) != 2 {
		t.Fatalf("history stays readable: %v %v", h, err)
	}

	// A late, older "active" must not reopen it ...
	p.sync(t, s, "active", time.Minute)
	if got, _ := s.OpenConversation(ctx, p.sellerUser, p.binding); got.Status != StatusReadOnly {
		t.Fatalf("stale sync reopened the conversation: %+v", got)
	}
	// ... but a newer one does.
	p.sync(t, s, "active", 3*time.Minute)
	if got, _ := s.OpenConversation(ctx, p.sellerUser, p.binding); got.Status != StatusActive || got.LastSeq != 3 {
		t.Fatalf("after reconnect: %+v", got)
	}
	say(t, s, p.sellerUser, conv, "welcome back")

	if err := s.SyncBinding(ctx, BindingSync{BindingID: "nope"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad payload: %v", err)
	}
	if _, err := s.OpenConversation(ctx, newID(t), p.binding); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a stranger cannot open someone else's binding: %v", err)
	}
	if _, err := s.OpenConversation(ctx, p.buyerUser, newID(t)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown binding: %v", err)
	}
}

func TestSend_Rules(t *testing.T) {
	pub := &capturePub{}
	s := NewService(testStore(t), pub)
	ctx := context.Background()
	p, conv := connect(t, s)
	stranger := newID(t)
	send := func(user, conv, id, body string) error {
		_, err := s.Send(ctx, user, conv, SendInput{ClientMsgID: id, Body: body})
		return err
	}

	if err := send(stranger, conv, newID(t), "hi"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("outsider: want ErrForbidden, got %v", err)
	}
	if err := send(p.sellerUser, conv, newID(t), "   "); !errors.Is(err, ErrInvalid) {
		t.Fatalf("blank body: %v", err)
	}
	if err := send(p.sellerUser, conv, newID(t), strings.Repeat("x", MaxBodyChars+1)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversized body: %v", err)
	}
	if err := send(p.sellerUser, conv, "", "hi"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing client_msg_id: %v", err)
	}
	if err := send(p.sellerUser, "not-a-uuid", newID(t), "hi"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bad conversation id: %v", err)
	}
	if err := send(p.sellerUser, newID(t), newID(t), "hi"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown conversation: %v", err)
	}
	before := pub.count()

	id := newID(t)
	m, err := s.Send(ctx, p.sellerUser, conv, SendInput{ClientMsgID: id, Body: "  hello  "})
	if err != nil || m.Body == nil || *m.Body != "hello" || m.Seq != 2 || m.Kind != KindText ||
		m.SenderBusinessID == nil || *m.SenderBusinessID != p.seller || m.SenderUserID == nil || *m.SenderUserID != p.sellerUser {
		t.Fatalf("send: %+v err=%v", m, err)
	}
	if pub.count() != before+1 || len(pub.users[len(pub.users)-1]) != 2 {
		t.Fatalf("want one push to both accounts, got %d (%v)", pub.count()-before, pub.users)
	}

	// The same send again (a retry after a lost response) returns the original.
	again, err := s.Send(ctx, p.sellerUser, conv, SendInput{ClientMsgID: id, Body: "  hello  "})
	if err != nil || again.ID != m.ID || again.Seq != m.Seq || pub.count() != before+1 {
		t.Fatalf("retry must be a no-op: %+v err=%v pushes=%d", again, err, pub.count()-before)
	}
	// Another business may reuse the same client id for its own message.
	if other, err := s.Send(ctx, p.buyerUser, conv, SendInput{ClientMsgID: id, Body: "mine"}); err != nil || other.Seq != 3 {
		t.Fatalf("same client id, other sender: %+v %v", other, err)
	}

	// Replies must point inside the same conversation.
	_, conv2 := connect(t, s)
	if _, err := s.Send(ctx, p.sellerUser, conv, SendInput{ClientMsgID: newID(t), Body: "re", ReplyToID: m.ID}); err != nil {
		t.Fatalf("reply: %v", err)
	}
	if _, err := s.Send(ctx, p.sellerUser, conv, SendInput{ClientMsgID: newID(t), Body: "re", ReplyToID: say(t, s, mustOwner(t, s, conv2), conv2, "x").ID}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("reply across conversations: %v", err)
	}

	// The inbox preview follows the newest message.
	sum, _ := s.OpenConversation(ctx, p.buyerUser, p.binding)
	if sum.LastMessagePreview == nil || *sum.LastMessagePreview != "re" {
		t.Fatalf("preview: %+v", sum.LastMessagePreview)
	}
}

// mustOwner returns an account in conversation conv (its seller).
func mustOwner(t *testing.T, s *Service, conv string) string {
	t.Helper()
	cid, _ := pgUUID(conv)
	users, err := s.store.ListConversationUsers(context.Background(), cid)
	if err != nil || len(users) == 0 {
		t.Fatal(err)
	}
	return idStr(users[0])
}

func TestSend_ConcurrentSendersGetGaplessSeq(t *testing.T) {
	s := NewService(testStore(t), &capturePub{})
	p, conv := connect(t, s)
	const n = 24
	var wg sync.WaitGroup
	seqs := make(chan int64, n)
	for i := 0; i < n; i++ {
		user := p.sellerUser
		if i%2 == 1 {
			user = p.buyerUser
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			m, err := s.Send(context.Background(), user, conv, SendInput{ClientMsgID: newID(t), Body: "x"})
			if err != nil {
				t.Error(err)
				return
			}
			seqs <- m.Seq
		}()
	}
	wg.Wait()
	close(seqs)
	seen := map[int64]bool{}
	for q := range seqs {
		if seen[q] {
			t.Fatalf("seq %d handed out twice", q)
		}
		seen[q] = true
	}
	for q := int64(2); q <= n+1; q++ { // seq 1 is the "connected" line
		if !seen[q] {
			t.Fatalf("gap: seq %d missing from %v", q, seen)
		}
	}
}

func TestSend_RacingRetriesStoreOnce(t *testing.T) {
	s := NewService(testStore(t), &capturePub{})
	p, conv := connect(t, s)
	id := newID(t)
	var wg sync.WaitGroup
	ids := make(chan string, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m, err := s.Send(context.Background(), p.sellerUser, conv, SendInput{ClientMsgID: id, Body: "once"})
			if err != nil {
				t.Error(err)
				return
			}
			ids <- m.ID
		}()
	}
	wg.Wait()
	close(ids)
	first := ""
	for got := range ids {
		if first == "" {
			first = got
		}
		if got != first {
			t.Fatalf("racing retries produced two messages: %s and %s", first, got)
		}
	}
	if h, _ := s.History(context.Background(), p.sellerUser, conv, 0, 0, 10); len(h) != 2 {
		t.Fatalf("want the system line + one message, got %d", len(h))
	}
}

func TestHistory_PagingAndSync(t *testing.T) {
	s := NewService(testStore(t), &capturePub{})
	ctx := context.Background()
	p, conv := connect(t, s)
	for _, b := range []string{"one", "two", "three"} {
		say(t, s, p.sellerUser, conv, b)
	}
	if _, err := s.History(ctx, newID(t), conv, 0, 0, 10); !errors.Is(err, ErrForbidden) {
		t.Fatalf("outsider: %v", err)
	}
	if _, err := s.History(ctx, p.buyerUser, conv, 5, 5, 10); !errors.Is(err, ErrInvalid) {
		t.Fatalf("before and after together: %v", err)
	}
	page, _ := s.History(ctx, p.buyerUser, conv, 0, 0, 2)
	if len(page) != 2 || *page[0].Body != "three" || *page[1].Body != "two" {
		t.Fatalf("newest first: %+v", page)
	}
	older, _ := s.History(ctx, p.buyerUser, conv, page[1].Seq, 0, 10)
	if len(older) != 2 || *older[0].Body != "one" || older[1].Kind != KindSystem {
		t.Fatalf("older page: %+v", older)
	}
	// Sync: "everything after the last seq I saw", oldest first.
	missed, _ := s.History(ctx, p.buyerUser, conv, 0, 2, 10)
	if len(missed) != 2 || missed[0].Seq != 3 || missed[1].Seq != 4 {
		t.Fatalf("after seq 2: %+v", missed)
	}
	if none, _ := s.History(ctx, p.buyerUser, conv, 0, 4, 10); len(none) != 0 {
		t.Fatalf("up to date: %+v", none)
	}
}

func TestUnreadAndMarkRead(t *testing.T) {
	s := NewService(testStore(t), &capturePub{})
	ctx := context.Background()
	p, conv := connect(t, s)
	p2, conv2 := connect(t, s)

	unread := func(user string) int {
		t.Helper()
		sums, err := s.ListConversations(ctx, user, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range sums {
			if c.ID == conv {
				return c.Unread
			}
		}
		t.Fatalf("conversation missing from %s's inbox", user)
		return -1
	}
	// "connected" is unread for both until they look.
	if unread(p.buyerUser) != 1 || unread(p.sellerUser) != 1 {
		t.Fatalf("system line should be unread: %d %d", unread(p.buyerUser), unread(p.sellerUser))
	}
	s.MarkRead(ctx, p.buyerUser, conv, 0)
	if unread(p.buyerUser) != 0 {
		t.Fatal("marking read clears the count")
	}
	for _, b := range []string{"one", "two", "three"} { // seq 2, 3, 4
		say(t, s, p.sellerUser, conv, b)
	}
	if got := unread(p.buyerUser); got != 3 {
		t.Fatalf("buyer unread = %d, want 3", got)
	}
	if got := unread(p.sellerUser); got != 0 {
		t.Fatalf("sending counts as having read everything before it: seller unread = %d", got)
	}
	if err := s.MarkRead(ctx, p.buyerUser, conv, 3); err != nil {
		t.Fatal(err)
	}
	if got := unread(p.buyerUser); got != 1 {
		t.Fatalf("after reading up to seq 3: %d", got)
	}
	s.MarkRead(ctx, p.buyerUser, conv, 1) // never backwards
	if got := unread(p.buyerUser); got != 1 {
		t.Fatalf("read position moved backwards: %d", got)
	}
	s.MarkRead(ctx, p.buyerUser, conv, 9999) // never past the newest
	if got := unread(p.buyerUser); got != 0 {
		t.Fatalf("reading past the end: %d", got)
	}
	say(t, s, p.buyerUser, conv, "my reply") // unread for the seller only
	if unread(p.sellerUser) != 1 || unread(p.buyerUser) != 0 {
		t.Fatalf("after the reply: seller %d buyer %d", unread(p.sellerUser), unread(p.buyerUser))
	}
	if err := s.MarkRead(ctx, newID(t), conv, 0); !errors.Is(err, ErrForbidden) {
		t.Fatalf("outsider: %v", err)
	}
	if err := s.MarkRead(ctx, p.buyerUser, conv, -1); !errors.Is(err, ErrInvalid) {
		t.Fatalf("negative: %v", err)
	}
	// Another conversation is untouched, and an archived-then-written thread returns to the inbox.
	if sums, _ := s.ListConversations(ctx, p2.buyerUser, false); len(sums) != 1 || sums[0].ID != conv2 || sums[0].Unread != 1 {
		t.Fatalf("other thread: %+v", sums)
	}
}

func TestInbox_OrderedByLatestActivity(t *testing.T) {
	s := NewService(testStore(t), &capturePub{})
	ctx := context.Background()
	// One buyer connected to two sellers.
	buyer, buyerUser := newID(t), newID(t)
	mk := func() (string, string) {
		p := pair{binding: newID(t), seller: newID(t), buyer: buyer, sellerUser: newID(t), buyerUser: buyerUser, at: time.Now().Add(-time.Hour)}
		p.sync(t, s, "active", 0)
		sums, _ := s.ListConversations(ctx, p.sellerUser, false)
		return p.sellerUser, sums[0].ID
	}
	u1, c1 := mk()
	_, c2 := mk()
	say(t, s, u1, c1, "newest")
	sums, _ := s.ListConversations(ctx, buyerUser, false)
	if len(sums) != 2 || sums[0].ID != c1 || sums[1].ID != c2 {
		t.Fatalf("most recently active first: %+v", sums)
	}
	if *sums[0].LastMessagePreview != "newest" {
		t.Fatalf("preview: %v", *sums[0].LastMessagePreview)
	}
}

func TestReport(t *testing.T) {
	s := NewService(testStore(t), &capturePub{})
	ctx := context.Background()
	p, conv := connect(t, s)
	theirs := say(t, s, p.sellerUser, conv, "buy my thing")
	mine := say(t, s, p.buyerUser, conv, "no")
	sys, _ := s.History(ctx, p.buyerUser, conv, 2, 0, 1) // seq 1: the "connected" line

	if err := s.Report(ctx, p.buyerUser, theirs.ID, "spam", "pushy"); err != nil {
		t.Fatal(err)
	}
	if err := s.Report(ctx, p.buyerUser, theirs.ID, "spam", "pushy"); err != nil {
		t.Fatalf("reporting twice is fine: %v", err)
	}
	for name, err := range map[string]error{
		"own message": s.Report(ctx, p.buyerUser, mine.ID, "spam", ""),
		"system line": s.Report(ctx, p.buyerUser, sys[0].ID, "spam", ""),
		"bad reason":  s.Report(ctx, p.buyerUser, theirs.ID, "boring", ""),
		"long note":   s.Report(ctx, p.buyerUser, theirs.ID, "abuse", strings.Repeat("n", 501)),
	} {
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: want ErrInvalid, got %v", name, err)
		}
	}
	if err := s.Report(ctx, newID(t), theirs.ID, "spam", ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("outsider: %v", err)
	}
	if err := s.Report(ctx, p.buyerUser, newID(t), "spam", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown message: %v", err)
	}
}

func token(t *testing.T, user string) string {
	t.Helper()
	tok, err := authkit.IssueAccessToken(authkit.RealClock{}, secret, user, 0)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func newServer(t *testing.T) (*httptest.Server, *Hub, *Service) {
	t.Helper()
	hub := NewHub()
	svc := NewService(testStore(t), hub)
	svc.Presence = NewMemPresence()
	h := &Handler{Service: svc, Hub: hub, Logger: zap.NewNop(), InternalToken: "internal-secret"}
	mux := http.NewServeMux()
	h.Routes(mux, middleware.JWTAuth(authkit.RealClock{}, secret))
	srv := httptest.NewServer(mux)
	t.Cleanup(func() { hub.Close(); srv.Close() })
	return srv, hub, svc
}

func call(t *testing.T, srv *httptest.Server, user, method, path, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	if user != "" {
		req.Header.Set("Authorization", "Bearer "+token(t, user))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestHTTP_RequiresValidJWT(t *testing.T) {
	srv, _, _ := newServer(t)
	for name, hdr := range map[string]string{"none": "", "garbage": "Bearer nope"} {
		req, _ := http.NewRequest("GET", srv.URL+"/api/v1/chat/conversations", nil)
		if hdr != "" {
			req.Header.Set("Authorization", hdr)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s: want 401, got %v err=%v", name, resp, err)
		}
	}
	bad, _ := authkit.IssueAccessToken(authkit.RealClock{}, "other-secret", newID(t), 0)
	req, _ := http.NewRequest("GET", srv.URL+"/api/v1/chat/conversations", nil)
	req.Header.Set("Authorization", "Bearer "+bad)
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong-secret token: want 401, got %d", resp.StatusCode)
	}
}

func TestHTTP_InternalSyncNeedsTheSharedToken(t *testing.T) {
	srv, _, _ := newServer(t)
	body := func(id string) string {
		return `{"binding_id":"` + id + `","seller_id":"` + newID(t) + `","buyer_id":"` + newID(t) + `","seller_user_id":"` + newID(t) +
			`","buyer_user_id":"` + newID(t) + `","status":"active","changed_at":"` + time.Now().Format(time.RFC3339Nano) + `"}`
	}
	put := func(token, id, payload string) int {
		req, _ := http.NewRequest("PUT", srv.URL+"/internal/v1/chat/bindings/"+id, strings.NewReader(payload))
		if token != "" {
			req.Header.Set("X-Internal-Token", token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	id := newID(t)
	if code := put("", id, body(id)); code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", code)
	}
	if code := put("wrong", id, body(id)); code != http.StatusUnauthorized {
		t.Fatalf("wrong token: %d", code)
	}
	if code := put("internal-secret", id, body(newID(t))); code != http.StatusBadRequest {
		t.Fatalf("id mismatch: %d", code)
	}
	if code := put("internal-secret", id, body(id)); code != http.StatusOK {
		t.Fatalf("valid: %d", code)
	}
	// A user's JWT is not enough.
	req, _ := http.NewRequest("PUT", srv.URL+"/internal/v1/chat/bindings/"+id, strings.NewReader(body(id)))
	req.Header.Set("Authorization", "Bearer "+token(t, newID(t)))
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("user token on internal route: %d", resp.StatusCode)
	}
}

func TestHTTP_OpenSendReadReport(t *testing.T) {
	srv, _, svc := newServer(t)
	p, _ := connect(t, svc)

	code, conv := call(t, srv, p.buyerUser, "POST", "/api/v1/chat/conversations", `{"binding_id":"`+p.binding+`"}`)
	if code != 200 || conv["my_role"] != "buyer" || conv["status"] != "active" {
		t.Fatalf("open: %d %v", code, conv)
	}
	id := conv["id"].(string)
	if code, _ := call(t, srv, newID(t), "POST", "/api/v1/chat/conversations", `{"binding_id":"`+p.binding+`"}`); code != http.StatusNotFound {
		t.Fatalf("stranger opening: %d", code)
	}

	msgURL := "/api/v1/chat/conversations/" + id + "/messages"
	cid := newID(t)
	code, m := call(t, srv, p.sellerUser, "POST", msgURL, `{"client_msg_id":"`+cid+`","body":"hello bob"}`)
	if code != http.StatusCreated || m["seq"].(float64) != 2 || m["kind"] != "text" {
		t.Fatalf("send: %d %v", code, m)
	}
	if code, again := call(t, srv, p.sellerUser, "POST", msgURL, `{"client_msg_id":"`+cid+`","body":"hello bob"}`); code != http.StatusCreated || again["id"] != m["id"] {
		t.Fatalf("retry: %d %v", code, again)
	}
	for name, c := range map[string]struct {
		user, body string
		want       int
	}{
		"blank":    {p.sellerUser, `{"client_msg_id":"` + newID(t) + `","body":" "}`, http.StatusBadRequest},
		"no id":    {p.sellerUser, `{"body":"hi"}`, http.StatusBadRequest},
		"outsider": {newID(t), `{"client_msg_id":"` + newID(t) + `","body":"hi"}`, http.StatusForbidden},
	} {
		if code, _ := call(t, srv, c.user, "POST", msgURL, c.body); code != c.want {
			t.Fatalf("%s: got %d want %d", name, code, c.want)
		}
	}

	_, list := call(t, srv, p.buyerUser, "GET", "/api/v1/chat/conversations", "")
	row := list["conversations"].([]any)[0].(map[string]any)
	if row["unread"].(float64) != 2 || row["last_message_preview"] != "hello bob" || row["peer_business_id"] != p.seller {
		t.Fatalf("buyer's inbox row: %+v", row)
	}
	if code, _ := call(t, srv, p.buyerUser, "POST", "/api/v1/chat/conversations/"+id+"/read", ``); code != http.StatusOK {
		t.Fatalf("mark read: %d", code)
	}
	_, list = call(t, srv, p.buyerUser, "GET", "/api/v1/chat/conversations", "")
	if list["conversations"].([]any)[0].(map[string]any)["unread"].(float64) != 0 {
		t.Fatalf("unread after read: %v", list)
	}
	if code, _ := call(t, srv, newID(t), "POST", "/api/v1/chat/conversations/"+id+"/read", ``); code != http.StatusForbidden {
		t.Fatalf("outsider mark read: %d", code)
	}

	// Sync endpoint.
	_, synced := call(t, srv, p.buyerUser, "GET", msgURL+"?after_seq=1", "")
	if got := synced["messages"].([]any); len(got) != 1 || got[0].(map[string]any)["seq"].(float64) != 2 {
		t.Fatalf("after_seq=1: %v", synced)
	}

	if code, _ := call(t, srv, p.buyerUser, "POST", "/api/v1/chat/messages/"+m["id"].(string)+"/report", `{"reason":"spam"}`); code != http.StatusOK {
		t.Fatalf("report: %d", code)
	}

	// Read-only conversations answer 409.
	p.sync(t, svc, "blocked", time.Minute)
	if code, _ := call(t, srv, p.sellerUser, "POST", msgURL, `{"client_msg_id":"`+newID(t)+`","body":"late"}`); code != http.StatusConflict {
		t.Fatalf("send when read-only: %d", code)
	}
}

func TestHTTP_TypingAndPresence(t *testing.T) {
	srv, _, svc := newServer(t)
	p, id := connect(t, svc)
	base := "/api/v1/chat/conversations/" + id + "/typing"

	if _, out := call(t, srv, p.buyerUser, "GET", base, ""); out["typing"] != false {
		t.Fatalf("nobody typing yet: %v", out)
	}
	if code, _ := call(t, srv, p.sellerUser, "POST", base, `{"typing":true}`); code != http.StatusOK {
		t.Fatalf("set typing: %d", code)
	}
	if _, out := call(t, srv, p.buyerUser, "GET", base, ""); out["typing"] != true {
		t.Fatalf("buyer should see the seller typing: %v", out)
	}
	if _, out := call(t, srv, p.sellerUser, "GET", base, ""); out["typing"] != false {
		t.Fatalf("seller does not see themselves typing: %v", out)
	}
	if code, _ := call(t, srv, newID(t), "POST", base, `{"typing":true}`); code != http.StatusForbidden {
		t.Fatalf("outsider typing: %d", code)
	}

	// Any authenticated chat call counts as a sign of life.
	_, out := call(t, srv, p.buyerUser, "GET", "/api/v1/chat/presence?ids="+p.sellerUser+","+newID(t)+",not-an-id", "")
	if online, _ := out["online"].(map[string]any); online[p.sellerUser] != true {
		t.Fatalf("seller has been calling the API, so they are online: %v", out)
	}
	if _, list := call(t, srv, p.buyerUser, "GET", "/api/v1/chat/conversations", ""); list["conversations"].([]any)[0].(map[string]any)["peer_online"] != true {
		t.Fatalf("inbox should carry peer_online: %v", list)
	}
	if code, _ := call(t, srv, p.buyerUser, "GET", "/api/v1/chat/presence?ids="+strings.Repeat(p.sellerUser+",", 101), ""); code != http.StatusBadRequest {
		t.Fatalf("more than 100 ids: %d", code)
	}
}

func dial(t *testing.T, srv *httptest.Server, user string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/chat/ws?access_token=" + token(t, user)
	c, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { c.CloseNow() })
	return c
}

func readOut(t *testing.T, c *websocket.Conn) outbound {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, data, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var o outbound
	if err := json.Unmarshal(data, &o); err != nil {
		t.Fatalf("decode %s: %v", data, err)
	}
	return o
}

func TestWebSocket_DeliversToPeerAndRejectsOutsiders(t *testing.T) {
	srv, _, svc := newServer(t)
	p, conv := connect(t, svc)

	wsSeller, wsBuyer, wsOutsider := dial(t, srv, p.sellerUser), dial(t, srv, p.buyerUser), dial(t, srv, newID(t))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	send := func(c *websocket.Conn, in inbound) {
		frame, _ := json.Marshal(in)
		if err := c.Write(ctx, websocket.MessageText, frame); err != nil {
			t.Fatal(err)
		}
	}

	send(wsSeller, inbound{ConversationID: conv, ClientMsgID: newID(t), Body: "hello buyer"})
	if got := readOut(t, wsBuyer); got.Type != "message" || *got.Message.Body != "hello buyer" || *got.Message.SenderUserID != p.sellerUser {
		t.Fatalf("buyer should receive the message, got %+v", got)
	}
	if got := readOut(t, wsSeller); got.Type != "message" || *got.Message.Body != "hello buyer" {
		t.Fatalf("sender gets their own message back as the ack, got %+v", got)
	}

	send(wsOutsider, inbound{ConversationID: conv, ClientMsgID: newID(t), Body: "intruder"})
	if got := readOut(t, wsOutsider); got.Type != "error" {
		t.Fatalf("outsider send: want error frame, got %+v", got)
	}
	send(wsOutsider, inbound{ConversationID: conv, Body: "no client id"})
	readOut(t, wsOutsider)
	send(wsSeller, inbound{ConversationID: conv, ClientMsgID: newID(t), Body: "still here"})
	if got := readOut(t, wsBuyer); got.Message == nil || *got.Message.Body != "still here" {
		t.Fatalf("buyer must not have seen the outsider's message; next frame was %+v", got)
	}
}

func TestHub_CloseDisconnectsClients(t *testing.T) {
	srv, hub, _ := newServer(t)
	c := dial(t, srv, newID(t))
	hub.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := c.Read(ctx); websocket.CloseStatus(err) != websocket.StatusGoingAway {
		t.Fatalf("want close status going-away, got %v", err)
	}
}

func TestProductCardsAndOrderCards(t *testing.T) {
	s := NewService(testStore(t), &capturePub{})
	ctx := context.Background()
	p, conv := connect(t, s)
	card := `{"product_id":"` + newID(t) + `","title":"Basmati Rice 25kg","price":"1450.00","extra":"dropped"}`

	m, err := s.Send(ctx, p.sellerUser, conv, SendInput{ClientMsgID: newID(t), Kind: KindProduct, Payload: json.RawMessage(card), Body: "Fresh batch"})
	if err != nil || m.Kind != KindProduct || strings.Contains(string(m.Payload), "extra") || !strings.Contains(string(m.Payload), "Basmati") {
		t.Fatalf("product card: %+v %v", m, err)
	}
	if sum, _ := s.OpenConversation(ctx, p.buyerUser, p.binding); *sum.LastMessagePreview != "Product: Basmati Rice 25kg" || *sum.LastSenderBusinessID != p.seller {
		t.Fatalf("inbox row: %+v", sum)
	}
	for name, in := range map[string]SendInput{
		"no payload":     {Kind: KindProduct},
		"bad product id": {Kind: KindProduct, Payload: json.RawMessage(`{"product_id":"x","title":"t","price":"1"}`)},
		"no title":       {Kind: KindProduct, Payload: json.RawMessage(`{"product_id":"` + newID(t) + `","price":"1"}`)},
		"order by user":  {Kind: KindOrder, Payload: json.RawMessage(`{}`)},
		"image":          {Kind: "image", Body: "x"},
	} {
		in.ClientMsgID = newID(t)
		if _, err := s.Send(ctx, p.sellerUser, conv, in); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: want ErrInvalid, got %v", name, err)
		}
	}

	// Order cards come from the API, once per (order, status), even into a closed thread.
	oc := OrderCard{OrderID: newID(t), OrderNo: "LBC-1042", Status: "placed", Total: "2900.00", SenderBusinessID: p.buyer}
	first, err := s.PostOrderCard(ctx, p.binding, oc)
	if err != nil || first.Kind != KindOrder || !strings.Contains(string(first.Payload), "LBC-1042") {
		t.Fatalf("order card: %+v %v", first, err)
	}
	if again, _ := s.PostOrderCard(ctx, p.binding, oc); again.ID != first.ID {
		t.Fatal("the same (order, status) must be stored once")
	}
	oc.Status = "dispatched"
	p.sync(t, s, "disconnected", time.Minute)
	if next, err := s.PostOrderCard(ctx, p.binding, oc); err != nil || next.Seq <= first.Seq {
		t.Fatalf("order update into a read-only thread: %+v %v", next, err)
	}
	if _, err := s.Send(ctx, p.buyerUser, conv, SendInput{ClientMsgID: newID(t), Body: "hi"}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("people still cannot write: %v", err)
	}
	if _, err := s.PostOrderCard(ctx, p.binding, OrderCard{OrderID: newID(t), OrderNo: "1", Status: "placed", Total: "1", SenderBusinessID: newID(t)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a stranger business: %v", err)
	}
	if _, err := s.PostOrderCard(ctx, newID(t), oc); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown binding: %v", err)
	}
}

func TestMuteAndArchive(t *testing.T) {
	s := NewService(testStore(t), &capturePub{})
	ctx := context.Background()
	p, conv := connect(t, s)
	inbox := func(user string, archived bool) []ConversationSummary {
		sums, err := s.ListConversations(ctx, user, archived)
		if err != nil {
			t.Fatal(err)
		}
		return sums
	}

	until := time.Now().Add(time.Hour)
	if err := s.SetMuted(ctx, p.buyerUser, conv, &until); err != nil {
		t.Fatal(err)
	}
	if got := inbox(p.buyerUser, false)[0]; got.MutedUntil == nil {
		t.Fatalf("muted_until missing: %+v", got)
	}
	if inbox(p.sellerUser, false)[0].MutedUntil != nil {
		t.Fatal("muting is per business")
	}
	past := time.Now().Add(-time.Hour)
	if err := s.SetMuted(ctx, p.buyerUser, conv, &past); !errors.Is(err, ErrInvalid) {
		t.Fatalf("mute in the past: %v", err)
	}
	if err := s.SetMuted(ctx, p.buyerUser, conv, nil); err != nil || inbox(p.buyerUser, false)[0].MutedUntil != nil {
		t.Fatalf("unmute: %v", err)
	}

	if err := s.SetArchived(ctx, p.buyerUser, conv, true); err != nil {
		t.Fatal(err)
	}
	if len(inbox(p.buyerUser, false)) != 0 || len(inbox(p.buyerUser, true)) != 1 || len(inbox(p.sellerUser, false)) != 1 {
		t.Fatal("archiving hides it from the caller's inbox only")
	}
	if sum, err := s.OpenConversation(ctx, p.buyerUser, p.binding); err != nil || sum.ArchivedAt == nil {
		t.Fatalf("opening an archived thread still works: %+v %v", sum, err)
	}
	say(t, s, p.sellerUser, conv, "ping") // a new message brings it back
	if len(inbox(p.buyerUser, false)) != 1 || len(inbox(p.buyerUser, true)) != 0 {
		t.Fatal("a new message must un-archive")
	}
	if err := s.SetArchived(ctx, newID(t), conv, true); !errors.Is(err, ErrForbidden) {
		t.Fatalf("outsider: %v", err)
	}
}

func TestHTTP_MuteArchiveAndOrderCards(t *testing.T) {
	srv, _, svc := newServer(t)
	p, id := connect(t, svc)
	base := "/api/v1/chat/conversations/" + id

	until := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	if code, _ := call(t, srv, p.buyerUser, "PUT", base+"/mute", `{"until":"`+until+`"}`); code != http.StatusOK {
		t.Fatalf("mute: %d", code)
	}
	if code, _ := call(t, srv, p.buyerUser, "PUT", base+"/mute", `{"until":"2001-01-01T00:00:00Z"}`); code != http.StatusBadRequest {
		t.Fatalf("mute in the past: %d", code)
	}
	if code, _ := call(t, srv, p.buyerUser, "PUT", base+"/archive", `{"archived":true}`); code != http.StatusOK {
		t.Fatalf("archive: %d", code)
	}
	_, inbox := call(t, srv, p.buyerUser, "GET", "/api/v1/chat/conversations", "")
	_, archived := call(t, srv, p.buyerUser, "GET", "/api/v1/chat/conversations?archived=true", "")
	if len(inbox["conversations"].([]any)) != 0 || len(archived["conversations"].([]any)) != 1 {
		t.Fatalf("inbox %v archived %v", inbox, archived)
	}
	if code, _ := call(t, srv, newID(t), "PUT", base+"/archive", `{"archived":true}`); code != http.StatusForbidden {
		t.Fatalf("outsider archive: %d", code)
	}

	order := `{"order_id":"` + newID(t) + `","order_no":"LBC-7","status":"placed","total":"10.00","sender_business_id":"` + p.buyer + `"}`
	post := func(token string) int {
		req, _ := http.NewRequest("POST", srv.URL+"/internal/v1/chat/bindings/"+p.binding+"/orders", strings.NewReader(order))
		req.Header.Set("X-Internal-Token", token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if post("nope") != http.StatusUnauthorized || post("internal-secret") != http.StatusOK {
		t.Fatal("order card endpoint must need the internal token and accept a valid card")
	}
	_, msgs := call(t, srv, p.sellerUser, "GET", base+"/messages?limit=1", "")
	if got := msgs["messages"].([]any)[0].(map[string]any); got["kind"] != "order" {
		t.Fatalf("newest message: %v", got)
	}
}
