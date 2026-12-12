package inventory

// ---------------------------------------------------------------------------
// warehouses
// ---------------------------------------------------------------------------

// AddressInput is a new address for a warehouse (created as a
// business address of type warehouse or shop).
type AddressInput struct {
	// Type is "warehouse" (default) or "shop".
	Type     string `json:"type" binding:"omitempty,oneof=warehouse shop"`
	Line1    string `json:"line1" binding:"required,min=3,max=200"`
	Line2    string `json:"line2" binding:"omitempty,max=200"`
	Landmark string `json:"landmark" binding:"omitempty,max=100"`
	City     string `json:"city" binding:"required,min=2,max=100"`
	State    string `json:"state" binding:"required,min=2,max=100"`
	Pincode  string `json:"pincode" binding:"required,max=10"`
}

// CreateWarehouseRequest creates a godown / shop / cold store. Give either
// address_id (one of your warehouse or shop addresses) or a new address.
type CreateWarehouseRequest struct {
	Name string `json:"name" binding:"required,min=2,max=100"`
	// Code is shown on pick lists ("GDN-1"): capital letters, digits, hyphen.
	// Generated when omitted.
	Code      string        `json:"code" binding:"omitempty,max=20"`
	AddressID string        `json:"address_id" binding:"omitempty,uuid"`
	Address   *AddressInput `json:"address"`
	// IsDefault makes this the warehouse orders are filled from first. The
	// first warehouse is always the default.
	IsDefault bool `json:"is_default"`
}

type UpdateWarehouseRequest struct {
	Name     *string `json:"name" binding:"omitempty,min=2,max=100"`
	Code     *string `json:"code" binding:"omitempty,min=1,max=20"`
	IsActive *bool   `json:"is_active"`
	// IsDefault can only be set to true (another warehouse stops being the default).
	IsDefault *bool `json:"is_default"`
}

type WarehouseAddress struct {
	ID       string  `json:"id"`
	Type     string  `json:"type"`
	Line1    string  `json:"line1"`
	Line2    *string `json:"line2"`
	Landmark *string `json:"landmark"`
	City     string  `json:"city"`
	State    string  `json:"state"`
	Pincode  string  `json:"pincode"`
}

type WarehouseResponse struct {
	ID        string           `json:"id"`
	Name      string           `json:"name"`
	Code      string           `json:"code"`
	IsDefault bool             `json:"is_default"`
	IsActive  bool             `json:"is_active"`
	Address   WarehouseAddress `json:"address"`
	CreatedAt string           `json:"created_at"`
	UpdatedAt string           `json:"updated_at"`
}

// ---------------------------------------------------------------------------
// stock
// ---------------------------------------------------------------------------

// OpeningStockRequest is the seller's first count of a variant in a warehouse.
type OpeningStockRequest struct {
	Quantity     *int32 `json:"quantity" binding:"required,min=0,max=100000000"`
	ReorderLevel *int32 `json:"reorder_level" binding:"omitempty,min=0,max=100000000"`
}

// ReorderLevelRequest sets the low-stock threshold; 0 means no early warning.
type ReorderLevelRequest struct {
	ReorderLevel *int32 `json:"reorder_level" binding:"required,min=0,max=100000000"`
}

// AdjustRequest changes on_hand for a reason: damaged, expired, lost, found,
// or a recount. Send quantity (a signed change) or counted (the true number
// on the shelf; the change is worked out for you) — exactly one of them.
type AdjustRequest struct {
	VariantID   string `json:"variant_id" binding:"required,uuid"`
	WarehouseID string `json:"warehouse_id" binding:"required,uuid"`
	Quantity    *int32 `json:"quantity" binding:"omitempty,min=-100000000,max=100000000"`
	Counted     *int32 `json:"counted" binding:"omitempty,min=0,max=100000000"`
	// Reason is required with quantity; a counted recount is always count_correction.
	Reason string `json:"reason" binding:"omitempty,oneof=damaged expired lost found count_correction other"`
	Note   string `json:"note" binding:"omitempty,max=300"`
}

type StockResponse struct {
	VariantID     string  `json:"variant_id"`
	WarehouseID   string  `json:"warehouse_id"`
	ProductID     string  `json:"product_id"`
	ProductTitle  string  `json:"product_title"`
	SKU           string  `json:"sku"`
	Unit          string  `json:"unit"`
	WarehouseName string  `json:"warehouse_name"`
	WarehouseCode string  `json:"warehouse_code"`
	OnHand        int32   `json:"on_hand"`
	Reserved      int32   `json:"reserved"`
	Available     int32   `json:"available"`
	ReorderLevel  *int32  `json:"reorder_level"`
	LowStock      bool    `json:"low_stock"`
	AvgCost       *string `json:"avg_cost"`
	UpdatedAt     string  `json:"updated_at"`
}

type MovementResponse struct {
	ID            string  `json:"id"`
	VariantID     string  `json:"variant_id"`
	WarehouseID   string  `json:"warehouse_id"`
	ProductTitle  string  `json:"product_title,omitempty"`
	SKU           string  `json:"sku,omitempty"`
	WarehouseName string  `json:"warehouse_name,omitempty"`
	Kind          string  `json:"kind"`
	QtyOnHand     int32   `json:"qty_on_hand"`
	QtyReserved   int32   `json:"qty_reserved"`
	OnHandAfter   int32   `json:"on_hand_after"`
	ReservedAfter int32   `json:"reserved_after"`
	Reason        *string `json:"reason"`
	UnitCost      *string `json:"unit_cost"`
	RefType       *string `json:"ref_type"`
	RefID         *string `json:"ref_id"`
	Note          *string `json:"note"`
	CreatedAt     string  `json:"created_at"`
}

type AdjustResponse struct {
	Stock    StockResponse    `json:"stock"`
	Movement MovementResponse `json:"movement"`
}

type ValuationLine struct {
	WarehouseID   string `json:"warehouse_id"`
	WarehouseName string `json:"warehouse_name"`
	WarehouseCode string `json:"warehouse_code"`
	Units         int64  `json:"units"`
	// Value is on_hand x average cost, summed. Lines with no cost are not
	// counted in it; uncosted_lines says how many there are.
	Value         string `json:"value"`
	UncostedLines int32  `json:"uncosted_lines"`
}

// ---------------------------------------------------------------------------
// receipts
// ---------------------------------------------------------------------------

type ReceiptItemInput struct {
	VariantID string `json:"variant_id" binding:"required,uuid"`
	Quantity  int32  `json:"quantity" binding:"required,min=1,max=100000000"`
	// UnitCost is the purchase price per unit, ex-GST, as a decimal string.
	UnitCost string `json:"unit_cost" binding:"omitempty,max=20"`
}

type CreateReceiptRequest struct {
	WarehouseID       string             `json:"warehouse_id" binding:"required,uuid"`
	SupplierName      string             `json:"supplier_name" binding:"omitempty,max=200"`
	SupplierInvoiceNo string             `json:"supplier_invoice_no" binding:"omitempty,max=50"`
	ReceivedOn        string             `json:"received_on" binding:"omitempty,max=10"` // YYYY-MM-DD, default today
	Note              string             `json:"note" binding:"omitempty,max=500"`
	Items             []ReceiptItemInput `json:"items" binding:"required,min=1,max=200,dive"`
}

// UpdateReceiptRequest edits a draft. If items is present it replaces them all.
type UpdateReceiptRequest struct {
	WarehouseID       *string             `json:"warehouse_id" binding:"omitempty,uuid"`
	SupplierName      *string             `json:"supplier_name" binding:"omitempty,max=200"`
	SupplierInvoiceNo *string             `json:"supplier_invoice_no" binding:"omitempty,max=50"`
	ReceivedOn        *string             `json:"received_on" binding:"omitempty,max=10"`
	Note              *string             `json:"note" binding:"omitempty,max=500"`
	Items             *[]ReceiptItemInput `json:"items" binding:"omitempty,min=1,max=200,dive"`
}

type ReceiptItemResponse struct {
	VariantID    string  `json:"variant_id"`
	SKU          string  `json:"sku"`
	ProductTitle string  `json:"product_title"`
	Unit         string  `json:"unit"`
	Quantity     int32   `json:"quantity"`
	UnitCost     *string `json:"unit_cost"`
}

type ReceiptResponse struct {
	ID                string                `json:"id"`
	WarehouseID       string                `json:"warehouse_id"`
	SupplierName      *string               `json:"supplier_name"`
	SupplierInvoiceNo *string               `json:"supplier_invoice_no"`
	ReceivedOn        string                `json:"received_on"`
	Note              *string               `json:"note"`
	Status            string                `json:"status"`
	PostedAt          *string               `json:"posted_at"`
	CreatedAt         string                `json:"created_at"`
	UpdatedAt         string                `json:"updated_at"`
	ItemCount         *int32                `json:"item_count,omitempty"`
	Items             []ReceiptItemResponse `json:"items,omitempty"`
}
