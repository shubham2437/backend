// Package store owns the seller's private store (store.stores) and its
// sections (store.sections), and the middleware that decides who may use the
// seller-side catalog and inventory endpoints: RequireSeller resolves the
// caller's business from the session, RequireStore also loads their store.
package store

import (
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/logging"
	"github.com/localbizconnect/platform-service/internal/storecache"
)

// Handler carries the dependencies of the store endpoints.
type Handler struct {
	Query  db.Store
	Logger *zap.Logger
	// Cache holds each seller's store lookup (loaded on every catalog call) and is
	// cleared when the store or its sections change. Optional (nil = no caching).
	Cache *storecache.Cache
}

// Log returns the request-scoped logger, else the base logger, else a no-op.
func (h *Handler) Log(c *gin.Context) *zap.Logger { return logging.ForRequest(c, h.Logger) }

// Routes registers the store endpoints on g (/api/v1). auth must be the
// RequireAuth middleware.
func (h *Handler) Routes(g *gin.RouterGroup, auth gin.HandlerFunc) {
	s := g.Group("/store", auth, h.RequireSeller())
	s.POST("", h.CreateStore)
	s.GET("", h.GetStore)
	s.PATCH("", h.UpdateStore)

	sec := s.Group("/sections", h.RequireStore())
	sec.POST("", h.CreateSection)
	sec.GET("", h.ListSections)
	sec.PATCH("/:section_id", h.UpdateSection)
	sec.DELETE("/:section_id", h.DeleteSection)
}
