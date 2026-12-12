package network

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/mail"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/localbizconnect/platform-service/internal/auth"
	"github.com/localbizconnect/platform-service/internal/platform/apierror"
	"github.com/localbizconnect/platform-service/internal/platform/authkit"
	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/httpx"
	"github.com/localbizconnect/platform-service/internal/store"
)

const defaultInviteDays = 14

// newToken returns a URL-safe secret and its SHA-256: only the hash is stored.
func newToken() (raw string, hash []byte) {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	raw = base64.RawURLEncoding.EncodeToString(b)
	return raw, hashToken(raw)
}

func hashToken(raw string) []byte {
	sum := sha256.Sum256([]byte(raw))
	return sum[:]
}

func inviteResponse(i db.Invite) InviteResponse {
	return InviteResponse{
		ID: httpx.ID(i.ID), Channel: i.Channel, Phone: httpx.Text(i.InviteePhone), Email: httpx.Text(i.InviteeEmail),
		Name: httpx.Text(i.InviteeName), Message: httpx.Text(i.Message), Status: i.Status, MaxUses: i.MaxUses, UseCount: i.UseCount,
		ExpiresAt: httpx.Time(i.ExpiresAt), CreatedAt: httpx.Time(i.CreatedAt),
	}
}

// existingBuyer finds the business behind a phone / email, if that person is
// already registered, and whether this seller already has a connection with it.
func existingBuyer(c *gin.Context, q db.Querier, seller pgtype.UUID, phone, email string) (self bool, status string, err error) {
	var user db.User
	switch {
	case phone != "":
		user, err = q.GetUserByPhone(c.Request.Context(), pgtype.Text{String: phone, Valid: true})
	case email != "":
		user, err = q.GetUserByEmail(c.Request.Context(), email)
	default:
		return false, "", nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	biz, err := q.GetBusinessByOwner(c.Request.Context(), user.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	if biz.ID == seller {
		return true, "", nil
	}
	b, err := q.GetBindingByPair(c.Request.Context(), db.GetBindingByPairParams{SellerID: seller, BuyerID: biz.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	return false, b.Status, nil
}

// CreateInvite adds a buyer by inviting them. The raw token is in the
// response once; for a link invite it is the code to share.
func (h *Handler) CreateInvite(c *gin.Context) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	user, _ := auth.UserFromContext(c)
	var req CreateInviteRequest
	if !httpx.BindJSON(c, &req) {
		return
	}

	var phone, email string
	switch req.Channel {
	case "phone":
		p, ok := authkit.NormalizeMobile(req.Phone)
		if !ok {
			httpx.Invalid(c, "phone", "enter a valid mobile number")
			return
		}
		phone = p
	case "email":
		addr, err := mail.ParseAddress(strings.TrimSpace(req.Email))
		if err != nil || addr.Address != strings.TrimSpace(req.Email) {
			httpx.Invalid(c, "email", "enter a valid email address")
			return
		}
		email = strings.ToLower(addr.Address)
	}
	days := defaultInviteDays
	if req.ExpiresInDays != nil {
		days = *req.ExpiresInDays
	}
	maxUses := int32(1)
	if req.Channel == "link" && req.MaxUses != nil {
		maxUses = int32(*req.MaxUses)
	}

	// Don't invite yourself, or someone who is already your buyer.
	if self, status, err := existingBuyer(c, h.Query, seller.Business.ID, phone, email); err != nil {
		h.internal(c, "check invitee", err)
		return
	} else if self {
		httpx.Invalid(c, req.Channel, "that is your own account")
		return
	} else if status == "active" || status == "blocked" {
		conflict("this person is already your buyer").respond(c)
		return
	}

	raw, hash := newToken()
	inv, err := h.Query.CreateInvite(ctx, db.CreateInviteParams{
		SellerID: seller.Business.ID, CreatedBy: user.ID, Channel: req.Channel,
		InviteePhone: httpx.NullText(phone), InviteeEmail: httpx.NullText(email), InviteeName: httpx.NullText(req.Name),
		TokenHash: hash, MaxUses: maxUses, Message: httpx.NullText(req.Message),
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(time.Duration(days) * 24 * time.Hour), Valid: true},
	})
	if err != nil {
		if name, uniq := httpx.UniqueViolation(err); uniq {
			switch name {
			case "invites_pending_phone_idx", "invites_pending_email_idx":
				conflict("you already have a pending invite for this " + req.Channel + "; revoke it first").respond(c)
				return
			}
		}
		h.internal(c, "create invite", err)
		return
	}
	resp := inviteResponse(inv)
	resp.Token = raw
	apierror.RespondWithSuccessCreated(c, apierror.LBC2010Created, resp)
}

// ListInvites lists the seller's invites. ?status= pending (default),
// accepted, declined, revoked, expired, or all.
func (h *Handler) ListInvites(c *gin.Context) {
	seller, _ := store.SellerFromContext(c)
	status := c.DefaultQuery("status", "pending")
	p := db.ListInvitesForSellerParams{SellerID: seller.Business.ID}
	switch status {
	case "all":
	case "pending", "accepted", "declined", "revoked", "expired":
		p.Status = pgtype.Text{String: status, Valid: true}
	default:
		httpx.Invalid(c, "status", "must be pending, accepted, declined, revoked, expired or all")
		return
	}
	rows, err := h.Query.ListInvitesForSeller(c.Request.Context(), p)
	if err != nil {
		h.internal(c, "list invites", err)
		return
	}
	out := make([]InviteResponse, 0, len(rows))
	for _, r := range rows {
		resp := inviteResponse(r)
		// A pending invite past its date is effectively expired; say so until the sweep marks it.
		if resp.Status == "pending" && r.ExpiresAt.Time.Before(time.Now()) {
			resp.Status = "expired"
		}
		out = append(out, resp)
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", gin.H{"invites": out})
}

// RevokeInvite cancels a pending invite.
func (h *Handler) RevokeInvite(c *gin.Context) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	id, ok := httpx.PathUUID(c, "invite_id")
	if !ok {
		return
	}
	var (
		fail *failure
		out  db.Invite
	)
	err := h.Query.ExecTx(ctx, func(q db.Querier) error {
		inv, err := q.GetInviteForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && inv.SellerID != seller.Business.ID) {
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
		out, err = q.SetInviteStatus(ctx, db.SetInviteStatusParams{ID: id, Status: "revoked"})
		return err
	})
	if err != nil {
		h.internal(c, "revoke invite", err)
		return
	}
	if fail != nil {
		fail.respond(c)
		return
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", inviteResponse(out))
}
