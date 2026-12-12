// Package catalog owns products and their variants, price tiers and
// attributes (catalog.*), as the seller edits them. Products belong to the
// seller's store; every query is scoped by the store id that
// store.RequireStore loads from the session, never from the request.
//
// Stock is not edited here: it lives in internal/inventory. This package only
// reads the per-variant availability so the seller sees it beside the price.
package catalog

import (
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/logging"
	"github.com/localbizconnect/platform-service/internal/storecache"
)

// Handler carries the dependencies of the catalog endpoints.
type Handler struct {
	Query  db.Store
	Logger *zap.Logger
	// Cache is the marketplace cache: the category list is read through it, and
	// every product write clears what the storefront cached. Optional (nil = no caching).
	Cache *storecache.Cache
}

// Log returns the request-scoped logger, else the base logger, else a no-op.
func (h *Handler) Log(c *gin.Context) *zap.Logger { return logging.ForRequest(c, h.Logger) }

// Routes registers the seller catalog endpoints under /catalog. mw must be
// auth.RequireAuth, store.RequireSeller and store.RequireStore, in that order.
func (h *Handler) Routes(g *gin.RouterGroup, mw ...gin.HandlerFunc) {
	r := g.Group("/catalog", mw...)

	r.GET("/categories", h.ListCategories)

	r.POST("/products", h.CreateProduct)
	r.GET("/products", h.ListProducts)
	r.GET("/products/:product_id", h.GetProduct)
	r.PATCH("/products/:product_id", h.UpdateProduct)
	r.DELETE("/products/:product_id", h.DeleteProduct)
	r.POST("/products/:product_id/publish", h.Publish)
	r.POST("/products/:product_id/pause", h.Pause)
	r.POST("/products/:product_id/archive", h.Archive)
	r.PUT("/products/:product_id/attributes", h.ReplaceAttributes)

	r.POST("/products/:product_id/variants", h.CreateVariant)
	r.PATCH("/products/:product_id/variants/:variant_id", h.UpdateVariant)
	r.DELETE("/products/:product_id/variants/:variant_id", h.DeleteVariant)
	r.PUT("/products/:product_id/variants/:variant_id/tiers", h.ReplaceTiers)
}
