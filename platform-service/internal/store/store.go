package store

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/platform/apierror"
	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/httpx"
	"github.com/localbizconnect/platform-service/internal/platform/money"
)

func storeResponse(s db.SellerStore) StoreResponse {
	return StoreResponse{
		ID:            httpx.ID(s.ID),
		Name:          s.Name,
		Slug:          s.Slug,
		Tagline:       httpx.Text(s.Tagline),
		BannerKey:     httpx.Text(s.BannerKey),
		MinOrderValue: money.Ptr(s.MinOrderValue, 2),
		AcceptsOrders: s.AcceptsOrders,
		Status:        s.Status,
		CreatedAt:     httpx.Time(s.CreatedAt),
		UpdatedAt:     httpx.Time(s.UpdatedAt),
	}
}

// parseMinOrder reads "" as "no minimum".
func parseMinOrder(s string) (pgtype.Numeric, bool) {
	if strings.TrimSpace(s) == "" {
		return pgtype.Numeric{}, true
	}
	n, err := money.Parse(s, 2)
	return n, err == nil
}

// respondStoreWriteError maps the unique indexes a store write can trip.
func (h *Handler) respondStoreWriteError(c *gin.Context, err error) {
	if name, ok := httpx.UniqueViolation(err); ok {
		switch name {
		case "stores_one_per_business_idx":
			apierror.RespondWithAPIError(c, "ErrConflict", "you already have a store")
			return
		case "stores_slug_unique_idx":
			apierror.RespondWithAPIError(c, "ErrConflict", "this store name is taken, choose another slug")
			return
		}
	}
	h.Log(c).Error("store write", zap.Error(err))
	apierror.RespondWithAPIError(c, "ErrInternalError")
}

// CreateStore opens the caller's store in "draft".
func (h *Handler) CreateStore(c *gin.Context) {
	seller, _ := SellerFromContext(c)
	var req CreateStoreRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	minOrder, ok := parseMinOrder(req.MinOrderValue)
	if !ok {
		httpx.Invalid(c, "min_order_value", "must be a non-negative amount with at most 2 decimals")
		return
	}
	accepts := true
	if req.AcceptsOrders != nil {
		accepts = *req.AcceptsOrders
	}

	slug := strings.TrimSpace(req.Slug)
	autoSlug := slug == ""
	if autoSlug {
		if slug = httpx.Slug(req.Name, 60); slug == "" {
			slug = "store"
		}
	} else if !httpx.SlugPattern.MatchString(slug) {
		httpx.Invalid(c, "slug", "use lowercase letters, digits and single hyphens")
		return
	}

	// One INSERT per attempt: a unique violation aborts a transaction, so the
	// retry with a random suffix for a derived slug must be a fresh statement.
	for attempt := 0; ; attempt++ {
		st, err := h.Query.CreateStore(c.Request.Context(), db.CreateStoreParams{
			BusinessID:    seller.Business.ID,
			Name:          strings.TrimSpace(req.Name),
			Slug:          slug,
			Tagline:       httpx.NullText(req.Tagline),
			MinOrderValue: minOrder,
			AcceptsOrders: accepts,
		})
		if err == nil {
			h.Cache.StoreChanged(c.Request.Context(), st.ID, seller.Business.ID)
			apierror.RespondWithSuccessCreated(c, apierror.LBC2010Created, storeResponse(st))
			return
		}
		if name, isUnique := httpx.UniqueViolation(err); autoSlug && isUnique && name == "stores_slug_unique_idx" && attempt < 5 {
			slug = httpx.Slug(req.Name, 52) + "-" + randHex(2)
			continue
		}
		h.respondStoreWriteError(c, err)
		return
	}
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// GetStore returns the caller's store, or 404 until they create one.
func (h *Handler) GetStore(c *gin.Context) {
	seller, _ := SellerFromContext(c)
	st, err := h.Query.GetStoreByBusiness(c.Request.Context(), seller.Business.ID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		apierror.RespondWithAPIError(c, "ErrNotFound", "create your store first")
	case err != nil:
		h.Log(c).Error("get store", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
	default:
		apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", storeResponse(st))
	}
}

// allowedTransition is the store lifecycle: draft -> active <-> paused, and
// any live state -> closed. Closed is final.
func allowedTransition(from, to string) bool {
	if from == to {
		return true
	}
	switch from {
	case "draft":
		return to == "active" || to == "closed"
	case "active":
		return to == "paused" || to == "closed"
	case "paused":
		return to == "active" || to == "closed"
	}
	return false
}

// UpdateStore edits the fields that are present in the body.
func (h *Handler) UpdateStore(c *gin.Context) {
	seller, _ := SellerFromContext(c)
	var req UpdateStoreRequest
	if !httpx.BindJSON(c, &req) {
		return
	}

	var (
		updated db.SellerStore
		failKey string
		failMsg string
	)
	err := h.Query.ExecTx(c.Request.Context(), func(q db.Querier) error {
		cur, err := q.GetStoreByBusinessForUpdate(c.Request.Context(), seller.Business.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			failKey, failMsg = "ErrNotFound", "create your store first"
			return nil
		}
		if err != nil {
			return err
		}
		p := db.UpdateStoreParams{
			ID: cur.ID, Name: cur.Name, Slug: cur.Slug, Tagline: cur.Tagline, BannerKey: cur.BannerKey,
			MinOrderValue: cur.MinOrderValue, AcceptsOrders: cur.AcceptsOrders, Status: cur.Status,
		}
		if req.Name != nil {
			p.Name = strings.TrimSpace(*req.Name)
		}
		if req.Slug != nil {
			if !httpx.SlugPattern.MatchString(*req.Slug) {
				failKey, failMsg = "ErrInvalidInput", "slug: use lowercase letters, digits and single hyphens"
				return nil
			}
			p.Slug = *req.Slug
		}
		if req.Tagline != nil {
			p.Tagline = httpx.NullText(*req.Tagline)
		}
		if req.BannerKey != nil {
			p.BannerKey = httpx.NullText(*req.BannerKey)
		}
		if req.MinOrderValue != nil {
			n, ok := parseMinOrder(*req.MinOrderValue)
			if !ok {
				failKey, failMsg = "ErrInvalidInput", "min_order_value: must be a non-negative amount with at most 2 decimals"
				return nil
			}
			p.MinOrderValue = n
		}
		if req.AcceptsOrders != nil {
			p.AcceptsOrders = *req.AcceptsOrders
		}
		if req.Status != nil && *req.Status != cur.Status {
			if !allowedTransition(cur.Status, *req.Status) {
				failKey, failMsg = "ErrConflict", "a "+cur.Status+" store cannot become "+*req.Status
				return nil
			}
			// Opening the store to buyers needs a verified business.
			if *req.Status == "active" && seller.Business.VerificationStatus != "verified" {
				failKey, failMsg = "ErrForbidden", "your business must be verified before the store can go live"
				return nil
			}
			p.Status = *req.Status
		}
		updated, err = q.UpdateStore(c.Request.Context(), p)
		return err
	})
	switch {
	case err != nil:
		h.respondStoreWriteError(c, err)
	case failKey != "":
		apierror.RespondWithAPIError(c, failKey, failMsg)
	default:
		h.Cache.StoreChanged(c.Request.Context(), updated.ID, seller.Business.ID)
		apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", storeResponse(updated))
	}
}
