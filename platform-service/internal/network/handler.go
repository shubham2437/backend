// Package network owns who a seller sells to: invites (adding a buyer) and the
// connection between one seller and one buyer (network.iam_binding), with the
// seller's controls over it: suspend, unsuspend, remove and reconnect.
//
// A seller adds a buyer by creating an invite (to a phone number, an email, or
// a share link). The buyer accepts it and a connection is born. A connection
// is one row per (seller, buyer) for life: remove and suspend only change its
// status, so notes and history survive and a returning buyer is restored, not
// duplicated. Every change writes network.iam_binding_events.
//
//	active        the buyer can see the seller's store and order
//	suspended     the seller paused them (DB status "blocked"): no access,
//	              and they cannot reconnect themselves
//	removed       disconnected (DB status "disconnected"); the seller can
//	              reconnect them or invite them again
package network

import (
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/chatsync"
	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/logging"
	"github.com/localbizconnect/platform-service/internal/storecache"
)

// Handler carries the dependencies of the network endpoints.
type Handler struct {
	Query  db.Store
	Logger *zap.Logger
	// Cache is cleared when a buyer's access to a store changes. Optional.
	Cache *storecache.Cache
	// Chat gets each connection's new state so its conversation opens, closes or
	// reopens with it. Optional (nil = no chat).
	Chat *chatsync.Client
}

// Log returns the request-scoped logger, else the base logger, else a no-op.
func (h *Handler) Log(c *gin.Context) *zap.Logger { return logging.ForRequest(c, h.Logger) }

// Routes registers the endpoints under /network. auth is auth.RequireAuth;
// requireSeller / requireStore are store.RequireSeller and store.RequireStore.
func (h *Handler) Routes(g *gin.RouterGroup, auth, requireSeller, requireStore gin.HandlerFunc) {
	n := g.Group("/network", auth)

	// Seller side: the caller's own buyers and invites.
	s := n.Group("", requireSeller)
	s.GET("/buyers", h.ListBuyers)
	s.GET("/buyers/:buyer_id", h.GetBuyer)
	s.PATCH("/buyers/:buyer_id", h.UpdateBuyer)
	s.POST("/buyers/:buyer_id/suspend", h.Suspend)
	s.POST("/buyers/:buyer_id/unsuspend", h.Unsuspend)
	s.POST("/buyers/:buyer_id/remove", h.Remove)
	s.POST("/buyers/:buyer_id/reconnect", h.Reconnect)
	s.POST("/invites", requireStore, h.CreateInvite)
	s.GET("/invites", h.ListInvites)
	s.POST("/invites/:invite_id/revoke", h.RevokeInvite)

	// Buyer side: invites addressed to the caller. The handler checks that the
	// caller has an active buyer business.
	n.GET("/sellers", h.MySellers)
	n.GET("/invites/pending", h.PendingInvites)
	n.POST("/invites/accept", h.AcceptByToken)
	n.POST("/invites/:invite_id/accept", h.AcceptByID)
	n.POST("/invites/:invite_id/decline", h.Decline)
}
