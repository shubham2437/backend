package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/chatsync"
	"github.com/localbizconnect/platform-service/internal/platform/authkit"
	"github.com/localbizconnect/platform-service/internal/platform/db"
)

// Integration tests for adding buyers and managing a connection. Same setup
// and caveats as seller_integration_test.go (PLATFORM_TEST_DATABASE_URL, rows
// are left behind).

var phoneSeq atomic.Int64

type buyerAcct struct {
	token string
	user  db.User
	biz   db.Business
	phone string // E.164, as stored
	email string
}

// buyer registers a buyer account. verified chooses whether its phone and email
// count as proven (invites to unverified contacts must not be claimable).
func (e *env) buyer(label string, verified bool) buyerAcct {
	e.t.Helper()
	ctx := context.Background()
	n := phoneSeq.Add(1)
	// A 10-digit Indian mobile, unique per call: microsecond clock plus a counter.
	local := fmt.Sprintf("9%09d", (time.Now().UnixNano()/1000+n)%1_000_000_000)
	phone := "+91" + local
	email := fmt.Sprintf("%s-%d-%s@example.test", label, n, e.run)
	u, err := e.store.RegisterUser(ctx, db.RegisterUserParams{FullName: "Buyer " + label, Email: email, Phone: pgtype.Text{String: phone, Valid: true}})
	if err != nil {
		e.t.Fatal(err)
	}
	if verified {
		if err := e.store.SetPhoneVerified(ctx, u.ID); err != nil {
			e.t.Fatal(err)
		}
		if err := e.store.SetEmailVerified(ctx, u.ID); err != nil {
			e.t.Fatal(err)
		}
	}
	biz, err := e.store.CreateBusiness(ctx, db.CreateBusinessParams{OwnerID: u.ID, BusinessType: "buyer", LegalName: label + " Stores", DisplayName: label + " Stores"})
	if err != nil {
		e.t.Fatal(err)
	}
	tok, err := authkit.IssueAccessToken(authkit.RealClock{}, testSecret, authkit.FormatUUID(u.ID.Bytes), u.TokenVersion)
	if err != nil {
		e.t.Fatal(err)
	}
	return buyerAcct{token: tok, user: u, biz: biz, phone: phone, email: email}
}

type inviteView struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Token  string `json:"token"`
}

type buyerView struct {
	ID          string  `json:"id"`
	BuyerUserID string  `json:"buyer_user_id"`
	Name        string  `json:"name"`
	Status      string  `json:"status"`
	Label       *string `json:"label"`
	Note        *string `json:"note"`
}

type buyersList struct {
	Buyers []buyerView `json:"buyers"`
}

// canView asks the database's access rule whether a buyer may see a store.
func (e *env) canView(buyer buyerAcct, storeID string) bool {
	e.t.Helper()
	var ok bool
	err := e.pool.QueryRow(context.Background(), `SELECT network.buyer_can_view_store($1, $2)`, buyer.biz.ID, mustUUID(storeID)).Scan(&ok)
	if err != nil {
		e.t.Fatal(err)
	}
	return ok
}

// sellerWithStore is a seller with a store (invites need one).
func (e *env) sellerWithStore(label string) (token, storeID string) {
	e.t.Helper()
	tok := e.seller(label)
	var st id
	e.want(201, "POST", "/store", map[string]any{"name": label + " Store"}, tok).into(e.t, &st)
	// Going live needs a verified business, which nothing can grant yet, so the
	// test opens the store directly: buyer_can_view_store only shows live stores.
	if _, err := e.pool.Exec(context.Background(), `UPDATE store.stores SET status = 'active' WHERE id = $1`, mustUUID(st.ID)); err != nil {
		e.t.Fatal(err)
	}
	return tok, st.ID
}

func (e *env) events(connectionID string) []string {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT event FROM network.iam_binding_events WHERE binding_id = $1 ORDER BY created_at, id`, mustUUID(connectionID))
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var ev string
		if err := rows.Scan(&ev); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, ev)
	}
	return out
}

func TestNetworkLifecycle(t *testing.T) {
	e := newEnv(t)
	seller, storeID := e.sellerWithStore("lifecycle")
	b1 := e.buyer("alpha", true)

	// --- add a buyer by phone ---
	var inv inviteView
	e.want(201, "POST", "/network/invites", map[string]any{"channel": "phone", "phone": b1.phone, "name": "Alpha Stores", "message": "Welcome"}, seller).into(t, &inv)
	if inv.Token == "" || inv.Status != "pending" {
		t.Fatalf("invite: %+v", inv)
	}
	e.want(409, "POST", "/network/invites", map[string]any{"channel": "phone", "phone": b1.phone}, seller) // already pending
	e.want(400, "POST", "/network/invites", map[string]any{"channel": "phone", "phone": "12345"}, seller)  // not a number
	e.want(400, "POST", "/network/invites", map[string]any{"channel": "email", "email": "not-an-email"}, seller)
	e.want(400, "POST", "/network/invites", map[string]any{"channel": "phone"}, seller)

	// The invite shows in the seller's list, without the secret.
	var invites struct {
		Invites []inviteView `json:"invites"`
	}
	e.want(200, "GET", "/network/invites", nil, seller).into(t, &invites)
	if len(invites.Invites) != 1 || invites.Invites[0].Token != "" {
		t.Fatalf("seller's invite list: %+v", invites.Invites)
	}

	// --- the buyer sees and accepts it ---
	var pending struct {
		Invites []struct {
			ID         string `json:"id"`
			SellerName string `json:"seller_name"`
		} `json:"invites"`
	}
	e.want(200, "GET", "/network/invites/pending", nil, b1.token).into(t, &pending)
	if len(pending.Invites) != 1 || pending.Invites[0].ID != inv.ID {
		t.Fatalf("buyer's pending invites: %+v", pending.Invites)
	}
	if e.canView(b1, storeID) {
		t.Fatal("a buyer must not see the store before accepting")
	}
	e.want(200, "POST", "/network/invites/"+inv.ID+"/accept", nil, b1.token)
	e.want(409, "POST", "/network/invites/"+inv.ID+"/accept", nil, b1.token) // already used

	var list buyersList
	e.want(200, "GET", "/network/buyers", nil, seller).into(t, &list)
	if len(list.Buyers) != 1 {
		t.Fatalf("buyers: %+v", list.Buyers)
	}
	conn := list.Buyers[0]
	if conn.Status != "active" || conn.Name != "alpha Stores" || conn.BuyerUserID != authkit.FormatUUID(b1.user.ID.Bytes) {
		t.Fatalf("connection: %+v", conn)
	}
	if !e.canView(b1, storeID) {
		t.Fatal("an active buyer must see the store")
	}
	e.want(409, "POST", "/network/invites", map[string]any{"channel": "phone", "phone": b1.phone}, seller) // already a buyer

	// The buyer sees the seller (with who to chat with), and only while connected.
	var mine struct {
		Sellers []struct {
			Name         string `json:"name"`
			SellerUserID string `json:"seller_user_id"`
			Status       string `json:"status"`
		} `json:"sellers"`
	}
	e.want(200, "GET", "/network/sellers", nil, b1.token).into(t, &mine)
	if len(mine.Sellers) != 1 || mine.Sellers[0].Name != "lifecycle Traders" {
		t.Fatalf("buyer's sellers: %+v", mine.Sellers)
	}

	// --- label and note ---
	e.want(200, "PATCH", "/network/buyers/"+conn.ID, map[string]any{"label": "Alpha - Pune", "note": "pays late"}, seller)
	var one buyerView
	e.want(200, "GET", "/network/buyers/"+conn.ID, nil, seller).into(t, &one)
	if one.Label == nil || *one.Label != "Alpha - Pune" || one.Note == nil || *one.Note != "pays late" {
		t.Fatalf("label/note: %+v", one)
	}
	e.want(200, "GET", "/network/buyers?q=pune", nil, seller).into(t, &list)
	if len(list.Buyers) != 1 {
		t.Fatalf("search by label: %+v", list.Buyers)
	}
	e.want(200, "GET", "/network/buyers?q=zzzz", nil, seller).into(t, &list)
	if len(list.Buyers) != 0 {
		t.Fatalf("search miss: %+v", list.Buyers)
	}

	// --- suspend / unsuspend ---
	e.want(200, "POST", "/network/buyers/"+conn.ID+"/suspend", map[string]any{"reason": "overdue"}, seller).into(t, &one)
	if one.Status != "suspended" || e.canView(b1, storeID) {
		t.Fatalf("suspended: %+v canView=%v", one, e.canView(b1, storeID))
	}
	e.want(200, "GET", "/network/sellers", nil, b1.token).into(t, &mine)
	if len(mine.Sellers) != 0 {
		t.Fatalf("a suspended connection must disappear from the buyer's list: %+v", mine.Sellers)
	}
	// ... unless the chat inbox asks for names, and then it only says "ended".
	e.want(200, "GET", "/network/sellers?include_ended=true", nil, b1.token).into(t, &mine)
	if len(mine.Sellers) != 1 || mine.Sellers[0].Status != "ended" {
		t.Fatalf("include_ended: %+v", mine.Sellers)
	}
	e.want(200, "POST", "/network/buyers/"+conn.ID+"/suspend", nil, seller)   // repeating is fine
	e.want(409, "POST", "/network/buyers/"+conn.ID+"/reconnect", nil, seller) // reconnect is for removed buyers
	// A new invite does not undo a suspension, and the buyer is not told why.
	var relink inviteView
	e.want(201, "POST", "/network/invites", map[string]any{"channel": "link"}, seller).into(t, &relink)
	e.want(403, "POST", "/network/invites/accept", map[string]any{"token": relink.Token}, b1.token)
	if e.canView(b1, storeID) {
		t.Fatal("accepting an invite must not lift a suspension")
	}
	e.want(200, "POST", "/network/buyers/"+conn.ID+"/unsuspend", nil, seller).into(t, &one)
	if one.Status != "active" || !e.canView(b1, storeID) {
		t.Fatalf("unsuspended: %+v", one)
	}
	e.want(200, "POST", "/network/buyers/"+conn.ID+"/unsuspend", nil, seller) // repeating is a no-op

	// --- remove / reconnect ---
	e.want(200, "POST", "/network/buyers/"+conn.ID+"/remove", nil, seller).into(t, &one)
	if one.Status != "removed" || e.canView(b1, storeID) {
		t.Fatalf("removed: %+v", one)
	}
	e.want(409, "POST", "/network/buyers/"+conn.ID+"/unsuspend", nil, seller) // a removed buyer is not "suspended"
	e.want(200, "POST", "/network/buyers/"+conn.ID+"/remove", nil, seller)    // repeating is a no-op
	e.want(200, "GET", "/network/buyers", nil, seller).into(t, &list)
	if len(list.Buyers) != 0 {
		t.Fatalf("removed buyers are hidden by default: %+v", list.Buyers)
	}
	e.want(200, "GET", "/network/buyers?status=removed", nil, seller).into(t, &list)
	if len(list.Buyers) != 1 {
		t.Fatalf("status=removed: %+v", list.Buyers)
	}
	e.want(200, "POST", "/network/buyers/"+conn.ID+"/reconnect", nil, seller).into(t, &one)
	if one.Status != "active" || !e.canView(b1, storeID) || one.Label == nil || *one.Label != "Alpha - Pune" {
		t.Fatalf("reconnected must restore access and keep the label: %+v", one)
	}

	// The whole story is in the history.
	want := []string{"connected", "blocked", "unblocked", "disconnected", "reconnected"}
	got := e.events(conn.ID)
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

func TestNetworkInviteRules(t *testing.T) {
	e := newEnv(t)
	seller, _ := e.sellerWithStore("rules")
	other, _ := e.sellerWithStore("rules-other")

	// Unverified contacts cannot claim an invite just by typing the number in.
	loose := e.buyer("loose", false)
	var inv inviteView
	e.want(201, "POST", "/network/invites", map[string]any{"channel": "phone", "phone": loose.phone}, seller).into(t, &inv)
	var pending struct {
		Invites []id `json:"invites"`
	}
	e.want(200, "GET", "/network/invites/pending", nil, loose.token).into(t, &pending)
	if len(pending.Invites) != 0 {
		t.Fatalf("an unverified phone must not see invites: %+v", pending.Invites)
	}
	e.want(404, "POST", "/network/invites/"+inv.ID+"/accept", nil, loose.token)
	// ... but the secret code works for anyone who holds it.
	e.want(200, "POST", "/network/invites/accept", map[string]any{"token": inv.Token}, loose.token)

	// Someone else's invite is not found, to accept, decline or revoke.
	mine := e.buyer("mine", true)
	var inv2 inviteView
	e.want(201, "POST", "/network/invites", map[string]any{"channel": "email", "email": mine.email}, seller).into(t, &inv2)
	bystander := e.buyer("bystander", true)
	e.want(404, "POST", "/network/invites/"+inv2.ID+"/accept", nil, bystander.token)
	e.want(404, "POST", "/network/invites/"+inv2.ID+"/decline", nil, bystander.token)
	e.want(404, "POST", "/network/invites/"+inv2.ID+"/revoke", nil, other) // another seller's invite
	e.want(404, "POST", "/network/invites/accept", map[string]any{"token": "not-a-real-code"}, bystander.token)
	e.want(200, "POST", "/network/invites/"+inv2.ID+"/decline", nil, mine.token)
	e.want(409, "POST", "/network/invites/"+inv2.ID+"/accept", nil, mine.token)                              // declined
	e.want(201, "POST", "/network/invites", map[string]any{"channel": "email", "email": mine.email}, seller) // a declined invite can be re-sent
	e.want(201, "POST", "/network/invites", map[string]any{"channel": "link"}, seller)

	// Revoke.
	var inv3 inviteView
	e.want(201, "POST", "/network/invites", map[string]any{"channel": "link", "max_uses": 5}, other).into(t, &inv3)
	e.want(200, "POST", "/network/invites/"+inv3.ID+"/revoke", nil, other)
	e.want(409, "POST", "/network/invites/"+inv3.ID+"/revoke", nil, other)
	e.want(409, "POST", "/network/invites/accept", map[string]any{"token": inv3.Token}, bystander.token)

	// Expired invites cannot be accepted, and are marked so.
	var inv4 inviteView
	e.want(201, "POST", "/network/invites", map[string]any{"channel": "link"}, seller).into(t, &inv4)
	if _, err := e.pool.Exec(context.Background(), `UPDATE network.invites SET expires_at = now() - interval '1 minute' WHERE id = $1`, mustUUID(inv4.ID)); err != nil {
		t.Fatal(err)
	}
	e.want(409, "POST", "/network/invites/accept", map[string]any{"token": inv4.Token}, bystander.token)
	var listed struct {
		Invites []inviteView `json:"invites"`
	}
	e.want(200, "GET", "/network/invites?status=expired", nil, seller).into(t, &listed)
	found := false
	for _, i := range listed.Invites {
		found = found || i.ID == inv4.ID
	}
	if !found {
		t.Fatalf("the expired invite should be listed as expired: %+v", listed.Invites)
	}

	// You cannot invite yourself, and a seller account cannot accept as a buyer.
	e.want(403, "POST", "/network/invites/accept", map[string]any{"token": inv3.Token}, seller)
	e.want(401, "GET", "/network/buyers", nil, "")
	noBiz, err := e.store.RegisterUser(context.Background(), db.RegisterUserParams{FullName: "No Biz", Email: "nb-" + e.run + "@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	tok, _ := authkit.IssueAccessToken(authkit.RealClock{}, testSecret, authkit.FormatUUID(noBiz.ID.Bytes), noBiz.TokenVersion)
	e.want(403, "GET", "/network/buyers", nil, tok)
	e.want(403, "GET", "/network/invites/pending", nil, tok)
}

func TestNetworkIsolation(t *testing.T) {
	e := newEnv(t)
	owner, storeID := e.sellerWithStore("owner-net")
	intruder, _ := e.sellerWithStore("intruder-net")
	b := e.buyer("held", true)

	var inv inviteView
	e.want(201, "POST", "/network/invites", map[string]any{"channel": "phone", "phone": b.phone}, owner).into(t, &inv)
	e.want(200, "POST", "/network/invites/"+inv.ID+"/accept", nil, b.token)
	var list buyersList
	e.want(200, "GET", "/network/buyers", nil, owner).into(t, &list)
	conn := list.Buyers[0].ID

	for _, c := range []struct{ method, path string }{
		{"GET", "/network/buyers/" + conn},
		{"PATCH", "/network/buyers/" + conn},
		{"POST", "/network/buyers/" + conn + "/suspend"},
		{"POST", "/network/buyers/" + conn + "/unsuspend"},
		{"POST", "/network/buyers/" + conn + "/remove"},
		{"POST", "/network/buyers/" + conn + "/reconnect"},
	} {
		if r := e.call(c.method, c.path, map[string]any{"label": "hijack"}, intruder); r.Code != 404 {
			t.Errorf("intruder %s %s = %d, want 404", c.method, c.path, r.Code)
		}
	}
	e.want(200, "GET", "/network/buyers", nil, intruder).into(t, &list)
	if len(list.Buyers) != 0 {
		t.Fatalf("intruder sees the owner's buyers: %+v", list.Buyers)
	}
	if !e.canView(b, storeID) {
		t.Fatal("the intruder's attempts must not have changed the connection")
	}
	// A buyer has no way to use the seller's controls.
	e.want(403, "POST", "/network/buyers/"+conn+"/suspend", nil, b.token)
}

// A shared link works exactly max_uses times, even when many buyers use it at once.
func TestNetworkLinkUsedConcurrently(t *testing.T) {
	e := newEnv(t)
	seller, _ := e.sellerWithStore("link-net")
	const uses, racers = 3, 10

	var link inviteView
	e.want(201, "POST", "/network/invites", map[string]any{"channel": "link", "max_uses": uses}, seller).into(t, &link)
	buyers := make([]buyerAcct, racers)
	for i := range buyers {
		buyers[i] = e.buyer(fmt.Sprintf("racer%d", i), true)
	}

	var ok, refused atomic.Int32
	var wg sync.WaitGroup
	for _, b := range buyers {
		wg.Add(1)
		go func(b buyerAcct) {
			defer wg.Done()
			switch r := e.call("POST", "/network/invites/accept", map[string]any{"token": link.Token}, b.token); r.Code {
			case 200:
				ok.Add(1)
			case 409:
				refused.Add(1)
			default:
				t.Errorf("unexpected %d: %s", r.Code, r.Body.Error.External)
			}
		}(b)
	}
	wg.Wait()
	if ok.Load() != uses || refused.Load() != racers-uses {
		t.Fatalf("%d accepted and %d refused, want %d and %d", ok.Load(), refused.Load(), uses, racers-uses)
	}
	var list buyersList
	e.want(200, "GET", "/network/buyers", nil, seller).into(t, &list)
	if len(list.Buyers) != uses {
		t.Fatalf("seller has %d buyers, want %d", len(list.Buyers), uses)
	}

	// The same buyer using a link twice is one connection and one use.
	var link2 inviteView
	e.want(201, "POST", "/network/invites", map[string]any{"channel": "link", "max_uses": 2}, seller).into(t, &link2)
	repeat := e.buyer("repeat", true)
	e.want(200, "POST", "/network/invites/accept", map[string]any{"token": link2.Token}, repeat.token)
	e.want(200, "POST", "/network/invites/accept", map[string]any{"token": link2.Token}, repeat.token)
	other := e.buyer("second", true)
	e.want(200, "POST", "/network/invites/accept", map[string]any{"token": link2.Token}, other.token) // still one use left
}

// Every change to a connection reaches the chat service, so its conversation
// opens, closes and reopens with the connection.
func TestNetworkPushesConnectionStateToChat(t *testing.T) {
	var (
		mu   sync.Mutex
		seen []chatsync.State
	)
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var s chatsync.State
		if r.Header.Get("X-Internal-Token") != "tok" || r.Method != http.MethodPut || json.NewDecoder(r.Body).Decode(&s) != nil ||
			r.URL.Path != "/internal/v1/chat/bindings/"+s.BindingID {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		mu.Lock()
		seen = append(seen, s)
		mu.Unlock()
	}))
	defer stub.Close()
	e := newEnvFull(t, nil, chatsync.New(stub.URL, "tok", zap.NewNop()))

	seller, _ := e.sellerWithStore("chatsync")
	b := e.buyer("chatbuyer", true)
	var inv inviteView
	e.want(201, "POST", "/network/invites", map[string]any{"channel": "phone", "phone": b.phone, "name": "Chat Buyer"}, seller).into(t, &inv)
	e.want(200, "POST", "/network/invites/"+inv.ID+"/accept", nil, b.token)

	var list buyersList
	e.want(200, "GET", "/network/buyers", nil, seller).into(t, &list)
	conn := list.Buyers[0]

	last := func(want string) chatsync.State {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if len(seen) == 0 || seen[len(seen)-1].Status != want {
			t.Fatalf("want a push with status %q, pushes: %+v", want, seen)
		}
		return seen[len(seen)-1]
	}
	first := last("active")
	if first.BindingID != conn.ID || first.BuyerUserID != authkit.FormatUUID(b.user.ID.Bytes) || first.SellerID == first.BuyerID || first.SellerUserID == "" || first.ChangedAt.IsZero() {
		t.Fatalf("payload: %+v (connection %s)", first, conn.ID)
	}
	e.want(200, "POST", "/network/buyers/"+conn.ID+"/suspend", nil, seller)
	if s := last("blocked"); !s.ChangedAt.After(first.ChangedAt) {
		t.Fatalf("a newer change must carry a newer timestamp: %v vs %v", s.ChangedAt, first.ChangedAt)
	}
	e.want(200, "POST", "/network/buyers/"+conn.ID+"/unsuspend", nil, seller)
	last("active")
	e.want(200, "POST", "/network/buyers/"+conn.ID+"/remove", nil, seller)
	last("disconnected")

	// A chat outage never fails the seller's request.
	stub.Close()
	e.want(200, "POST", "/network/buyers/"+conn.ID+"/reconnect", nil, seller)
}
