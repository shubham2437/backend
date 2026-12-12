// Package business owns the business profile (seller/buyer) attached
// to a user account, plus GET /me, which joins the signed-in user with their
// business. It owns the businesses, business_addresses and business_documents
// tables and reads the signed-in user through the auth module.
package business

import (
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/logging"
	"github.com/localbizconnect/platform-service/internal/storecache"
)

// Handler carries the dependencies of the business endpoints.
type Handler struct {
	Query  db.Store
	Logger *zap.Logger
	// Cache holds the storefront's store profile, which carries the business name
	// and logo: a business edit clears it. Optional.
	Cache *storecache.Cache
}

// Log returns the request-scoped logger, else the base logger, else a no-op.
func (s *Handler) Log(c *gin.Context) *zap.Logger { return logging.ForRequest(c, s.Logger) }
