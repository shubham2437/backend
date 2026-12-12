-- Reads for the buyer-facing storefront (internal/storefront). Everything here
-- is cached except the special-price lookup (see internal/storecache).

-- name: GetStoreProfile :one
-- The store page header: the store and its business's name and logo. Returned
-- whatever the store's status is: the caller decides whether a buyer may see it.
SELECT s.id, s.business_id, s.name, s.slug, s.tagline, s.banner_key, s.min_order_value, s.accepts_orders,
       s.status AS store_status,
       b.display_name AS business_name, b.logo_key AS business_logo_key, b.status AS business_status
FROM store.stores s
JOIN business.businesses b ON b.id = s.business_id AND b.deleted_at IS NULL
WHERE s.id = $1 AND s.deleted_at IS NULL;

-- name: GetBuyerStoreAccess :one
-- The connection that lets this buyer into this store, if there is one: the
-- single access rule (network.buyer_can_view_store) plus the binding's id.
SELECT d.id AS binding_id
FROM network.iam_binding d
JOIN store.stores s ON s.business_id = d.seller_id
WHERE d.buyer_id = $1 AND s.id = $2 AND d.status = 'active'
  AND network.buyer_can_view_store($1, $2);

-- name: ListStorefrontProducts :many
-- One page of a store's live products: each with its default variant's BASE
-- price (a buyer's special price is applied per request, never stored here).
SELECT p.id, p.section_id, p.title, p.brand, p.unit, p.moq, p.published_at,
       v.id AS variant_id, v.sku, v.base_price, v.mrp
FROM catalog.products p
JOIN catalog.product_variants v ON v.product_id = p.id AND v.is_default AND v.is_active AND v.deleted_at IS NULL
WHERE p.store_id = @store_id AND p.status = 'active' AND p.deleted_at IS NULL
  AND (sqlc.narg('section_id')::uuid IS NULL OR p.section_id = sqlc.narg('section_id')::uuid)
ORDER BY p.sort_order, COALESCE(p.published_at, p.created_at) DESC, p.id
LIMIT @row_limit OFFSET @row_offset;

-- name: GetActiveProduct :one
SELECT id, store_id, section_id, category_id, title, description, brand, hsn_code, gst_rate, unit, moq, lead_time_days
FROM catalog.products
WHERE id = $1 AND store_id = $2 AND status = 'active' AND deleted_at IS NULL;

-- name: ListProductMedia :many
SELECT id, media_type, file_key, sort_order, is_cover
FROM catalog.product_media
WHERE product_id = $1 AND deleted_at IS NULL
ORDER BY is_cover DESC, sort_order, id;

-- name: ListBindingPrices :many
-- This buyer's special prices for these variants. One small indexed query,
-- never cached: a stale value would be a wrong price.
SELECT variant_id, price
FROM catalog.iam_binding_prices
WHERE binding_id = $1 AND variant_id = ANY(@variant_ids::uuid[]);
