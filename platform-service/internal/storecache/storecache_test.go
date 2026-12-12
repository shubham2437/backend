package storecache

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/localbizconnect/platform-service/internal/platform/cache"
	"github.com/localbizconnect/platform-service/internal/platform/httpx"
	"github.com/localbizconnect/platform-service/internal/platform/redistest"
)

// The key names and lifetimes are a contract with the people who read Redis:
// pin them.
func TestKeysAndTTLsMatchThePlan(t *testing.T) {
	keys := map[string]string{
		KeyCategories():                    "categories",
		KeyStore("S"):                      "store:S",
		KeyStoreSections("S"):              "store:S:sections",
		KeyStoreVersion("S"):               "store:S:ver",
		KeyProduct("P"):                    "product:P",
		KeyProductPage("S", 7, "all", 2):   "store:S:v7:products:all:2",
		KeyProductPage("S", 7, "sec-1", 1): "store:S:v7:products:sec-1:1",
		KeyAccess("B", "S"):                "access:B:S",
		KeyStock("V"):                      "stock:V",
		KeySellerStore("BIZ"):              "store:biz:BIZ",
	}
	for got, want := range keys {
		if got != want {
			t.Errorf("key = %q, want %q", got, want)
		}
	}
	ttls := map[string][2]time.Duration{
		"categories":   {CategoriesTTL, 24 * time.Hour},
		"store":        {StoreTTL, 10 * time.Minute},
		"sections":     {SectionsTTL, 10 * time.Minute},
		"product":      {ProductTTL, 10 * time.Minute},
		"product list": {ProductListTTL, 5 * time.Minute},
		"access":       {AccessTTL, 30 * time.Second},
	}
	for name, d := range ttls {
		if d[0] != d[1] {
			t.Errorf("%s TTL = %v, want %v", name, d[0], d[1])
		}
	}
	if StockTTL < 30*time.Second || StockTTL > 60*time.Second {
		t.Errorf("stock TTL = %v, want 30-60s", StockTTL)
	}
}

func uuid(b byte) pgtype.UUID {
	return pgtype.UUID{Bytes: [16]byte{b, byte(time.Now().UnixNano()), byte(time.Now().UnixNano() >> 8), byte(time.Now().UnixNano() >> 16)}, Valid: true}
}

func TestInvalidationClearsExactlyWhatThePlanSays(t *testing.T) {
	client, mr := redistest.New(t)
	raw := cache.NewRedis(client)
	mc := New(raw)
	ctx := context.Background()

	store, biz, product, buyer := uuid(1), uuid(2), uuid(3), uuid(4)
	s, b, p, by := httpx.ID(store), httpx.ID(biz), httpx.ID(product), httpx.ID(buyer)
	setAll := func() {
		for _, k := range []string{
			KeyCategories(), KeyStore(s), KeyStoreSections(s), KeyProduct(p), KeySellerStore(b), KeyAccess(by, s),
			KeyProductPage(s, 1, "all", 1), KeyStock("V"),
		} {
			raw.Set(ctx, k, []byte("x"), time.Hour)
		}
	}
	has := func(k string) bool { _, ok := raw.Get(ctx, k); return ok }

	// Store or business edited: the profile and the seller's lookup, nothing else.
	setAll()
	mc.StoreChanged(ctx, store, biz)
	if has(KeyStore(s)) || has(KeySellerStore(b)) {
		t.Error("StoreChanged must clear the store profile and the seller lookup")
	}
	for _, k := range []string{KeyStoreSections(s), KeyProduct(p), KeyAccess(by, s), KeyCategories(), KeyStock("V")} {
		if !has(k) {
			t.Errorf("StoreChanged must not clear %s", k)
		}
	}

	// Section edited: the sections and, through the version, every page.
	setAll()
	v0 := mc.ProductListVersion(ctx, s)
	mc.SectionsChanged(ctx, store)
	if has(KeyStoreSections(s)) {
		t.Error("SectionsChanged must clear the sections")
	}
	if v1 := mc.ProductListVersion(ctx, s); v1 != v0+1 {
		t.Errorf("SectionsChanged must bump the list version: %d -> %d", v0, v1)
	}
	if !has(KeyStore(s)) || !has(KeyProduct(p)) {
		t.Error("SectionsChanged must not clear the profile or a product")
	}

	// Product changed: its detail, and every list page via the version.
	setAll()
	v0 = mc.ProductListVersion(ctx, s)
	raw.Set(ctx, KeyProductPage(s, v0, "all", 1), []byte("a cached page"), time.Hour)
	mc.ProductChanged(ctx, store, product)
	if has(KeyProduct(p)) {
		t.Error("ProductChanged must clear the product")
	}
	if v1 := mc.ProductListVersion(ctx, s); v1 != v0+1 {
		t.Errorf("ProductChanged must bump the list version: %d -> %d", v0, v1)
	}
	// The old pages are unreachable, not deleted: nothing has to find them.
	if !has(KeyProductPage(s, v0, "all", 1)) {
		t.Error("old pages are left to expire; deleting them would mean finding them")
	}
	if has(KeyProductPage(s, mc.ProductListVersion(ctx, s), "all", 1)) {
		t.Error("the current version has no cached pages yet")
	}

	// Connection suspended or removed: that buyer's access key only.
	setAll()
	mc.AccessChanged(ctx, buyer, store)
	if has(KeyAccess(by, s)) {
		t.Error("AccessChanged must clear the access key")
	}
	if !has(KeyStore(s)) {
		t.Error("AccessChanged must not clear the store")
	}

	// Categories edited.
	setAll()
	mc.CategoriesChanged(ctx)
	if has(KeyCategories()) || !has(KeyStore(s)) {
		t.Error("CategoriesChanged clears only the category tree")
	}

	if mr != nil { // keys really are namespaced cache:*
		for _, k := range mr.Keys() {
			if !strings.HasPrefix(k, "cache:") {
				t.Errorf("key %q is outside the cache: namespace", k)
			}
		}
	}
}

func TestNilCacheIsHarmless(t *testing.T) {
	var mc *Cache
	ctx := context.Background()
	mc.CategoriesChanged(ctx)
	mc.StoreChanged(ctx, uuid(1), uuid(2))
	mc.SectionsChanged(ctx, uuid(1))
	mc.ProductChanged(ctx, uuid(1), uuid(3))
	mc.AccessChanged(ctx, uuid(4), uuid(1))
	if v := mc.ProductListVersion(ctx, "S"); v != 0 {
		t.Errorf("no cache: version = %d, want 0", v)
	}
	if _, ok := mc.Raw().Get(ctx, "k"); ok {
		t.Error("no cache must never hit")
	}
}
