package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/redis/go-redis/v9"

	"github.com/localbizconnect/platform-service/internal/platform/authkit"
	"github.com/localbizconnect/platform-service/internal/platform/cache"
	"github.com/localbizconnect/platform-service/internal/platform/redistest"
	"github.com/localbizconnect/platform-service/internal/storecache"
)

// The storefront on real Postgres and a real (or in-memory) Redis: what is
// cached, that a buyer's special price never reaches another buyer, that every
// kind of edit shows up at once, and that Redis being down changes nothing.

type shop struct {
	e                     *env
	rc                    *redis.Client
	seller, storeID       string
	catID                 string
	sugar, rice           string // product ids
	sugarVariant, riceVar string
	sectionID             string
	buyer1, buyer2        buyerAcct
}

func newShop(t *testing.T) *shop {
	t.Helper()
	rc, _ := redistest.New(t)
	e := newEnvWith(t, storecache.New(cache.NewRedis(rc)))
	tok, storeID := e.sellerWithStore("shop")
	s := &shop{e: e, rc: rc, seller: tok, storeID: storeID}

	var cats struct {
		Categories []id `json:"categories"`
	}
	e.want(200, "GET", "/catalog/categories", nil, tok).into(t, &cats)
	s.catID = cats.Categories[0].ID
	var sec id
	e.want(201, "POST", "/store/sections", map[string]any{"name": "Staples"}, tok).into(t, &sec)
	s.sectionID = sec.ID

	mk := func(title, sku, price string) (string, string) {
		var p struct {
			ID       string `json:"id"`
			Variants []id   `json:"variants"`
		}
		e.want(201, "POST", "/catalog/products", map[string]any{
			"title": title, "category_id": s.catID, "section_id": sec.ID, "unit": "pack",
			"variant": map[string]any{"sku": sku, "base_price": price, "mrp": "100.00", "price_tiers": []map[string]any{{"min_qty": 10, "price": "40.00"}}},
		}, tok).into(t, &p)
		e.want(200, "POST", "/catalog/products/"+p.ID+"/publish", nil, tok)
		return p.ID, p.Variants[0].ID
	}
	s.sugar, s.sugarVariant = mk("Sugar 1kg", "SUG", "50.00")
	s.rice, s.riceVar = mk("Rice 5kg", "RICE", "80.00")

	s.buyer1, s.buyer2 = e.buyer("one", true), e.buyer("two", true)
	for _, b := range []buyerAcct{s.buyer1, s.buyer2} {
		var inv inviteView
		e.want(201, "POST", "/network/invites", map[string]any{"channel": "link"}, tok).into(t, &inv)
		e.want(200, "POST", "/network/invites/accept", map[string]any{"token": inv.Token}, b.token)
	}
	return s
}

func (s *shop) get(path string, b buyerAcct) resp {
	return s.e.call("GET", "/stores/"+s.storeID+path, nil, b.token)
}

func (s *shop) key(k string) (string, bool) {
	v, err := s.rc.Get(context.Background(), "cache:"+k).Result()
	return v, err == nil
}

type cardView struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	Price        string `json:"price"`
	SpecialPrice bool   `json:"special_price"`
	StockStatus  string `json:"stock_status"`
}

func (s *shop) products(b buyerAcct, query string) []cardView {
	s.e.t.Helper()
	r := s.get("/products"+query, b)
	if r.Code != 200 {
		s.e.t.Fatalf("list products: %d %s", r.Code, r.Body.Error.External)
	}
	var out struct {
		Products []cardView `json:"products"`
	}
	r.into(s.e.t, &out)
	return out.Products
}

func priceOf(cards []cardView, title string) (cardView, bool) {
	for _, c := range cards {
		if c.Title == title {
			return c, true
		}
	}
	return cardView{}, false
}

func TestStorefrontCachesSharedDataAndNothingPerBuyer(t *testing.T) {
	s := newShop(t)
	e := s.e

	// The store page: header and shelves, then the keys exist with the planned names.
	var page struct {
		Name         string `json:"name"`
		BusinessName string `json:"business_name"`
		Sections     []id   `json:"sections"`
	}
	e.want(200, "GET", "/stores/"+s.storeID, nil, s.buyer1.token).into(t, &page)
	if page.Name != "shop Store" || page.BusinessName != "shop Traders" || len(page.Sections) != 1 {
		t.Fatalf("store page: %+v", page)
	}
	for _, k := range []string{"store:" + s.storeID, "store:" + s.storeID + ":sections", "access:" + httpID(s.buyer1) + ":" + s.storeID} {
		if _, ok := s.key(k); !ok {
			t.Errorf("expected cache:%s after the store page", k)
		}
	}

	// The product list and a product detail: cached under their keys.
	list := s.products(s.buyer1, "")
	if len(list) != 2 {
		t.Fatalf("list: %+v", list)
	}
	ver, _ := s.rc.Get(context.Background(), "cache:store:"+s.storeID+":ver").Result()
	if ver == "" {
		t.Fatal("the store's list version counter should exist after a list read")
	}
	if _, ok := s.key("store:" + s.storeID + ":v" + ver + ":products:all:1"); !ok {
		t.Error("expected the product page under cache:store:{id}:v{ver}:products:all:1")
	}
	e.want(200, "GET", "/stores/"+s.storeID+"/products/"+s.sugar, nil, s.buyer1.token)
	if _, ok := s.key("product:" + s.sugar); !ok {
		t.Error("expected cache:product:{id}")
	}
	if _, ok := s.key("stock:" + s.sugarVariant); !ok {
		t.Error("expected cache:stock:{variant}")
	}

	// A special price for buyer one only.
	var binding string
	if err := e.pool.QueryRow(context.Background(),
		`SELECT d.id::text FROM network.iam_binding d WHERE d.buyer_id = $1`, s.buyer1.biz.ID).Scan(&binding); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO catalog.iam_binding_prices (binding_id, variant_id, price) VALUES ($1, $2, 42.00)`,
		mustUUID(binding), mustUUID(s.sugarVariant)); err != nil {
		t.Fatal(err)
	}

	one, _ := priceOf(s.products(s.buyer1, ""), "Sugar 1kg")
	two, _ := priceOf(s.products(s.buyer2, ""), "Sugar 1kg")
	if one.Price != "42.00" || !one.SpecialPrice {
		t.Fatalf("buyer one should see the special price: %+v", one)
	}
	if two.Price != "50.00" || two.SpecialPrice {
		t.Fatalf("buyer two must see the base price, never buyer one's: %+v", two)
	}
	// ... and the shared copy in Redis holds the base price only.
	for _, k := range s.scan("store:" + s.storeID + ":v*") {
		raw, _ := s.rc.Get(context.Background(), k).Result()
		if strings.Contains(raw, "42.00") {
			t.Fatalf("a special price leaked into the shared cache entry %s", k)
		}
	}
	var detail struct {
		Variants []struct {
			Price        string `json:"price"`
			SpecialPrice bool   `json:"special_price"`
			PriceTiers   []any  `json:"price_tiers"`
		} `json:"variants"`
	}
	e.want(200, "GET", "/stores/"+s.storeID+"/products/"+s.sugar, nil, s.buyer1.token).into(t, &detail)
	if v := detail.Variants[0]; v.Price != "42.00" || !v.SpecialPrice || len(v.PriceTiers) != 0 {
		t.Fatalf("buyer one's detail: %+v", v)
	}
	e.want(200, "GET", "/stores/"+s.storeID+"/products/"+s.sugar, nil, s.buyer2.token).into(t, &detail)
	if v := detail.Variants[0]; v.Price != "50.00" || v.SpecialPrice || len(v.PriceTiers) != 1 {
		t.Fatalf("buyer two's detail (base price and the bulk tier): %+v", v)
	}

	// Nothing exact is ever cached: no stock counts or reservations anywhere.
	for _, k := range s.scan("*") {
		raw, _ := s.rc.Get(context.Background(), k).Result()
		for _, banned := range []string{"on_hand", "reserved", "\"available\""} {
			if strings.Contains(raw, banned) {
				t.Fatalf("cache entry %s contains %q: exact stock must never be cached", k, banned)
			}
		}
	}
}

func httpID(b buyerAcct) string { return authkit.FormatUUID(b.biz.ID.Bytes) }

func (s *shop) scan(pattern string) []string {
	s.e.t.Helper()
	keys, err := s.rc.Keys(context.Background(), "cache:"+pattern).Result()
	if err != nil {
		s.e.t.Fatal(err)
	}
	for i, k := range keys {
		keys[i] = strings.TrimPrefix(k, "cache:")
	}
	return keys
}

// Every kind of edit is visible at once, even though the data was cached a moment ago.
func TestStorefrontShowsEditsImmediately(t *testing.T) {
	s := newShop(t)
	e := s.e
	e.want(200, "GET", "/stores/"+s.storeID, nil, s.buyer1.token) // warm every cache
	s.products(s.buyer1, "")
	e.want(200, "GET", "/stores/"+s.storeID+"/products/"+s.sugar, nil, s.buyer1.token)

	// A price edit: the cached page and the cached product must not serve the old price.
	var detail struct {
		Variants []id `json:"variants"`
	}
	e.want(200, "GET", "/catalog/products/"+s.sugar, nil, s.seller).into(t, &detail)
	e.want(200, "PATCH", "/catalog/products/"+s.sugar+"/variants/"+s.sugarVariant, map[string]any{"base_price": "45.00", "mrp": "100.00"}, s.seller)
	if c, _ := priceOf(s.products(s.buyer1, ""), "Sugar 1kg"); c.Price != "45.00" {
		t.Fatalf("page after a price edit: %+v", c)
	}
	var d struct {
		Variants []struct {
			Price string `json:"price"`
		} `json:"variants"`
	}
	e.want(200, "GET", "/stores/"+s.storeID+"/products/"+s.sugar, nil, s.buyer1.token).into(t, &d)
	if d.Variants[0].Price != "45.00" {
		t.Fatalf("product after a price edit: %+v", d)
	}

	// A title edit.
	e.want(200, "PATCH", "/catalog/products/"+s.sugar, map[string]any{"title": "Sugar 1kg Premium"}, s.seller)
	if _, ok := priceOf(s.products(s.buyer1, ""), "Sugar 1kg Premium"); !ok {
		t.Fatal("renamed product missing from the list")
	}

	// Pausing hides the product from the list and the detail at once; publishing brings it back.
	e.want(200, "POST", "/catalog/products/"+s.rice+"/pause", nil, s.seller)
	if _, ok := priceOf(s.products(s.buyer1, ""), "Rice 5kg"); ok {
		t.Fatal("a paused product is still in the cached list")
	}
	e.want(404, "GET", "/stores/"+s.storeID+"/products/"+s.rice, nil, s.buyer1.token)
	e.want(200, "POST", "/catalog/products/"+s.rice+"/publish", nil, s.seller)
	if _, ok := priceOf(s.products(s.buyer1, ""), "Rice 5kg"); !ok {
		t.Fatal("a re-published product is missing")
	}
	e.want(200, "POST", "/catalog/products/"+s.rice+"/archive", nil, s.seller)
	e.want(404, "GET", "/stores/"+s.storeID+"/products/"+s.rice, nil, s.buyer1.token)

	// A tier edit.
	e.want(200, "PUT", "/catalog/products/"+s.sugar+"/variants/"+s.sugarVariant+"/tiers", map[string]any{"tiers": []map[string]any{{"min_qty": 5, "price": "40.00"}}}, s.seller)
	var td struct {
		Variants []struct {
			PriceTiers []struct {
				MinQty int `json:"min_qty"`
			} `json:"price_tiers"`
		} `json:"variants"`
	}
	e.want(200, "GET", "/stores/"+s.storeID+"/products/"+s.sugar, nil, s.buyer1.token).into(t, &td)
	if len(td.Variants[0].PriceTiers) != 1 || td.Variants[0].PriceTiers[0].MinQty != 5 {
		t.Fatalf("tiers after an edit: %+v", td)
	}

	// Sections: a rename shows up in the store page and a delete unshelves products.
	e.want(200, "PATCH", "/store/sections/"+s.sectionID, map[string]any{"name": "Grains"}, s.seller)
	var page struct {
		Sections []struct {
			Name string `json:"name"`
		} `json:"sections"`
	}
	e.want(200, "GET", "/stores/"+s.storeID, nil, s.buyer1.token).into(t, &page)
	if len(page.Sections) != 1 || page.Sections[0].Name != "Grains" {
		t.Fatalf("sections after a rename: %+v", page)
	}
	if got := s.products(s.buyer1, "?section_id="+s.sectionID); len(got) == 0 {
		t.Fatal("the shelf should list its products")
	}
	e.want(200, "DELETE", "/store/sections/"+s.sectionID, nil, s.seller)
	if got := s.products(s.buyer1, "?section_id="+s.sectionID); len(got) != 0 {
		t.Fatalf("a deleted shelf must be empty, got %+v", got)
	}
	e.want(200, "GET", "/stores/"+s.storeID, nil, s.buyer1.token).into(t, &page)
	if len(page.Sections) != 0 {
		t.Fatalf("sections after a delete: %+v", page)
	}

	// Store and business edits: the profile carries both.
	e.want(200, "PATCH", "/store", map[string]any{"tagline": "Fresh stock daily", "name": "Shop Prime"}, s.seller)
	var sp struct {
		Name    string  `json:"name"`
		Tagline *string `json:"tagline"`
	}
	e.want(200, "GET", "/stores/"+s.storeID, nil, s.buyer1.token).into(t, &sp)
	if sp.Name != "Shop Prime" || sp.Tagline == nil || *sp.Tagline != "Fresh stock daily" {
		t.Fatalf("store profile after an edit: %+v", sp)
	}
	// A business edit goes through the handler too, which clears the profile (it carries the business name).
	micro := time.Now().UnixNano() / 1000
	e.want(200, "PUT", "/business", map[string]any{
		"business_name": "Renamed Traders", "gstin": gstinFor(micro), "phone": phoneFor(micro),
		"address": map[string]any{"line1": "12 MG Road", "city": "Pune", "state": "Maharashtra", "pincode": "411001"},
	}, s.seller)
	var bp struct {
		BusinessName string `json:"business_name"`
	}
	e.want(200, "GET", "/stores/"+s.storeID, nil, s.buyer1.token).into(t, &bp)
	if bp.BusinessName != "Renamed Traders" {
		t.Fatalf("the cached store profile kept the old business name: %q", bp.BusinessName)
	}
}

// gstinFor and phoneFor make values that are valid and, for any call, unique.
func gstinFor(n int64) string {
	letters := func(x int64, k int) string {
		out := make([]byte, k)
		for i := range out {
			out[i] = byte('A' + x%26)
			x /= 26
		}
		return string(out)
	}
	return fmt.Sprintf("27%s%04d%s1Z5", letters(n, 5), n/26/26/26/26/26%10000, letters(n/7, 1))
}

func phoneFor(n int64) string { return fmt.Sprintf("9%09d", n%1_000_000_000) }

// Suspending, removing a buyer or pausing the store takes effect on the very next request.
func TestStorefrontAccessChangesApplyAtOnce(t *testing.T) {
	s := newShop(t)
	e := s.e
	e.want(200, "GET", "/stores/"+s.storeID, nil, s.buyer1.token) // caches the allow
	if _, ok := s.key("access:" + httpID(s.buyer1) + ":" + s.storeID); !ok {
		t.Fatal("the allow should be cached")
	}
	var list buyersList
	e.want(200, "GET", "/network/buyers", nil, s.seller).into(t, &list)
	conn := map[string]string{}
	for _, b := range list.Buyers {
		conn[b.BuyerUserID] = b.ID
	}
	c1 := conn[authkit.FormatUUID(s.buyer1.user.ID.Bytes)]

	e.want(200, "POST", "/network/buyers/"+c1+"/suspend", nil, s.seller)
	if _, ok := s.key("access:" + httpID(s.buyer1) + ":" + s.storeID); ok {
		t.Fatal("suspending must delete the cached access key in the same request")
	}
	e.want(404, "GET", "/stores/"+s.storeID, nil, s.buyer1.token)
	e.want(404, "GET", "/stores/"+s.storeID+"/products", nil, s.buyer1.token)
	e.want(200, "GET", "/stores/"+s.storeID, nil, s.buyer2.token) // the other buyer is unaffected

	e.want(200, "POST", "/network/buyers/"+c1+"/unsuspend", nil, s.seller)
	e.want(200, "GET", "/stores/"+s.storeID, nil, s.buyer1.token)
	e.want(200, "POST", "/network/buyers/"+c1+"/remove", nil, s.seller)
	e.want(404, "GET", "/stores/"+s.storeID+"/products", nil, s.buyer1.token)
	e.want(200, "POST", "/network/buyers/"+c1+"/reconnect", nil, s.seller)
	e.want(200, "GET", "/stores/"+s.storeID+"/products", nil, s.buyer1.token)

	// Pausing the store hides it from everyone at once; resuming brings it back.
	// (Going live needs a verified business, so flip the store to active/paused directly,
	// then edit through the handler for the pause, which is the path that clears the key.)
	e.want(200, "PATCH", "/store", map[string]any{"status": "paused"}, s.seller)
	e.want(404, "GET", "/stores/"+s.storeID, nil, s.buyer2.token)
	e.want(404, "GET", "/stores/"+s.storeID+"/products", nil, s.buyer2.token)
	if _, err := e.pool.Exec(context.Background(), `UPDATE store.stores SET status = 'active' WHERE id = $1`, mustUUID(s.storeID)); err != nil {
		t.Fatal(err)
	}
	// The store profile (with its status) was cached with the paused value; clear it the way a real edit would.
	s.rc.Del(context.Background(), "cache:store:"+s.storeID, "cache:store:biz:"+s.sellerBusiness())
	e.want(200, "GET", "/stores/"+s.storeID, nil, s.buyer2.token)

	// Everything is a plain 404 for someone with no connection, a seller, or a bad id.
	stranger := e.buyer("stranger", true)
	e.want(404, "GET", "/stores/"+s.storeID, nil, stranger.token)
	e.want(404, "GET", "/stores/"+s.storeID+"/products/"+s.sugar, nil, stranger.token)
	e.want(404, "GET", "/stores/00000000-0000-0000-0000-000000000000", nil, s.buyer1.token)
	e.want(404, "GET", "/stores/not-a-uuid", nil, s.buyer1.token)
	e.want(404, "GET", "/stores/"+s.storeID, nil, s.seller) // a seller account is not a buyer
	e.want(401, "GET", "/stores/"+s.storeID, nil, "")
}

// sellerBusiness is the id of the business that owns the store.
func (s *shop) sellerBusiness() string {
	var b pgtype.UUID
	if err := s.e.pool.QueryRow(context.Background(), `SELECT business_id FROM store.stores WHERE id = $1`, mustUUID(s.storeID)).Scan(&b); err != nil {
		s.e.t.Fatal(err)
	}
	return authkit.FormatUUID(b.Bytes)
}

// A cached product belongs to its own store only: another store's id in the path is a 404.
func TestStorefrontProductsAreScopedToTheirStore(t *testing.T) {
	s := newShop(t)
	other := newShop(t)
	// buyer1 is connected to s only. Warm s's product cache, then ask for it through another store.
	s.e.want(200, "GET", "/stores/"+s.storeID+"/products/"+s.sugar, nil, s.buyer1.token)
	// A buyer of the other store asking for s's product through their own store id:
	if r := other.e.call("GET", "/stores/"+other.storeID+"/products/"+s.sugar, nil, other.buyer1.token); r.Code != 404 {
		t.Fatalf("a product of another store through my store = %d, want 404 (it is cached by product id)", r.Code)
	}
}

// Stock status is cached for 45 s, is display only, and never shows a count.
func TestStorefrontStockStatusIsCachedForDisplayOnly(t *testing.T) {
	rc, mr := redistest.New(t)
	e := newEnvWith(t, storecache.New(cache.NewRedis(rc)))
	tok, storeID := e.sellerWithStore("stock")
	var cats struct {
		Categories []id `json:"categories"`
	}
	e.want(200, "GET", "/catalog/categories", nil, tok).into(t, &cats)
	var p struct {
		ID       string `json:"id"`
		Variants []id   `json:"variants"`
	}
	e.want(201, "POST", "/catalog/products", map[string]any{"title": "Salt", "category_id": cats.Categories[0].ID,
		"variant": map[string]any{"sku": "SALT", "base_price": "20.00"}}, tok).into(t, &p)
	e.want(200, "POST", "/catalog/products/"+p.ID+"/publish", nil, tok)
	var w id
	e.want(201, "POST", "/inventory/warehouses", map[string]any{"name": "Godown", "address": map[string]any{"line1": "Plot 5 MIDC", "city": "Pune", "state": "MH", "pincode": "411019"}}, tok).into(t, &w)
	b := e.buyer("stocky", true)
	var inv inviteView
	e.want(201, "POST", "/network/invites", map[string]any{"channel": "link"}, tok).into(t, &inv)
	e.want(200, "POST", "/network/invites/accept", map[string]any{"token": inv.Token}, b.token)

	status := func() string {
		var out struct {
			Products []cardView `json:"products"`
		}
		e.want(200, "GET", "/stores/"+storeID+"/products", nil, b.token).into(t, &out)
		raw, _ := json.Marshal(out)
		if strings.Contains(string(raw), "on_hand") || strings.Contains(string(raw), "available") {
			t.Fatalf("a buyer must never see counts: %s", raw)
		}
		return out.Products[0].StockStatus
	}
	if got := status(); got != "out_of_stock" {
		t.Fatalf("no stock yet: %q", got)
	}
	e.want(201, "PUT", "/inventory/stock/"+p.Variants[0].ID+"/"+w.ID+"/opening", map[string]any{"quantity": 100, "reorder_level": 10}, tok)
	if got := status(); got != "out_of_stock" {
		t.Fatalf("stock status is cached for display (<= 60 s): %q", got)
	}
	if mr != nil {
		mr.FastForward(61 * time.Second)
		if got := status(); got != "in_stock" {
			t.Fatalf("after the TTL it must refresh: %q", got)
		}
	} else {
		rc.Del(context.Background(), "cache:stock:"+p.Variants[0].ID)
		if got := status(); got != "in_stock" {
			t.Fatalf("after the key is gone it must refresh: %q", got)
		}
	}
	// ... and the seller's own view is exact and never cached.
	var seen struct {
		Variants []struct {
			Available int32 `json:"available"`
		} `json:"variants"`
	}
	e.want(200, "GET", "/catalog/products/"+p.ID, nil, tok).into(t, &seen)
	if seen.Variants[0].Available != 100 {
		t.Fatalf("the seller sees exact stock: %+v", seen)
	}
}

// With Redis gone, every request is served from Postgres and nothing fails.
func TestStorefrontWorksWithRedisDown(t *testing.T) {
	rc, mr := redistest.New(t)
	if mr == nil {
		t.Skip("needs miniredis to shut the server down")
	}
	s := &shop{}
	_ = s
	e := newEnvWith(t, storecache.New(cache.NewRedis(rc)))
	tok, storeID := e.sellerWithStore("down")
	var cats struct {
		Categories []id `json:"categories"`
	}
	e.want(200, "GET", "/catalog/categories", nil, tok).into(t, &cats)
	var p id
	e.want(201, "POST", "/catalog/products", map[string]any{"title": "Tea", "category_id": cats.Categories[0].ID,
		"variant": map[string]any{"sku": "TEA", "base_price": "99.00"}}, tok).into(t, &p)
	e.want(200, "POST", "/catalog/products/"+p.ID+"/publish", nil, tok)
	b := e.buyer("down", true)
	var inv inviteView
	e.want(201, "POST", "/network/invites", map[string]any{"channel": "link"}, tok).into(t, &inv)
	e.want(200, "POST", "/network/invites/accept", map[string]any{"token": inv.Token}, b.token)

	mr.Close() // Redis goes away
	e.want(200, "GET", "/stores/"+storeID, nil, b.token)
	e.want(200, "GET", "/stores/"+storeID+"/products", nil, b.token)
	e.want(200, "GET", "/stores/"+storeID+"/products/"+p.ID, nil, b.token)
	e.want(200, "GET", "/catalog/categories", nil, tok)
	e.want(200, "PATCH", "/catalog/products/"+p.ID, map[string]any{"title": "Tea Gold"}, tok) // writes still succeed
	var out struct {
		Products []cardView `json:"products"`
	}
	e.want(200, "GET", "/stores/"+storeID+"/products", nil, b.token).into(t, &out)
	if out.Products[0].Title != "Tea Gold" {
		t.Fatalf("with no cache every read is fresh: %+v", out.Products)
	}
}
