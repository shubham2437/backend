package business

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/auth"
	"github.com/localbizconnect/platform-service/internal/platform/apierror"
	"github.com/localbizconnect/platform-service/internal/platform/authkit"
	"github.com/localbizconnect/platform-service/internal/platform/db"
)

const (
	roleSeller = "seller"
	roleBuyer  = "buyer"
)

var (
	// Same patterns as the businesses / business_addresses CHECK constraints,
	// so a bad value is a clear 400 here instead of a 500 from Postgres.
	gstinPattern   = regexp.MustCompile(`^[0-9]{2}[A-Z]{5}[0-9]{4}[A-Z][1-9A-Z]Z[0-9A-Z]$`)
	pincodePattern = regexp.MustCompile(`^[1-9][0-9]{5}$`)
)

// businessInput is BusinessDetails after validation and normalisation.
type businessInput struct {
	name     string
	owner    string // empty = keep the account's current name
	gstin    string // empty = none
	pan      string // derived from the GSTIN
	phone    string // E.164
	address  AddressType
	hasOwner bool
}

// parseBusinessDetails validates role-specific rules and normalises the
// values. The second result is a user-facing message when invalid.
func parseBusinessDetails(role string, d BusinessDetails) (businessInput, string) {
	in := businessInput{
		name:  strings.TrimSpace(d.BusinessName),
		owner: strings.TrimSpace(d.OwnerName),
		gstin: strings.ToUpper(strings.TrimSpace(d.GSTIN)),
		address: AddressType{
			Line1:    strings.TrimSpace(d.Address.Line1),
			Line2:    strings.TrimSpace(d.Address.Line2),
			Landmark: strings.TrimSpace(d.Address.Landmark),
			City:     strings.TrimSpace(d.Address.City),
			State:    strings.TrimSpace(d.Address.State),
			Pincode:  strings.TrimSpace(d.Address.Pincode),
		},
	}
	in.hasOwner = in.owner != ""

	if len([]rune(in.name)) < 2 {
		return in, "enter the business name"
	}
	phone, ok := authkit.NormalizeMobile(d.Phone)
	if !ok {
		return in, "enter a valid mobile number"
	}
	in.phone = phone

	switch {
	case in.gstin == "" && role == roleSeller:
		return in, "GSTIN is required for sellers"
	case in.gstin != "" && !gstinPattern.MatchString(in.gstin):
		return in, "enter a valid 15-character GSTIN"
	}
	if in.gstin != "" {
		in.pan = in.gstin[2:12] // the DB requires GSTIN chars 3-12 to equal the PAN
	}

	a := in.address
	if len([]rune(a.Line1)) < 3 || len([]rune(a.City)) < 2 || len([]rune(a.State)) < 2 {
		return in, "enter the full address (street, city and state)"
	}
	if !pincodePattern.MatchString(a.Pincode) {
		return in, "enter a valid 6-digit pincode"
	}
	return in, ""
}

func nullText(s string) pgtype.Text { return pgtype.Text{String: s, Valid: s != ""} }

func businessResponse(b db.Business, a *db.BusinessAddress) BusinessResponse {
	r := BusinessResponse{
		ID:                 authkit.FormatUUID(b.ID.Bytes),
		Role:               b.BusinessType,
		LegalName:          b.LegalName,
		BusinessName:       b.DisplayName,
		GSTIN:              b.Gstin.String,
		Phone:              b.BusinessPhone.String,
		VerificationStatus: b.VerificationStatus,
	}
	if a != nil {
		r.Address = &AddressResponse{
			Line1: a.Line1, Line2: a.Line2.String, Landmark: a.Landmark.String,
			City: a.City, State: a.State, Pincode: a.Pincode,
		}
	}
	return r
}

// loadBusiness returns the user's business and primary address; found is
// false when they have not registered one yet.
func loadBusiness(ctx context.Context, q db.Querier, owner pgtype.UUID) (biz db.Business, addr *db.BusinessAddress, found bool, err error) {
	biz, err = q.GetBusinessByOwner(ctx, owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Business{}, nil, false, nil
	}
	if err != nil {
		return db.Business{}, nil, false, err
	}
	a, err := q.GetPrimaryBusinessAddress(ctx, biz.ID)
	switch {
	case err == nil:
		addr = &a
	case !errors.Is(err, pgx.ErrNoRows):
		return db.Business{}, nil, false, err
	}
	return biz, addr, true, nil
}

// respondBusinessWriteError maps the unique indexes a business write can
// trip to specific 409s; anything else is a 500.
func (s *Handler) respondBusinessWriteError(c *gin.Context, err error) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		switch pgErr.ConstraintName {
		case "users_phone_unique_idx":
			apierror.RespondWithAPIError(c, "ErrPhoneInUse")
			return
		case "businesses_gstin_unique_idx":
			apierror.RespondWithAPIError(c, "ErrGSTINInUse")
			return
		case "businesses_one_per_owner_idx":
			apierror.RespondWithAPIError(c, "ErrBusinessAlreadyExists")
			return
		}
	}
	s.Log(c).Error("business write", zap.Error(err))
	apierror.RespondWithAPIError(c, "ErrInternalError")
}

// GetMe returns the signed-in user and their business, if registered. The
// app calls it after login to decide between the business-registration
// screen and the dashboard.
func (s *Handler) GetMe(c *gin.Context) {
	ctx := c.Request.Context()
	user, ok := auth.UserFromContext(c)
	if !ok {
		apierror.RespondWithAPIError(c, "ErrUnauthorized")
		return
	}

	biz, addr, found, err := loadBusiness(ctx, s.Query, user.ID)
	if err != nil {
		s.Log(c).Error("load business", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}
	resp := MeResponse{User: auth.NewUserResponse(authkit.FormatUUID(user.ID.Bytes), user)}
	if found {
		b := businessResponse(biz, addr)
		resp.Business = &b
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", resp)
}

// RegisterBusiness creates the user's business (role fixed from now on) with
// its primary address, and saves the mobile number — and owner name, if
// given — on the user. All of it is one transaction.
func (s *Handler) RegisterBusiness(c *gin.Context) {
	ctx := c.Request.Context()
	user, ok := auth.UserFromContext(c)
	if !ok {
		apierror.RespondWithAPIError(c, "ErrUnauthorized")
		return
	}

	var req RegisterBusinessType
	if err := c.ShouldBindJSON(&req); err != nil {
		apierror.RespondWithAPIError(c, "ErrInvalidInput")
		return
	}
	in, msg := parseBusinessDetails(req.Role, req.BusinessDetails)
	if msg != "" {
		apierror.RespondWithAPIError(c, "ErrInvalidInput", msg)
		return
	}

	var (
		updated db.User
		biz     db.Business
		addr    db.BusinessAddress
		exists  bool
	)
	err := s.Query.ExecTx(ctx, func(q db.Querier) error {
		if _, err := q.GetBusinessByOwner(ctx, user.ID); err == nil {
			exists = true
			return nil
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		fullName := user.FullName
		if in.hasOwner {
			fullName = in.owner
		}
		var err error
		if updated, err = q.UpdateUserContact(ctx, db.UpdateUserContactParams{
			ID: user.ID, FullName: fullName, Phone: nullText(in.phone),
		}); err != nil {
			return err
		}
		if biz, err = q.CreateBusiness(ctx, db.CreateBusinessParams{
			OwnerID:       user.ID,
			BusinessType:  req.Role,
			LegalName:     in.name,
			DisplayName:   in.name,
			Gstin:         nullText(in.gstin),
			Pan:           nullText(in.pan),
			BusinessPhone: nullText(in.phone),
		}); err != nil {
			return err
		}
		addrType := "office"
		if req.Role == roleBuyer {
			addrType = "shop"
		}
		addr, err = q.CreatePrimaryBusinessAddress(ctx, db.CreatePrimaryBusinessAddressParams{
			BusinessID: biz.ID, AddressType: addrType,
			Line1: in.address.Line1, Line2: nullText(in.address.Line2), Landmark: nullText(in.address.Landmark),
			City: in.address.City, State: in.address.State, Pincode: in.address.Pincode,
		})
		return err
	})
	if err != nil {
		s.respondBusinessWriteError(c, err)
		return
	}
	if exists {
		apierror.RespondWithAPIError(c, "ErrBusinessAlreadyExists")
		return
	}

	b := businessResponse(biz, &addr)
	apierror.RespondWithSuccessCreated(c, apierror.LBC2010Created, MeResponse{
		User:     auth.NewUserResponse(authkit.FormatUUID(updated.ID.Bytes), updated),
		Business: &b,
	})
}

// GetBusiness returns the user's business, or 404 if none is registered yet.
func (s *Handler) GetBusiness(c *gin.Context) {
	user, ok := auth.UserFromContext(c)
	if !ok {
		apierror.RespondWithAPIError(c, "ErrUnauthorized")
		return
	}
	biz, addr, found, err := loadBusiness(c.Request.Context(), s.Query, user.ID)
	if err != nil {
		s.Log(c).Error("load business", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}
	if !found {
		apierror.RespondWithAPIError(c, "ErrNotFound", "no business registered for this account")
		return
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", businessResponse(biz, addr))
}

// UpdateBusiness edits the details given at registration. The role cannot
// change. Changing the GSTIN sends the business back to "pending"
// verification; a changed mobile number is unverified again.
func (s *Handler) UpdateBusiness(c *gin.Context) {
	ctx := c.Request.Context()
	user, ok := auth.UserFromContext(c)
	if !ok {
		apierror.RespondWithAPIError(c, "ErrUnauthorized")
		return
	}

	var req UpdateBusinessType
	if err := c.ShouldBindJSON(&req); err != nil {
		apierror.RespondWithAPIError(c, "ErrInvalidInput")
		return
	}

	var (
		biz      db.Business
		addr     db.BusinessAddress
		updated  db.User
		notFound bool
		invalid  string
	)
	err := s.Query.ExecTx(ctx, func(q db.Querier) error {
		current, _, found, err := loadBusiness(ctx, q, user.ID)
		if err != nil {
			return err
		}
		if !found {
			notFound = true
			return nil
		}
		in, msg := parseBusinessDetails(current.BusinessType, req.BusinessDetails)
		if msg != "" {
			invalid = msg
			return nil
		}

		fullName := user.FullName
		if in.hasOwner {
			fullName = in.owner
		}
		if updated, err = q.UpdateUserContact(ctx, db.UpdateUserContactParams{
			ID: user.ID, FullName: fullName, Phone: nullText(in.phone),
		}); err != nil {
			return err
		}
		if biz, err = q.UpdateBusiness(ctx, db.UpdateBusinessParams{
			ID: current.ID, LegalName: in.name, DisplayName: in.name,
			Gstin: nullText(in.gstin), Pan: nullText(in.pan), BusinessPhone: nullText(in.phone),
		}); err != nil {
			return err
		}
		addr, err = q.UpdatePrimaryBusinessAddress(ctx, db.UpdatePrimaryBusinessAddressParams{
			BusinessID: current.ID, Line1: in.address.Line1, Line2: nullText(in.address.Line2),
			Landmark: nullText(in.address.Landmark), City: in.address.City, State: in.address.State, Pincode: in.address.Pincode,
		})
		if errors.Is(err, pgx.ErrNoRows) { // a business without a primary address: add it
			addr, err = q.CreatePrimaryBusinessAddress(ctx, db.CreatePrimaryBusinessAddressParams{
				BusinessID: current.ID, AddressType: "office",
				Line1: in.address.Line1, Line2: nullText(in.address.Line2), Landmark: nullText(in.address.Landmark),
				City: in.address.City, State: in.address.State, Pincode: in.address.Pincode,
			})
		}
		return err
	})
	switch {
	case err != nil:
		s.respondBusinessWriteError(c, err)
	case notFound:
		apierror.RespondWithAPIError(c, "ErrNotFound", "no business registered for this account")
	case invalid != "":
		apierror.RespondWithAPIError(c, "ErrInvalidInput", invalid)
	default:
		// The business name and logo are part of the cached store profile.
		s.Cache.StoreOfBusinessChanged(ctx, s.Query, biz.ID)
		b := businessResponse(biz, &addr)
		apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", MeResponse{
			User:     auth.NewUserResponse(authkit.FormatUUID(updated.ID.Bytes), updated),
			Business: &b,
		})
	}
}
