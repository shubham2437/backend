package storefront

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/auth"
	"github.com/localbizconnect/platform-service/internal/platform/apierror"
	"github.com/localbizconnect/platform-service/internal/platform/cache"
	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/httpx"
	"github.com/localbizconnect/platform-service/internal/platform/money"
	"github.com/localbizconnect/platform-service/internal/storecache"
)

func (h *Handler) internal(c *gin.Context, what string, err error) {
	h.Log(c).Error(what, zap.Error(err))
	apierror.RespondWithAPIError(c, "ErrInternalError")
}

func notFound(c *gin.Context) { apierror.RespondWithAPIError(c, "ErrNotFound") }

func optText(t pgtype.Text) *string { return httpx.Text(t) }

// ---------------------------------------------------------------------------
// the gate: who is asking, and may they see this store
// ---------------------------------------------------------------------------

// gate is the result of a passed access check.
type gate struct {
	storeID string
	store   storeProfile
	binding string // the buyer's connection id, for per-buyer prices
}

// pass resolves the buyer and checks they may view the store named in the path.
// It answers the request itself and returns false when they may not.
func (h *Handler) pass(c *gin.Context) (gate, bool) {
	ctx := c.Request.Context()
	user, ok := auth.UserFromContext(c)
	if !ok {
		apierror.RespondWithAPIError(c, "ErrUnauthorized")
		return gate{}, false
	}
	storeUUID, ok := httpx.PathUUID(c, "store_id")
	if !ok {
		return gate{}, false
	}
	storeID := httpx.ID(storeUUID)

	// 1. The caller's business, from the session. (One indexed query; not cached.)
	biz, err := h.Query.GetBusinessByOwner(ctx, user.ID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		notFound(c)
		return gate{}, false
	case err != nil:
		h.internal(c, "storefront: buyer business", err)
		return gate{}, false
	}
	if biz.Status != "active" || biz.BusinessType == "seller" {
		notFound(c)
		return gate{}, false
	}

	// 2. The store profile (cache:store:{id}). A store that is not live, or whose
	//    business is not active, is invisible. This status check is what makes
	//    pausing or closing a store take effect at once: the profile key is
	//    cleared by that very edit.
	profile, err := h.profile(ctx, storeUUID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		notFound(c)
		return gate{}, false
	case err != nil:
		h.internal(c, "storefront: store profile", err)
		return gate{}, false
	}
	if profile.Status != "active" || profile.BusinessStatus != "active" {
		notFound(c)
		return gate{}, false
	}

	// 3. The connection (cache:access:{buyer}:{store}, 30 s). Only an allow is
	//    cached, so a buyer who has just been let in is not stuck behind a cached
	//    refusal; a suspension or removal deletes the key as it happens.
	a, err := cache.Remember(ctx, h.Cache.Raw(), storecache.KeyAccess(httpx.ID(biz.ID), storeID), storecache.AccessTTL, func() (access, error) {
		id, err := h.Query.GetBuyerStoreAccess(ctx, db.GetBuyerStoreAccessParams{BuyerID: biz.ID, ID: storeUUID})
		return access{BindingID: httpx.ID(id)}, err
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		notFound(c)
		return gate{}, false
	case err != nil:
		h.internal(c, "storefront: access check", err)
		return gate{}, false
	}
	return gate{storeID: storeID, store: profile, binding: a.BindingID}, true
}

func (h *Handler) profile(ctx context.Context, storeUUID pgtype.UUID) (storeProfile, error) {
	return cache.Remember(ctx, h.Cache.Raw(), storecache.KeyStore(httpx.ID(storeUUID)), storecache.StoreTTL, func() (storeProfile, error) {
		r, err := h.Query.GetStoreProfile(ctx, storeUUID)
		if err != nil {
			return storeProfile{}, err
		}
		return storeProfile{
			ID: httpx.ID(r.ID), BusinessID: httpx.ID(r.BusinessID), Name: r.Name, Slug: r.Slug,
			Tagline: optText(r.Tagline), BannerKey: optText(r.BannerKey), MinOrderValue: money.Ptr(r.MinOrderValue, 2),
			AcceptsOrders: r.AcceptsOrders, Status: r.StoreStatus,
			BusinessName: r.BusinessName, BusinessLogoKey: optText(r.BusinessLogoKey), BusinessStatus: r.BusinessStatus,
		}, nil
	})
}

// ---------------------------------------------------------------------------
// per-buyer, uncached
// ---------------------------------------------------------------------------

// specialPrices reads this buyer's special prices for the variants, straight
// from Postgres every time. Not cached: a stale value would be a wrong price.
func (h *Handler) specialPrices(ctx context.Context, binding string, variantIDs []string) (map[string]string, error) {
	out := map[string]string{}
	bid, ok := httpx.UUID(binding)
	if !ok || len(variantIDs) == 0 {
		return out, nil
	}
	ids := make([]pgtype.UUID, 0, len(variantIDs))
	for _, v := range variantIDs {
		if u, ok := httpx.UUID(v); ok {
			ids = append(ids, u)
		}
	}
	rows, err := h.Query.ListBindingPrices(ctx, db.ListBindingPricesParams{BindingID: bid, VariantIds: ids})
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[httpx.ID(r.VariantID)] = money.Format(r.Price, 2)
	}
	return out, nil
}

// stockStatuses returns in_stock / low_stock / out_of_stock for each variant,
// from cache:stock:{id} (45 s) and Postgres for what is missing. For DISPLAY
// only: reserving never reads this, it uses the guarded update on Postgres.
func (h *Handler) stockStatuses(ctx context.Context, variantIDs []string) (map[string]string, error) {
	out := make(map[string]string, len(variantIDs))
	if len(variantIDs) == 0 {
		return out, nil
	}
	keys := make([]string, len(variantIDs))
	for i, v := range variantIDs {
		keys[i] = storecache.KeyStock(v)
	}
	hits := h.Cache.Raw().GetMany(ctx, keys)
	var missing []pgtype.UUID
	for i, v := range variantIDs {
		if raw, ok := hits[keys[i]]; ok {
			out[v] = string(raw)
			continue
		}
		if u, ok := httpx.UUID(v); ok {
			missing = append(missing, u)
		}
	}
	if len(missing) == 0 {
		return out, nil
	}
	rows, err := h.Query.ListAvailability(ctx, missing)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		id := httpx.ID(r.VariantID)
		out[id] = r.StockStatus
		h.Cache.Raw().Set(ctx, storecache.KeyStock(id), []byte(r.StockStatus), storecache.StockTTL)
	}
	return out, nil
}

func statusOr(m map[string]string, id string) string {
	if s, ok := m[id]; ok {
		return s
	}
	return "out_of_stock" // unknown variant: do not promise stock
}

// ---------------------------------------------------------------------------
// GET /stores/{store_id}
// ---------------------------------------------------------------------------

// GetStore is the store page: its header (cached) and its shelves (cached).
func (h *Handler) GetStore(c *gin.Context) {
	ctx := c.Request.Context()
	g, ok := h.pass(c)
	if !ok {
		return
	}
	storeUUID, _ := httpx.UUID(g.storeID)
	sections, err := cache.Remember(ctx, h.Cache.Raw(), storecache.KeyStoreSections(g.storeID), storecache.SectionsTTL, func() ([]sectionView, error) {
		rows, err := h.Query.ListStoreSections(ctx, storeUUID)
		if err != nil {
			return nil, err
		}
		out := make([]sectionView, 0, len(rows))
		for _, r := range rows {
			out = append(out, sectionView{ID: httpx.ID(r.ID), Name: r.Name, SortOrder: r.SortOrder})
		}
		return out, nil
	})
	if err != nil {
		h.internal(c, "storefront: sections", err)
		return
	}
	s := g.store
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", StoreResponse{
		ID: s.ID, Name: s.Name, Slug: s.Slug, Tagline: s.Tagline, BannerKey: s.BannerKey, MinOrderValue: s.MinOrderValue,
		AcceptsOrders: s.AcceptsOrders, BusinessName: s.BusinessName, BusinessLogoKey: s.BusinessLogoKey, Sections: sections,
	})
}

// ---------------------------------------------------------------------------
// GET /stores/{store_id}/products?section_id=&page=
// ---------------------------------------------------------------------------

// ListProducts is one page (20) of the store's live products, optionally one
// shelf. The page is cached under the store's list version, so any product
// change makes every page stale at once; the buyer's price and the stock
// status are applied on top, per request.
func (h *Handler) ListProducts(c *gin.Context) {
	ctx := c.Request.Context()
	g, ok := h.pass(c)
	if !ok {
		return
	}
	storeUUID, _ := httpx.UUID(g.storeID)

	section, present, ok := httpx.QueryUUID(c, "section_id")
	if !ok {
		return
	}
	sectionKey := "all"
	if present {
		sectionKey = httpx.ID(section)
	}
	page := 1
	if raw := c.Query("page"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 1000 {
			httpx.Invalid(c, "page", "must be a number from 1 to 1000")
			return
		}
		page = n
	}

	ver := h.Cache.ProductListVersion(ctx, g.storeID)
	base, err := cache.Remember(ctx, h.Cache.Raw(), storecache.KeyProductPage(g.storeID, ver, sectionKey, page), storecache.ProductListTTL, func() (pageBase, error) {
		p := db.ListStorefrontProductsParams{StoreID: storeUUID, RowLimit: pageSize + 1, RowOffset: int32((page - 1) * pageSize)}
		if present {
			p.SectionID = section
		}
		rows, err := h.Query.ListStorefrontProducts(ctx, p)
		if err != nil {
			return pageBase{}, err
		}
		out := pageBase{Products: make([]cardBase, 0, len(rows))}
		if len(rows) > pageSize {
			out.HasMore, rows = true, rows[:pageSize]
		}
		for _, r := range rows {
			out.Products = append(out.Products, cardBase{
				ID: httpx.ID(r.ID), SectionID: httpx.OptID(r.SectionID), Title: r.Title, Brand: optText(r.Brand), Unit: r.Unit, MOQ: r.Moq,
				VariantID: httpx.ID(r.VariantID), SKU: r.Sku, BasePrice: money.Format(r.BasePrice, 2), MRP: money.Ptr(r.Mrp, 2),
			})
		}
		return out, nil
	})
	if err != nil {
		h.internal(c, "storefront: product page", err)
		return
	}

	variantIDs := make([]string, len(base.Products))
	for i, p := range base.Products {
		variantIDs[i] = p.VariantID
	}
	special, err := h.specialPrices(ctx, g.binding, variantIDs)
	if err != nil {
		h.internal(c, "storefront: special prices", err)
		return
	}
	stock, err := h.stockStatuses(ctx, variantIDs)
	if err != nil {
		h.internal(c, "storefront: stock status", err)
		return
	}

	cards := make([]ProductCard, 0, len(base.Products))
	for _, p := range base.Products {
		card := ProductCard{
			ID: p.ID, SectionID: p.SectionID, Title: p.Title, Brand: p.Brand, Unit: p.Unit, MOQ: p.MOQ, VariantID: p.VariantID, SKU: p.SKU,
			Price: p.BasePrice, MRP: p.MRP, StockStatus: statusOr(stock, p.VariantID),
		}
		if sp, ok := special[p.VariantID]; ok {
			card.Price, card.SpecialPrice = sp, true
		}
		cards = append(cards, card)
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", ProductListResponse{Products: cards, Page: page, HasMore: base.HasMore})
}

// ---------------------------------------------------------------------------
// GET /stores/{store_id}/products/{product_id}
// ---------------------------------------------------------------------------

// GetProduct is one live product with its variants, tiers, attributes and media
// keys (cached), priced for this buyer with a current stock status.
func (h *Handler) GetProduct(c *gin.Context) {
	ctx := c.Request.Context()
	g, ok := h.pass(c)
	if !ok {
		return
	}
	productUUID, ok := httpx.PathUUID(c, "product_id")
	if !ok {
		return
	}
	storeUUID, _ := httpx.UUID(g.storeID)

	base, err := cache.Remember(ctx, h.Cache.Raw(), storecache.KeyProduct(httpx.ID(productUUID)), storecache.ProductTTL, func() (productBase, error) {
		return h.loadProduct(ctx, productUUID, storeUUID)
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		notFound(c)
		return
	case err != nil:
		h.internal(c, "storefront: product", err)
		return
	}
	// cache:product:{id} is keyed by product alone: make sure it is THIS store's.
	if base.StoreID != g.storeID {
		notFound(c)
		return
	}

	variantIDs := make([]string, len(base.Variants))
	for i, v := range base.Variants {
		variantIDs[i] = v.ID
	}
	special, err := h.specialPrices(ctx, g.binding, variantIDs)
	if err != nil {
		h.internal(c, "storefront: special prices", err)
		return
	}
	stock, err := h.stockStatuses(ctx, variantIDs)
	if err != nil {
		h.internal(c, "storefront: stock status", err)
		return
	}

	out := ProductResponse{
		ID: base.ID, StoreID: base.StoreID, SectionID: base.SectionID, CategoryID: base.CategoryID, Title: base.Title,
		Description: base.Description, Brand: base.Brand, HSNCode: base.HSNCode, GSTRate: base.GSTRate, Unit: base.Unit, MOQ: base.MOQ,
		LeadTimeDays: base.LeadTimeDays, Attributes: base.Attributes, Media: base.Media,
		Variants: make([]VariantView, 0, len(base.Variants)),
	}
	for _, v := range base.Variants {
		view := VariantView{
			ID: v.ID, SKU: v.SKU, Options: v.Options, Price: v.BasePrice, MRP: v.MRP, IsDefault: v.IsDefault,
			PriceTiers: v.Tiers, StockStatus: statusOr(stock, v.ID),
		}
		if sp, ok := special[v.ID]; ok {
			view.Price, view.SpecialPrice, view.PriceTiers = sp, true, []tierBase{}
		}
		out.Variants = append(out.Variants, view)
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", out)
}

// loadProduct reads the shared, base-price view of a live product from Postgres.
func (h *Handler) loadProduct(ctx context.Context, productID, storeID pgtype.UUID) (productBase, error) {
	p, err := h.Query.GetActiveProduct(ctx, db.GetActiveProductParams{ID: productID, StoreID: storeID})
	if err != nil {
		return productBase{}, err
	}
	out := productBase{
		ID: httpx.ID(p.ID), StoreID: httpx.ID(p.StoreID), SectionID: httpx.OptID(p.SectionID), CategoryID: httpx.ID(p.CategoryID),
		Title: p.Title, Description: optText(p.Description), Brand: optText(p.Brand), HSNCode: optText(p.HsnCode),
		GSTRate: money.Ptr(p.GstRate, 2), Unit: p.Unit, MOQ: p.Moq,
		Variants: []variantBase{}, Attributes: []attributeView{}, Media: []mediaView{},
	}
	if p.LeadTimeDays.Valid {
		out.LeadTimeDays = &p.LeadTimeDays.Int16
	}

	variants, err := h.Query.ListVariants(ctx, productID)
	if err != nil {
		return productBase{}, err
	}
	live := variants[:0:0]
	ids := []pgtype.UUID{}
	for _, v := range variants {
		if v.IsActive { // an inactive variant is not for sale
			live = append(live, v)
			ids = append(ids, v.ID)
		}
	}
	tiers, err := h.Query.ListTiersForVariants(ctx, ids)
	if err != nil {
		return productBase{}, err
	}
	tiersBy := map[pgtype.UUID][]tierBase{}
	for _, t := range tiers {
		tiersBy[t.VariantID] = append(tiersBy[t.VariantID], tierBase{MinQty: t.MinQty, Price: money.Format(t.Price, 2)})
	}
	for _, v := range live {
		opts := map[string]string{}
		_ = json.Unmarshal(v.Options, &opts)
		t := tiersBy[v.ID]
		if t == nil {
			t = []tierBase{}
		}
		out.Variants = append(out.Variants, variantBase{
			ID: httpx.ID(v.ID), SKU: v.Sku, Options: opts, BasePrice: money.Format(v.BasePrice, 2), MRP: money.Ptr(v.Mrp, 2),
			IsDefault: v.IsDefault, Tiers: t,
		})
	}

	attrs, err := h.Query.ListAttributes(ctx, productID)
	if err != nil {
		return productBase{}, err
	}
	for _, a := range attrs {
		out.Attributes = append(out.Attributes, attributeView{Key: a.AttrKey, Value: a.AttrValue})
	}
	media, err := h.Query.ListProductMedia(ctx, productID)
	if err != nil {
		return productBase{}, err
	}
	for _, m := range media {
		out.Media = append(out.Media, mediaView{Type: m.MediaType, FileKey: m.FileKey, IsCover: m.IsCover})
	}
	return out, nil
}
