package catalog

// TierInput is one bulk-price step: from min_qty units, the unit price is price.
type TierInput struct {
	MinQty int32  `json:"min_qty" binding:"required,min=1,max=1000000"`
	Price  string `json:"price" binding:"required,max=20"`
}

type AttributeInput struct {
	Key   string `json:"key" binding:"required,min=1,max=60"`
	Value string `json:"value" binding:"required,min=1,max=200"`
}

// VariantInput is a sellable SKU. Money fields are decimal strings ("50.00").
type VariantInput struct {
	// SKU is generated when omitted. Unique within the product.
	SKU     string            `json:"sku" binding:"omitempty,max=64"`
	Options map[string]string `json:"options" binding:"omitempty,max=20"`
	// MRP is the printed maximum retail price; base_price may not exceed it.
	MRP       string `json:"mrp" binding:"omitempty,max=20"`
	BasePrice string `json:"base_price" binding:"required,max=20"`
	// TrackStock false = make-to-order: always orderable, no stock rows.
	TrackStock *bool       `json:"track_stock"`
	PriceTiers []TierInput `json:"price_tiers" binding:"omitempty,max=20,dive"`
}

// CreateProductRequest creates the product together with its default variant.
type CreateProductRequest struct {
	Title       string `json:"title" binding:"required,min=3,max=150"`
	CategoryID  string `json:"category_id" binding:"required,uuid"`
	SectionID   string `json:"section_id" binding:"omitempty,uuid"`
	Description string `json:"description" binding:"omitempty,max=5000"`
	Brand       string `json:"brand" binding:"omitempty,max=100"`
	// HSNCode is 4-8 digits.
	HSNCode string `json:"hsn_code" binding:"omitempty,max=8"`
	// GSTRate is one of 0, 0.25, 3, 5, 12, 18, 28 (as a string).
	GSTRate string `json:"gst_rate" binding:"omitempty,max=6"`
	// Unit defaults to "piece". Quantities everywhere are whole numbers of this unit.
	Unit         string           `json:"unit" binding:"omitempty,oneof=piece kg g litre ml metre box carton dozen pack"`
	MOQ          *int32           `json:"moq" binding:"omitempty,min=1,max=1000000"`
	LeadTimeDays *int16           `json:"lead_time_days" binding:"omitempty,min=0,max=365"`
	SortOrder    *int32           `json:"sort_order"`
	Variant      VariantInput     `json:"variant"`
	Attributes   []AttributeInput `json:"attributes" binding:"omitempty,max=50,dive"`
}

// UpdateProductRequest changes the fields that are present. To clear
// section_id, description, brand, hsn_code or gst_rate send "".
type UpdateProductRequest struct {
	Title        *string `json:"title" binding:"omitempty,min=3,max=150"`
	CategoryID   *string `json:"category_id" binding:"omitempty,uuid"`
	SectionID    *string `json:"section_id"`
	Description  *string `json:"description" binding:"omitempty,max=5000"`
	Brand        *string `json:"brand" binding:"omitempty,max=100"`
	HSNCode      *string `json:"hsn_code" binding:"omitempty,max=8"`
	GSTRate      *string `json:"gst_rate" binding:"omitempty,max=6"`
	Unit         *string `json:"unit" binding:"omitempty,oneof=piece kg g litre ml metre box carton dozen pack"`
	MOQ          *int32  `json:"moq" binding:"omitempty,min=1,max=1000000"`
	LeadTimeDays *int16  `json:"lead_time_days" binding:"omitempty,min=0,max=365"`
	SortOrder    *int32  `json:"sort_order"`
}

// CreateVariantRequest adds a variant to an existing product.
type CreateVariantRequest struct {
	VariantInput
	IsActive  *bool `json:"is_active"`
	IsDefault bool  `json:"is_default"`
}

// UpdateVariantRequest changes the fields that are present. To clear mrp send "".
type UpdateVariantRequest struct {
	SKU        *string            `json:"sku" binding:"omitempty,min=1,max=64"`
	Options    *map[string]string `json:"options" binding:"omitempty,max=20"`
	MRP        *string            `json:"mrp" binding:"omitempty,max=20"`
	BasePrice  *string            `json:"base_price" binding:"omitempty,max=20"`
	IsActive   *bool              `json:"is_active"`
	TrackStock *bool              `json:"track_stock"`
	// IsDefault can only be set to true (another variant becomes the default).
	IsDefault *bool `json:"is_default"`
}

type ReplaceTiersRequest struct {
	Tiers []TierInput `json:"tiers" binding:"omitempty,max=20,dive"`
}

type ReplaceAttributesRequest struct {
	Attributes []AttributeInput `json:"attributes" binding:"omitempty,max=50,dive"`
}

// ---------------------------------------------------------------------------
// responses
// ---------------------------------------------------------------------------

type TierResponse struct {
	MinQty int32  `json:"min_qty"`
	Price  string `json:"price"`
}

type AttributeResponse struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type VariantResponse struct {
	ID         string            `json:"id"`
	SKU        string            `json:"sku"`
	Options    map[string]string `json:"options"`
	MRP        *string           `json:"mrp"`
	BasePrice  string            `json:"base_price"`
	IsDefault  bool              `json:"is_default"`
	IsActive   bool              `json:"is_active"`
	TrackStock bool              `json:"track_stock"`
	PriceTiers []TierResponse    `json:"price_tiers"`
	// Stock across every active warehouse. Seller-only: buyers get a status, never counts.
	Available   int32  `json:"available"`
	StockStatus string `json:"stock_status"`
}

type ProductResponse struct {
	ID           string              `json:"id"`
	StoreID      string              `json:"store_id"`
	SectionID    *string             `json:"section_id"`
	CategoryID   string              `json:"category_id"`
	Title        string              `json:"title"`
	Slug         string              `json:"slug"`
	Description  *string             `json:"description"`
	Brand        *string             `json:"brand"`
	HSNCode      *string             `json:"hsn_code"`
	GSTRate      *string             `json:"gst_rate"`
	Unit         string              `json:"unit"`
	MOQ          int32               `json:"moq"`
	LeadTimeDays *int16              `json:"lead_time_days"`
	Status       string              `json:"status"`
	PublishedAt  *string             `json:"published_at"`
	SortOrder    int32               `json:"sort_order"`
	CreatedAt    string              `json:"created_at"`
	UpdatedAt    string              `json:"updated_at"`
	Variants     []VariantResponse   `json:"variants"`
	Attributes   []AttributeResponse `json:"attributes"`
}

// ProductListItem is a product row in the seller's list: the default
// variant's price and the stock summary, without every variant.
type ProductListItem struct {
	ID          string  `json:"id"`
	SectionID   *string `json:"section_id"`
	CategoryID  string  `json:"category_id"`
	Title       string  `json:"title"`
	Slug        string  `json:"slug"`
	Brand       *string `json:"brand"`
	Unit        string  `json:"unit"`
	MOQ         int32   `json:"moq"`
	Status      string  `json:"status"`
	PublishedAt *string `json:"published_at"`
	SortOrder   int32   `json:"sort_order"`
	UpdatedAt   string  `json:"updated_at"`

	VariantID   *string `json:"default_variant_id"`
	SKU         *string `json:"sku"`
	BasePrice   *string `json:"base_price"`
	MRP         *string `json:"mrp"`
	TrackStock  bool    `json:"track_stock"`
	Available   int32   `json:"available"`
	StockStatus string  `json:"stock_status"`
}

type CategoryResponse struct {
	ID       string  `json:"id"`
	ParentID *string `json:"parent_id"`
	Name     string  `json:"name"`
	Slug     string  `json:"slug"`
	Path     string  `json:"path"`
	Depth    int16   `json:"depth"`
}
