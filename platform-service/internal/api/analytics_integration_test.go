package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/localbizconnect/platform-service/internal/analytics"
)

// A seller's home-screen numbers, computed from real orders in the database.
// Orders have no API yet, so the test inserts them directly with the same
// columns the commerce module will write.

type fixtureProduct struct {
	id, variant, sku, title string
	price                   int
}

func (e *env) analyticsProduct(tok, catID, wh, title, sku string, price int, stock, reorder *int) fixtureProduct {
	e.t.Helper()
	var p struct {
		ID       string `json:"id"`
		Variants []id   `json:"variants"`
	}
	e.want(201, "POST", "/catalog/products", map[string]any{
		"title": title, "category_id": catID, "unit": "pack",
		"variant": map[string]any{"sku": sku, "base_price": fmt.Sprintf("%d.00", price)},
	}, tok).into(e.t, &p)
	e.want(200, "POST", "/catalog/products/"+p.ID+"/publish", nil, tok)
	if stock != nil {
		body := map[string]any{"quantity": *stock}
		if reorder != nil {
			body["reorder_level"] = *reorder
		}
		e.want(201, "PUT", "/inventory/stock/"+p.Variants[0].ID+"/"+wh+"/opening", body, tok)
	}
	return fixtureProduct{id: p.ID, variant: p.Variants[0].ID, sku: sku, title: title, price: price}
}

type orderLine struct {
	p   fixtureProduct
	qty int
}

// order inserts one order with its lines, placed daysAgo days ago.
func (e *env) order(seller, buyer pgtype.UUID, binding pgtype.UUID, status string, daysAgo int, lines ...orderLine) {
	e.t.Helper()
	ctx := context.Background()
	subtotal := 0
	for _, l := range lines {
		subtotal += l.qty * l.p.price
	}
	var oid pgtype.UUID
	err := e.pool.QueryRow(ctx, `
		INSERT INTO commerce.orders (store_id, seller_id, buyer_id, binding_id, status, subtotal, gst_total, total, delivery_address, cancel_reason, placed_at)
		VALUES ((SELECT id FROM store.stores WHERE business_id = $1), $1, $2, $3, $4, $5, 0, $5, '{}'::jsonb, CASE WHEN $4 IN ('rejected','cancelled') THEN 'test' END, now() - make_interval(days => $6))
		RETURNING id`,
		seller, buyer, binding, status, subtotal, daysAgo).Scan(&oid)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, l := range lines {
		if _, err := e.pool.Exec(ctx, `
			INSERT INTO commerce.order_items (order_id, variant_id, product_title, sku, unit, quantity, unit_price, line_subtotal)
			VALUES ($1, $2, $3, $4, 'pack', $5, $6, $7)`,
			oid, mustUUID(l.p.variant), l.p.title, l.p.sku, l.qty, l.p.price, l.qty*l.p.price); err != nil {
			e.t.Fatal(err)
		}
	}
}

func (e *env) connect(seller, buyer pgtype.UUID) pgtype.UUID {
	e.t.Helper()
	var b pgtype.UUID
	if err := e.pool.QueryRow(context.Background(),
		`INSERT INTO network.iam_binding (seller_id, buyer_id) VALUES ($1, $2) RETURNING id`, seller, buyer).Scan(&b); err != nil {
		e.t.Fatal(err)
	}
	return b
}

func TestAnalyticsOverview(t *testing.T) {
	e := newEnv(t)
	tok := e.seller("analytics")
	e.want(201, "POST", "/store", map[string]any{"name": "Analytics Store"}, tok)
	var cats struct {
		Categories []id `json:"categories"`
	}
	e.want(200, "GET", "/catalog/categories", nil, tok).into(t, &cats)
	var w id
	e.want(201, "POST", "/inventory/warehouses", map[string]any{
		"name": "Godown", "address": map[string]any{"line1": "Plot 5 MIDC", "city": "Pune", "state": "Maharashtra", "pincode": "411019"},
	}, tok).into(t, &w)

	n := func(v int) *int { return &v }
	rice := e.analyticsProduct(tok, cats.Categories[0].ID, w.ID, "Rice 5kg", "RICE-5", 100, nil, nil) // never stocked: out
	oil := e.analyticsProduct(tok, cats.Categories[0].ID, w.ID, "Oil 1L", "OIL-1", 200, n(500), nil)
	e.analyticsProduct(tok, cats.Categories[0].ID, w.ID, "Tea 250g", "TEA-250", 50, n(500), nil) // live, never sells
	e.analyticsProduct(tok, cats.Categories[0].ID, w.ID, "Soap", "SOAP-1", 20, n(3), n(5))       // 3 left, reorder at 5: low

	var sellerBiz pgtype.UUID
	if err := e.pool.QueryRow(context.Background(), `SELECT b.id FROM business.businesses b JOIN auth.users u ON u.id = b.owner_id WHERE u.email = $1`,
		fmt.Sprintf("analytics-%s@example.test", e.run)).Scan(&sellerBiz); err != nil {
		t.Fatal(err)
	}
	b1, b2 := e.buyer("big", true), e.buyer("small", true)
	c1, c2 := e.connect(sellerBiz, b1.biz.ID), e.connect(sellerBiz, b2.biz.ID)

	e.order(sellerBiz, b1.biz.ID, c1, "delivered", 2, orderLine{rice, 10}, orderLine{oil, 2}) // 1400
	e.order(sellerBiz, b2.biz.ID, c2, "accepted", 5, orderLine{rice, 5})                      // 500
	e.order(sellerBiz, b1.biz.ID, c1, "placed", 0, orderLine{oil, 1})                         // still a request
	e.order(sellerBiz, b1.biz.ID, c1, "rejected", 3, orderLine{rice, 100})                    // never happened
	e.order(sellerBiz, b2.biz.ID, c2, "delivered", 40, orderLine{rice, 5}, orderLine{oil, 4}) // previous period: 1300

	var o analytics.Overview
	e.want(200, "GET", "/analytics/overview?period=30d", nil, tok).into(t, &o)
	s := o.Summary
	if s.Orders != 4 || s.NewOrders != 1 || s.ConfirmedOrders != 2 || s.Revenue != "1900.00" || s.DeliveredRevenue != "1400.00" ||
		s.AverageOrderValue != "950.00" || s.UnitsSold != 17 || s.ActiveBuyers != 2 || s.LiveProducts != 4 || s.UnsoldProducts != 2 {
		t.Fatalf("summary: %+v", s)
	}
	if s.Previous.Revenue != "1300.00" || s.Previous.Orders != 1 || s.Previous.UnitsSold != 9 ||
		s.Change.Revenue == nil || *s.Change.Revenue != 46.2 || s.Change.UnitsSold == nil || *s.Change.UnitsSold != 88.9 {
		t.Fatalf("previous / change: %+v", s)
	}

	if len(o.Daily) != 30 || o.Daily[29].Date != o.To {
		t.Fatalf("daily: %d points, last %v", len(o.Daily), o.Daily[len(o.Daily)-1])
	}
	total, orders := 0.0, int32(0)
	for _, d := range o.Daily {
		var f float64
		fmt.Sscanf(d.Revenue, "%f", &f)
		total += f
		orders += d.Orders
	}
	if total != 1900 || orders != 2 {
		t.Fatalf("daily must add up to the summary: %v revenue, %d orders", total, orders)
	}

	if len(o.BestSellers) != 2 {
		t.Fatalf("best sellers: %+v", o.BestSellers)
	}
	top, second := o.BestSellers[0], o.BestSellers[1]
	if top.Title != "Rice 5kg" || top.UnitsSold != 15 || top.Revenue != "1500.00" || top.ShareOfRevenue != 78.9 || top.Trend != "up" || top.PreviousUnits != 5 || top.Buyers != 2 || top.Orders != 2 ||
		second.Title != "Oil 1L" || second.UnitsSold != 2 || second.Trend != "down" || second.PreviousUnits != 4 {
		t.Fatalf("best sellers: %+v", o.BestSellers)
	}
	e.want(200, "GET", "/analytics/overview?by=units", nil, tok).into(t, &o)
	if o.BestSellers[0].Title != "Rice 5kg" {
		t.Fatalf("by units: %+v", o.BestSellers)
	}

	if len(o.TopBuyers) != 2 || o.TopBuyers[0].Name != "big Stores" || o.TopBuyers[0].Revenue != "1400.00" || o.TopBuyers[1].Revenue != "500.00" || o.TopBuyers[0].ShareOfRevenue != 73.7 {
		t.Fatalf("top buyers: %+v", o.TopBuyers)
	}

	byStatus := map[string]int32{}
	for _, st := range o.StatusBreakdown {
		byStatus[st.Status] = st.Orders
	}
	if byStatus["placed"] != 1 || byStatus["rejected"] != 1 || byStatus["delivered"] != 1 || byStatus["accepted"] != 1 {
		t.Fatalf("status mix: %+v", o.StatusBreakdown)
	}

	// Stock: Rice is out and the best seller, so it comes first; Soap is low.
	if len(o.StockAlerts) != 2 || o.StockAlerts[0].Title != "Rice 5kg" || o.StockAlerts[0].Status != "out_of_stock" || o.StockAlerts[0].SoldLast30Days != 15 ||
		o.StockAlerts[1].Title != "Soap" || o.StockAlerts[1].Status != "low_stock" || o.StockAlerts[1].Available != 3 {
		t.Fatalf("stock alerts: %+v", o.StockAlerts)
	}

	// A shorter period: the earlier order is outside the comparison window, so no percentage.
	e.want(200, "GET", "/analytics/overview?period=7d", nil, tok).into(t, &o)
	if o.Summary.Revenue != "1900.00" || len(o.Daily) != 7 || o.Summary.Change.Revenue != nil {
		t.Fatalf("7d: %+v", o.Summary)
	}

	// Nobody else's numbers.
	other := e.seller("analytics-other")
	e.want(200, "GET", "/analytics/overview", nil, other).into(t, &o)
	if o.Summary.Orders != 0 || o.Summary.Revenue != "0.00" || len(o.BestSellers) != 0 || len(o.StockAlerts) != 0 || o.Summary.Change.Revenue != nil {
		t.Fatalf("another seller sees %+v", o)
	}

	e.want(400, "GET", "/analytics/overview?period=1y", nil, tok)
	e.want(400, "GET", "/analytics/overview?by=colour", nil, tok)
	e.want(401, "GET", "/analytics/overview", nil, "")
	buyerTok := e.buyer("nope", true).token
	e.want(403, "GET", "/analytics/overview", nil, buyerTok)
}

func TestAnalyticsWindow(t *testing.T) {
	// 23:30 UTC on 9 Oct is already 10 Oct in India: the window follows India's calendar.
	now := time.Date(2026, 10, 9, 23, 30, 0, 0, time.UTC)
	w := analytics.WindowFor(now, 7)
	if w.ToDay.Format("2006-01-02") != "2026-10-10" || w.FromDay.Format("2006-01-02") != "2026-10-04" || w.PrevFrom.Format("2006-01-02") != "2026-09-27" {
		t.Fatalf("window: %v %v %v", w.FromDay, w.ToDay, w.PrevFrom)
	}
	if !w.To.Equal(time.Date(2026, 10, 10, 18, 30, 0, 0, time.UTC)) { // midnight IST at the start of 11 Oct
		t.Fatalf("to: %v", w.To)
	}
}
