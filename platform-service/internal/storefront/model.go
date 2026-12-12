package storefront

// ---- what is cached (shared by every buyer: base prices only) ----

// storeProfile is cache:store:{id}.
type storeProfile struct {
	ID              string  `json:"id"`
	BusinessID      string  `json:"business_id"`
	Name            string  `json:"name"`
	Slug            string  `json:"slug"`
	Tagline         *string `json:"tagline"`
	BannerKey       *string `json:"banner_key"`
	MinOrderValue   *string `json:"min_order_value"`
	AcceptsOrders   bool    `json:"accepts_orders"`
	Status          string  `json:"status"`
	BusinessName    string  `json:"business_name"`
	BusinessLogoKey *string `json:"business_logo_key"`
	BusinessStatus  string  `json:"business_status"`
}

// access is cache:access:{buyer}:{store}: the connection that admits the buyer.
type access struct {
	BindingID string `json:"binding_id"`
}

type sectionView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	SortOrder int16  `json:"sort_order"`
}

// cardBase is one product in a cached page, with its BASE price.
type cardBase struct {
	ID        string  `json:"id"`
	SectionID *string `json:"section_id"`
	Title     string  `json:"title"`
	Brand     *string `json:"brand"`
	Unit      string  `json:"unit"`
	MOQ       int32   `json:"moq"`
	VariantID string  `json:"variant_id"`
	SKU       string  `json:"sku"`
	BasePrice string  `json:"base_price"`
	MRP       *string `json:"mrp"`
}

// pageBase is cache:store:{id}:v{ver}:products:{section}:{page}.
type pageBase struct {
	Products []cardBase `json:"products"`
	HasMore  bool       `json:"has_more"`
}

type tierBase struct {
	MinQty int32  `json:"min_qty"`
	Price  string `json:"price"`
}

type variantBase struct {
	ID        string            `json:"id"`
	SKU       string            `json:"sku"`
	Options   map[string]string `json:"options"`
	BasePrice string            `json:"base_price"`
	MRP       *string           `json:"mrp"`
	IsDefault bool              `json:"is_default"`
	Tiers     []tierBase        `json:"tiers"`
}

type attributeView struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type mediaView struct {
	Type    string `json:"type"`
	FileKey string `json:"file_key"` // a storage key; the app asks for a signed URL
	IsCover bool   `json:"is_cover"`
}

// productBase is cache:product:{id}.
type productBase struct {
	ID           string          `json:"id"`
	StoreID      string          `json:"store_id"`
	SectionID    *string         `json:"section_id"`
	CategoryID   string          `json:"category_id"`
	Title        string          `json:"title"`
	Description  *string         `json:"description"`
	Brand        *string         `json:"brand"`
	HSNCode      *string         `json:"hsn_code"`
	GSTRate      *string         `json:"gst_rate"`
	Unit         string          `json:"unit"`
	MOQ          int32           `json:"moq"`
	LeadTimeDays *int16          `json:"lead_time_days"`
	Variants     []variantBase   `json:"variants"`
	Attributes   []attributeView `json:"attributes"`
	Media        []mediaView     `json:"media"`
}

// ---- what is sent: the cached payload plus what is per buyer ----

// StoreResponse is the store page: header and shelves.
type StoreResponse struct {
	ID              string        `json:"id"`
	Name            string        `json:"name"`
	Slug            string        `json:"slug"`
	Tagline         *string       `json:"tagline"`
	BannerKey       *string       `json:"banner_key"`
	MinOrderValue   *string       `json:"min_order_value"`
	AcceptsOrders   bool          `json:"accepts_orders"`
	BusinessName    string        `json:"business_name"`
	BusinessLogoKey *string       `json:"business_logo_key"`
	Sections        []sectionView `json:"sections"`
}

// ProductCard is a product in a list, priced for the signed-in buyer.
type ProductCard struct {
	ID        string  `json:"id"`
	SectionID *string `json:"section_id"`
	Title     string  `json:"title"`
	Brand     *string `json:"brand"`
	Unit      string  `json:"unit"`
	MOQ       int32   `json:"moq"`
	VariantID string  `json:"variant_id"`
	SKU       string  `json:"sku"`
	// Price is this buyer's price: their special price if the seller set one,
	// else the base price. MRP is the printed price.
	Price        string  `json:"price"`
	MRP          *string `json:"mrp"`
	SpecialPrice bool    `json:"special_price"`
	// StockStatus is in_stock, low_stock or out_of_stock. Never a count.
	StockStatus string `json:"stock_status"`
}

type ProductListResponse struct {
	Products []ProductCard `json:"products"`
	Page     int           `json:"page"`
	HasMore  bool          `json:"has_more"`
}

type VariantView struct {
	ID           string            `json:"id"`
	SKU          string            `json:"sku"`
	Options      map[string]string `json:"options"`
	Price        string            `json:"price"`
	MRP          *string           `json:"mrp"`
	IsDefault    bool              `json:"is_default"`
	SpecialPrice bool              `json:"special_price"`
	// Bulk tiers apply to base pricing; a buyer with a special price has none.
	PriceTiers  []tierBase `json:"price_tiers"`
	StockStatus string     `json:"stock_status"`
}

type ProductResponse struct {
	ID           string          `json:"id"`
	StoreID      string          `json:"store_id"`
	SectionID    *string         `json:"section_id"`
	CategoryID   string          `json:"category_id"`
	Title        string          `json:"title"`
	Description  *string         `json:"description"`
	Brand        *string         `json:"brand"`
	HSNCode      *string         `json:"hsn_code"`
	GSTRate      *string         `json:"gst_rate"`
	Unit         string          `json:"unit"`
	MOQ          int32           `json:"moq"`
	LeadTimeDays *int16          `json:"lead_time_days"`
	Variants     []VariantView   `json:"variants"`
	Attributes   []attributeView `json:"attributes"`
	Media        []mediaView     `json:"media"`
}
