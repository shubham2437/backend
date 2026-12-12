package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/analytics"
	"github.com/localbizconnect/platform-service/internal/auth"
	"github.com/localbizconnect/platform-service/internal/business"
	"github.com/localbizconnect/platform-service/internal/catalog"
	"github.com/localbizconnect/platform-service/internal/chatsync"
	"github.com/localbizconnect/platform-service/internal/inventory"
	"github.com/localbizconnect/platform-service/internal/network"
	"github.com/localbizconnect/platform-service/internal/platform/authkit"
	"github.com/localbizconnect/platform-service/internal/platform/config"
	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/health"
	"github.com/localbizconnect/platform-service/internal/store"
	"github.com/localbizconnect/platform-service/internal/storecache"
	"github.com/localbizconnect/platform-service/internal/storefront"
)

// These tests drive the real router against Postgres: seller store, catalog
// and inventory end to end, tenant isolation, and the no-overselling guard
// under concurrent requests. They are skipped unless PLATFORM_TEST_DATABASE_URL
// is set, e.g. (after `make up`, as the API's own role):
//
//	PLATFORM_TEST_DATABASE_URL='postgres://main_svc:<pw>@localhost:5438/main_db?sslmode=disable' \
//	  go test ./internal/api -run Seller -v
//
// Each run creates its own uniquely named users and leaves its rows behind
// (the stock ledger is append-only by design), so point it at a development
// or CI database, never production.

const testSecret = "integration-test-secret"

type env struct {
	t      *testing.T
	pool   db.ConnPool
	store  db.Store
	router *gin.Engine
	run    string // unique per test run
}

func newEnv(t *testing.T) *env { return newEnvWith(t, nil) }

// newEnvWith builds the router with the marketplace cache backed by mc (nil = no cache).
func newEnvWith(t *testing.T, mc *storecache.Cache) *env { return newEnvFull(t, mc, nil) }

// newEnvFull also wires the chat sync client (nil = no chat).
func newEnvFull(t *testing.T, mc *storecache.Cache, chat *chatsync.Client) *env {
	t.Helper()
	url := os.Getenv("PLATFORM_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PLATFORM_TEST_DATABASE_URL not set")
	}
	pool, err := db.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st := db.NewStore(pool)
	log := zap.NewNop()
	gin.SetMode(gin.TestMode)
	router := NewRouter(Handlers{
		Health:     &health.Handler{DB: pool},
		Auth:       &auth.Handler{Config: config.Config{JWTSecret: testSecret}, Query: st, Clock: authkit.RealClock{}, Logger: log},
		Business:   &business.Handler{Query: st, Logger: log, Cache: mc},
		Store:      &store.Handler{Query: st, Logger: log, Cache: mc},
		Catalog:    &catalog.Handler{Query: st, Logger: log, Cache: mc},
		Inventory:  &inventory.Handler{Query: st, Logger: log},
		Analytics:  &analytics.Handler{Query: st, Logger: log},
		Network:    &network.Handler{Query: st, Logger: log, Cache: mc, Chat: chat},
		Storefront: &storefront.Handler{Query: st, Logger: log, Cache: mc},
	}, log)
	return &env{t: t, pool: pool, store: st, router: router, run: fmt.Sprintf("%d", time.Now().UnixNano())}
}

type resp struct {
	Code int
	Body struct {
		Status string          `json:"status"`
		Data   json.RawMessage `json:"data"`
		Error  struct {
			Code     string `json:"code"`
			External string `json:"external"`
		} `json:"error"`
	}
}

func (r resp) into(t *testing.T, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Body.Data, v); err != nil {
		t.Fatalf("decode %s: %v", r.Body.Data, err)
	}
}

func (e *env) call(method, path string, body any, token string) resp {
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, "/api/v1"+path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	r := resp{Code: rec.Code}
	_ = json.Unmarshal(rec.Body.Bytes(), &r.Body)
	return r
}

// want fails the test unless the call answered code.
func (e *env) want(code int, method, path string, body any, token string) resp {
	e.t.Helper()
	r := e.call(method, path, body, token)
	if r.Code != code {
		e.t.Fatalf("%s %s: want %d, got %d (%s %s)", method, path, code, r.Code, r.Body.Error.Code, r.Body.Error.External)
	}
	return r
}

type id struct {
	ID string `json:"id"`
}

// seller creates a user with a seller business and returns their token.
func (e *env) seller(label string) string {
	e.t.Helper()
	ctx := context.Background()
	u, err := e.store.RegisterUser(ctx, db.RegisterUserParams{
		FullName: "Seller " + label, Email: fmt.Sprintf("%s-%s@example.test", label, e.run),
	})
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.store.CreateBusiness(ctx, db.CreateBusinessParams{
		OwnerID: u.ID, BusinessType: "seller", LegalName: label + " Traders", DisplayName: label + " Traders",
	}); err != nil {
		e.t.Fatal(err)
	}
	tok, err := authkit.IssueAccessToken(authkit.RealClock{}, testSecret, authkit.FormatUUID(u.ID.Bytes), u.TokenVersion)
	if err != nil {
		e.t.Fatal(err)
	}
	return tok
}

// stocked is one seller with a store, a tracked variant and a warehouse.
type stocked struct {
	token, product, variant, warehouse string
}

func (e *env) stockedSeller(label string) stocked {
	e.t.Helper()
	tok := e.seller(label)
	e.want(201, "POST", "/store", map[string]any{"name": label + " Store"}, tok)
	var cats struct {
		Categories []id `json:"categories"`
	}
	e.want(200, "GET", "/catalog/categories", nil, tok).into(e.t, &cats)
	var p struct {
		ID       string `json:"id"`
		Variants []id   `json:"variants"`
	}
	e.want(201, "POST", "/catalog/products", map[string]any{
		"title": label + " Sugar 1kg", "category_id": cats.Categories[0].ID, "unit": "pack",
		"variant": map[string]any{"sku": "SUG-1", "base_price": "50.00", "mrp": "55.00"},
	}, tok).into(e.t, &p)
	var w id
	e.want(201, "POST", "/inventory/warehouses", map[string]any{
		"name": "Godown", "address": map[string]any{"line1": "Plot 5 MIDC", "city": "Pune", "state": "Maharashtra", "pincode": "411019"},
	}, tok).into(e.t, &w)
	return stocked{token: tok, product: p.ID, variant: p.Variants[0].ID, warehouse: w.ID}
}

func (s stocked) stockPath() string { return "/inventory/stock/" + s.variant + "/" + s.warehouse }

type stockView struct {
	OnHand    int32   `json:"on_hand"`
	Reserved  int32   `json:"reserved"`
	Available int32   `json:"available"`
	AvgCost   *string `json:"avg_cost"`
}

func (e *env) stock(s stocked) stockView {
	e.t.Helper()
	var v stockView
	e.want(200, "GET", s.stockPath(), nil, s.token).into(e.t, &v)
	return v
}

// ledgerSum is SUM(qty_on_hand) over the ledger of one stock row; it must
// always equal on_hand (the invariant the nightly reconcile job will check).
func (e *env) ledgerSum(s stocked) int32 {
	e.t.Helper()
	var sum int32
	row := e.pool.QueryRow(context.Background(),
		`SELECT COALESCE(SUM(qty_on_hand), 0)::int FROM inventory.stock_movements WHERE variant_id = $1 AND warehouse_id = $2`,
		mustUUID(s.variant), mustUUID(s.warehouse))
	if err := row.Scan(&sum); err != nil {
		e.t.Fatal(err)
	}
	return sum
}

func mustUUID(s string) pgtype.UUID {
	b, err := authkit.ParseUUID(s)
	if err != nil {
		panic(err)
	}
	return pgtype.UUID{Bytes: b, Valid: true}
}

// ---------------------------------------------------------------------------

func TestSellerFlow(t *testing.T) {
	e := newEnv(t)
	s := e.stockedSeller("flow")

	// Opening count, then a receipt with a unit cost, then a write-off.
	e.want(201, "PUT", s.stockPath()+"/opening", map[string]any{"quantity": 10, "reorder_level": 5}, s.token)
	e.want(409, "PUT", s.stockPath()+"/opening", map[string]any{"quantity": 10}, s.token) // only once

	var rc struct {
		ID string `json:"id"`
	}
	e.want(201, "POST", "/inventory/receipts", map[string]any{
		"warehouse_id": s.warehouse, "supplier_name": "Mill",
		"items": []map[string]any{{"variant_id": s.variant, "quantity": 20, "unit_cost": "42.50"}},
	}, s.token).into(t, &rc)
	if got := e.stock(s).OnHand; got != 10 {
		t.Fatalf("a draft receipt must not move stock, on_hand = %d", got)
	}
	e.want(200, "POST", "/inventory/receipts/"+rc.ID+"/post", nil, s.token)
	e.want(409, "POST", "/inventory/receipts/"+rc.ID+"/post", nil, s.token)
	v := e.stock(s)
	if v.OnHand != 30 || v.Available != 30 || v.AvgCost == nil || *v.AvgCost != "42.50" {
		t.Fatalf("after receipt: %+v", v)
	}

	// A second receipt re-weights the average: (30*42.50 + 10*52.50) / 40 = 45.00.
	var rc2 id
	e.want(201, "POST", "/inventory/receipts", map[string]any{
		"warehouse_id": s.warehouse, "items": []map[string]any{{"variant_id": s.variant, "quantity": 10, "unit_cost": "52.50"}},
	}, s.token).into(t, &rc2)
	e.want(200, "POST", "/inventory/receipts/"+rc2.ID+"/post", nil, s.token)
	if v := e.stock(s); v.OnHand != 40 || *v.AvgCost != "45.00" {
		t.Fatalf("weighted average: %+v", v)
	}

	e.want(200, "POST", "/inventory/adjustments", map[string]any{"variant_id": s.variant, "warehouse_id": s.warehouse, "quantity": -5, "reason": "damaged"}, s.token)
	e.want(409, "POST", "/inventory/adjustments", map[string]any{"variant_id": s.variant, "warehouse_id": s.warehouse, "quantity": -500, "reason": "lost"}, s.token)
	e.want(200, "POST", "/inventory/adjustments", map[string]any{"variant_id": s.variant, "warehouse_id": s.warehouse, "counted": 30}, s.token)
	if v := e.stock(s); v.OnHand != 30 {
		t.Fatalf("after recount: %+v", v)
	}
	if got := e.ledgerSum(s); got != 30 {
		t.Fatalf("ledger sums to %d, on_hand is 30", got)
	}

	// The ledger is append-only.
	if _, err := e.pool.Exec(context.Background(), `UPDATE inventory.stock_movements SET note = 'x' WHERE variant_id = $1`, mustUUID(s.variant)); err == nil {
		t.Fatal("ledger UPDATE must be refused")
	}

	// The product sees its own stock; a stocked product can't be deleted or change unit.
	var prod struct {
		Variants []struct {
			Available   int32  `json:"available"`
			StockStatus string `json:"stock_status"`
		} `json:"variants"`
	}
	e.want(200, "GET", "/catalog/products/"+s.product, nil, s.token).into(t, &prod)
	if prod.Variants[0].Available != 30 || prod.Variants[0].StockStatus != "in_stock" {
		t.Fatalf("product stock summary: %+v", prod.Variants)
	}
	e.want(409, "DELETE", "/catalog/products/"+s.product, nil, s.token)
	e.want(409, "PATCH", "/catalog/products/"+s.product, map[string]any{"unit": "kg"}, s.token)
	e.want(409, "DELETE", "/inventory/warehouses/"+s.warehouse, nil, s.token)

	// Zero it out, then deletes are allowed.
	e.want(200, "POST", "/inventory/adjustments", map[string]any{"variant_id": s.variant, "warehouse_id": s.warehouse, "counted": 0}, s.token)
	e.want(200, "DELETE", "/catalog/products/"+s.product, nil, s.token)
	e.want(404, "GET", "/catalog/products/"+s.product, nil, s.token)
	e.want(200, "DELETE", "/inventory/warehouses/"+s.warehouse, nil, s.token)
}

func TestSellerIsolation(t *testing.T) {
	e := newEnv(t)
	a := e.stockedSeller("owner")
	e.want(201, "PUT", a.stockPath()+"/opening", map[string]any{"quantity": 7}, a.token)
	var rc id
	e.want(201, "POST", "/inventory/receipts", map[string]any{
		"warehouse_id": a.warehouse, "items": []map[string]any{{"variant_id": a.variant, "quantity": 1}},
	}, a.token).into(t, &rc)

	b := e.stockedSeller("intruder")

	// B cannot read or change any of A's data, and every miss looks the same as "no such id".
	for _, c := range []struct {
		method, path string
		body         any
		want         int
	}{
		{"GET", "/catalog/products/" + a.product, nil, 404},
		{"PATCH", "/catalog/products/" + a.product, map[string]any{"title": "hijacked"}, 404},
		{"DELETE", "/catalog/products/" + a.product, nil, 404},
		{"POST", "/catalog/products/" + a.product + "/publish", nil, 404},
		{"DELETE", "/catalog/products/" + a.product + "/variants/" + a.variant, nil, 404},
		{"PUT", "/catalog/products/" + a.product + "/variants/" + a.variant + "/tiers", map[string]any{"tiers": []any{}}, 404},
		{"GET", "/inventory/warehouses/" + a.warehouse, nil, 404},
		{"PATCH", "/inventory/warehouses/" + a.warehouse, map[string]any{"name": "mine now"}, 404},
		{"DELETE", "/inventory/warehouses/" + a.warehouse, nil, 404},
		{"GET", a.stockPath(), nil, 404},
		{"PATCH", a.stockPath(), map[string]any{"reorder_level": 1}, 404},
		{"GET", "/inventory/receipts/" + rc.ID, nil, 404},
		{"POST", "/inventory/receipts/" + rc.ID + "/post", nil, 404},
		{"POST", "/inventory/adjustments", map[string]any{"variant_id": a.variant, "warehouse_id": a.warehouse, "quantity": 5, "reason": "found"}, 404},
		// B's own warehouse with A's variant, and the reverse.
		{"POST", "/inventory/adjustments", map[string]any{"variant_id": a.variant, "warehouse_id": b.warehouse, "quantity": 5, "reason": "found"}, 404},
		{"PUT", "/inventory/stock/" + a.variant + "/" + b.warehouse + "/opening", map[string]any{"quantity": 5}, 404},
		{"POST", "/inventory/receipts", map[string]any{"warehouse_id": b.warehouse, "items": []map[string]any{{"variant_id": a.variant, "quantity": 1}}}, 400},
		{"POST", "/inventory/receipts", map[string]any{"warehouse_id": a.warehouse, "items": []map[string]any{{"variant_id": b.variant, "quantity": 1}}}, 400},
	} {
		if r := e.call(c.method, c.path, c.body, b.token); r.Code != c.want {
			t.Errorf("intruder %s %s: want %d, got %d (%s)", c.method, c.path, c.want, r.Code, r.Body.Error.External)
		}
	}

	// B's lists contain only B's rows, and A is untouched.
	var list struct {
		Stock []stockView `json:"stock"`
	}
	e.want(200, "GET", "/inventory/stock", nil, b.token).into(t, &list)
	if len(list.Stock) != 0 {
		t.Errorf("intruder sees %d of the owner's stock rows", len(list.Stock))
	}
	var prods struct {
		Products []id `json:"products"`
	}
	e.want(200, "GET", "/catalog/products", nil, b.token).into(t, &prods)
	for _, p := range prods.Products {
		if p.ID == a.product {
			t.Error("intruder's product list contains the owner's product")
		}
	}
	if v := e.stock(a); v.OnHand != 7 {
		t.Errorf("owner's stock changed to %d", v.OnHand)
	}

	// Buyers, and users without a business, cannot reach seller endpoints.
	e.want(401, "GET", "/store", nil, "")
	u, err := e.store.RegisterUser(context.Background(), db.RegisterUserParams{FullName: "No Biz", Email: "nobiz-" + e.run + "@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	tok, _ := authkit.IssueAccessToken(authkit.RealClock{}, testSecret, authkit.FormatUUID(u.ID.Bytes), u.TokenVersion)
	e.want(403, "GET", "/store", nil, tok)
	if _, err := e.store.CreateBusiness(context.Background(), db.CreateBusinessParams{OwnerID: u.ID, BusinessType: "buyer", LegalName: "Shop", DisplayName: "Shop"}); err != nil {
		t.Fatal(err)
	}
	e.want(403, "GET", "/store", nil, tok)
	e.want(403, "GET", "/inventory/warehouses", nil, tok)
}

// Many requests race for the same stock: exactly as many succeed as there are
// units, and the books still balance.
func TestNoOverselling(t *testing.T) {
	e := newEnv(t)
	s := e.stockedSeller("race")
	const units, racers = 10, 30
	e.want(201, "PUT", s.stockPath()+"/opening", map[string]any{"quantity": units}, s.token)

	var ok, refused atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := e.call("POST", "/inventory/adjustments",
				map[string]any{"variant_id": s.variant, "warehouse_id": s.warehouse, "quantity": -1, "reason": "lost"}, s.token)
			switch r.Code {
			case 200:
				ok.Add(1)
			case 409:
				refused.Add(1)
			default:
				t.Errorf("unexpected %d: %s", r.Code, r.Body.Error.External)
			}
		}()
	}
	wg.Wait()

	if ok.Load() != units || refused.Load() != racers-units {
		t.Fatalf("%d succeeded and %d were refused, want %d and %d", ok.Load(), refused.Load(), units, racers-units)
	}
	if v := e.stock(s); v.OnHand != 0 {
		t.Fatalf("on_hand = %d, want 0", v.OnHand)
	}
	if got := e.ledgerSum(s); got != 0 {
		t.Fatalf("ledger sums to %d, want 0", got)
	}
}

// Only one of several simultaneous opening counts, and only one of several
// simultaneous posts of the same draft, may take effect.
func TestConcurrentOpeningAndPost(t *testing.T) {
	e := newEnv(t)
	s := e.stockedSeller("once")

	run := func(n int, f func() int) (created, conflicts int) {
		var c, k atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				switch code := f(); code {
				case 200, 201:
					c.Add(1)
				case 409:
					k.Add(1)
				default:
					t.Errorf("unexpected status %d", code)
				}
			}()
		}
		wg.Wait()
		return int(c.Load()), int(k.Load())
	}

	created, conflicts := run(8, func() int {
		return e.call("PUT", s.stockPath()+"/opening", map[string]any{"quantity": 100}, s.token).Code
	})
	if created != 1 || conflicts != 7 {
		t.Fatalf("opening: %d created, %d conflicts", created, conflicts)
	}
	if v := e.stock(s); v.OnHand != 100 {
		t.Fatalf("opening applied more than once: on_hand = %d", v.OnHand)
	}

	var rc id
	e.want(201, "POST", "/inventory/receipts", map[string]any{
		"warehouse_id": s.warehouse, "items": []map[string]any{{"variant_id": s.variant, "quantity": 25, "unit_cost": "10"}},
	}, s.token).into(t, &rc)
	posted, conflicts := run(8, func() int {
		return e.call("POST", "/inventory/receipts/"+rc.ID+"/post", nil, s.token).Code
	})
	if posted != 1 || conflicts != 7 {
		t.Fatalf("post: %d posted, %d conflicts", posted, conflicts)
	}
	if v := e.stock(s); v.OnHand != 125 {
		t.Fatalf("receipt posted more than once: on_hand = %d, want 125", v.OnHand)
	}
	if got := e.ledgerSum(s); got != 125 {
		t.Fatalf("ledger sums to %d, want 125", got)
	}
}

// ?sort=newest lists the most recently listed (published) product first; without it
// the seller's own order applies.
func TestProductListNewestFirst(t *testing.T) {
	e := newEnv(t)
	tok := e.seller("recent")
	e.want(201, "POST", "/store", map[string]any{"name": "Recent Store"}, tok)
	var cats struct {
		Categories []id `json:"categories"`
	}
	e.want(200, "GET", "/catalog/categories", nil, tok).into(t, &cats)

	ids := map[string]string{}
	for _, name := range []string{"Alpha", "Bravo", "Charlie"} {
		var p id
		e.want(201, "POST", "/catalog/products", map[string]any{
			"title": name + " goods", "category_id": cats.Categories[0].ID,
			"variant": map[string]any{"sku": "R-" + name, "base_price": "10"},
		}, tok).into(t, &p)
		ids[name] = p.ID
	}
	// Listed (published) in this order: Alpha, Charlie, Bravo.
	for _, name := range []string{"Alpha", "Charlie", "Bravo"} {
		e.want(200, "POST", "/catalog/products/"+ids[name]+"/publish", nil, tok)
		time.Sleep(15 * time.Millisecond)
	}

	titles := func(path string) []string {
		var out struct {
			Products []struct {
				Title string `json:"title"`
			} `json:"products"`
		}
		e.want(200, "GET", path, nil, tok).into(t, &out)
		var got []string
		for _, p := range out.Products {
			got = append(got, p.Title)
		}
		return got
	}
	got := titles("/catalog/products?status=active&sort=newest&limit=2")
	if len(got) != 2 || got[0] != "Bravo goods" || got[1] != "Charlie goods" {
		t.Fatalf("newest two = %v, want [Bravo goods Charlie goods]", got)
	}
	e.want(400, "GET", "/catalog/products?sort=oldest", nil, tok)
	if all := titles("/catalog/products?sort=newest"); len(all) != 3 {
		t.Fatalf("sort must not drop products: %v", all)
	}
}
