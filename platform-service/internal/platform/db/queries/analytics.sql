-- Seller analytics over commerce.orders / order_items. All amounts are ex-GST
-- (orders.subtotal, order_items.line_subtotal), so a product's revenue adds up
-- to the order totals. "Sold" orders are the ones the seller has accepted or
-- moved on: placed is a request, rejected / cancelled never happened.

-- name: AnalyticsOrderTotals :one
-- One window of order totals. Call it for the period and for the one before it.
SELECT
  count(*)::int                                                                    AS orders,
  (count(*) FILTER (WHERE status = 'placed'))::int                                 AS new_orders,
  (count(*) FILTER (WHERE status IN ('accepted','packed','dispatched','delivered')))::int AS confirmed_orders,
  COALESCE(sum(subtotal) FILTER (WHERE status IN ('accepted','packed','dispatched','delivered')), 0)::numeric(14,2) AS revenue,
  COALESCE(sum(subtotal) FILTER (WHERE status = 'delivered'), 0)::numeric(14,2)    AS delivered_revenue,
  (count(DISTINCT buyer_id) FILTER (WHERE status IN ('accepted','packed','dispatched','delivered')))::int AS active_buyers
FROM commerce.orders
WHERE seller_id = @seller_id AND placed_at >= @from_at AND placed_at < @to_at;

-- name: AnalyticsUnitsSold :one
SELECT COALESCE(sum(oi.quantity), 0)::bigint AS units
FROM commerce.order_items oi
JOIN commerce.orders o ON o.id = oi.order_id
WHERE o.seller_id = @seller_id AND o.placed_at >= @from_at AND o.placed_at < @to_at
  AND o.status IN ('accepted','packed','dispatched','delivered');

-- name: AnalyticsDaily :many
-- One row per calendar day (India time) from from_day to to_day, zero-filled.
SELECT d::date AS day,
       COALESCE(a.orders, 0)::int AS orders,
       COALESCE(a.revenue, 0)::numeric(14,2) AS revenue
FROM generate_series(@from_day::date, @to_day::date, interval '1 day') d
LEFT JOIN (
  SELECT (placed_at AT TIME ZONE 'Asia/Kolkata')::date AS day,
         count(*) AS orders, sum(subtotal) AS revenue
  FROM commerce.orders
  WHERE seller_id = @seller_id AND placed_at >= @from_at AND placed_at < @to_at
    AND status IN ('accepted','packed','dispatched','delivered')
  GROUP BY 1
) a ON a.day = d::date
ORDER BY d;

-- name: AnalyticsStatusBreakdown :many
SELECT status, count(*)::int AS orders, COALESCE(sum(subtotal), 0)::numeric(14,2) AS amount
FROM commerce.orders
WHERE seller_id = @seller_id AND placed_at >= @from_at AND placed_at < @to_at
GROUP BY status
ORDER BY orders DESC, status;

-- name: AnalyticsBestSellers :many
-- Top products of the period. The window also covers the period before it
-- (prev_from_at) so each row carries the previous period's units for a trend
-- arrow. Items are snapshots, so the product is matched through the variant
-- when it still exists and by its title when it was deleted.
SELECT p.id AS product_id,
       oi.product_title AS title,
       oi.unit,
       (sum(oi.quantity) FILTER (WHERE o.placed_at >= @from_at))::bigint AS units,
       (COALESCE(sum(oi.line_subtotal) FILTER (WHERE o.placed_at >= @from_at), 0))::numeric(14,2) AS revenue,
       (count(DISTINCT o.id) FILTER (WHERE o.placed_at >= @from_at))::int AS orders,
       (count(DISTINCT o.buyer_id) FILTER (WHERE o.placed_at >= @from_at))::int AS buyers,
       (COALESCE(sum(oi.quantity) FILTER (WHERE o.placed_at < @from_at), 0))::bigint AS prev_units,
       max(o.placed_at) FILTER (WHERE o.placed_at >= @from_at)::timestamptz AS last_sold_at
FROM commerce.order_items oi
JOIN commerce.orders o ON o.id = oi.order_id
LEFT JOIN catalog.product_variants v ON v.id = oi.variant_id
LEFT JOIN catalog.products p ON p.id = v.product_id
WHERE o.seller_id = @seller_id AND o.placed_at >= @prev_from_at AND o.placed_at < @to_at
  AND o.status IN ('accepted','packed','dispatched','delivered')
GROUP BY p.id, oi.product_title, oi.unit
HAVING sum(oi.quantity) FILTER (WHERE o.placed_at >= @from_at) > 0
ORDER BY CASE WHEN @by_revenue::bool THEN sum(oi.line_subtotal) FILTER (WHERE o.placed_at >= @from_at) END DESC NULLS LAST,
         sum(oi.quantity) FILTER (WHERE o.placed_at >= @from_at) DESC,
         oi.product_title
LIMIT @max_rows::int;

-- name: AnalyticsTopBuyers :many
SELECT o.buyer_id, b.display_name,
       count(*)::int AS orders,
       sum(o.subtotal)::numeric(14,2) AS revenue,
       max(o.placed_at)::timestamptz AS last_order_at
FROM commerce.orders o
JOIN business.businesses b ON b.id = o.buyer_id
WHERE o.seller_id = @seller_id AND o.placed_at >= @from_at AND o.placed_at < @to_at
  AND o.status IN ('accepted','packed','dispatched','delivered')
GROUP BY o.buyer_id, b.display_name
ORDER BY sum(o.subtotal) DESC, b.display_name
LIMIT @max_rows::int;

-- name: AnalyticsCatalogHealth :one
-- Active (live) products, and how many of them sold nothing in the period.
SELECT count(*)::int AS live_products,
       (count(*) FILTER (WHERE NOT EXISTS (
          SELECT 1 FROM commerce.order_items oi
          JOIN commerce.orders o ON o.id = oi.order_id
          JOIN catalog.product_variants v ON v.id = oi.variant_id
          WHERE v.product_id = p.id AND o.seller_id = @seller_id
            AND o.placed_at >= @from_at AND o.placed_at < @to_at
            AND o.status IN ('accepted','packed','dispatched','delivered'))))::int AS unsold_products
FROM catalog.products p
JOIN store.stores s ON s.id = p.store_id
WHERE s.business_id = @seller_id AND p.status = 'active' AND p.deleted_at IS NULL;

-- name: AnalyticsStockAlerts :many
-- Active, stock-tracked variants that are out or running low, most urgent first,
-- with what they sold over the last 30 days so the seller can see how long the
-- rest will last.
SELECT p.id AS product_id, p.title, v.id AS variant_id, v.sku, p.unit,
       va.available, va.stock_status,
       COALESCE((SELECT sum(oi.quantity) FROM commerce.order_items oi
                 JOIN commerce.orders o ON o.id = oi.order_id
                 WHERE oi.variant_id = v.id AND o.seller_id = @seller_id
                   AND o.placed_at >= @since_at
                   AND o.status IN ('accepted','packed','dispatched','delivered')), 0)::bigint AS sold_recently
FROM catalog.product_variants v
JOIN catalog.products p ON p.id = v.product_id
JOIN store.stores s ON s.id = p.store_id
JOIN inventory.variant_availability va ON va.variant_id = v.id
WHERE s.business_id = @seller_id AND p.status = 'active' AND p.deleted_at IS NULL
  AND v.deleted_at IS NULL AND v.is_active AND v.track_stock
  AND va.stock_status IN ('out_of_stock','low_stock')
ORDER BY (va.stock_status = 'out_of_stock') DESC, sold_recently DESC, va.available, p.title
LIMIT @max_rows::int;
