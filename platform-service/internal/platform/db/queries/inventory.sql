-- ---------------------------------------------------------------------
-- Warehouses
-- ---------------------------------------------------------------------

-- name: GetOwnedAddress :one
-- An address the caller may attach a warehouse to: theirs, live.
SELECT * FROM business.business_addresses
WHERE id = $1 AND business_id = $2 AND deleted_at IS NULL;

-- name: CreateWarehouseAddress :one
INSERT INTO business.business_addresses (business_id, address_type, line1, line2, landmark, city, state, pincode)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;

-- name: CreateWarehouse :one
INSERT INTO inventory.warehouses (business_id, address_id, name, code, is_default)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: CountWarehouses :one
SELECT count(*)::int FROM inventory.warehouses WHERE business_id = $1 AND deleted_at IS NULL;

-- name: ListWarehouses :many
SELECT w.id, w.business_id, w.address_id, w.name, w.code, w.is_default, w.is_active, w.created_at, w.updated_at,
       a.address_type, a.line1, a.line2, a.landmark, a.city, a.state, a.pincode
FROM inventory.warehouses w
JOIN business.business_addresses a ON a.id = w.address_id
WHERE w.business_id = $1 AND w.deleted_at IS NULL
ORDER BY w.is_default DESC, w.name, w.id;

-- name: GetWarehouse :one
SELECT w.id, w.business_id, w.address_id, w.name, w.code, w.is_default, w.is_active, w.created_at, w.updated_at,
       a.address_type, a.line1, a.line2, a.landmark, a.city, a.state, a.pincode
FROM inventory.warehouses w
JOIN business.business_addresses a ON a.id = w.address_id
WHERE w.id = $1 AND w.business_id = $2 AND w.deleted_at IS NULL;

-- name: GetWarehouseForUpdate :one
SELECT * FROM inventory.warehouses
WHERE id = $1 AND business_id = $2 AND deleted_at IS NULL
FOR UPDATE;

-- name: UpdateWarehouse :one
UPDATE inventory.warehouses
SET name = $2, code = $3, is_active = $4, updated_at = now()
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- name: ClearDefaultWarehouse :exec
UPDATE inventory.warehouses SET is_default = false, updated_at = now()
WHERE business_id = $1 AND is_default AND deleted_at IS NULL;

-- name: SetDefaultWarehouse :exec
UPDATE inventory.warehouses SET is_default = true, updated_at = now()
WHERE id = $1 AND deleted_at IS NULL;

-- name: SoftDeleteWarehouse :exec
UPDATE inventory.warehouses SET deleted_at = now(), is_default = false, is_active = false, updated_at = now()
WHERE id = $1 AND deleted_at IS NULL;

-- name: WarehouseHasStock :one
SELECT EXISTS (
    SELECT 1 FROM inventory.stock_levels WHERE warehouse_id = $1 AND (on_hand > 0 OR reserved > 0)
);

-- name: WarehouseHasDraftReceipts :one
SELECT EXISTS (
    SELECT 1 FROM inventory.stock_receipts WHERE warehouse_id = $1 AND status = 'draft'
);

-- ---------------------------------------------------------------------
-- Variants as the inventory module sees them (scoped to the caller)
-- ---------------------------------------------------------------------

-- name: GetOwnedVariant :one
-- A live variant of one of the caller's products. Every stock endpoint goes
-- through this, so a variant id from another seller is just "not found".
SELECT v.id AS variant_id, v.sku, v.track_stock, v.is_active, p.id AS product_id, p.title AS product_title, p.unit
FROM catalog.product_variants v
JOIN catalog.products p ON p.id = v.product_id AND p.deleted_at IS NULL
JOIN store.stores s     ON s.id = p.store_id     AND s.deleted_at IS NULL
WHERE v.id = $1 AND s.business_id = $2 AND v.deleted_at IS NULL;

-- name: CountOwnedVariants :one
SELECT count(*)::int
FROM catalog.product_variants v
JOIN catalog.products p ON p.id = v.product_id AND p.deleted_at IS NULL
JOIN store.stores s     ON s.id = p.store_id     AND s.deleted_at IS NULL
WHERE v.id = ANY(@variant_ids::uuid[]) AND s.business_id = @business_id AND v.deleted_at IS NULL;

-- ---------------------------------------------------------------------
-- Stock levels
-- ---------------------------------------------------------------------

-- name: CreateStockLevel :one
-- Opening stock: fails with a unique violation if the level already exists.
INSERT INTO inventory.stock_levels (variant_id, warehouse_id, on_hand, reorder_level)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: GetStockLevelForUpdate :one
SELECT * FROM inventory.stock_levels
WHERE variant_id = $1 AND warehouse_id = $2
FOR UPDATE;

-- name: AdjustStockOnHand :one
-- The guarded write: a decrease may not dig into stock already promised to
-- orders (on_hand - reserved must stay >= 0). No row back = guard failed.
UPDATE inventory.stock_levels
SET on_hand = on_hand + $3::int, updated_at = now()
WHERE variant_id = $1 AND warehouse_id = $2
  AND on_hand + $3::int - reserved >= 0
RETURNING *;

-- name: UpsertReceivedStock :one
-- Stock-in: create the level if this variant was never in this warehouse,
-- else add to it. avg_cost is the weighted average of what was on hand and
-- what just arrived; an item without a unit cost ($4 NULL) leaves it alone.
INSERT INTO inventory.stock_levels (variant_id, warehouse_id, on_hand, avg_cost)
VALUES ($1, $2, $3, $4)
ON CONFLICT (variant_id, warehouse_id) DO UPDATE
SET on_hand = inventory.stock_levels.on_hand + EXCLUDED.on_hand,
    avg_cost = CASE
        WHEN EXCLUDED.avg_cost IS NULL                                              THEN inventory.stock_levels.avg_cost
        WHEN inventory.stock_levels.avg_cost IS NULL OR inventory.stock_levels.on_hand = 0 THEN EXCLUDED.avg_cost
        ELSE round((inventory.stock_levels.on_hand * inventory.stock_levels.avg_cost + EXCLUDED.on_hand * EXCLUDED.avg_cost)
                   / (inventory.stock_levels.on_hand + EXCLUDED.on_hand), 2)
    END,
    updated_at = now()
RETURNING *;

-- name: SetReorderLevel :one
UPDATE inventory.stock_levels SET reorder_level = $3, updated_at = now()
WHERE variant_id = $1 AND warehouse_id = $2
RETURNING *;

-- name: GetStockRow :one
SELECT l.variant_id, l.warehouse_id, l.on_hand, l.reserved, (l.on_hand - l.reserved)::int AS available,
       l.reorder_level, l.avg_cost, l.updated_at,
       v.sku, v.track_stock, p.id AS product_id, p.title AS product_title, p.unit,
       w.name AS warehouse_name, w.code AS warehouse_code
FROM inventory.stock_levels l
JOIN catalog.product_variants v ON v.id = l.variant_id AND v.deleted_at IS NULL
JOIN catalog.products p         ON p.id = v.product_id  AND p.deleted_at IS NULL
JOIN store.stores s             ON s.id = p.store_id
JOIN inventory.warehouses w     ON w.id = l.warehouse_id AND w.deleted_at IS NULL
WHERE l.variant_id = $1 AND l.warehouse_id = $2 AND s.business_id = $3;

-- name: ListStock :many
SELECT l.variant_id, l.warehouse_id, l.on_hand, l.reserved, (l.on_hand - l.reserved)::int AS available,
       l.reorder_level, l.avg_cost, l.updated_at,
       v.sku, v.track_stock, p.id AS product_id, p.title AS product_title, p.unit,
       w.name AS warehouse_name, w.code AS warehouse_code
FROM inventory.stock_levels l
JOIN catalog.product_variants v ON v.id = l.variant_id AND v.deleted_at IS NULL
JOIN catalog.products p         ON p.id = v.product_id  AND p.deleted_at IS NULL
JOIN store.stores s             ON s.id = p.store_id
JOIN inventory.warehouses w     ON w.id = l.warehouse_id AND w.deleted_at IS NULL
WHERE s.business_id = @business_id
  AND (sqlc.narg('warehouse_id')::uuid IS NULL OR l.warehouse_id = sqlc.narg('warehouse_id')::uuid)
  AND (sqlc.narg('variant_id')::uuid   IS NULL OR l.variant_id   = sqlc.narg('variant_id')::uuid)
  AND (sqlc.narg('q')::text IS NULL OR p.title ILIKE '%' || sqlc.narg('q')::text || '%'
                                    OR v.sku   ILIKE '%' || sqlc.narg('q')::text || '%')
  AND (NOT @low_only::bool OR (l.reorder_level IS NOT NULL AND l.on_hand - l.reserved <= l.reorder_level))
ORDER BY p.title, v.sku, w.name, l.variant_id, l.warehouse_id
LIMIT @row_limit OFFSET @row_offset;

-- name: StockValuation :many
SELECT w.id AS warehouse_id, w.name AS warehouse_name, w.code AS warehouse_code,
       COALESCE(SUM(l.on_hand), 0)::bigint                               AS units,
       COALESCE(SUM(l.on_hand * l.avg_cost), 0)::numeric                 AS value,
       COUNT(*) FILTER (WHERE l.avg_cost IS NULL AND l.on_hand > 0)::int AS uncosted_lines
FROM inventory.warehouses w
LEFT JOIN inventory.stock_levels l ON l.warehouse_id = w.id
WHERE w.business_id = $1 AND w.deleted_at IS NULL
GROUP BY w.id, w.name, w.code
ORDER BY w.name, w.id;

-- ---------------------------------------------------------------------
-- Ledger
-- ---------------------------------------------------------------------

-- name: InsertStockMovement :one
INSERT INTO inventory.stock_movements
    (variant_id, warehouse_id, kind, qty_on_hand, qty_reserved, on_hand_after, reserved_after,
     reason, unit_cost, ref_type, ref_id, note, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
RETURNING *;

-- name: ListStockMovements :many
SELECT m.id, m.variant_id, m.warehouse_id, m.kind, m.qty_on_hand, m.qty_reserved, m.on_hand_after, m.reserved_after,
       m.reason, m.unit_cost, m.ref_type, m.ref_id, m.note, m.created_by, m.created_at,
       v.sku, p.title AS product_title, w.name AS warehouse_name
FROM inventory.stock_movements m
JOIN catalog.product_variants v ON v.id = m.variant_id
JOIN catalog.products p         ON p.id = v.product_id
JOIN store.stores s             ON s.id = p.store_id
JOIN inventory.warehouses w     ON w.id = m.warehouse_id
WHERE s.business_id = @business_id
  AND (sqlc.narg('variant_id')::uuid   IS NULL OR m.variant_id   = sqlc.narg('variant_id')::uuid)
  AND (sqlc.narg('warehouse_id')::uuid IS NULL OR m.warehouse_id = sqlc.narg('warehouse_id')::uuid)
  AND (sqlc.narg('kind')::text         IS NULL OR m.kind         = sqlc.narg('kind')::text)
ORDER BY m.created_at DESC, m.id DESC
LIMIT @row_limit OFFSET @row_offset;

-- ---------------------------------------------------------------------
-- Receipts (stock-in)
-- ---------------------------------------------------------------------

-- name: CreateReceipt :one
INSERT INTO inventory.stock_receipts (business_id, warehouse_id, supplier_name, supplier_invoice_no, received_on, note, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: GetReceipt :one
SELECT * FROM inventory.stock_receipts WHERE id = $1 AND business_id = $2;

-- name: GetReceiptForUpdate :one
SELECT * FROM inventory.stock_receipts WHERE id = $1 AND business_id = $2 FOR UPDATE;

-- name: ListReceipts :many
SELECT r.*, (SELECT count(*)::int FROM inventory.stock_receipt_items i WHERE i.receipt_id = r.id) AS item_count
FROM inventory.stock_receipts r
WHERE r.business_id = @business_id
  AND (sqlc.narg('status')::text       IS NULL OR r.status       = sqlc.narg('status')::text)
  AND (sqlc.narg('warehouse_id')::uuid IS NULL OR r.warehouse_id = sqlc.narg('warehouse_id')::uuid)
ORDER BY r.received_on DESC, r.created_at DESC, r.id DESC
LIMIT @row_limit OFFSET @row_offset;

-- name: UpdateReceipt :one
UPDATE inventory.stock_receipts
SET warehouse_id = $2, supplier_name = $3, supplier_invoice_no = $4, received_on = $5, note = $6, updated_at = now()
WHERE id = $1 AND status = 'draft'
RETURNING *;

-- name: SetReceiptStatus :one
UPDATE inventory.stock_receipts
SET status = $2,
    posted_at = CASE WHEN $2 = 'posted' THEN now() ELSE posted_at END,
    updated_at = now()
WHERE id = $1 AND status = 'draft'
RETURNING *;

-- name: InsertReceiptItem :one
INSERT INTO inventory.stock_receipt_items (receipt_id, variant_id, quantity, unit_cost)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: DeleteReceiptItems :exec
DELETE FROM inventory.stock_receipt_items WHERE receipt_id = $1;

-- name: ListReceiptItems :many
SELECT i.id, i.receipt_id, i.variant_id, i.quantity, i.unit_cost, v.sku, p.title AS product_title, p.unit
FROM inventory.stock_receipt_items i
JOIN catalog.product_variants v ON v.id = i.variant_id
JOIN catalog.products p         ON p.id = v.product_id
WHERE i.receipt_id = $1
ORDER BY i.variant_id;
