package store

import (
	"context"
	"errors"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/auth"
	"github.com/localbizconnect/platform-service/internal/platform/apierror"
	"github.com/localbizconnect/platform-service/internal/platform/cache"
	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/httpx"
	"github.com/localbizconnect/platform-service/internal/storecache"
)

const ctxSellerKey = "seller"

// Seller is who is calling a seller-side endpoint: their business, and their
// store once RequireStore has loaded it.
type Seller struct {
	Business db.Business
	Store    *db.SellerStore
}

// SellerFromContext returns what RequireSeller / RequireStore stored.
func SellerFromContext(c *gin.Context) (Seller, bool) {
	v, ok := c.Get(ctxSellerKey)
	if !ok {
		return Seller{}, false
	}
	s, ok := v.(Seller)
	return s, ok
}

// RequireSeller resolves the caller's business from the signed-in user —
// never from the request — and lets only an active seller (or "both")
// business through. It must run after auth.RequireAuth.
func (h *Handler) RequireSeller() gin.HandlerFunc {
	return func(c *gin.Context) {
		user, ok := auth.UserFromContext(c)
		if !ok {
			apierror.RespondWithAPIError(c, "ErrUnauthorized")
			c.Abort()
			return
		}
		biz, err := h.Query.GetBusinessByOwner(c.Request.Context(), user.ID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			apierror.RespondWithAPIError(c, "ErrForbidden", "register your business before selling")
			c.Abort()
			return
		case err != nil:
			h.Log(c).Error("seller: load business", zap.Error(err))
			apierror.RespondWithAPIError(c, "ErrInternalError")
			c.Abort()
			return
		}
		if biz.Status != "active" {
			apierror.RespondWithAPIError(c, "ErrForbidden", "your business account is not active")
			c.Abort()
			return
		}
		if biz.BusinessType == "buyer" {
			apierror.RespondWithAPIError(c, "ErrForbidden", "only seller businesses can sell")
			c.Abort()
			return
		}
		c.Set(ctxSellerKey, Seller{Business: biz})
		c.Next()
	}
}

// loadStore reads the seller's store through the cache (cache:store:biz:{id},
// 10 min, cleared by StoreChanged). A missing store is not cached
// (pgx.ErrNoRows passes through), so creating one is seen immediately.
func (h *Handler) loadStore(ctx context.Context, business pgtype.UUID) (db.SellerStore, error) {
	return cache.Remember(ctx, h.Cache.Raw(), storecache.KeySellerStore(httpx.ID(business)), storecache.StoreTTL, func() (db.SellerStore, error) {
		return h.Query.GetStoreByBusiness(ctx, business)
	})
}

// RequireStore loads the seller's store; 404 until they create one. It must
// run after RequireSeller.
func (h *Handler) RequireStore() gin.HandlerFunc {
	return func(c *gin.Context) {
		seller, ok := SellerFromContext(c)
		if !ok {
			apierror.RespondWithAPIError(c, "ErrUnauthorized")
			c.Abort()
			return
		}
		st, err := h.loadStore(c.Request.Context(), seller.Business.ID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			apierror.RespondWithAPIError(c, "ErrNotFound", "create your store first")
			c.Abort()
			return
		case err != nil:
			h.Log(c).Error("seller: load store", zap.Error(err))
			apierror.RespondWithAPIError(c, "ErrInternalError")
			c.Abort()
			return
		}
		seller.Store = &st
		c.Set(ctxSellerKey, seller)
		c.Next()
	}
}
