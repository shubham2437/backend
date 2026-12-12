// Package storecache is the marketplace's cache plan in one place: what is
// cached, under which key, for how long, and which writes clear it.
//
//	key                                          TTL     cleared when
//	cache:categories                             24 h    categories are edited (CategoriesChanged)
//	cache:store:{store_id}                       10 min  the store or the business profile is edited (StoreChanged)
//	cache:store:{store_id}:sections              10 min  a section is added, renamed or deleted (SectionsChanged)
//	cache:product:{product_id}                   10 min  the product, a variant, a tier, an attribute or media changes (ProductChanged)
//	cache:store:{store_id}:v{ver}:products:{section}:{page}
//	                                             5 min   any product of the store changes: the counter
//	                                                     cache:store:{store_id}:ver is bumped, so every page is stale at once
//	cache:access:{buyer_id}:{store_id}           30 s    the connection is suspended or removed (AccessChanged)
//	cache:stock:{variant_id}                     45 s    never: a short TTL is enough (display only)
//	cache:store:biz:{business_id}                10 min  as the store profile (the seller's own lookup)
//
// Only base prices are cached. A buyer's special price (iam_binding_prices) is
// read from Postgres on every request, so one buyer's price can never reach another.
//
// Never cached, on purpose: exact stock counts and reservations (reserving reads
// Postgres with the guarded update), buyer special prices, the seller's own
// product list and dashboard, orders, search, and the chat inbox.
//
// Writes follow one rule: update Postgres first, then delete the key (never
// overwrite it). Every method here is safe on a nil *Cache and never fails: a
// cache problem must not fail a write that already committed.
package storecache

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/localbizconnect/platform-service/internal/platform/cache"
	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/httpx"
)

// TTLs. Each is jittered by +-10% when stored (see cache.Jitter).
const (
	CategoriesTTL  = 24 * time.Hour
	StoreTTL       = 10 * time.Minute
	SectionsTTL    = 10 * time.Minute
	ProductTTL     = 10 * time.Minute
	ProductListTTL = 5 * time.Minute
	AccessTTL      = 30 * time.Second
	StockTTL       = 45 * time.Second // 30-60 s
)

// Key builders. The cache package adds the "cache:" prefix.

func KeyCategories() string                  { return "categories" }
func KeyStore(storeID string) string         { return "store:" + storeID }
func KeyStoreSections(storeID string) string { return "store:" + storeID + ":sections" }
func KeyStoreVersion(storeID string) string  { return "store:" + storeID + ":ver" }
func KeyProduct(productID string) string     { return "product:" + productID }
func KeyStock(variantID string) string       { return "stock:" + variantID }
func KeySellerStore(businessID string) string {
	return "store:biz:" + businessID
}
func KeyAccess(buyerBusinessID, storeID string) string {
	return "access:" + buyerBusinessID + ":" + storeID
}

// KeyProductPage is one page of a store's active products. section is "all" or
// a section id; ver is the store's list version.
func KeyProductPage(storeID string, ver int64, section string, page int) string {
	return fmt.Sprintf("store:%s:v%d:products:%s:%d", storeID, ver, section, page)
}

// Cache is the marketplace cache. The zero value and nil both mean "no cache".
type Cache struct{ c cache.Cache }

func New(c cache.Cache) *Cache { return &Cache{c: c} }

// Raw is the underlying cache (a Nop when there is none), for cache.Remember.
func (s *Cache) Raw() cache.Cache {
	if s == nil || s.c == nil {
		return cache.Nop{}
	}
	return s.c
}

// ProductListVersion is the current list version of a store.
func (s *Cache) ProductListVersion(ctx context.Context, storeID string) int64 {
	return s.Raw().Version(ctx, KeyStoreVersion(storeID))
}

// ---------------------------------------------------------------------------
// invalidation: call after the write has committed
// ---------------------------------------------------------------------------

// CategoriesChanged: an admin edited the category tree.
func (s *Cache) CategoriesChanged(ctx context.Context) {
	s.Raw().Delete(ctx, KeyCategories())
}

// StoreChanged: the store (name, slug, tagline, banner, minimum order, status)
// or its business (name, logo) was edited.
func (s *Cache) StoreChanged(ctx context.Context, storeID, businessID pgtype.UUID) {
	keys := []string{}
	if storeID.Valid {
		keys = append(keys, KeyStore(httpx.ID(storeID)))
	}
	if businessID.Valid {
		keys = append(keys, KeySellerStore(httpx.ID(businessID)))
	}
	s.Raw().Delete(ctx, keys...)
}

// StoreOfBusinessChanged is StoreChanged for a change that only knows the
// business (a business profile edit): it finds the store, if there is one.
func (s *Cache) StoreOfBusinessChanged(ctx context.Context, q db.Querier, businessID pgtype.UUID) {
	if s == nil || s.c == nil {
		return
	}
	st, err := q.GetStoreByBusiness(ctx, businessID)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			// Cannot find the store to clear its key; the 10 minute TTL is the safety net.
			return
		}
		s.StoreChanged(ctx, pgtype.UUID{}, businessID)
		return
	}
	s.StoreChanged(ctx, st.ID, businessID)
}

// SectionsChanged: a section was added, renamed or deleted. Product lists group
// by section, so every page of the store goes stale too.
func (s *Cache) SectionsChanged(ctx context.Context, storeID pgtype.UUID) {
	id := httpx.ID(storeID)
	s.Raw().Delete(ctx, KeyStoreSections(id))
	s.Raw().Bump(ctx, KeyStoreVersion(id))
}

// ProductChanged: a product was published, edited, paused, archived or deleted,
// or its variants, tiers, attributes or media changed. Its detail is dropped and
// every list page of the store goes stale at once.
func (s *Cache) ProductChanged(ctx context.Context, storeID, productID pgtype.UUID) {
	if productID.Valid {
		s.Raw().Delete(ctx, KeyProduct(httpx.ID(productID)))
	}
	s.Raw().Bump(ctx, KeyStoreVersion(httpx.ID(storeID)))
}

// AccessChanged: a buyer's connection to a store was suspended or removed.
// Delete the key in the same code path as the change.
func (s *Cache) AccessChanged(ctx context.Context, buyerBusinessID, storeID pgtype.UUID) {
	s.Raw().Delete(ctx, KeyAccess(httpx.ID(buyerBusinessID), httpx.ID(storeID)))
}
