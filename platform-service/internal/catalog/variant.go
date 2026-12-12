package catalog

import (
	"errors"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/localbizconnect/platform-service/internal/platform/apierror"
	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/httpx"
	"github.com/localbizconnect/platform-service/internal/platform/money"
	"github.com/localbizconnect/platform-service/internal/store"
)

// variantWriteFailure turns the unique index a variant write can trip into a
// 409; nil means the error is something else.
func variantWriteFailure(err error) *failure {
	if name, ok := httpx.UniqueViolation(err); ok {
		switch name {
		case "variants_sku_unique_idx":
			return conflict("this product already has a variant with that SKU")
		case "variants_one_default_idx":
			return conflict("the product already has a default variant")
		}
	}
	return nil
}

// CreateVariant adds a variant to a product. is_default=true makes it the
// product's default (the previous default is demoted in the same transaction).
func (h *Handler) CreateVariant(c *gin.Context) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	productID, ok := httpx.PathUUID(c, "product_id")
	if !ok {
		return
	}
	var req CreateVariantRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	pv, f := parseVariant(req.VariantInput)
	if f != nil {
		f.respond(c)
		return
	}
	sku := pv.sku
	if sku == "" {
		sku = generatedSKU()
	}
	active := req.IsActive == nil || *req.IsActive

	var (
		fail *failure
		newV pgtype.UUID
	)
	err := h.Query.ExecTx(ctx, func(q db.Querier) error {
		if _, err := q.GetProductForUpdate(ctx, db.GetProductForUpdateParams{ID: productID, StoreID: seller.Store.ID}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				fail = notFound("")
				return nil
			}
			return err
		}
		if req.IsDefault {
			if !active {
				fail = invalid("is_active", "the default variant must be active")
				return nil
			}
			if err := q.ClearDefaultVariant(ctx, productID); err != nil {
				return err
			}
		}
		v, err := q.CreateVariant(ctx, db.CreateVariantParams{
			ProductID: productID, Sku: sku, Options: pv.options, Mrp: pv.mrp, BasePrice: pv.base,
			IsDefault: req.IsDefault, IsActive: active, TrackStock: pv.trackStock,
		})
		if err != nil {
			return err
		}
		newV = v.ID
		return writeTiers(ctx, q, v.ID, pv.tiers)
	})
	if err != nil {
		if vf := variantWriteFailure(err); vf != nil {
			vf.respond(c)
			return
		}
		h.internal(c, "create variant", err)
		return
	}
	if fail != nil {
		fail.respond(c)
		return
	}
	h.Cache.ProductChanged(ctx, seller.Store.ID, productID)
	h.respondVariant(c, productID, newV, true)
}

// respondVariant answers with the variant as part of its freshly loaded product.
func (h *Handler) respondVariant(c *gin.Context, productID, variantID pgtype.UUID, created bool) {
	seller, _ := store.SellerFromContext(c)
	prod, err := loadProduct(c.Request.Context(), h.Query, seller.Store.ID, productID)
	if err != nil {
		h.internal(c, "load product", err)
		return
	}
	want := httpx.ID(variantID)
	for _, v := range prod.Variants {
		if v.ID == want {
			if created {
				apierror.RespondWithSuccessCreated(c, apierror.LBC2010Created, v)
			} else {
				apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", v)
			}
			return
		}
	}
	apierror.RespondWithAPIError(c, "ErrNotFound")
}

// UpdateVariant edits the fields that are present.
func (h *Handler) UpdateVariant(c *gin.Context) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	productID, ok := httpx.PathUUID(c, "product_id")
	if !ok {
		return
	}
	variantID, ok := httpx.PathUUID(c, "variant_id")
	if !ok {
		return
	}
	var req UpdateVariantRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	if req.IsDefault != nil && !*req.IsDefault {
		httpx.Invalid(c, "is_default", "cannot be unset; make another variant the default instead")
		return
	}

	var fail *failure
	err := h.Query.ExecTx(ctx, func(q db.Querier) error {
		if _, err := q.GetProductForUpdate(ctx, db.GetProductForUpdateParams{ID: productID, StoreID: seller.Store.ID}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				fail = notFound("")
				return nil
			}
			return err
		}
		cur, err := q.GetVariantForUpdate(ctx, db.GetVariantForUpdateParams{ID: variantID, ProductID: productID})
		if errors.Is(err, pgx.ErrNoRows) {
			fail = notFound("")
			return nil
		}
		if err != nil {
			return err
		}
		p := db.UpdateVariantParams{
			ID: cur.ID, Sku: cur.Sku, Options: cur.Options, Mrp: cur.Mrp, BasePrice: cur.BasePrice,
			IsActive: cur.IsActive, TrackStock: cur.TrackStock,
		}
		if req.SKU != nil {
			sku, f := parseSKU(*req.SKU)
			if f != nil {
				fail = f
				return nil
			}
			p.Sku = sku
		}
		if req.Options != nil {
			opts, f := parseOptions(*req.Options)
			if f != nil {
				fail = f
				return nil
			}
			p.Options = opts
		}
		if req.BasePrice != nil || req.MRP != nil {
			base, mrp := money.Format(cur.BasePrice, 2), ""
			if cur.Mrp.Valid {
				mrp = money.Format(cur.Mrp, 2)
			}
			if req.BasePrice != nil {
				base = *req.BasePrice
			}
			if req.MRP != nil {
				mrp = *req.MRP
			}
			b, m, f := parsePrices(base, mrp)
			if f != nil {
				fail = f
				return nil
			}
			p.BasePrice, p.Mrp = b, m
			// Tiers may not exceed the new base price.
			if req.BasePrice != nil {
				tiers, err := q.ListTiersForVariants(ctx, []pgtype.UUID{cur.ID})
				if err != nil {
					return err
				}
				for _, t := range tiers {
					if money.Cmp(t.Price, b) > 0 {
						fail = conflict("a bulk price tier is higher than the new base price; update the tiers first")
						return nil
					}
				}
			}
		}
		if req.IsActive != nil {
			p.IsActive = *req.IsActive
		}
		if req.TrackStock != nil {
			p.TrackStock = *req.TrackStock
		}
		becomesDefault := req.IsDefault != nil && *req.IsDefault && !cur.IsDefault
		if cur.IsDefault && !p.IsActive {
			fail = conflict("the default variant cannot be deactivated; make another variant the default first")
			return nil
		}
		if becomesDefault && !p.IsActive {
			fail = invalid("is_active", "the default variant must be active")
			return nil
		}
		if _, err := q.UpdateVariant(ctx, p); err != nil {
			return err
		}
		if becomesDefault {
			if err := q.ClearDefaultVariant(ctx, productID); err != nil {
				return err
			}
			return q.SetDefaultVariant(ctx, cur.ID)
		}
		return nil
	})
	if err != nil {
		if vf := variantWriteFailure(err); vf != nil {
			vf.respond(c)
			return
		}
		h.internal(c, "update variant", err)
		return
	}
	if fail != nil {
		fail.respond(c)
		return
	}
	h.Cache.ProductChanged(ctx, seller.Store.ID, productID)
	h.respondVariant(c, productID, variantID, false)
}

// DeleteVariant removes a non-default variant that holds no stock.
func (h *Handler) DeleteVariant(c *gin.Context) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	productID, ok := httpx.PathUUID(c, "product_id")
	if !ok {
		return
	}
	variantID, ok := httpx.PathUUID(c, "variant_id")
	if !ok {
		return
	}
	var fail *failure
	err := h.Query.ExecTx(ctx, func(q db.Querier) error {
		if _, err := q.GetProductForUpdate(ctx, db.GetProductForUpdateParams{ID: productID, StoreID: seller.Store.ID}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				fail = notFound("")
				return nil
			}
			return err
		}
		cur, err := q.GetVariantForUpdate(ctx, db.GetVariantForUpdateParams{ID: variantID, ProductID: productID})
		if errors.Is(err, pgx.ErrNoRows) {
			fail = notFound("")
			return nil
		}
		if err != nil {
			return err
		}
		if cur.IsDefault {
			fail = conflict("the default variant cannot be deleted; make another variant the default first")
			return nil
		}
		has, err := q.VariantHasStock(ctx, cur.ID)
		if err != nil {
			return err
		}
		if has {
			fail = conflict("this variant still has stock; adjust it to zero before deleting")
			return nil
		}
		return q.SoftDeleteVariant(ctx, cur.ID)
	})
	switch {
	case err != nil:
		h.internal(c, "delete variant", err)
	case fail != nil:
		fail.respond(c)
	default:
		h.Cache.ProductChanged(ctx, seller.Store.ID, productID)
		apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", nil)
	}
}

// ReplaceTiers sets a variant's complete bulk-price list (an empty list clears it).
func (h *Handler) ReplaceTiers(c *gin.Context) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	productID, ok := httpx.PathUUID(c, "product_id")
	if !ok {
		return
	}
	variantID, ok := httpx.PathUUID(c, "variant_id")
	if !ok {
		return
	}
	var req ReplaceTiersRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	var fail *failure
	err := h.Query.ExecTx(ctx, func(q db.Querier) error {
		if _, err := q.GetProductForUpdate(ctx, db.GetProductForUpdateParams{ID: productID, StoreID: seller.Store.ID}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				fail = notFound("")
				return nil
			}
			return err
		}
		v, err := q.GetVariantForUpdate(ctx, db.GetVariantForUpdateParams{ID: variantID, ProductID: productID})
		if errors.Is(err, pgx.ErrNoRows) {
			fail = notFound("")
			return nil
		}
		if err != nil {
			return err
		}
		tiers, f := parseTiers(req.Tiers, v.BasePrice)
		if f != nil {
			fail = f
			return nil
		}
		return writeTiers(ctx, q, v.ID, tiers)
	})
	if err != nil {
		h.internal(c, "replace tiers", err)
		return
	}
	if fail != nil {
		fail.respond(c)
		return
	}
	h.Cache.ProductChanged(ctx, seller.Store.ID, productID)
	h.respondVariant(c, productID, variantID, false)
}

// ReplaceAttributes sets a product's complete spec table.
func (h *Handler) ReplaceAttributes(c *gin.Context) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	productID, ok := httpx.PathUUID(c, "product_id")
	if !ok {
		return
	}
	var req ReplaceAttributesRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	attrs, f := parseAttributes(req.Attributes)
	if f != nil {
		f.respond(c)
		return
	}
	var fail *failure
	err := h.Query.ExecTx(ctx, func(q db.Querier) error {
		if _, err := q.GetProductForUpdate(ctx, db.GetProductForUpdateParams{ID: productID, StoreID: seller.Store.ID}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				fail = notFound("")
				return nil
			}
			return err
		}
		return writeAttributes(ctx, q, productID, attrs)
	})
	if err != nil {
		h.internal(c, "replace attributes", err)
		return
	}
	if fail != nil {
		fail.respond(c)
		return
	}
	h.Cache.ProductChanged(ctx, seller.Store.ID, productID)
	prod, err := loadProduct(ctx, h.Query, seller.Store.ID, productID)
	if err != nil {
		h.internal(c, "load product", err)
		return
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", gin.H{"attributes": prod.Attributes})
}
