-- name: CreateStore :one
INSERT INTO store.stores (business_id, name, slug, tagline, banner_key, min_order_value, accepts_orders)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: GetStoreByBusiness :one
SELECT * FROM store.stores
WHERE business_id = $1 AND deleted_at IS NULL;

-- name: GetStoreByBusinessForUpdate :one
SELECT * FROM store.stores
WHERE business_id = $1 AND deleted_at IS NULL
FOR UPDATE;

-- name: UpdateStore :one
UPDATE store.stores
SET name = $2, slug = $3, tagline = $4, banner_key = $5,
    min_order_value = $6, accepts_orders = $7, status = $8, updated_at = now()
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- name: CreateStoreSection :one
INSERT INTO store.sections (store_id, name, sort_order)
VALUES ($1, $2, $3)
RETURNING *;

-- name: ListStoreSections :many
SELECT * FROM store.sections
WHERE store_id = $1 AND deleted_at IS NULL
ORDER BY sort_order, lower(name), id;

-- name: GetStoreSectionForUpdate :one
SELECT * FROM store.sections
WHERE id = $1 AND store_id = $2 AND deleted_at IS NULL
FOR UPDATE;

-- name: GetStoreSection :one
SELECT * FROM store.sections
WHERE id = $1 AND store_id = $2 AND deleted_at IS NULL;

-- name: UpdateStoreSection :one
UPDATE store.sections SET name = $2, sort_order = $3
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- name: SoftDeleteStoreSection :exec
UPDATE store.sections SET deleted_at = now() WHERE id = $1 AND deleted_at IS NULL;

-- name: ClearProductsSection :exec
-- A deleted shelf is soft-deleted, so the ON DELETE SET NULL never fires:
-- detach its products explicitly.
UPDATE catalog.products SET section_id = NULL, updated_at = now() WHERE section_id = $1;
