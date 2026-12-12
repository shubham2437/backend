package store

import (
	"errors"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/platform/apierror"
	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/httpx"
)

func sectionResponse(s db.StoreSection) SectionResponse {
	return SectionResponse{ID: httpx.ID(s.ID), Name: s.Name, SortOrder: s.SortOrder, CreatedAt: httpx.Time(s.CreatedAt)}
}

func (h *Handler) respondSectionWriteError(c *gin.Context, err error) {
	if name, ok := httpx.UniqueViolation(err); ok && name == "sections_name_unique_idx" {
		apierror.RespondWithAPIError(c, "ErrConflict", "you already have a section with this name")
		return
	}
	h.Log(c).Error("section write", zap.Error(err))
	apierror.RespondWithAPIError(c, "ErrInternalError")
}

func (h *Handler) CreateSection(c *gin.Context) {
	seller, _ := SellerFromContext(c)
	var req CreateSectionRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	var order int16
	if req.SortOrder != nil {
		order = *req.SortOrder
	}
	sec, err := h.Query.CreateStoreSection(c.Request.Context(), db.CreateStoreSectionParams{
		StoreID: seller.Store.ID, Name: strings.TrimSpace(req.Name), SortOrder: order,
	})
	if err != nil {
		h.respondSectionWriteError(c, err)
		return
	}
	h.Cache.SectionsChanged(c.Request.Context(), seller.Store.ID)
	apierror.RespondWithSuccessCreated(c, apierror.LBC2010Created, sectionResponse(sec))
}

func (h *Handler) ListSections(c *gin.Context) {
	seller, _ := SellerFromContext(c)
	rows, err := h.Query.ListStoreSections(c.Request.Context(), seller.Store.ID)
	if err != nil {
		h.Log(c).Error("list sections", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}
	out := make([]SectionResponse, 0, len(rows))
	for _, r := range rows {
		out = append(out, sectionResponse(r))
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", gin.H{"sections": out})
}

func (h *Handler) UpdateSection(c *gin.Context) {
	seller, _ := SellerFromContext(c)
	id, ok := httpx.PathUUID(c, "section_id")
	if !ok {
		return
	}
	var req UpdateSectionRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	var updated db.StoreSection
	notFound := false
	err := h.Query.ExecTx(c.Request.Context(), func(q db.Querier) error {
		cur, err := q.GetStoreSectionForUpdate(c.Request.Context(), db.GetStoreSectionForUpdateParams{ID: id, StoreID: seller.Store.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			notFound = true
			return nil
		}
		if err != nil {
			return err
		}
		p := db.UpdateStoreSectionParams{ID: cur.ID, Name: cur.Name, SortOrder: cur.SortOrder}
		if req.Name != nil {
			p.Name = strings.TrimSpace(*req.Name)
		}
		if req.SortOrder != nil {
			p.SortOrder = *req.SortOrder
		}
		updated, err = q.UpdateStoreSection(c.Request.Context(), p)
		return err
	})
	switch {
	case err != nil:
		h.respondSectionWriteError(c, err)
	case notFound:
		apierror.RespondWithAPIError(c, "ErrNotFound")
	default:
		h.Cache.SectionsChanged(c.Request.Context(), seller.Store.ID)
		apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", sectionResponse(updated))
	}
}

// DeleteSection removes the shelf; its products stay in the store, unshelved.
func (h *Handler) DeleteSection(c *gin.Context) {
	seller, _ := SellerFromContext(c)
	id, ok := httpx.PathUUID(c, "section_id")
	if !ok {
		return
	}
	notFound := false
	err := h.Query.ExecTx(c.Request.Context(), func(q db.Querier) error {
		if _, err := q.GetStoreSectionForUpdate(c.Request.Context(), db.GetStoreSectionForUpdateParams{ID: id, StoreID: seller.Store.ID}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				notFound = true
				return nil
			}
			return err
		}
		if err := q.ClearProductsSection(c.Request.Context(), id); err != nil {
			return err
		}
		return q.SoftDeleteStoreSection(c.Request.Context(), id)
	})
	switch {
	case err != nil:
		h.Log(c).Error("delete section", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
	case notFound:
		apierror.RespondWithAPIError(c, "ErrNotFound")
	default:
		h.Cache.SectionsChanged(c.Request.Context(), seller.Store.ID)
		apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", nil)
	}
}
