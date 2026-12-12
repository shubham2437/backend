package business

import "github.com/localbizconnect/platform-service/internal/auth"

// AddressType is the postal address of a business (its primary address).
type AddressType struct {
	Line1    string `json:"line1" binding:"required,min=3,max=200"`
	Line2    string `json:"line2" binding:"omitempty,max=200"`
	Landmark string `json:"landmark" binding:"omitempty,max=100"`
	City     string `json:"city" binding:"required,min=2,max=100"`
	State    string `json:"state" binding:"required,min=2,max=100"`
	Pincode  string `json:"pincode" binding:"required,max=10"`
}

// BusinessDetails is everything a person fills in about their business; it
// is shared by registration and later edits (the role is fixed at sign-up).
type BusinessDetails struct {
	// Display name: the seller's business name or the buyer's shop name.
	BusinessName string `json:"business_name" binding:"required,min=2,max=100"`
	// Retailers give the owner's name; it becomes users.full_name. Optional
	// for sellers (their account name is kept).
	OwnerName string `json:"owner_name" binding:"omitempty,min=2,max=100"`
	// Required for sellers, optional for buyers. PAN is derived from it.
	GSTIN string `json:"gstin" binding:"omitempty,max=20"`
	// Mobile number: 10-digit Indian mobile or +E.164. Saved on the user too.
	Phone   string      `json:"phone" binding:"required,max=20"`
	Address AddressType `json:"address"`
}

type RegisterBusinessType struct {
	Role string `json:"role" binding:"required,oneof=seller buyer"`
	BusinessDetails
}

type UpdateBusinessType struct {
	BusinessDetails
}

type AddressResponse struct {
	Line1    string `json:"line1"`
	Line2    string `json:"line2,omitempty"`
	Landmark string `json:"landmark,omitempty"`
	City     string `json:"city"`
	State    string `json:"state"`
	Pincode  string `json:"pincode"`
}

type BusinessResponse struct {
	ID                 string           `json:"id"`
	Role               string           `json:"role"` // "seller" | "buyer" | "both"
	LegalName          string           `json:"legal_name"`
	BusinessName       string           `json:"business_name"`
	GSTIN              string           `json:"gstin,omitempty"`
	Phone              string           `json:"phone,omitempty"`
	VerificationStatus string           `json:"verification_status"`
	Address            *AddressResponse `json:"address,omitempty"`
}

// MeResponse is the signed-in user plus their business (null until they
// complete business registration — that is how the app decides which screen
// to show after login).
type MeResponse struct {
	User     auth.UserResponse `json:"user"`
	Business *BusinessResponse `json:"business"`
}
