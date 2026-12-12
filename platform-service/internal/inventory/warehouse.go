package inventory

import (
	"crypto/rand"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/platform/apierror"
	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/httpx"
	"github.com/localbizconnect/platform-service/internal/store"
)

var (
	codePattern    = regexp.MustCompile(`^[A-Z0-9-]{1,20}$`)
	pincodePattern = regexp.MustCompile(`^[1-9][0-9]{5}$`)
)

// failure is a business-rule rejection found inside a transaction: the
// closure returns nil (nothing half-written) and the handler answers it.
type failure struct {
	key   string
	msg   string
	field string
}

func (f *failure) respond(c *gin.Context) {
	if f.field != "" {
		httpx.Invalid(c, f.field, f.msg)
		return
	}
	apierror.RespondWithAPIError(c, f.key, f.msg)
}

func invalid(field, msg string) *failure {
	return &failure{key: "ErrInvalidInput", field: field, msg: msg}
}
func conflict(msg string) *failure { return &failure{key: "ErrConflict", msg: msg} }
func notFound(msg string) *failure { return &failure{key: "ErrNotFound", msg: msg} }

func (h *Handler) internal(c *gin.Context, what string, err error) {
	h.Log(c).Error(what, zap.Error(err))
	apierror.RespondWithAPIError(c, "ErrInternalError")
}

func warehouseResponse(w db.GetWarehouseRow) WarehouseResponse {
	return WarehouseResponse{
		ID: httpx.ID(w.ID), Name: w.Name, Code: w.Code, IsDefault: w.IsDefault, IsActive: w.IsActive,
		Address: WarehouseAddress{
			ID: httpx.ID(w.AddressID), Type: w.AddressType, Line1: w.Line1, Line2: httpx.Text(w.Line2),
			Landmark: httpx.Text(w.Landmark), City: w.City, State: w.State, Pincode: w.Pincode,
		},
		CreatedAt: httpx.Time(w.CreatedAt), UpdatedAt: httpx.Time(w.UpdatedAt),
	}
}

func warehouseFailure(err error) *failure {
	if name, ok := httpx.UniqueViolation(err); ok {
		switch name {
		case "warehouses_code_unique_idx":
			return conflict("you already have a warehouse with this code")
		case "warehouses_one_default_idx":
			return conflict("another warehouse is already the default")
		}
	}
	return nil
}

// newRef is a random v4 UUID for ledger lines that have no document to point
// at (manual adjustments): ref_type and ref_id are either both set or both NULL.
func newRef() pgtype.UUID {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return pgtype.UUID{Bytes: b, Valid: true}
}

func normCode(s string) string { return strings.ToUpper(strings.TrimSpace(s)) }

// CreateWarehouse adds a godown / shop. The first one is the default.
func (h *Handler) CreateWarehouse(c *gin.Context) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	var req CreateWarehouseRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	if (req.AddressID == "") == (req.Address == nil) {
		httpx.Invalid(c, "address", "give either address_id or a new address")
		return
	}
	code := normCode(req.Code)
	if code != "" && !codePattern.MatchString(code) {
		httpx.Invalid(c, "code", "use capital letters, digits and hyphens (up to 20)")
		return
	}
	if a := req.Address; a != nil && !pincodePattern.MatchString(strings.TrimSpace(a.Pincode)) {
		httpx.Invalid(c, "address.pincode", "enter a valid 6-digit pincode")
		return
	}

	var (
		fail *failure
		newW pgtype.UUID
	)
	err := h.Query.ExecTx(ctx, func(q db.Querier) error {
		n, err := q.CountWarehouses(ctx, seller.Business.ID)
		if err != nil {
			return err
		}
		if code == "" {
			code = fmt.Sprintf("WH-%d", n+1)
		}

		var addrID pgtype.UUID
		if req.AddressID != "" {
			id, valid := httpx.UUID(req.AddressID)
			if !valid {
				fail = invalid("address_id", "must be a valid id")
				return nil
			}
			a, err := q.GetOwnedAddress(ctx, db.GetOwnedAddressParams{ID: id, BusinessID: seller.Business.ID})
			if errors.Is(err, pgx.ErrNoRows) {
				fail = invalid("address_id", "no such address on your business")
				return nil
			}
			if err != nil {
				return err
			}
			if a.AddressType != "warehouse" && a.AddressType != "shop" {
				fail = invalid("address_id", "a warehouse needs a warehouse or shop address")
				return nil
			}
			addrID = a.ID
		} else {
			typ := req.Address.Type
			if typ == "" {
				typ = "warehouse"
			}
			a, err := q.CreateWarehouseAddress(ctx, db.CreateWarehouseAddressParams{
				BusinessID: seller.Business.ID, AddressType: typ, Line1: strings.TrimSpace(req.Address.Line1),
				Line2: httpx.NullText(req.Address.Line2), Landmark: httpx.NullText(req.Address.Landmark),
				City: strings.TrimSpace(req.Address.City), State: strings.TrimSpace(req.Address.State),
				Pincode: strings.TrimSpace(req.Address.Pincode),
			})
			if err != nil {
				return err
			}
			addrID = a.ID
		}

		isDefault := req.IsDefault || n == 0
		if isDefault {
			if err := q.ClearDefaultWarehouse(ctx, seller.Business.ID); err != nil {
				return err
			}
		}
		w, err := q.CreateWarehouse(ctx, db.CreateWarehouseParams{
			BusinessID: seller.Business.ID, AddressID: addrID, Name: strings.TrimSpace(req.Name), Code: code, IsDefault: isDefault,
		})
		newW = w.ID
		return err
	})
	if err != nil {
		if f := warehouseFailure(err); f != nil {
			f.respond(c)
			return
		}
		h.internal(c, "create warehouse", err)
		return
	}
	if fail != nil {
		fail.respond(c)
		return
	}
	w, err := h.Query.GetWarehouse(ctx, db.GetWarehouseParams{ID: newW, BusinessID: seller.Business.ID})
	if err != nil {
		h.internal(c, "load warehouse", err)
		return
	}
	apierror.RespondWithSuccessCreated(c, apierror.LBC2010Created, warehouseResponse(w))
}

func (h *Handler) ListWarehouses(c *gin.Context) {
	seller, _ := store.SellerFromContext(c)
	rows, err := h.Query.ListWarehouses(c.Request.Context(), seller.Business.ID)
	if err != nil {
		h.internal(c, "list warehouses", err)
		return
	}
	out := make([]WarehouseResponse, 0, len(rows))
	for _, r := range rows {
		out = append(out, warehouseResponse(db.GetWarehouseRow(r)))
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", gin.H{"warehouses": out})
}

func (h *Handler) GetWarehouse(c *gin.Context) {
	seller, _ := store.SellerFromContext(c)
	id, ok := httpx.PathUUID(c, "warehouse_id")
	if !ok {
		return
	}
	w, err := h.Query.GetWarehouse(c.Request.Context(), db.GetWarehouseParams{ID: id, BusinessID: seller.Business.ID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		apierror.RespondWithAPIError(c, "ErrNotFound")
	case err != nil:
		h.internal(c, "get warehouse", err)
	default:
		apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", warehouseResponse(w))
	}
}

// UpdateWarehouse edits name, code, active flag, and can make this the default.
func (h *Handler) UpdateWarehouse(c *gin.Context) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	id, ok := httpx.PathUUID(c, "warehouse_id")
	if !ok {
		return
	}
	var req UpdateWarehouseRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	if req.IsDefault != nil && !*req.IsDefault {
		httpx.Invalid(c, "is_default", "cannot be unset; make another warehouse the default instead")
		return
	}
	var fail *failure
	err := h.Query.ExecTx(ctx, func(q db.Querier) error {
		cur, err := q.GetWarehouseForUpdate(ctx, db.GetWarehouseForUpdateParams{ID: id, BusinessID: seller.Business.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			fail = notFound("")
			return nil
		}
		if err != nil {
			return err
		}
		p := db.UpdateWarehouseParams{ID: cur.ID, Name: cur.Name, Code: cur.Code, IsActive: cur.IsActive}
		if req.Name != nil {
			p.Name = strings.TrimSpace(*req.Name)
		}
		if req.Code != nil {
			p.Code = normCode(*req.Code)
			if !codePattern.MatchString(p.Code) {
				fail = invalid("code", "use capital letters, digits and hyphens (up to 20)")
				return nil
			}
		}
		if req.IsActive != nil {
			p.IsActive = *req.IsActive
		}
		if cur.IsDefault && !p.IsActive {
			fail = conflict("the default warehouse cannot be deactivated; make another warehouse the default first")
			return nil
		}
		becomesDefault := req.IsDefault != nil && *req.IsDefault && !cur.IsDefault
		if becomesDefault && !p.IsActive {
			fail = invalid("is_active", "the default warehouse must be active")
			return nil
		}
		if _, err := q.UpdateWarehouse(ctx, p); err != nil {
			return err
		}
		if becomesDefault {
			if err := q.ClearDefaultWarehouse(ctx, seller.Business.ID); err != nil {
				return err
			}
			return q.SetDefaultWarehouse(ctx, cur.ID)
		}
		return nil
	})
	if err != nil {
		if f := warehouseFailure(err); f != nil {
			f.respond(c)
			return
		}
		h.internal(c, "update warehouse", err)
		return
	}
	if fail != nil {
		fail.respond(c)
		return
	}
	w, err := h.Query.GetWarehouse(ctx, db.GetWarehouseParams{ID: id, BusinessID: seller.Business.ID})
	if err != nil {
		h.internal(c, "load warehouse", err)
		return
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", warehouseResponse(w))
}

// DeleteWarehouse removes an empty warehouse: no stock, no open drafts, and not
// the default while others exist.
func (h *Handler) DeleteWarehouse(c *gin.Context) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	id, ok := httpx.PathUUID(c, "warehouse_id")
	if !ok {
		return
	}
	var fail *failure
	err := h.Query.ExecTx(ctx, func(q db.Querier) error {
		cur, err := q.GetWarehouseForUpdate(ctx, db.GetWarehouseForUpdateParams{ID: id, BusinessID: seller.Business.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			fail = notFound("")
			return nil
		}
		if err != nil {
			return err
		}
		if cur.IsDefault {
			n, err := q.CountWarehouses(ctx, seller.Business.ID)
			if err != nil {
				return err
			}
			if n > 1 {
				fail = conflict("make another warehouse the default before deleting this one")
				return nil
			}
		}
		if has, err := q.WarehouseHasStock(ctx, cur.ID); err != nil {
			return err
		} else if has {
			fail = conflict("this warehouse still has stock; move or adjust it to zero first")
			return nil
		}
		if has, err := q.WarehouseHasDraftReceipts(ctx, cur.ID); err != nil {
			return err
		} else if has {
			fail = conflict("this warehouse has draft stock receipts; post or cancel them first")
			return nil
		}
		return q.SoftDeleteWarehouse(ctx, cur.ID)
	})
	switch {
	case err != nil:
		h.internal(c, "delete warehouse", err)
	case fail != nil:
		fail.respond(c)
	default:
		apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", nil)
	}
}
