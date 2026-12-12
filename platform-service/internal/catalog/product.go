package catalog

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/platform/apierror"
	"github.com/localbizconnect/platform-service/internal/platform/cache"
	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/httpx"
	"github.com/localbizconnect/platform-service/internal/platform/money"
	"github.com/localbizconnect/platform-service/internal/store"
	"github.com/localbizconnect/platform-service/internal/storecache"
)

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (h *Handler) internal(c *gin.Context, what string, err error) {
	h.Log(c).Error(what, zap.Error(err))
	apierror.RespondWithAPIError(c, "ErrInternalError")
}

// ---------------------------------------------------------------------------
// response building
// ---------------------------------------------------------------------------

func optInt16(v pgtype.Int2) *int16 {
	if !v.Valid {
		return nil
	}
	return &v.Int16
}

func decodeOptions(raw []byte) map[string]string {
	out := map[string]string{}
	_ = json.Unmarshal(raw, &out)
	return out
}

func baseResponse(p db.GetProductRow) ProductResponse {
	return ProductResponse{
		ID: httpx.ID(p.ID), StoreID: httpx.ID(p.StoreID), SectionID: httpx.OptID(p.SectionID),
		CategoryID: httpx.ID(p.CategoryID), Title: p.Title, Slug: p.Slug,
		Description: httpx.Text(p.Description), Brand: httpx.Text(p.Brand), HSNCode: httpx.Text(p.HsnCode),
		GSTRate: money.Ptr(p.GstRate, 2), Unit: p.Unit, MOQ: p.Moq, LeadTimeDays: optInt16(p.LeadTimeDays),
		Status: p.Status, PublishedAt: httpx.OptTime(p.PublishedAt), SortOrder: p.SortOrder,
		CreatedAt: httpx.Time(p.CreatedAt), UpdatedAt: httpx.Time(p.UpdatedAt),
		Variants: []VariantResponse{}, Attributes: []AttributeResponse{},
	}
}

// loadProduct returns a product with its variants (tiers and stock summary
// included) and attributes. pgx.ErrNoRows when it is not in this store.
func loadProduct(ctx context.Context, q db.Querier, storeID, productID pgtype.UUID) (ProductResponse, error) {
	p, err := q.GetProduct(ctx, db.GetProductParams{ID: productID, StoreID: storeID})
	if err != nil {
		return ProductResponse{}, err
	}
	resp := baseResponse(p)

	variants, err := q.ListVariants(ctx, productID)
	if err != nil {
		return resp, err
	}
	ids := make([]pgtype.UUID, len(variants))
	for i, v := range variants {
		ids[i] = v.ID
	}
	tiers, err := q.ListTiersForVariants(ctx, ids)
	if err != nil {
		return resp, err
	}
	avail, err := q.ListAvailability(ctx, ids)
	if err != nil {
		return resp, err
	}
	tiersBy := map[pgtype.UUID][]TierResponse{}
	for _, t := range tiers {
		tiersBy[t.VariantID] = append(tiersBy[t.VariantID], TierResponse{MinQty: t.MinQty, Price: money.Format(t.Price, 2)})
	}
	availBy := map[pgtype.UUID]db.VariantAvailability{}
	for _, a := range avail {
		availBy[a.VariantID] = a
	}
	for _, v := range variants {
		vr := VariantResponse{
			ID: httpx.ID(v.ID), SKU: v.Sku, Options: decodeOptions(v.Options), MRP: money.Ptr(v.Mrp, 2),
			BasePrice: money.Format(v.BasePrice, 2), IsDefault: v.IsDefault, IsActive: v.IsActive, TrackStock: v.TrackStock,
			PriceTiers: tiersBy[v.ID], StockStatus: "in_stock",
		}
		if vr.PriceTiers == nil {
			vr.PriceTiers = []TierResponse{}
		}
		if a, ok := availBy[v.ID]; ok {
			vr.Available, vr.StockStatus = a.Available, a.StockStatus
		}
		resp.Variants = append(resp.Variants, vr)
	}

	attrs, err := q.ListAttributes(ctx, productID)
	if err != nil {
		return resp, err
	}
	for _, a := range attrs {
		resp.Attributes = append(resp.Attributes, AttributeResponse{Key: a.AttrKey, Value: a.AttrValue})
	}
	return resp, nil
}

// ---------------------------------------------------------------------------
// categories
// ---------------------------------------------------------------------------

// ListCategories returns the global category tree, flat, in path order.
func (h *Handler) ListCategories(c *gin.Context) {
	// The tree is global, the same for every user, and almost never changes:
	// cached for 24 h, cleared by CategoriesChanged when an admin edits it.
	out, err := cache.Remember(c.Request.Context(), h.Cache.Raw(), storecache.KeyCategories(), storecache.CategoriesTTL, func() ([]CategoryResponse, error) {
		rows, err := h.Query.ListCategories(c.Request.Context())
		if err != nil {
			return nil, err
		}
		list := make([]CategoryResponse, 0, len(rows))
		for _, r := range rows {
			list = append(list, CategoryResponse{ID: httpx.ID(r.ID), ParentID: httpx.OptID(r.ParentID), Name: r.Name, Slug: r.Slug, Path: r.Path, Depth: r.Depth})
		}
		return list, nil
	})
	if err != nil {
		h.internal(c, "list categories", err)
		return
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", gin.H{"categories": out})
}

// ---------------------------------------------------------------------------
// create
// ---------------------------------------------------------------------------

// writeVariantExtras stores a variant's price tiers.
func writeTiers(ctx context.Context, q db.Querier, variantID pgtype.UUID, tiers []parsedTier) error {
	if err := q.DeleteTiers(ctx, variantID); err != nil {
		return err
	}
	for _, t := range tiers {
		if err := q.InsertTier(ctx, db.InsertTierParams{VariantID: variantID, MinQty: t.minQty, Price: t.price}); err != nil {
			return err
		}
	}
	return nil
}

func writeAttributes(ctx context.Context, q db.Querier, productID pgtype.UUID, attrs []AttributeInput) error {
	if err := q.DeleteAttributes(ctx, productID); err != nil {
		return err
	}
	for i, a := range attrs {
		if err := q.InsertAttribute(ctx, db.InsertAttributeParams{ProductID: productID, AttrKey: a.Key, AttrValue: a.Value, SortOrder: int16(i)}); err != nil {
			return err
		}
	}
	return nil
}

func generatedSKU() string { return "SKU-" + strings.ToUpper(randHex(4)) }

// CreateProduct creates a draft product and its default variant in one
// transaction. The slug comes from the title; a clash adds a short suffix.
func (h *Handler) CreateProduct(c *gin.Context) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	var req CreateProductRequest
	if !httpx.BindJSON(c, &req) {
		return
	}

	categoryID, _ := httpx.UUID(req.CategoryID)
	var sectionID pgtype.UUID
	if req.SectionID != "" {
		sectionID, _ = httpx.UUID(req.SectionID)
	}
	gst, f := parseGST(req.GSTRate)
	if f != nil {
		f.respond(c)
		return
	}
	hsn, f := parseHSN(req.HSNCode)
	if f != nil {
		f.respond(c)
		return
	}
	pv, f := parseVariant(req.Variant)
	if f != nil {
		f.respond(c)
		return
	}
	attrs, f := parseAttributes(req.Attributes)
	if f != nil {
		f.respond(c)
		return
	}
	if _, err := h.Query.GetCategory(ctx, categoryID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.Invalid(c, "category_id", "no such category")
			return
		}
		h.internal(c, "get category", err)
		return
	}
	if sectionID.Valid {
		if _, err := h.Query.GetStoreSection(ctx, db.GetStoreSectionParams{ID: sectionID, StoreID: seller.Store.ID}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				httpx.Invalid(c, "section_id", "no such section in your store")
				return
			}
			h.internal(c, "get section", err)
			return
		}
	}

	unit, moq, sortOrder := req.Unit, int32(1), int32(0)
	if unit == "" {
		unit = "piece"
	}
	if req.MOQ != nil {
		moq = *req.MOQ
	}
	if req.SortOrder != nil {
		sortOrder = *req.SortOrder
	}
	var lead pgtype.Int2
	if req.LeadTimeDays != nil {
		lead = pgtype.Int2{Int16: *req.LeadTimeDays, Valid: true}
	}
	title := strings.TrimSpace(req.Title)
	sku := pv.sku
	if sku == "" {
		sku = generatedSKU()
	}

	slug := httpx.Slug(title, 60)
	if slug == "" {
		slug = "product"
	}
	var productID pgtype.UUID
	for attempt := 0; ; attempt++ {
		err := h.Query.ExecTx(ctx, func(q db.Querier) error {
			p, err := q.CreateProduct(ctx, db.CreateProductParams{
				StoreID: seller.Store.ID, SectionID: sectionID, CategoryID: categoryID, Title: title, Slug: slug,
				Description: httpx.NullText(req.Description), Brand: httpx.NullText(req.Brand), HsnCode: hsn, GstRate: gst,
				Unit: unit, Moq: moq, LeadTimeDays: lead, SortOrder: sortOrder,
			})
			if err != nil {
				return err
			}
			productID = p.ID
			v, err := q.CreateVariant(ctx, db.CreateVariantParams{
				ProductID: p.ID, Sku: sku, Options: pv.options, Mrp: pv.mrp, BasePrice: pv.base,
				IsDefault: true, IsActive: true, TrackStock: pv.trackStock,
			})
			if err != nil {
				return err
			}
			if err := writeTiers(ctx, q, v.ID, pv.tiers); err != nil {
				return err
			}
			return writeAttributes(ctx, q, p.ID, attrs)
		})
		if err == nil {
			break
		}
		if name, uniq := httpx.UniqueViolation(err); uniq && name == "products_slug_unique_idx" && attempt < 5 {
			slug = httpx.Slug(title, 52) + "-" + randHex(2)
			if slug[0] == '-' {
				slug = "product" + slug
			}
			continue
		}
		h.internal(c, "create product", err)
		return
	}

	resp, err := loadProduct(ctx, h.Query, seller.Store.ID, productID)
	if err != nil {
		h.internal(c, "load created product", err)
		return
	}
	apierror.RespondWithSuccessCreated(c, apierror.LBC2010Created, resp)
}

// ---------------------------------------------------------------------------
// read
// ---------------------------------------------------------------------------

var productStatuses = map[string]bool{"draft": true, "active": true, "paused": true, "archived": true}

// ListProducts lists the store's products in the seller's own order, or with
// ?sort=newest the most recently listed first. Filters: status, section_id,
// q (title / brand / SKU), limit, offset.
func (h *Handler) ListProducts(c *gin.Context) {
	seller, _ := store.SellerFromContext(c)
	page, ok := httpx.ParsePage(c)
	if !ok {
		return
	}
	p := db.ListProductsParams{StoreID: seller.Store.ID, RowLimit: page.Fetch(), RowOffset: page.Offset}
	switch sort := c.Query("sort"); sort {
	case "":
	case "newest":
		p.Newest = true // most recently listed first
	default:
		httpx.Invalid(c, "sort", "must be newest, or leave it out for your own order")
		return
	}
	if s := c.Query("status"); s != "" {
		if !productStatuses[s] {
			httpx.Invalid(c, "status", "must be one of: draft, active, paused, archived")
			return
		}
		p.Status = pgtype.Text{String: s, Valid: true}
	}
	section, present, ok := httpx.QueryUUID(c, "section_id")
	if !ok {
		return
	}
	if present {
		p.SectionID = section
	}
	if q := strings.TrimSpace(c.Query("q")); q != "" {
		p.Q = pgtype.Text{String: q, Valid: true}
	}

	rows, err := h.Query.ListProducts(c.Request.Context(), p)
	if err != nil {
		h.internal(c, "list products", err)
		return
	}
	rows, info := httpx.Trim(page, rows)
	items := make([]ProductListItem, 0, len(rows))
	for _, r := range rows {
		it := ProductListItem{
			ID: httpx.ID(r.ID), SectionID: httpx.OptID(r.SectionID), CategoryID: httpx.ID(r.CategoryID),
			Title: r.Title, Slug: r.Slug, Brand: httpx.Text(r.Brand), Unit: r.Unit, MOQ: r.Moq, Status: r.Status,
			PublishedAt: httpx.OptTime(r.PublishedAt), SortOrder: r.SortOrder, UpdatedAt: httpx.Time(r.UpdatedAt),
			VariantID: httpx.OptID(r.VariantID), SKU: httpx.Text(r.Sku), MRP: money.Ptr(r.Mrp, 2),
			TrackStock: r.TrackStock.Bool, Available: r.Available, StockStatus: r.StockStatus,
		}
		if r.BasePrice.Valid {
			s := money.Format(r.BasePrice, 2)
			it.BasePrice = &s
		}
		items = append(items, it)
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", gin.H{"products": items, "page": info})
}

func (h *Handler) GetProduct(c *gin.Context) {
	seller, _ := store.SellerFromContext(c)
	id, ok := httpx.PathUUID(c, "product_id")
	if !ok {
		return
	}
	resp, err := loadProduct(c.Request.Context(), h.Query, seller.Store.ID, id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		apierror.RespondWithAPIError(c, "ErrNotFound")
	case err != nil:
		h.internal(c, "get product", err)
	default:
		apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", resp)
	}
}

// ---------------------------------------------------------------------------
// update
// ---------------------------------------------------------------------------

func (h *Handler) UpdateProduct(c *gin.Context) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	id, ok := httpx.PathUUID(c, "product_id")
	if !ok {
		return
	}
	var req UpdateProductRequest
	if !httpx.BindJSON(c, &req) {
		return
	}

	var fail *failure
	err := h.Query.ExecTx(ctx, func(q db.Querier) error {
		cur, err := q.GetProductForUpdate(ctx, db.GetProductForUpdateParams{ID: id, StoreID: seller.Store.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			fail = notFound("")
			return nil
		}
		if err != nil {
			return err
		}
		p := db.UpdateProductParams{
			ID: cur.ID, SectionID: cur.SectionID, CategoryID: cur.CategoryID, Title: cur.Title, Description: cur.Description,
			Brand: cur.Brand, HsnCode: cur.HsnCode, GstRate: cur.GstRate, Unit: cur.Unit, Moq: cur.Moq,
			LeadTimeDays: cur.LeadTimeDays, SortOrder: cur.SortOrder,
		}
		if req.Title != nil {
			p.Title = strings.TrimSpace(*req.Title)
		}
		if req.CategoryID != nil {
			cid, _ := httpx.UUID(*req.CategoryID)
			if _, err := q.GetCategory(ctx, cid); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					fail = invalid("category_id", "no such category")
					return nil
				}
				return err
			}
			p.CategoryID = cid
		}
		if req.SectionID != nil {
			if *req.SectionID == "" {
				p.SectionID = pgtype.UUID{}
			} else {
				sid, valid := httpx.UUID(*req.SectionID)
				if !valid {
					fail = invalid("section_id", "must be a valid id")
					return nil
				}
				if _, err := q.GetStoreSection(ctx, db.GetStoreSectionParams{ID: sid, StoreID: seller.Store.ID}); err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						fail = invalid("section_id", "no such section in your store")
						return nil
					}
					return err
				}
				p.SectionID = sid
			}
		}
		if req.Description != nil {
			p.Description = httpx.NullText(*req.Description)
		}
		if req.Brand != nil {
			p.Brand = httpx.NullText(*req.Brand)
		}
		if req.HSNCode != nil {
			hsn, f := parseHSN(*req.HSNCode)
			if f != nil {
				fail = f
				return nil
			}
			p.HsnCode = hsn
		}
		if req.GSTRate != nil {
			gst, f := parseGST(*req.GSTRate)
			if f != nil {
				fail = f
				return nil
			}
			p.GstRate = gst
		}
		if req.Unit != nil && *req.Unit != cur.Unit {
			// Quantities are whole numbers *of the unit*: 30 "kg" is not 30 "g".
			has, err := q.ProductHasStock(ctx, cur.ID)
			if err != nil {
				return err
			}
			if has {
				fail = conflict("the unit cannot change while the product has stock; adjust the stock to zero first")
				return nil
			}
			p.Unit = *req.Unit
		}
		if req.MOQ != nil {
			p.Moq = *req.MOQ
		}
		if req.LeadTimeDays != nil {
			p.LeadTimeDays = pgtype.Int2{Int16: *req.LeadTimeDays, Valid: true}
		}
		if req.SortOrder != nil {
			p.SortOrder = *req.SortOrder
		}
		_, err = q.UpdateProduct(ctx, p)
		return err
	})
	if err != nil {
		h.internal(c, "update product", err)
		return
	}
	if fail != nil {
		fail.respond(c)
		return
	}
	h.Cache.ProductChanged(ctx, seller.Store.ID, id)
	resp, err := loadProduct(ctx, h.Query, seller.Store.ID, id)
	if err != nil {
		h.internal(c, "load updated product", err)
		return
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", resp)
}

// ---------------------------------------------------------------------------
// delete and lifecycle
// ---------------------------------------------------------------------------

// DeleteProduct soft-deletes a product and its variants. Refused while any
// variant still has stock: write it off with an adjustment first, so the
// ledger explains where it went.
func (h *Handler) DeleteProduct(c *gin.Context) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	id, ok := httpx.PathUUID(c, "product_id")
	if !ok {
		return
	}
	var fail *failure
	err := h.Query.ExecTx(ctx, func(q db.Querier) error {
		if _, err := q.GetProductForUpdate(ctx, db.GetProductForUpdateParams{ID: id, StoreID: seller.Store.ID}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				fail = notFound("")
				return nil
			}
			return err
		}
		has, err := q.ProductHasStock(ctx, id)
		if err != nil {
			return err
		}
		if has {
			fail = conflict("this product still has stock; adjust it to zero before deleting")
			return nil
		}
		if err := q.SoftDeleteVariantsOfProduct(ctx, id); err != nil {
			return err
		}
		return q.SoftDeleteProduct(ctx, id)
	})
	switch {
	case err != nil:
		h.internal(c, "delete product", err)
	case fail != nil:
		fail.respond(c)
	default:
		h.Cache.ProductChanged(ctx, seller.Store.ID, id)
		apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", nil)
	}
}

// setStatus moves a product between draft / active / paused / archived.
// Repeating the current status is a no-op success.
func (h *Handler) setStatus(c *gin.Context, to string, allowedFrom ...string) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	id, ok := httpx.PathUUID(c, "product_id")
	if !ok {
		return
	}
	var fail *failure
	err := h.Query.ExecTx(ctx, func(q db.Querier) error {
		cur, err := q.GetProductForUpdate(ctx, db.GetProductForUpdateParams{ID: id, StoreID: seller.Store.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			fail = notFound("")
			return nil
		}
		if err != nil {
			return err
		}
		if cur.Status == to {
			return nil
		}
		allowed := false
		for _, s := range allowedFrom {
			allowed = allowed || s == cur.Status
		}
		if !allowed {
			fail = conflict("a " + cur.Status + " product cannot become " + to)
			return nil
		}
		if to == "active" {
			n, err := q.CountActiveVariants(ctx, id)
			if err != nil {
				return err
			}
			if n == 0 {
				fail = conflict("add an active variant with a price before publishing")
				return nil
			}
		}
		_, err = q.SetProductStatus(ctx, db.SetProductStatusParams{ID: id, Status: to})
		return err
	})
	if err != nil {
		h.internal(c, "set product status", err)
		return
	}
	if fail != nil {
		fail.respond(c)
		return
	}
	h.Cache.ProductChanged(ctx, seller.Store.ID, id)
	resp, err := loadProduct(ctx, h.Query, seller.Store.ID, id)
	if err != nil {
		h.internal(c, "load product", err)
		return
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", resp)
}

func (h *Handler) Publish(c *gin.Context) { h.setStatus(c, "active", "draft", "paused") }
func (h *Handler) Pause(c *gin.Context)   { h.setStatus(c, "paused", "active") }
func (h *Handler) Archive(c *gin.Context) { h.setStatus(c, "archived", "draft", "active", "paused") }
