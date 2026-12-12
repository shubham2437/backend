package network

import (
	"errors"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/localbizconnect/platform-service/internal/auth"
	"github.com/localbizconnect/platform-service/internal/platform/apierror"
	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/httpx"
)

// buyerOf resolves the caller's business and checks it may act as a buyer.
// It answers the request itself and returns false when it may not.
func (h *Handler) buyerOf(c *gin.Context) (db.User, db.Business, bool) {
	user, ok := auth.UserFromContext(c)
	if !ok {
		apierror.RespondWithAPIError(c, "ErrUnauthorized")
		return db.User{}, db.Business{}, false
	}
	biz, err := h.Query.GetBusinessByOwner(c.Request.Context(), user.ID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		apierror.RespondWithAPIError(c, "ErrForbidden", "register your business first")
		return user, db.Business{}, false
	case err != nil:
		h.internal(c, "buyer business", err)
		return user, db.Business{}, false
	}
	if biz.Status != "active" {
		apierror.RespondWithAPIError(c, "ErrForbidden", "your business account is not active")
		return user, biz, false
	}
	if biz.BusinessType == "seller" {
		apierror.RespondWithAPIError(c, "ErrForbidden", "only buyer accounts can accept an invite")
		return user, biz, false
	}
	return user, biz, true
}

// verifiedContacts are the phone / email the caller has proved they own: an
// invite addressed to an unverified number must not be claimable by typing it in.
func verifiedContacts(u db.User) (phone, email pgtype.Text) {
	if u.Phone.Valid && u.PhoneVerifiedAt.Valid {
		phone = u.Phone
	}
	if u.EmailVerifiedAt.Valid {
		email = pgtype.Text{String: strings.ToLower(u.Email), Valid: true}
	}
	return phone, email
}

func addressedTo(inv db.Invite, u db.User) bool {
	phone, email := verifiedContacts(u)
	return (phone.Valid && inv.InviteePhone.Valid && inv.InviteePhone.String == phone.String) ||
		(email.Valid && inv.InviteeEmail.Valid && strings.EqualFold(inv.InviteeEmail.String, email.String))
}

// PendingInvites lists open invites addressed to the caller's verified phone
// or email: "who wants to sell to me".
func (h *Handler) PendingInvites(c *gin.Context) {
	user, _, ok := h.buyerOf(c)
	if !ok {
		return
	}
	phone, email := verifiedContacts(user)
	rows := []db.ListPendingInvitesForRow{}
	if phone.Valid || email.Valid {
		var err error
		rows, err = h.Query.ListPendingInvitesFor(c.Request.Context(), db.ListPendingInvitesForParams{Phone: phone, Email: email})
		if err != nil {
			h.internal(c, "pending invites", err)
			return
		}
	}
	out := make([]PendingInviteResponse, 0, len(rows))
	for _, r := range rows {
		out = append(out, PendingInviteResponse{
			ID: httpx.ID(r.ID), SellerBusiness: httpx.ID(r.SellerBusinessID), SellerName: r.SellerName,
			Message: httpx.Text(r.Message), ExpiresAt: httpx.Time(r.ExpiresAt),
		})
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", gin.H{"invites": out})
}

// AcceptByToken accepts an invite from its secret code (a shared link, or the
// code of a phone / email invite).
func (h *Handler) AcceptByToken(c *gin.Context) {
	user, biz, ok := h.buyerOf(c)
	if !ok {
		return
	}
	var req AcceptByTokenRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	h.accept(c, user, biz, func(q db.Querier) (db.Invite, error) {
		return q.GetInviteByTokenForUpdate(c.Request.Context(), hashToken(strings.TrimSpace(req.Token)))
	}, false)
}

// AcceptByID accepts an invite addressed to the caller's verified phone / email.
func (h *Handler) AcceptByID(c *gin.Context) {
	user, biz, ok := h.buyerOf(c)
	if !ok {
		return
	}
	id, ok := httpx.PathUUID(c, "invite_id")
	if !ok {
		return
	}
	h.accept(c, user, biz, func(q db.Querier) (db.Invite, error) { return q.GetInviteForUpdate(c.Request.Context(), id) }, true)
}

// accept is one transaction: validate the invite, create or restore the
// connection, count the use, write the history line.
func (h *Handler) accept(c *gin.Context, user db.User, buyer db.Business, load func(db.Querier) (db.Invite, error), mustBeAddressed bool) {
	ctx := c.Request.Context()
	var (
		fail    *failure
		resp    ConnectionResponse
		binding pgtype.UUID
	)
	err := h.Query.ExecTx(ctx, func(q db.Querier) error {
		inv, err := load(q)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && mustBeAddressed && !addressedTo(inv, user)) {
			fail = notFound() // wrong code, or not yours: the same answer
			return nil
		}
		if err != nil {
			return err
		}
		switch {
		case inv.Status != "pending":
			fail = conflict("this invite is no longer valid")
			return nil
		case !inv.ExpiresAt.Time.After(time.Now()):
			if _, err := q.SetInviteStatus(ctx, db.SetInviteStatusParams{ID: inv.ID, Status: "expired"}); err != nil {
				return err
			}
			fail = conflict("this invite has expired; ask the seller for a new one")
			return nil
		case inv.UseCount >= inv.MaxUses:
			fail = conflict("this invite has already been used")
			return nil
		case inv.SellerID == buyer.ID:
			fail = invalid("token", "you cannot accept your own invite")
			return nil
		}
		seller, err := q.GetActiveBusinessByID(ctx, inv.SellerID)
		if errors.Is(err, pgx.ErrNoRows) {
			fail = conflict("this seller is no longer available")
			return nil
		}
		if err != nil {
			return err
		}

		event, bound := "connected", false
		cur, err := q.GetBindingByPairForUpdate(ctx, db.GetBindingByPairForUpdateParams{SellerID: inv.SellerID, BuyerID: buyer.ID})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			cur, err = q.CreateBinding(ctx, db.CreateBindingParams{SellerID: inv.SellerID, BuyerID: buyer.ID, InviteID: inv.ID})
			bound = true
		case err != nil:
			return err
		case cur.Status == "blocked":
			// The seller suspended them: an invite does not undo that, and we do not say why.
			fail = forbidden("you cannot connect to this seller")
			return nil
		case cur.Status == "disconnected":
			cur, err = q.ReactivateBinding(ctx, db.ReactivateBindingParams{ID: cur.ID, InviteID: inv.ID})
			event, bound = "reconnected", true
		}
		if err != nil {
			return err
		}
		if bound { // already connected: accepting again changes nothing and uses no invite
			if _, err := q.UseInvite(ctx, inv.ID); err != nil {
				return err
			}
			if err := q.InsertBindingEvent(ctx, db.InsertBindingEventParams{
				BindingID: cur.ID, Event: event, ActorBusiness: buyer.ID, ActorUser: user.ID, InviteID: inv.ID,
			}); err != nil {
				return err
			}
		}
		if !bound && inv.Channel != "link" { // already connected: close a personal invite, but leave a shared link's uses alone
			if _, err := q.UseInvite(ctx, inv.ID); err != nil {
				return err
			}
		}
		binding = cur.ID
		resp = ConnectionResponse{SellerBusinessID: httpx.ID(seller.ID), SellerName: seller.DisplayName, Status: toAPI[cur.Status]}
		return nil
	})
	if err != nil {
		h.internal(c, "accept invite", err)
		return
	}
	if fail != nil {
		fail.respond(c)
		return
	}
	h.Chat.Push(ctx, h.Query, binding)
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", resp)
}

// Decline turns down a personal invite addressed to the caller.
func (h *Handler) Decline(c *gin.Context) {
	ctx := c.Request.Context()
	user, _, ok := h.buyerOf(c)
	if !ok {
		return
	}
	id, ok := httpx.PathUUID(c, "invite_id")
	if !ok {
		return
	}
	var fail *failure
	err := h.Query.ExecTx(ctx, func(q db.Querier) error {
		inv, err := q.GetInviteForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !addressedTo(inv, user)) {
			fail = notFound()
			return nil
		}
		if err != nil {
			return err
		}
		if inv.Status != "pending" {
			fail = conflict("this invite is already " + inv.Status)
			return nil
		}
		_, err = q.SetInviteStatus(ctx, db.SetInviteStatusParams{ID: id, Status: "declined"})
		return err
	})
	if err != nil {
		h.internal(c, "decline invite", err)
		return
	}
	if fail != nil {
		fail.respond(c)
		return
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", nil)
}

// MySellers lists the sellers the signed-in buyer is connected to.
func (h *Handler) MySellers(c *gin.Context) {
	_, biz, ok := h.buyerOf(c)
	if !ok {
		return
	}
	rows, err := h.Query.ListBuyerSellers(c.Request.Context(), db.ListBuyerSellersParams{BuyerID: biz.ID, IncludeEnded: c.Query("include_ended") == "true"})
	if err != nil {
		h.internal(c, "my sellers", err)
		return
	}
	out := make([]SellerResponse, 0, len(rows))
	for _, r := range rows {
		status := "ended"
		if r.IsActive {
			status = "active"
		}
		out = append(out, SellerResponse{Status: status,
			ID: httpx.ID(r.ID), SellerBusinessID: httpx.ID(r.SellerID), SellerUserID: httpx.ID(r.SellerUserID), Name: r.DisplayName,
			Phone: httpx.Text(r.BusinessPhone), City: httpx.Text(r.City), State: httpx.Text(r.State), ConnectedAt: httpx.Time(r.ConnectedAt),
		})
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", gin.H{"sellers": out})
}
