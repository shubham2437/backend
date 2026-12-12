-- name: ListCategories :many
SELECT id, parent_id, name, slug, path, depth, sort_order
FROM catalog.categories
WHERE is_active AND deleted_at IS NULL
ORDER BY path, sort_order, name;

-- name: GetCategory :one
SELECT id, parent_id, name, slug, path, depth, sort_order
FROM catalog.categories
WHERE id = $1 AND is_active AND deleted_at IS NULL;

-- name: CreateProduct :one
INSERT INTO catalog.products
    (store_id, section_id, category_id, title, slug, description, brand, hsn_code, gst_rate, unit, moq, lead_time_days, sort_order)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
RETURNING id, store_id, section_id, category_id, title, slug, description, brand, hsn_code, gst_rate, unit, moq,
          lead_time_days, status, published_at, sort_order, created_at, updated_at;

-- name: GetProduct :one
SELECT id, store_id, section_id, category_id, title, slug, description, brand, hsn_code, gst_rate, unit, moq,
       lead_time_days, status, published_at, sort_order, created_at, updated_at
FROM catalog.products
WHERE id = $1 AND store_id = $2 AND deleted_at IS NULL;

-- name: GetProductForUpdate :one
SELECT id, store_id, section_id, category_id, title, slug, description, brand, hsn_code, gst_rate, unit, moq,
       lead_time_days, status, published_at, sort_order, created_at, updated_at
FROM catalog.products
WHERE id = $1 AND store_id = $2 AND deleted_at IS NULL
FOR UPDATE;

-- name: ListProducts :many
-- The seller's product list: each product with its default variant's price
-- and the stock summed over every active warehouse. Ordered by the seller's
-- own sort_order, or (newest) by when it was listed, most recent first.
SELECT p.id, p.store_id, p.section_id, p.category_id, p.title, p.slug, p.brand, p.unit, p.moq,
       p.status, p.published_at, p.sort_order, p.created_at, p.updated_at,
       v.id AS variant_id, v.sku, v.base_price, v.mrp, v.track_stock,
       COALESCE(a.available, 0)::int            AS available,
       COALESCE(a.stock_status, 'in_stock')::text AS stock_status
FROM catalog.products p
LEFT JOIN catalog.product_variants v
       ON v.product_id = p.id AND v.is_default AND v.deleted_at IS NULL
LEFT JOIN inventory.variant_availability a ON a.variant_id = v.id
WHERE p.store_id = @store_id AND p.deleted_at IS NULL
  AND (sqlc.narg('status')::text      IS NULL OR p.status     = sqlc.narg('status')::text)
  AND (sqlc.narg('section_id')::uuid  IS NULL OR p.section_id = sqlc.narg('section_id')::uuid)
  AND (sqlc.narg('q')::text           IS NULL OR p.title ILIKE '%' || sqlc.narg('q')::text || '%'
                                              OR p.brand ILIKE '%' || sqlc.narg('q')::text || '%'
                                              OR EXISTS (SELECT 1 FROM catalog.product_variants sv
                                                         WHERE sv.product_id = p.id AND sv.deleted_at IS NULL
                                                           AND sv.sku ILIKE '%' || sqlc.narg('q')::text || '%'))
ORDER BY CASE WHEN sqlc.arg('newest')::bool THEN 0 ELSE p.sort_order END,
         CASE WHEN sqlc.arg('newest')::bool THEN COALESCE(p.published_at, p.created_at) END DESC NULLS LAST,
         p.updated_at DESC, p.id
LIMIT @row_limit OFFSET @row_offset;

-- name: UpdateProduct :one
UPDATE catalog.products
SET section_id = $2, category_id = $3, title = $4, description = $5, brand = $6, hsn_code = $7,
    gst_rate = $8, unit = $9, moq = $10, lead_time_days = $11, sort_order = $12, updated_at = now()
WHERE id = $1 AND deleted_at IS NULL
RETURNING id, store_id, section_id, category_id, title, slug, description, brand, hsn_code, gst_rate, unit, moq,
          lead_time_days, status, published_at, sort_order, created_at, updated_at;

-- name: SetProductStatus :one
UPDATE catalog.products
SET status = $2,
    published_at = CASE WHEN $2 = 'active' AND published_at IS NULL THEN now() ELSE published_at END,
    updated_at = now()
WHERE id = $1 AND deleted_at IS NULL
RETURNING id, store_id, section_id, category_id, title, slug, description, brand, hsn_code, gst_rate, unit, moq,
          lead_time_days, status, published_at, sort_order, created_at, updated_at;

-- name: SoftDeleteProduct :exec
UPDATE catalog.products SET deleted_at = now(), status = CASE WHEN status = 'active' THEN 'archived' ELSE status END, updated_at = now()
WHERE id = $1 AND deleted_at IS NULL;

-- name: SoftDeleteVariantsOfProduct :exec
UPDATE catalog.product_variants SET deleted_at = now(), is_default = false, updated_at = now()
WHERE product_id = $1 AND deleted_at IS NULL;

-- name: CreateVariant :one
INSERT INTO catalog.product_variants (product_id, sku, options, mrp, base_price, is_default, is_active, track_stock)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;

-- name: ListVariants :many
SELECT * FROM catalog.product_variants
WHERE product_id = $1 AND deleted_at IS NULL
ORDER BY is_default DESC, created_at, id;

-- name: GetVariantForUpdate :one
SELECT * FROM catalog.product_variants
WHERE id = $1 AND product_id = $2 AND deleted_at IS NULL
FOR UPDATE;

-- name: GetVariant :one
SELECT * FROM catalog.product_variants
WHERE id = $1 AND product_id = $2 AND deleted_at IS NULL;

-- name: UpdateVariant :one
UPDATE catalog.product_variants
SET sku = $2, options = $3, mrp = $4, base_price = $5, is_active = $6, track_stock = $7, updated_at = now()
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- name: ClearDefaultVariant :exec
UPDATE catalog.product_variants SET is_default = false, updated_at = now()
WHERE product_id = $1 AND is_default AND deleted_at IS NULL;

-- name: SetDefaultVariant :exec
UPDATE catalog.product_variants SET is_default = true, updated_at = now()
WHERE id = $1 AND deleted_at IS NULL;

-- name: SoftDeleteVariant :exec
UPDATE catalog.product_variants SET deleted_at = now(), updated_at = now()
WHERE id = $1 AND deleted_at IS NULL;

-- name: CountActiveVariants :one
SELECT count(*)::int FROM catalog.product_variants
WHERE product_id = $1 AND deleted_at IS NULL AND is_active;

-- name: ListTiersForVariants :many
SELECT * FROM catalog.product_price_tiers
WHERE variant_id = ANY(@variant_ids::uuid[])
ORDER BY variant_id, min_qty;

-- name: DeleteTiers :exec
DELETE FROM catalog.product_price_tiers WHERE variant_id = $1;

-- name: InsertTier :exec
INSERT INTO catalog.product_price_tiers (variant_id, min_qty, price) VALUES ($1, $2, $3);

-- name: ListAttributes :many
SELECT * FROM catalog.product_attributes WHERE product_id = $1 ORDER BY sort_order, attr_key;

-- name: DeleteAttributes :exec
DELETE FROM catalog.product_attributes WHERE product_id = $1;

-- name: InsertAttribute :exec
INSERT INTO catalog.product_attributes (product_id, attr_key, attr_value, sort_order) VALUES ($1, $2, $3, $4);

-- name: ListAvailability :many
-- Seller-only: the exact available count, not just the buyer-facing status.
SELECT variant_id, track_stock, available, stock_status
FROM inventory.variant_availability
WHERE variant_id = ANY(@variant_ids::uuid[]);

-- name: VariantHasStock :one
SELECT EXISTS (
    SELECT 1 FROM inventory.stock_levels WHERE variant_id = $1 AND (on_hand > 0 OR reserved > 0)
);

-- name: ProductHasStock :one
SELECT EXISTS (
    SELECT 1 FROM inventory.stock_levels l
    JOIN catalog.product_variants v ON v.id = l.variant_id
    WHERE v.product_id = $1 AND (l.on_hand > 0 OR l.reserved > 0)
);
