package network

import (
	"errors"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/auth"
	"github.com/localbizconnect/platform-service/internal/platform/apierror"
	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/httpx"
	"github.com/localbizconnect/platform-service/internal/store"
)

// failure is a business-rule rejection found inside a transaction: the closure
// returns nil (nothing half-written) and the handler answers it afterwards.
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
func conflict(msg string) *failure  { return &failure{key: "ErrConflict", msg: msg} }
func notFound() *failure            { return &failure{key: "ErrNotFound"} }
func forbidden(msg string) *failure { return &failure{key: "ErrForbidden", msg: msg} }

func (h *Handler) internal(c *gin.Context, what string, err error) {
	h.Log(c).Error(what, zap.Error(err))
	apierror.RespondWithAPIError(c, "ErrInternalError")
}

// The API says suspended / removed; the table says blocked / disconnected.
const (
	apiActive    = "active"
	apiSuspended = "suspended"
	apiRemoved   = "removed"
)

var (
	toAPI = map[string]string{"active": apiActive, "blocked": apiSuspended, "disconnected": apiRemoved}
	toDB  = map[string]string{apiActive: "active", apiSuspended: "blocked", apiRemoved: "disconnected"}
)

func buyerResponse(r db.GetSellerBuyerRow) BuyerResponse {
	return BuyerResponse{
		ID: httpx.ID(r.ID), BuyerBusinessID: httpx.ID(r.BuyerID), BuyerUserID: httpx.ID(r.BuyerUserID),
		Name: r.DisplayName, OwnerName: r.OwnerName, Phone: httpx.Text(r.BusinessPhone),
		City: httpx.Text(r.City), State: httpx.Text(r.State), Status: toAPI[r.Status],
		Label: httpx.Text(r.SellerLabel), Note: httpx.Text(r.SellerNote),
		ConnectedAt: httpx.Time(r.ConnectedAt), DisconnectedAt: httpx.OptTime(r.DisconnectedAt),
	}
}

// ListBuyers lists the seller's buyers. ?status= takes a comma-separated list
// of active, suspended, removed (default: active,suspended) or "all";
// ?q= searches name, phone, label and owner.
func (h *Handler) ListBuyers(c *gin.Context) {
	seller, _ := store.SellerFromContext(c)
	page, ok := httpx.ParsePage(c)
	if !ok {
		return
	}
	statuses := []string{"active", "blocked"}
	if raw := strings.TrimSpace(c.Query("status")); raw != "" {
		statuses = statuses[:0]
		for _, s := range strings.Split(raw, ",") {
			s = strings.TrimSpace(s)
			if s == "all" {
				statuses = []string{"active", "blocked", "disconnected"}
				break
			}
			d, known := toDB[s]
			if !known {
				httpx.Invalid(c, "status", "must be active, suspended, removed or all")
				return
			}
			statuses = append(statuses, d)
		}
	}
	p := db.ListSellerBuyersParams{SellerID: seller.Business.ID, Statuses: statuses, RowLimit: page.Fetch(), RowOffset: page.Offset}
	if q := strings.TrimSpace(c.Query("q")); q != "" {
		p.Q = pgtype.Text{String: q, Valid: true}
	}
	rows, err := h.Query.ListSellerBuyers(c.Request.Context(), p)
	if err != nil {
		h.internal(c, "list buyers", err)
		return
	}
	rows, info := httpx.Trim(page, rows)
	out := make([]BuyerResponse, 0, len(rows))
	for _, r := range rows {
		out = append(out, buyerResponse(db.GetSellerBuyerRow(r)))
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", gin.H{"buyers": out, "page": info})
}

func (h *Handler) GetBuyer(c *gin.Context) {
	seller, _ := store.SellerFromContext(c)
	id, ok := httpx.PathUUID(c, "buyer_id")
	if !ok {
		return
	}
	r, err := h.Query.GetSellerBuyer(c.Request.Context(), db.GetSellerBuyerParams{ID: id, SellerID: seller.Business.ID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		apierror.RespondWithAPIError(c, "ErrNotFound")
	case err != nil:
		h.internal(c, "get buyer", err)
	default:
		apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", buyerResponse(r))
	}
}

// UpdateBuyer edits the seller's private label and note.
func (h *Handler) UpdateBuyer(c *gin.Context) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	id, ok := httpx.PathUUID(c, "buyer_id")
	if !ok {
		return
	}
	var req UpdateBuyerRequest
	if !httpx.BindJSON(c, &req) {
		return
	}
	var fail *failure
	err := h.Query.ExecTx(ctx, func(q db.Querier) error {
		cur, err := q.GetBindingForSellerForUpdate(ctx, db.GetBindingForSellerForUpdateParams{ID: id, SellerID: seller.Business.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			fail = notFound()
			return nil
		}
		if err != nil {
			return err
		}
		label, note := cur.SellerLabel, cur.SellerNote
		if req.Label != nil {
			label = httpx.NullText(*req.Label)
		}
		if req.Note != nil {
			note = httpx.NullText(*req.Note)
		}
		_, err = q.UpdateBindingNotes(ctx, db.UpdateBindingNotesParams{ID: cur.ID, SellerLabel: label, SellerNote: note})
		return err
	})
	if err != nil {
		h.internal(c, "update buyer", err)
		return
	}
	if fail != nil {
		fail.respond(c)
		return
	}
	h.respondBuyer(c, id)
}

func (h *Handler) respondBuyer(c *gin.Context, id pgtype.UUID) {
	seller, _ := store.SellerFromContext(c)
	r, err := h.Query.GetSellerBuyer(c.Request.Context(), db.GetSellerBuyerParams{ID: id, SellerID: seller.Business.ID})
	if err != nil {
		h.internal(c, "load buyer", err)
		return
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", buyerResponse(r))
}

// action is one seller-side status change on a connection.
type action struct {
	from  []string // DB statuses it may start from
	to    string   // DB status it ends in
	event string   // network.iam_binding_events.event
	deny  string   // message when the current status does not allow it
}

var (
	actSuspend   = action{from: []string{"active"}, to: "blocked", event: "blocked", deny: "only an active buyer can be suspended"}
	actUnsuspend = action{from: []string{"blocked"}, to: "active", event: "unblocked", deny: "this buyer is not suspended"}
	actRemove    = action{from: []string{"active", "blocked"}, to: "disconnected", event: "disconnected", deny: "this buyer is already removed"}
	actReconnect = action{from: []string{"disconnected"}, to: "active", event: "reconnected", deny: "only a removed buyer can be reconnected; unsuspend a suspended one"}
)

// change applies one action in a transaction and writes the history line.
// Repeating the action a connection is already in is a no-op success.
func (h *Handler) change(c *gin.Context, act action) {
	ctx := c.Request.Context()
	seller, _ := store.SellerFromContext(c)
	user, _ := auth.UserFromContext(c)
	id, ok := httpx.PathUUID(c, "buyer_id")
	if !ok {
		return
	}
	var req ReasonRequest
	if c.Request.ContentLength != 0 && !httpx.BindJSON(c, &req) {
		return
	}
	reason := httpx.NullText(req.Reason)

	var (
		fail  *failure
		buyer pgtype.UUID
	)
	err := h.Query.ExecTx(ctx, func(q db.Querier) error {
		cur, err := q.GetBindingForSellerForUpdate(ctx, db.GetBindingForSellerForUpdateParams{ID: id, SellerID: seller.Business.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			fail = notFound()
			return nil
		}
		if err != nil {
			return err
		}
		buyer = cur.BuyerID
		if cur.Status == act.to {
			return nil
		}
		allowed := false
		for _, s := range act.from {
			allowed = allowed || s == cur.Status
		}
		if !allowed {
			fail = conflict(act.deny)
			return nil
		}
		if act.to == "active" {
			_, err = q.ReactivateBinding(ctx, db.ReactivateBindingParams{ID: cur.ID})
		} else {
			_, err = q.DeactivateBinding(ctx, db.DeactivateBindingParams{ID: cur.ID, Status: act.to, DisconnectedBy: seller.Business.ID, DisconnectReason: reason})
		}
		if err != nil {
			return err
		}
		return q.InsertBindingEvent(ctx, db.InsertBindingEventParams{
			BindingID: cur.ID, Event: act.event, ActorBusiness: seller.Business.ID, ActorUser: user.ID, Note: reason,
		})
	})
	if err != nil {
		h.internal(c, act.event, err)
		return
	}
	if fail != nil {
		fail.respond(c)
		return
	}
	// The connection just changed: drop the buyer's cached "may view this store",
	// in the same code path as the change, so a suspended buyer is refused at once.
	if act.to != "active" {
		if st, err := h.Query.GetStoreByBusiness(ctx, seller.Business.ID); err == nil {
			h.Cache.AccessChanged(ctx, buyer, st.ID)
		}
	}
	h.Chat.Push(ctx, h.Query, id)
	h.respondBuyer(c, id)
}

func (h *Handler) Suspend(c *gin.Context)   { h.change(c, actSuspend) }
func (h *Handler) Unsuspend(c *gin.Context) { h.change(c, actUnsuspend) }
func (h *Handler) Remove(c *gin.Context)    { h.change(c, actRemove) }
func (h *Handler) Reconnect(c *gin.Context) { h.change(c, actReconnect) }
