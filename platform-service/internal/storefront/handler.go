// Package storefront is what a connected buyer sees of a seller's private
// store: the store page, its shelves, a page of live products, one product.
//
// It is the read path the cache plan (internal/storecache) exists for. Each
// request does, in order:
//
//  1. resolve the caller's business from the session (never from the request);
//  2. load the store profile        - cache:store:{id}                   10 min
//  3. check the buyer's access      - cache:access:{buyer}:{store}       30 s
//  4. read the shared payload       - sections, product page, product    5-10 min
//  5. apply what is per buyer, uncached: their special price (Postgres) and
//     the stock STATUS (cache:stock:{variant}, 45 s, display only).
//
// Only base prices are ever cached, so one buyer's price cannot reach another.
// Every denial is a plain 404, so a buyer cannot probe which stores exist.
package storefront

import (
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/logging"
	"github.com/localbizconnect/platform-service/internal/storecache"
)

// pageSize is fixed: page keys must stay a small, finite family.
const pageSize = 20

// Handler carries the dependencies of the storefront endpoints.
type Handler struct {
	Query  db.Store
	Logger *zap.Logger
	// Cache is the marketplace cache. Optional (nil = every request reads Postgres).
	Cache *storecache.Cache
}

// Log returns the request-scoped logger, else the base logger, else a no-op.
func (h *Handler) Log(c *gin.Context) *zap.Logger { return logging.ForRequest(c, h.Logger) }

// Routes registers the endpoints under /stores. auth is auth.RequireAuth.
func (h *Handler) Routes(g *gin.RouterGroup, auth gin.HandlerFunc) {
	s := g.Group("/stores", auth)
	s.GET("/:store_id", h.GetStore)
	s.GET("/:store_id/products", h.ListProducts)
	s.GET("/:store_id/products/:product_id", h.GetProduct)
}
