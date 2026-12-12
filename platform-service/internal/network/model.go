package network

// CreateInviteRequest adds a buyer. Give the phone or email to invite, or use
// channel "link" for a code anyone can use (up to max_uses times).
type CreateInviteRequest struct {
	Channel string `json:"channel" binding:"required,oneof=phone email link"`
	Phone   string `json:"phone" binding:"omitempty,max=20"`
	Email   string `json:"email" binding:"omitempty,max=254"`
	// Name is what you call them ("Sharma Traders"), shown in your list.
	Name    string `json:"name" binding:"omitempty,max=100"`
	Message string `json:"message" binding:"omitempty,max=500"`
	// ExpiresInDays defaults to 14.
	ExpiresInDays *int `json:"expires_in_days" binding:"omitempty,min=1,max=60"`
	// MaxUses applies to links only (default 1).
	MaxUses *int `json:"max_uses" binding:"omitempty,min=1,max=1000"`
}

// UpdateBuyerRequest edits the seller's private label and note for a buyer.
// Send "" to clear one.
type UpdateBuyerRequest struct {
	Label *string `json:"label" binding:"omitempty,max=100"`
	Note  *string `json:"note" binding:"omitempty,max=500"`
}

// ReasonRequest is the optional reason given when suspending or removing.
type ReasonRequest struct {
	Reason string `json:"reason" binding:"omitempty,max=300"`
}

type AcceptByTokenRequest struct {
	Token string `json:"token" binding:"required,max=200"`
}

// BuyerResponse is one connected buyer in the seller's list.
type BuyerResponse struct {
	// ID is the connection id; use it for the actions on /network/buyers/{id}.
	ID              string `json:"id"`
	BuyerBusinessID string `json:"buyer_business_id"`
	// BuyerUserID is the buyer owner's account id: who to open a chat with.
	BuyerUserID    string  `json:"buyer_user_id"`
	Name           string  `json:"name"`
	OwnerName      string  `json:"owner_name"`
	Phone          *string `json:"phone"`
	City           *string `json:"city"`
	State          *string `json:"state"`
	Status         string  `json:"status"` // active | suspended | removed
	Label          *string `json:"label"`
	Note           *string `json:"note"`
	ConnectedAt    string  `json:"connected_at"`
	DisconnectedAt *string `json:"disconnected_at"`
}

type InviteResponse struct {
	ID        string  `json:"id"`
	Channel   string  `json:"channel"`
	Phone     *string `json:"phone"`
	Email     *string `json:"email"`
	Name      *string `json:"name"`
	Message   *string `json:"message"`
	Status    string  `json:"status"`
	MaxUses   int32   `json:"max_uses"`
	UseCount  int32   `json:"use_count"`
	ExpiresAt string  `json:"expires_at"`
	CreatedAt string  `json:"created_at"`
	// Token is returned once, when the invite is created. Only its hash is
	// stored, so it cannot be shown again.
	Token string `json:"token,omitempty"`
}

// PendingInviteResponse is an invite waiting for the signed-in buyer.
type PendingInviteResponse struct {
	ID             string  `json:"id"`
	SellerBusiness string  `json:"seller_business_id"`
	SellerName     string  `json:"seller_name"`
	Message        *string `json:"message"`
	ExpiresAt      string  `json:"expires_at"`
}

// ConnectionResponse is the result of accepting an invite.
type ConnectionResponse struct {
	SellerBusinessID string `json:"seller_business_id"`
	SellerName       string `json:"seller_name"`
	Status           string `json:"status"`
}

// SellerResponse is one seller a buyer is connected to.
type SellerResponse struct {
	ID               string `json:"id"`
	SellerBusinessID string `json:"seller_business_id"`
	// SellerUserID is the seller owner's account id: who to open a chat with.
	SellerUserID string  `json:"seller_user_id"`
	Name         string  `json:"name"`
	Phone        *string `json:"phone"`
	City         *string `json:"city"`
	State        *string `json:"state"`
	ConnectedAt  string  `json:"connected_at"`
	// Status is "active", or "ended" for a connection that was removed or suspended
	// (only listed with ?include_ended=true).
	Status string `json:"status"`
}
