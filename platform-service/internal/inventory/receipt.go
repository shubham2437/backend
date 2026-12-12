package inventory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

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

const dateLayout = "2006-01-02"

func receiptResponse(r db.StockReceipt) ReceiptResponse {
	return ReceiptResponse{
		ID: httpx.ID(r.ID), WarehouseID: httpx.ID(r.WarehouseID), SupplierName: httpx.Text(r.SupplierName),
		SupplierInvoiceNo: httpx.Text(r.SupplierInvoiceNo), ReceivedOn: r.ReceivedOn.Time.Format(dateLayout),
		Note: httpx.Text(r.Note), Status: r.Status, PostedAt: httpx.OptTime(r.PostedAt),
		CreatedAt: httpx.Time(r.CreatedAt), UpdatedAt: httpx.Time(r.UpdatedAt),
	}
}

func loadReceipt(ctx context.Context, q db.Querier, business, id pgtype.UUID) (ReceiptResponse, error) {
	r, err := q.GetReceipt(ctx, db.GetReceiptParams{ID: id, BusinessID: business})
	if err != nil {
		return ReceiptResponse{}, err
	}
	resp := receiptResponse(r)
	items, err := q.ListReceiptItems(ctx, id)
	if err != nil {
		return resp, err
	}
	resp.Items = make([]ReceiptItemResponse, 0, len(items))
	for _, it := range items {
		resp.Items = append(resp.Items, ReceiptItemResponse{
			VariantID: httpx.ID(it.VariantID), SKU: it.Sku, ProductTitle: it.ProductTitle, Unit: it.Unit,
			Quantity: it.Quantity, UnitCost: money.Ptr(it.UnitCost, 2),
		})
	}
	return resp, nil
}

// parseReceivedOn reads YYYY-MM-DD; empty means today. A date more than a
// day ahead is a typo, not a delivery.
func parseReceivedOn(s string) (pgtype.Date, *failure) {
	if strings.TrimSpace(s) == "" {
		return pgtype.Date{Time: time.Now().UTC().Truncate(24 * time.Hour), Valid: true}, nil
	}
	t, err := time.Parse(dateLayout, s)
	if err != nil {
		return pgtype.Date{}, invalid("received_on", "use the format YYYY-MM-DD")
	}
	if t.After(time.Now().UTC().Add(48 * time.Hour)) {
		return pgtype.Date{}, invalid("received_on", "cannot be in the future")
	}
	return pgtype.Date{Time: t, Valid: true}, nil
}

type parsedItem struct {
	variant pgtype.UUID
	qty     int32
	cost    pgtype.Numeric
}

func parseItems(in []ReceiptItemInput) ([]parsedItem, *failure) {
	seen := map[pgtype.UUID]bool{}
	out := make([]parsedItem, 0, len(in))
	for _, it := range in {
		id, ok := httpx.UUID(it.VariantID)
		if !ok {
			return nil, invalid("items", "variant_id must be a valid id")
		}
		if seen[id] {
			return nil, invalid("items", "a variant can appear only once per receipt")
		}
		seen[id] = true
		pi := parsedItem{variant: id, qty: it.Quantity}
		if strings.TrimSpace(it.UnitCost) != "" {
			cost, err := money.Parse(it.UnitCost, 2)
			if err != nil {
				return nil, invalid("items", "unit_cost must be a non-negative amount with at most 2 decimals")
			}
			pi.cost = cost
		}
		out = append(out, pi)
	}
	return out, nil
}

// checkReceiptTargets confirms the warehouse is the caller's and active, and
// every variant is the caller's and tracks stock.
func checkReceiptTargets(ctx context.Context, q db.Querier, business, warehouse pgtype.UUID, items []parsedItem) (*failure, error) {
	w, err := q.GetWarehouse(ctx, db.GetWarehouseParams{ID: warehouse, BusinessID: business})
	if errors.Is(err, pgx.ErrNoRows) {
		return invalid("warehouse_id", "no such warehouse"), nil
	}
	if err != nil {
		return nil, err
	}
	if !w.IsActive {
		return conflict("this warehouse is inactive"), nil
	}
	for _, it := range items {
		v, err := q.GetOwnedVariant(ctx, db.GetOwnedVariantParams{ID: it.variant, BusinessID: business})
		if errors.Is(err, pgx.ErrNoRows) {
			return invalid("items", "unknown variant "+httpx.ID(it.variant)), nil
		}
		if err != nil {
			return nil, err
		}
		if !v.TrackStock {
			return conflict("variant " + v.Sku + " is make-to-order (track_stock is off), so it cannot be received"), nil
		}
	}
	return nil, nil
}

func writeItems(ctx context.Context, q db.Querier, receipt pgtype.UUID, items []parsedItem) error {
	if err := q.DeleteReceiptItems(ctx, receipt); err != nil {
		return err
	}
	for _, it := range items {
		if _, err := q.InsertReceiptItem(ctx, db.InsertReceiptItemParams{ReceiptID: receipt, VariantID: it.variant, Quantity: it.qty, UnitCost: it.cost}); err != nil {
			return err
		}
	}
	return nil
}

// CreateReceipt saves a draft stock-in. Nothing changes in stock until it is posted.
func (h *Handler) CreateReceipt(c *gin.Context) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	user, _ := auth.UserFromContext(c)
	var req CreateReceiptRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	warehouse, _ := httpx.UUID(req.WarehouseID)
	receivedOn, f := parseReceivedOn(req.ReceivedOn)
	if f != nil {
		f.respond(c)
		return
	}
	items, f := parseItems(req.Items)
	if f != nil {
		f.respond(c)
		return
	}

	var (
		fail *failure
		id   pgtype.UUID
	)
	err := h.Query.ExecTx(ctx, func(q db.Querier) error {
		ff, err := checkReceiptTargets(ctx, q, seller.Business.ID, warehouse, items)
		if err != nil {
			return err
		}
		if ff != nil {
			fail = ff
			return nil
		}
		r, err := q.CreateReceipt(ctx, db.CreateReceiptParams{
			BusinessID: seller.Business.ID, WarehouseID: warehouse, SupplierName: httpx.NullText(req.SupplierName),
			SupplierInvoiceNo: httpx.NullText(req.SupplierInvoiceNo), ReceivedOn: receivedOn, Note: httpx.NullText(req.Note), CreatedBy: user.ID,
		})
		if err != nil {
			return err
		}
		id = r.ID
		return writeItems(ctx, q, r.ID, items)
	})
	if err != nil {
		h.internal(c, "create receipt", err)
		return
	}
	if fail != nil {
		fail.respond(c)
		return
	}
	resp, err := loadReceipt(ctx, h.Query, seller.Business.ID, id)
	if err != nil {
		h.internal(c, "load receipt", err)
		return
	}
	apierror.RespondWithSuccessCreated(c, apierror.LBC2010Created, resp)
}

// ListReceipts lists stock-ins, newest first. Filters: status, warehouse_id.
func (h *Handler) ListReceipts(c *gin.Context) {
	seller, _ := store.SellerFromContext(c)
	page, ok := httpx.ParsePage(c)
	if !ok {
		return
	}
	p := db.ListReceiptsParams{BusinessID: seller.Business.ID, RowLimit: page.Fetch(), RowOffset: page.Offset}
	if s := c.Query("status"); s != "" {
		if s != "draft" && s != "posted" && s != "cancelled" {
			httpx.Invalid(c, "status", "must be one of: draft, posted, cancelled")
			return
		}
		p.Status = pgtype.Text{String: s, Valid: true}
	}
	wh, present, ok := httpx.QueryUUID(c, "warehouse_id")
	if !ok {
		return
	}
	if present {
		p.WarehouseID = wh
	}
	rows, err := h.Query.ListReceipts(c.Request.Context(), p)
	if err != nil {
		h.internal(c, "list receipts", err)
		return
	}
	rows, info := httpx.Trim(page, rows)
	out := make([]ReceiptResponse, 0, len(rows))
	for _, r := range rows {
		resp := receiptResponse(db.StockReceipt{
			ID: r.ID, BusinessID: r.BusinessID, WarehouseID: r.WarehouseID, SupplierName: r.SupplierName,
			SupplierInvoiceNo: r.SupplierInvoiceNo, ReceivedOn: r.ReceivedOn, Note: r.Note, Status: r.Status,
			PostedAt: r.PostedAt, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		})
		n := r.ItemCount
		resp.ItemCount = &n
		out = append(out, resp)
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", gin.H{"receipts": out, "page": info})
}

func (h *Handler) GetReceipt(c *gin.Context) {
	seller, _ := store.SellerFromContext(c)
	id, ok := httpx.PathUUID(c, "receipt_id")
	if !ok {
		return
	}
	resp, err := loadReceipt(c.Request.Context(), h.Query, seller.Business.ID, id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		apierror.RespondWithAPIError(c, "ErrNotFound")
	case err != nil:
		h.internal(c, "get receipt", err)
	default:
		apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", resp)
	}
}

// UpdateReceipt edits a draft; a posted or cancelled receipt is read-only
// (fix a posted mistake with an adjustment).
func (h *Handler) UpdateReceipt(c *gin.Context) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	id, ok := httpx.PathUUID(c, "receipt_id")
	if !ok {
		return
	}
	var req UpdateReceiptRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	var items []parsedItem
	if req.Items != nil {
		var f *failure
		if items, f = parseItems(*req.Items); f != nil {
			f.respond(c)
			return
		}
	}

	var fail *failure
	err := h.Query.ExecTx(ctx, func(q db.Querier) error {
		cur, err := q.GetReceiptForUpdate(ctx, db.GetReceiptForUpdateParams{ID: id, BusinessID: seller.Business.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			fail = notFound("")
			return nil
		}
		if err != nil {
			return err
		}
		if cur.Status != "draft" {
			fail = conflict("only a draft receipt can be edited; this one is " + cur.Status)
			return nil
		}
		p := db.UpdateReceiptParams{
			ID: cur.ID, WarehouseID: cur.WarehouseID, SupplierName: cur.SupplierName,
			SupplierInvoiceNo: cur.SupplierInvoiceNo, ReceivedOn: cur.ReceivedOn, Note: cur.Note,
		}
		if req.WarehouseID != nil {
			p.WarehouseID, _ = httpx.UUID(*req.WarehouseID)
		}
		if req.SupplierName != nil {
			p.SupplierName = httpx.NullText(*req.SupplierName)
		}
		if req.SupplierInvoiceNo != nil {
			p.SupplierInvoiceNo = httpx.NullText(*req.SupplierInvoiceNo)
		}
		if req.ReceivedOn != nil {
			d, f := parseReceivedOn(*req.ReceivedOn)
			if f != nil {
				fail = f
				return nil
			}
			p.ReceivedOn = d
		}
		if req.Note != nil {
			p.Note = httpx.NullText(*req.Note)
		}

		// Re-check what the draft will point at: the new warehouse, and the new
		// items (or, if only the warehouse changed, the existing ones).
		check := items
		if req.Items == nil {
			existing, err := q.ListReceiptItems(ctx, cur.ID)
			if err != nil {
				return err
			}
			check = make([]parsedItem, 0, len(existing))
			for _, e := range existing {
				check = append(check, parsedItem{variant: e.VariantID, qty: e.Quantity, cost: e.UnitCost})
			}
		}
		ff, err := checkReceiptTargets(ctx, q, seller.Business.ID, p.WarehouseID, check)
		if err != nil {
			return err
		}
		if ff != nil {
			fail = ff
			return nil
		}
		if _, err := q.UpdateReceipt(ctx, p); err != nil {
			return err
		}
		if req.Items != nil {
			return writeItems(ctx, q, cur.ID, items)
		}
		return nil
	})
	if err != nil {
		h.internal(c, "update receipt", err)
		return
	}
	if fail != nil {
		fail.respond(c)
		return
	}
	resp, err := loadReceipt(ctx, h.Query, seller.Business.ID, id)
	if err != nil {
		h.internal(c, "load receipt", err)
		return
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", resp)
}

// PostReceipt turns a draft into stock: for each item the level goes up (and
// is created if this variant was never in the warehouse), the average cost is
// re-weighted, and a ledger line is written. All in one transaction.
func (h *Handler) PostReceipt(c *gin.Context) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	user, _ := auth.UserFromContext(c)
	id, ok := httpx.PathUUID(c, "receipt_id")
	if !ok {
		return
	}
	var fail *failure
	err := h.Query.ExecTx(ctx, func(q db.Querier) error {
		cur, err := q.GetReceiptForUpdate(ctx, db.GetReceiptForUpdateParams{ID: id, BusinessID: seller.Business.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			fail = notFound("")
			return nil
		}
		if err != nil {
			return err
		}
		if cur.Status != "draft" {
			fail = conflict("this receipt is already " + cur.Status)
			return nil
		}
		rows, err := q.ListReceiptItems(ctx, cur.ID) // ordered by variant_id: a stable lock order
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			fail = conflict("the receipt has no items")
			return nil
		}
		items := make([]parsedItem, 0, len(rows))
		for _, r := range rows {
			items = append(items, parsedItem{variant: r.VariantID, qty: r.Quantity, cost: r.UnitCost})
		}
		ff, err := checkReceiptTargets(ctx, q, seller.Business.ID, cur.WarehouseID, items)
		if err != nil {
			return err
		}
		if ff != nil {
			fail = ff
			return nil
		}
		for _, it := range items {
			lvl, err := q.UpsertReceivedStock(ctx, db.UpsertReceivedStockParams{
				VariantID: it.variant, WarehouseID: cur.WarehouseID, OnHand: it.qty, AvgCost: it.cost,
			})
			if err != nil {
				return err
			}
			if _, err := q.InsertStockMovement(ctx, db.InsertStockMovementParams{
				VariantID: it.variant, WarehouseID: cur.WarehouseID, Kind: "receipt", QtyOnHand: it.qty,
				OnHandAfter: lvl.OnHand, ReservedAfter: lvl.Reserved, UnitCost: it.cost,
				RefType: pgtype.Text{String: "receipt", Valid: true}, RefID: cur.ID, CreatedBy: user.ID,
			}); err != nil {
				return err
			}
		}
		_, err = q.SetReceiptStatus(ctx, db.SetReceiptStatusParams{ID: cur.ID, Status: "posted"})
		return err
	})
	if err != nil {
		h.internal(c, "post receipt", err)
		return
	}
	if fail != nil {
		fail.respond(c)
		return
	}
	resp, err := loadReceipt(ctx, h.Query, seller.Business.ID, id)
	if err != nil {
		h.internal(c, "load receipt", err)
		return
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", resp)
}

// CancelReceipt discards a draft. A posted receipt cannot be cancelled.
func (h *Handler) CancelReceipt(c *gin.Context) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	id, ok := httpx.PathUUID(c, "receipt_id")
	if !ok {
		return
	}
	var fail *failure
	err := h.Query.ExecTx(ctx, func(q db.Querier) error {
		cur, err := q.GetReceiptForUpdate(ctx, db.GetReceiptForUpdateParams{ID: id, BusinessID: seller.Business.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			fail = notFound("")
			return nil
		}
		if err != nil {
			return err
		}
		if cur.Status != "draft" {
			fail = conflict(fmt.Sprintf("a %s receipt cannot be cancelled; correct stock with an adjustment", cur.Status))
			return nil
		}
		_, err = q.SetReceiptStatus(ctx, db.SetReceiptStatusParams{ID: cur.ID, Status: "cancelled"})
		return err
	})
	if err != nil {
		h.internal(c, "cancel receipt", err)
		return
	}
	if fail != nil {
		fail.respond(c)
		return
	}
	resp, err := loadReceipt(ctx, h.Query, seller.Business.ID, id)
	if err != nil {
		h.internal(c, "load receipt", err)
		return
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", resp)
}
