package store

// CreateStoreRequest opens the seller's store (one per business). It starts
// in "draft"; buyers only ever see an "active" store.
type CreateStoreRequest struct {
	Name string `json:"name" binding:"required,min=2,max=100"`
	// Slug is the store's URL name. Derived from Name when omitted.
	Slug    string `json:"slug" binding:"omitempty,min=2,max=60"`
	Tagline string `json:"tagline" binding:"omitempty,max=150"`
	// MinOrderValue is a decimal string ("500.00"); omit for no minimum.
	MinOrderValue string `json:"min_order_value" binding:"omitempty,max=20"`
	AcceptsOrders *bool  `json:"accepts_orders"`
}

// UpdateStoreRequest changes the fields that are present. To clear tagline
// or min_order_value send "".
type UpdateStoreRequest struct {
	Name          *string `json:"name" binding:"omitempty,min=2,max=100"`
	Slug          *string `json:"slug" binding:"omitempty,min=2,max=60"`
	Tagline       *string `json:"tagline" binding:"omitempty,max=150"`
	BannerKey     *string `json:"banner_key" binding:"omitempty,max=500"`
	MinOrderValue *string `json:"min_order_value" binding:"omitempty,max=20"`
	AcceptsOrders *bool   `json:"accepts_orders"`
	// Status moves the store through draft -> active <-> paused -> closed.
	Status *string `json:"status" binding:"omitempty,oneof=draft active paused closed"`
}

type StoreResponse struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	Slug          string  `json:"slug"`
	Tagline       *string `json:"tagline"`
	BannerKey     *string `json:"banner_key"`
	MinOrderValue *string `json:"min_order_value"`
	AcceptsOrders bool    `json:"accepts_orders"`
	Status        string  `json:"status"`
	CreatedAt     string  `json:"created_at"`
	UpdatedAt     string  `json:"updated_at"`
}

type CreateSectionRequest struct {
	Name      string `json:"name" binding:"required,min=1,max=80"`
	SortOrder *int16 `json:"sort_order"`
}

type UpdateSectionRequest struct {
	Name      *string `json:"name" binding:"omitempty,min=1,max=80"`
	SortOrder *int16  `json:"sort_order"`
}

type SectionResponse struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	SortOrder int16  `json:"sort_order"`
	CreatedAt string `json:"created_at"`
}
