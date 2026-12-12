package inventory

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/localbizconnect/platform-service/internal/auth"
	"github.com/localbizconnect/platform-service/internal/platform/apierror"
	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/httpx"
	"github.com/localbizconnect/platform-service/internal/platform/money"
	"github.com/localbizconnect/platform-service/internal/store"
)

func stockResponse(r db.GetStockRowRow) StockResponse {
	s := StockResponse{
		VariantID: httpx.ID(r.VariantID), WarehouseID: httpx.ID(r.WarehouseID), ProductID: httpx.ID(r.ProductID),
		ProductTitle: r.ProductTitle, SKU: r.Sku, Unit: r.Unit, WarehouseName: r.WarehouseName, WarehouseCode: r.WarehouseCode,
		OnHand: r.OnHand, Reserved: r.Reserved, Available: r.Available, AvgCost: money.Ptr(r.AvgCost, 2),
		UpdatedAt: httpx.Time(r.UpdatedAt),
	}
	if r.ReorderLevel.Valid {
		s.ReorderLevel = &r.ReorderLevel.Int32
		s.LowStock = r.Available <= r.ReorderLevel.Int32
	}
	return s
}

func movementResponse(m db.StockMovement) MovementResponse {
	return MovementResponse{
		ID: httpx.ID(m.ID), VariantID: httpx.ID(m.VariantID), WarehouseID: httpx.ID(m.WarehouseID),
		Kind: m.Kind, QtyOnHand: m.QtyOnHand, QtyReserved: m.QtyReserved,
		OnHandAfter: m.OnHandAfter, ReservedAfter: m.ReservedAfter,
		Reason: httpx.Text(m.Reason), UnitCost: money.Ptr(m.UnitCost, 2), RefType: httpx.Text(m.RefType),
		RefID: httpx.OptID(m.RefID), Note: httpx.Text(m.Note), CreatedAt: httpx.Time(m.CreatedAt),
	}
}

// stockTarget resolves a (variant, warehouse) pair inside the caller's
// business, with the rules every stock write shares: the variant exists and
// tracks stock, the warehouse exists and is active. A nil failure means ok.
func stockTarget(ctx context.Context, q db.Querier, business, variant, warehouse pgtype.UUID) (*failure, error) {
	v, err := q.GetOwnedVariant(ctx, db.GetOwnedVariantParams{ID: variant, BusinessID: business})
	if errors.Is(err, pgx.ErrNoRows) {
		return notFound("no such product variant"), nil
	}
	if err != nil {
		return nil, err
	}
	if !v.TrackStock {
		return conflict("this variant is make-to-order (track_stock is off), so it has no stock"), nil
	}
	w, err := q.GetWarehouse(ctx, db.GetWarehouseParams{ID: warehouse, BusinessID: business})
	if errors.Is(err, pgx.ErrNoRows) {
		return notFound("no such warehouse"), nil
	}
	if err != nil {
		return nil, err
	}
	if !w.IsActive {
		return conflict("this warehouse is inactive"), nil
	}
	return nil, nil
}

// loadStock returns one stock row in the caller's business.
func loadStock(ctx context.Context, q db.Querier, business, variant, warehouse pgtype.UUID) (StockResponse, error) {
	r, err := q.GetStockRow(ctx, db.GetStockRowParams{VariantID: variant, WarehouseID: warehouse, BusinessID: business})
	if err != nil {
		return StockResponse{}, err
	}
	return stockResponse(r), nil
}

// ---------------------------------------------------------------------------
// reads
// ---------------------------------------------------------------------------

// ListStock lists stock rows (variant x warehouse). Filters: warehouse_id,
// variant_id, q (product title / SKU), low=true (at or below reorder level).
func (h *Handler) ListStock(c *gin.Context) {
	seller, _ := store.SellerFromContext(c)
	page, ok := httpx.ParsePage(c)
	if !ok {
		return
	}
	p := db.ListStockParams{BusinessID: seller.Business.ID, RowLimit: page.Fetch(), RowOffset: page.Offset}
	wh, present, ok := httpx.QueryUUID(c, "warehouse_id")
	if !ok {
		return
	}
	if present {
		p.WarehouseID = wh
	}
	vr, present, ok := httpx.QueryUUID(c, "variant_id")
	if !ok {
		return
	}
	if present {
		p.VariantID = vr
	}
	if q := strings.TrimSpace(c.Query("q")); q != "" {
		p.Q = pgtype.Text{String: q, Valid: true}
	}
	if raw := c.Query("low"); raw != "" {
		low, err := strconv.ParseBool(raw)
		if err != nil {
			httpx.Invalid(c, "low", "must be true or false")
			return
		}
		p.LowOnly = low
	}
	rows, err := h.Query.ListStock(c.Request.Context(), p)
	if err != nil {
		h.internal(c, "list stock", err)
		return
	}
	rows, info := httpx.Trim(page, rows)
	out := make([]StockResponse, 0, len(rows))
	for _, r := range rows {
		out = append(out, stockResponse(db.GetStockRowRow(r)))
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", gin.H{"stock": out, "page": info})
}

func (h *Handler) GetStock(c *gin.Context) {
	seller, _ := store.SellerFromContext(c)
	variant, ok := httpx.PathUUID(c, "variant_id")
	if !ok {
		return
	}
	warehouse, ok := httpx.PathUUID(c, "warehouse_id")
	if !ok {
		return
	}
	s, err := loadStock(c.Request.Context(), h.Query, seller.Business.ID, variant, warehouse)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		apierror.RespondWithAPIError(c, "ErrNotFound", "no stock record for this variant in that warehouse")
	case err != nil:
		h.internal(c, "get stock", err)
	default:
		apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", s)
	}
}

var movementKinds = map[string]bool{"opening": true, "receipt": true, "adjustment": true, "reserve": true, "release": true, "dispatch": true, "return": true}

// ListMovements is the ledger, newest first. Filters: variant_id,
// warehouse_id, kind.
func (h *Handler) ListMovements(c *gin.Context) {
	seller, _ := store.SellerFromContext(c)
	page, ok := httpx.ParsePage(c)
	if !ok {
		return
	}
	p := db.ListStockMovementsParams{BusinessID: seller.Business.ID, RowLimit: page.Fetch(), RowOffset: page.Offset}
	vr, present, ok := httpx.QueryUUID(c, "variant_id")
	if !ok {
		return
	}
	if present {
		p.VariantID = vr
	}
	wh, present, ok := httpx.QueryUUID(c, "warehouse_id")
	if !ok {
		return
	}
	if present {
		p.WarehouseID = wh
	}
	if k := c.Query("kind"); k != "" {
		if !movementKinds[k] {
			httpx.Invalid(c, "kind", "unknown movement kind")
			return
		}
		p.Kind = pgtype.Text{String: k, Valid: true}
	}
	rows, err := h.Query.ListStockMovements(c.Request.Context(), p)
	if err != nil {
		h.internal(c, "list movements", err)
		return
	}
	rows, info := httpx.Trim(page, rows)
	out := make([]MovementResponse, 0, len(rows))
	for _, r := range rows {
		m := movementResponse(db.StockMovement{
			ID: r.ID, VariantID: r.VariantID, WarehouseID: r.WarehouseID, Kind: r.Kind, QtyOnHand: r.QtyOnHand,
			QtyReserved: r.QtyReserved, OnHandAfter: r.OnHandAfter, ReservedAfter: r.ReservedAfter, Reason: r.Reason,
			UnitCost: r.UnitCost, RefType: r.RefType, RefID: r.RefID, Note: r.Note, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt,
		})
		m.ProductTitle, m.SKU, m.WarehouseName = r.ProductTitle, r.Sku, r.WarehouseName
		out = append(out, m)
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", gin.H{"movements": out, "page": info})
}

// Valuation reports stock value per warehouse: on_hand x average cost.
func (h *Handler) Valuation(c *gin.Context) {
	seller, _ := store.SellerFromContext(c)
	rows, err := h.Query.StockValuation(c.Request.Context(), seller.Business.ID)
	if err != nil {
		h.internal(c, "stock valuation", err)
		return
	}
	lines := make([]ValuationLine, 0, len(rows))
	for _, r := range rows {
		lines = append(lines, ValuationLine{
			WarehouseID: httpx.ID(r.WarehouseID), WarehouseName: r.WarehouseName, WarehouseCode: r.WarehouseCode,
			Units: r.Units, Value: money.Format(r.Value, 2), UncostedLines: r.UncostedLines,
		})
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", gin.H{"warehouses": lines})
}

// ---------------------------------------------------------------------------
// writes
// ---------------------------------------------------------------------------

// SetOpeningStock records the first count of a variant in a warehouse. It can
// only be done once per pair; after that, stock changes by receipt or
// adjustment so the ledger stays the full story.
func (h *Handler) SetOpeningStock(c *gin.Context) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	user, _ := auth.UserFromContext(c)
	variant, ok := httpx.PathUUID(c, "variant_id")
	if !ok {
		return
	}
	warehouse, ok := httpx.PathUUID(c, "warehouse_id")
	if !ok {
		return
	}
	var req OpeningStockRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	qty := *req.Quantity
	var reorder pgtype.Int4
	if req.ReorderLevel != nil {
		reorder = pgtype.Int4{Int32: *req.ReorderLevel, Valid: true}
	}

	var fail *failure
	err := h.Query.ExecTx(ctx, func(q db.Querier) error {
		f, err := stockTarget(ctx, q, seller.Business.ID, variant, warehouse)
		if err != nil {
			return err
		}
		if f != nil {
			fail = f
			return nil
		}
		lvl, err := q.CreateStockLevel(ctx, db.CreateStockLevelParams{VariantID: variant, WarehouseID: warehouse, OnHand: qty, ReorderLevel: reorder})
		if err != nil {
			return err
		}
		if qty == 0 {
			return nil // a zero count writes the row but there is no change to record
		}
		_, err = q.InsertStockMovement(ctx, db.InsertStockMovementParams{
			VariantID: variant, WarehouseID: warehouse, Kind: "opening", QtyOnHand: qty,
			OnHandAfter: lvl.OnHand, ReservedAfter: lvl.Reserved, CreatedBy: user.ID,
		})
		return err
	})
	if err != nil {
		if name, uniq := httpx.UniqueViolation(err); uniq && name == "stock_levels_pkey" {
			conflict("opening stock is already set for this variant and warehouse; use a stock receipt or an adjustment").respond(c)
			return
		}
		h.internal(c, "set opening stock", err)
		return
	}
	if fail != nil {
		fail.respond(c)
		return
	}
	s, err := loadStock(ctx, h.Query, seller.Business.ID, variant, warehouse)
	if err != nil {
		h.internal(c, "load stock", err)
		return
	}
	apierror.RespondWithSuccessCreated(c, apierror.LBC2010Created, s)
}

// UpdateReorderLevel sets the low-stock threshold of one stock row.
func (h *Handler) UpdateReorderLevel(c *gin.Context) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	variant, ok := httpx.PathUUID(c, "variant_id")
	if !ok {
		return
	}
	warehouse, ok := httpx.PathUUID(c, "warehouse_id")
	if !ok {
		return
	}
	var req ReorderLevelRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	// Prove the pair is the caller's before touching it.
	if _, err := loadStock(ctx, h.Query, seller.Business.ID, variant, warehouse); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			apierror.RespondWithAPIError(c, "ErrNotFound", "no stock record for this variant in that warehouse")
			return
		}
		h.internal(c, "get stock", err)
		return
	}
	if _, err := h.Query.SetReorderLevel(ctx, db.SetReorderLevelParams{
		VariantID: variant, WarehouseID: warehouse, ReorderLevel: pgtype.Int4{Int32: *req.ReorderLevel, Valid: true},
	}); err != nil {
		h.internal(c, "set reorder level", err)
		return
	}
	s, err := loadStock(ctx, h.Query, seller.Business.ID, variant, warehouse)
	if err != nil {
		h.internal(c, "load stock", err)
		return
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", s)
}

// Adjust changes on_hand for a reason and writes the ledger line.
func (h *Handler) Adjust(c *gin.Context) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	user, _ := auth.UserFromContext(c)
	var req AdjustRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	if (req.Quantity == nil) == (req.Counted == nil) {
		httpx.Invalid(c, "quantity", "give exactly one of quantity or counted")
		return
	}
	reason := req.Reason
	if req.Quantity != nil {
		if *req.Quantity == 0 {
			httpx.Invalid(c, "quantity", "cannot be 0")
			return
		}
		if reason == "" {
			httpx.Invalid(c, "reason", "is required with quantity")
			return
		}
	} else {
		reason = "count_correction"
	}
	variant, _ := httpx.UUID(req.VariantID)
	warehouse, _ := httpx.UUID(req.WarehouseID)

	var (
		fail *failure
		mv   db.StockMovement
	)
	err := h.Query.ExecTx(ctx, func(q db.Querier) error {
		f, err := stockTarget(ctx, q, seller.Business.ID, variant, warehouse)
		if err != nil {
			return err
		}
		if f != nil {
			fail = f
			return nil
		}
		lvl, err := q.GetStockLevelForUpdate(ctx, db.GetStockLevelForUpdateParams{VariantID: variant, WarehouseID: warehouse})
		if errors.Is(err, pgx.ErrNoRows) {
			fail = notFound("no stock record yet; set the opening stock or post a receipt first")
			return nil
		}
		if err != nil {
			return err
		}
		var delta int32
		if req.Quantity != nil {
			delta = *req.Quantity
		} else {
			delta = *req.Counted - lvl.OnHand
			if delta == 0 {
				fail = invalid("counted", "matches the current on-hand quantity; nothing to adjust")
				return nil
			}
		}
		upd, err := q.AdjustStockOnHand(ctx, db.AdjustStockOnHandParams{VariantID: variant, WarehouseID: warehouse, Column3: delta})
		if errors.Is(err, pgx.ErrNoRows) {
			// The guard refused: this would dig into stock promised to orders.
			fail = &failure{key: "ErrInsufficientStock", msg: fmt.Sprintf(
				"cannot reduce below the %d unit(s) reserved for orders (on hand %d)", lvl.Reserved, lvl.OnHand)}
			return nil
		}
		if err != nil {
			return err
		}
		mv, err = q.InsertStockMovement(ctx, db.InsertStockMovementParams{
			VariantID: variant, WarehouseID: warehouse, Kind: "adjustment", QtyOnHand: delta,
			OnHandAfter: upd.OnHand, ReservedAfter: upd.Reserved,
			Reason: pgtype.Text{String: reason, Valid: true}, RefType: pgtype.Text{String: "manual", Valid: true},
			RefID: newRef(), Note: httpx.NullText(req.Note), CreatedBy: user.ID,
		})
		return err
	})
	if err != nil {
		h.internal(c, "adjust stock", err)
		return
	}
	if fail != nil {
		fail.respond(c)
		return
	}
	s, err := loadStock(ctx, h.Query, seller.Business.ID, variant, warehouse)
	if err != nil {
		h.internal(c, "load stock", err)
		return
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", AdjustResponse{Stock: s, Movement: movementResponse(mv)})
}
