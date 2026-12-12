// Package analytics answers the seller's "how is my business doing?" for the
// home screen: sales and orders for a period against the one before it, a daily
// trend, best-selling products, top buyers, the order-status mix and the items
// that are about to run out.
//
// It only reads. Everything comes from commerce.orders / order_items (snapshots,
// so a later product edit never rewrites history), joined to the catalog and
// inventory views for names and stock. Amounts are ex-GST decimal strings.
// "Sold" means the seller accepted the order or it moved on (accepted, packed,
// dispatched, delivered); placed is still a request and rejected / cancelled
// never happened.
//
// The whole overview is read inside one read-only repeatable-read transaction,
// so the totals, the trend and the rankings describe the same moment even while
// orders are changing. The result is not cached: it is the seller's own live
// numbers, and the home screen asks for it at most every few seconds.
package analytics

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/localbizconnect/platform-service/internal/platform/apierror"
	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/httpx"
	"github.com/localbizconnect/platform-service/internal/platform/logging"
	"github.com/localbizconnect/platform-service/internal/platform/money"
	"github.com/localbizconnect/platform-service/internal/store"
)

// India has no daylight saving, so a fixed offset is exact and needs no tzdata.
var ist = time.FixedZone("IST", 5*3600+1800)

// Handler carries the dependencies of the analytics endpoints.
type Handler struct {
	Query  db.Store
	Logger *zap.Logger
	// Now is the clock; nil means time.Now. Tests set it.
	Now func() time.Time
}

func (h *Handler) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

// Log returns the request-scoped logger, else the base logger, else a no-op.
func (h *Handler) Log(c *gin.Context) *zap.Logger { return logging.ForRequest(c, h.Logger) }

// Routes registers GET /analytics/overview. mw must be auth.RequireAuth and
// store.RequireSeller, in that order.
func (h *Handler) Routes(g *gin.RouterGroup, mw ...gin.HandlerFunc) {
	r := g.Group("/analytics", mw...)
	r.GET("/overview", h.Overview)
}

var periods = map[string]int{"7d": 7, "30d": 30, "90d": 90}

// Window is the period asked for and the equally long one before it, as whole
// India-time days: the period is the last N days including today.
type Window struct {
	Days           int
	FromDay, ToDay time.Time // first and last calendar day (IST midnight)
	From, To       time.Time // [From, To): From = FromDay 00:00, To = the day after ToDay
	PrevFrom       time.Time
	StockLookback  time.Time
}

func WindowFor(now time.Time, days int) Window {
	local := now.In(ist)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, ist)
	from := today.AddDate(0, 0, -(days - 1))
	return Window{
		Days: days, FromDay: from, ToDay: today,
		From: from, To: today.AddDate(0, 0, 1), PrevFrom: from.AddDate(0, 0, -days),
		StockLookback: today.AddDate(0, 0, -29),
	}
}

func ts(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }
func day(t time.Time) pgtype.Date       { return pgtype.Date{Time: t, Valid: true} }

// Overview is GET /analytics/overview?period=7d|30d|90d (default 30d)&by=units|revenue.
func (h *Handler) Overview(c *gin.Context) {
	seller, _ := store.SellerFromContext(c)
	period := c.DefaultQuery("period", "30d")
	days, ok := periods[period]
	if !ok {
		httpx.Invalid(c, "period", "must be 7d, 30d or 90d")
		return
	}
	by := c.DefaultQuery("by", "revenue")
	if by != "revenue" && by != "units" {
		httpx.Invalid(c, "by", "must be revenue or units")
		return
	}
	w := WindowFor(h.now(), days)

	out, err := h.load(c.Request.Context(), seller.Business.ID, period, w, by == "revenue")
	if err != nil {
		h.Log(c).Error("analytics overview", zap.Error(err))
		apierror.RespondWithAPIError(c, "ErrInternalError")
		return
	}
	apierror.RespondWithSuccess(c, apierror.LBC2000OK, "OK", out)
}

func (h *Handler) load(ctx context.Context, seller pgtype.UUID, period string, w Window, byRevenue bool) (Overview, error) {
	var out Overview
	err := h.Query.ExecTxWith(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(q db.Querier) error {
		cur, err := q.AnalyticsOrderTotals(ctx, db.AnalyticsOrderTotalsParams{SellerID: seller, FromAt: ts(w.From), ToAt: ts(w.To)})
		if err != nil {
			return err
		}
		prev, err := q.AnalyticsOrderTotals(ctx, db.AnalyticsOrderTotalsParams{SellerID: seller, FromAt: ts(w.PrevFrom), ToAt: ts(w.From)})
		if err != nil {
			return err
		}
		curUnits, err := q.AnalyticsUnitsSold(ctx, db.AnalyticsUnitsSoldParams{SellerID: seller, FromAt: ts(w.From), ToAt: ts(w.To)})
		if err != nil {
			return err
		}
		prevUnits, err := q.AnalyticsUnitsSold(ctx, db.AnalyticsUnitsSoldParams{SellerID: seller, FromAt: ts(w.PrevFrom), ToAt: ts(w.From)})
		if err != nil {
			return err
		}
		health, err := q.AnalyticsCatalogHealth(ctx, db.AnalyticsCatalogHealthParams{SellerID: seller, FromAt: ts(w.From), ToAt: ts(w.To)})
		if err != nil {
			return err
		}
		daily, err := q.AnalyticsDaily(ctx, db.AnalyticsDailyParams{SellerID: seller, FromAt: ts(w.From), ToAt: ts(w.To), FromDay: day(w.FromDay), ToDay: day(w.ToDay)})
		if err != nil {
			return err
		}
		statuses, err := q.AnalyticsStatusBreakdown(ctx, db.AnalyticsStatusBreakdownParams{SellerID: seller, FromAt: ts(w.From), ToAt: ts(w.To)})
		if err != nil {
			return err
		}
		best, err := q.AnalyticsBestSellers(ctx, db.AnalyticsBestSellersParams{
			SellerID: seller, FromAt: ts(w.From), PrevFromAt: ts(w.PrevFrom), ToAt: ts(w.To), ByRevenue: byRevenue, MaxRows: 5,
		})
		if err != nil {
			return err
		}
		buyers, err := q.AnalyticsTopBuyers(ctx, db.AnalyticsTopBuyersParams{SellerID: seller, FromAt: ts(w.From), ToAt: ts(w.To), MaxRows: 5})
		if err != nil {
			return err
		}
		alerts, err := q.AnalyticsStockAlerts(ctx, db.AnalyticsStockAlertsParams{SellerID: seller, SinceAt: ts(w.StockLookback), MaxRows: 8})
		if err != nil {
			return err
		}
		out = buildOverview(period, w, cur, prev, curUnits, prevUnits, health, daily, statuses, best, buyers, alerts)
		return nil
	})
	return out, err
}

func buildOverview(period string, w Window, cur, prev db.AnalyticsOrderTotalsRow, curUnits, prevUnits int64, health db.AnalyticsCatalogHealthRow,
	daily []db.AnalyticsDailyRow, statuses []db.AnalyticsStatusBreakdownRow, best []db.AnalyticsBestSellersRow,
	buyers []db.AnalyticsTopBuyersRow, alerts []db.AnalyticsStockAlertsRow) Overview {

	o := Overview{
		Period: period, Days: w.Days,
		From: w.FromDay.Format("2006-01-02"), To: w.ToDay.Format("2006-01-02"),
		Summary: Summary{
			Orders: cur.Orders, NewOrders: cur.NewOrders, ConfirmedOrders: cur.ConfirmedOrders,
			Revenue: money.Format(cur.Revenue, 2), DeliveredRevenue: money.Format(cur.DeliveredRevenue, 2),
			AverageOrderValue: average(cur.Revenue, cur.ConfirmedOrders),
			UnitsSold:         curUnits, ActiveBuyers: cur.ActiveBuyers,
			LiveProducts: health.LiveProducts, UnsoldProducts: health.UnsoldProducts,
			Previous: Previous{Orders: prev.ConfirmedOrders, Revenue: money.Format(prev.Revenue, 2), UnitsSold: prevUnits},
			Change: Change{
				Orders:    percent(float64(cur.ConfirmedOrders), float64(prev.ConfirmedOrders)),
				Revenue:   percent(toFloat(cur.Revenue), toFloat(prev.Revenue)),
				UnitsSold: percent(float64(curUnits), float64(prevUnits)),
			},
		},
		Daily: make([]DayPoint, 0, len(daily)), StatusBreakdown: make([]StatusCount, 0, len(statuses)),
		BestSellers: make([]BestSeller, 0, len(best)), TopBuyers: make([]TopBuyer, 0, len(buyers)), StockAlerts: make([]StockAlert, 0, len(alerts)),
	}
	for _, d := range daily {
		o.Daily = append(o.Daily, DayPoint{Date: d.Day.Time.Format("2006-01-02"), Orders: d.Orders, Revenue: money.Format(d.Revenue, 2)})
	}
	for _, s := range statuses {
		o.StatusBreakdown = append(o.StatusBreakdown, StatusCount{Status: s.Status, Orders: s.Orders, Amount: money.Format(s.Amount, 2)})
	}
	total := toFloat(cur.Revenue)
	for _, b := range best {
		o.BestSellers = append(o.BestSellers, BestSeller{
			ProductID: httpx.OptID(b.ProductID), Title: b.Title, Unit: b.Unit, UnitsSold: b.Units, Revenue: money.Format(b.Revenue, 2),
			Orders: b.Orders, Buyers: b.Buyers, ShareOfRevenue: share(toFloat(b.Revenue), total),
			PreviousUnits: b.PrevUnits, Trend: trend(b.Units, b.PrevUnits), LastSoldAt: httpx.Time(b.LastSoldAt),
		})
	}
	for _, b := range buyers {
		o.TopBuyers = append(o.TopBuyers, TopBuyer{
			BuyerBusinessID: httpx.ID(b.BuyerID), Name: b.DisplayName, Orders: b.Orders, Revenue: money.Format(b.Revenue, 2),
			ShareOfRevenue: share(toFloat(b.Revenue), total), LastOrderAt: httpx.Time(b.LastOrderAt),
		})
	}
	for _, a := range alerts {
		al := StockAlert{
			ProductID: httpx.ID(a.ProductID), VariantID: httpx.ID(a.VariantID), Title: a.Title, SKU: a.Sku, Unit: a.Unit,
			Available: a.Available, Status: a.StockStatus, SoldLast30Days: a.SoldRecently,
		}
		// How long what is left lasts at the last 30 days' pace; unknown when nothing sold.
		if a.SoldRecently > 0 && a.Available > 0 {
			d := int(float64(a.Available) / (float64(a.SoldRecently) / 30))
			al.DaysOfCover = &d
		}
		o.StockAlerts = append(o.StockAlerts, al)
	}
	return o
}
