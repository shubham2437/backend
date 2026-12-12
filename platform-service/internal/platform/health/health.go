// Package health serves the liveness and readiness probes.
package health

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"
)

// Pinger is what readiness checks: *pgxpool.Pool satisfies it.
type Pinger interface {
	Ping(ctx context.Context) error
}

type Handler struct {
	DB Pinger
}

// Healthz reports that the process is up.
func (h *Handler) Healthz(c *gin.Context) {
	c.Status(http.StatusOK)
}

// Readyz reports that the process can reach its database.
func (h *Handler) Readyz(c *gin.Context) {
	if err := h.DB.Ping(c.Request.Context()); err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "database unreachable"})
		return
	}
	c.Status(http.StatusOK)
}
