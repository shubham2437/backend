// Package inventory owns how much of each variant the seller has and where
// (inventory.*): warehouses, per-warehouse stock levels, stock-in receipts,
// manual adjustments and the append-only movement ledger.
//
// Every change to a stock level is one guarded UPDATE that returns the new
// balances, followed by a stock_movements row built from that result, in the
// same transaction. Nothing is read first and written after, so two requests
// cannot oversell or drive stock negative; the table CHECKs are only the last
// line of defence. Callers are always scoped to their own business through the
// session: a variant or warehouse id from another seller is simply "not found".
//
// Reserve / Release / Consume for orders belong here too but wait for the
// commerce module (see docs/inventory-design.md section 8).
package inventory

import (
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/logging"
)

// Handler carries the dependencies of the inventory endpoints.
type Handler struct {
	Query  db.Store
	Logger *zap.Logger
}

// Log returns the request-scoped logger, else the base logger, else a no-op.
func (h *Handler) Log(c *gin.Context) *zap.Logger { return logging.ForRequest(c, h.Logger) }

// Routes registers the seller inventory endpoints under /inventory. mw must be
// auth.RequireAuth and store.RequireSeller, in that order.
func (h *Handler) Routes(g *gin.RouterGroup, mw ...gin.HandlerFunc) {
	r := g.Group("/inventory", mw...)

	r.POST("/warehouses", h.CreateWarehouse)
	r.GET("/warehouses", h.ListWarehouses)
	r.GET("/warehouses/:warehouse_id", h.GetWarehouse)
	r.PATCH("/warehouses/:warehouse_id", h.UpdateWarehouse)
	r.DELETE("/warehouses/:warehouse_id", h.DeleteWarehouse)

	r.GET("/stock", h.ListStock)
	r.GET("/stock/:variant_id/:warehouse_id", h.GetStock)
	r.PUT("/stock/:variant_id/:warehouse_id/opening", h.SetOpeningStock)
	r.PATCH("/stock/:variant_id/:warehouse_id", h.UpdateReorderLevel)

	r.POST("/adjustments", h.Adjust)
	r.GET("/movements", h.ListMovements)

	r.POST("/receipts", h.CreateReceipt)
	r.GET("/receipts", h.ListReceipts)
	r.GET("/receipts/:receipt_id", h.GetReceipt)
	r.PATCH("/receipts/:receipt_id", h.UpdateReceipt)
	r.POST("/receipts/:receipt_id/post", h.PostReceipt)
	r.POST("/receipts/:receipt_id/cancel", h.CancelReceipt)

	r.GET("/reports/valuation", h.Valuation)
}
