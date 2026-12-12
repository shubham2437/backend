// Package api assembles the Gin router from already-constructed module
// handlers. It never constructs them — cmd/api/main.go does — so the router
// stays testable with fakes in place of real dependencies.
package api

import (
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/analytics"
	"github.com/localbizconnect/platform-service/internal/auth"
	"github.com/localbizconnect/platform-service/internal/business"
	"github.com/localbizconnect/platform-service/internal/catalog"
	"github.com/localbizconnect/platform-service/internal/inventory"
	"github.com/localbizconnect/platform-service/internal/network"
	"github.com/localbizconnect/platform-service/internal/platform/apierror"
	"github.com/localbizconnect/platform-service/internal/platform/health"
	"github.com/localbizconnect/platform-service/internal/platform/logging"
	"github.com/localbizconnect/platform-service/internal/platform/middleware"
	"github.com/localbizconnect/platform-service/internal/store"
	"github.com/localbizconnect/platform-service/internal/storefront"
)

// Auth endpoint throttling.
const (
	authIPLimit      = 30 // requests per authIPWindow, per client IP
	authIPWindow     = time.Minute
	loginEmailLimit  = 5 // attempts per loginEmailWindow, per email
	loginEmailWindow = 15 * time.Minute
)

// Handlers is every module the API serves.
type Handlers struct {
	Health   *health.Handler
	Auth     *auth.Handler
	Business *business.Handler

	// Seller side. Optional: a nil module's routes are simply not served.
	Store     *store.Handler
	Catalog   *catalog.Handler
	Inventory *inventory.Handler
	Network   *network.Handler
	// Analytics is the seller's home-screen overview (sales, best sellers, stock alerts).
	Analytics *analytics.Handler
	// Storefront is the buyer-facing read side of a seller's store. Optional.
	Storefront *storefront.Handler

	// NewLimiter builds a named rate limiter. Optional: nil means the in-memory
	// limiter (per process); cmd/api passes a Redis one so limits hold across replicas.
	NewLimiter func(name string, limit int, window time.Duration) middleware.RateLimiter
}

func NewRouter(h Handlers, baseLogger *zap.Logger) *gin.Engine {
	newLimiter := h.NewLimiter
	if newLimiter == nil {
		newLimiter = func(_ string, limit int, window time.Duration) middleware.RateLimiter {
			return middleware.NewLimiter(limit, window)
		}
	}

	router := gin.Default()
	router.Use(apierror.RequestIDMiddleware())
	router.Use(logging.Middleware(baseLogger))

	router.GET("/healthz", h.Health.Healthz)
	router.GET("/readyz", h.Health.Readyz)

	api := router.Group("/api/v1")

	a := api.Group("/auth")
	a.Use(middleware.RateLimitByIP(newLimiter("auth-ip", authIPLimit, authIPWindow)))
	a.POST("/register", h.Auth.Register)

	loginLimiter := newLimiter("login-email", loginEmailLimit, loginEmailWindow)
	a.POST("/login", middleware.RateLimitByEmail(loginLimiter), h.Auth.Login)

	a.POST("/refresh", h.Auth.Refresh)
	a.POST("/logout", h.Auth.Logout)

	a.POST("/verify-email", h.Auth.VerifyEmail)
	a.POST("/resend-verification-email", h.Auth.ResendVerificationEmail)

	a.POST("/google", h.Auth.GoogleLogin)

	a.POST("/forgot-password", h.Auth.ForgotPassword)
	a.POST("/reset-password", h.Auth.ResetPassword)
	a.POST("/change-password", h.Auth.RequireAuth(), h.Auth.ChangePassword)

	// Signed-in endpoints: who am I, and my business.
	me := api.Group("")
	me.Use(h.Auth.RequireAuth())
	me.GET("/me", h.Business.GetMe)
	me.POST("/business", h.Business.RegisterBusiness)
	me.GET("/business", h.Business.GetBusiness)
	me.PUT("/business", h.Business.UpdateBusiness)

	// Buyer side: the stores a buyer is connected to.
	if h.Storefront != nil {
		h.Storefront.Routes(api, h.Auth.RequireAuth())
	}

	// Seller side: the caller's business comes from the session (RequireSeller),
	// never from the request. Catalog also needs their store (RequireStore).
	if h.Store != nil {
		requireAuth := h.Auth.RequireAuth()
		h.Store.Routes(api, requireAuth)
		if h.Catalog != nil {
			h.Catalog.Routes(api, requireAuth, h.Store.RequireSeller(), h.Store.RequireStore())
		}
		if h.Inventory != nil {
			h.Inventory.Routes(api, requireAuth, h.Store.RequireSeller())
		}
		if h.Analytics != nil {
			h.Analytics.Routes(api, requireAuth, h.Store.RequireSeller())
		}
		if h.Network != nil {
			h.Network.Routes(api, requireAuth, h.Store.RequireSeller(), h.Store.RequireStore())
		}
	}

	return router
}
