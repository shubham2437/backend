-- 000007_inventory.up.sql — how much of each variant the seller has, and where.
-- Module internal/inventory owns these tables. catalog and commerce never
-- write them directly; they call inventory's service. Reservations point at
-- order lines, so they are created in 000008_commerce.
--
-- Quantities are whole numbers in the product's `unit` (INT). Sell loose
-- goods in a unit that keeps them whole: 'g' not 'kg', or 'pack'.

-- Where a seller keeps stock: godown, shop, cold store. Each one points at an
-- existing business.business_addresses row (address_type 'warehouse' or
-- 'shop'); the service checks the address belongs to the same business.
CREATE TABLE inventory.warehouses (
    id           UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id  UUID        NOT NULL REFERENCES business.businesses(id) ON DELETE RESTRICT,
    address_id   UUID        NOT NULL REFERENCES business.business_addresses(id) ON DELETE RESTRICT,
    name         TEXT        NOT NULL CHECK (char_length(name) BETWEEN 2 AND 100),
    code         TEXT        NOT NULL CHECK (code ~ '^[A-Z0-9-]{1,20}$'),       -- "GDN-1", shown on pick lists
    is_default   BOOLEAN     NOT NULL DEFAULT false,                             -- allocate orders here first
    is_active    BOOLEAN     NOT NULL DEFAULT true,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at   TIMESTAMPTZ
);
CREATE UNIQUE INDEX warehouses_code_unique_idx ON inventory.warehouses (business_id, code) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX warehouses_one_default_idx ON inventory.warehouses (business_id) WHERE is_default AND deleted_at IS NULL;

-- Current stock of one variant in one warehouse. The fast-read table; every
-- change also writes a stock_movements row in the same transaction.
--   available = on_hand - reserved   (computed, never stored)
CREATE TABLE inventory.stock_levels (
    variant_id     UUID        NOT NULL REFERENCES catalog.product_variants(id) ON DELETE RESTRICT,
    warehouse_id   UUID        NOT NULL REFERENCES inventory.warehouses(id)     ON DELETE RESTRICT,
    on_hand        INT         NOT NULL DEFAULT 0 CHECK (on_hand  >= 0),   -- physically in the warehouse
    reserved       INT         NOT NULL DEFAULT 0 CHECK (reserved >= 0),   -- promised to placed orders, not yet dispatched
    reorder_level  INT         CHECK (reorder_level IS NULL OR reorder_level >= 0), -- "low stock" threshold
    avg_cost       NUMERIC(12,2) CHECK (avg_cost IS NULL OR avg_cost >= 0),          -- weighted average purchase cost, seller-only
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (variant_id, warehouse_id),
    CHECK (reserved <= on_hand)
);
CREATE INDEX stock_levels_warehouse_idx ON inventory.stock_levels (warehouse_id);

-- Stock-in: goods received from a supplier or own production (a GRN).
-- draft -> posted (stock goes up, becomes read-only) | cancelled.
-- A mistake in a posted receipt is fixed with an adjustment, not an edit.
CREATE TABLE inventory.stock_receipts (
    id                  UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id         UUID        NOT NULL REFERENCES business.businesses(id) ON DELETE RESTRICT,
    warehouse_id        UUID        NOT NULL REFERENCES inventory.warehouses(id) ON DELETE RESTRICT,
    supplier_name       TEXT        CHECK (supplier_name IS NULL OR char_length(supplier_name) <= 200),
    supplier_invoice_no TEXT        CHECK (supplier_invoice_no IS NULL OR char_length(supplier_invoice_no) <= 50),
    received_on         DATE        NOT NULL DEFAULT current_date,
    note                TEXT        CHECK (note IS NULL OR char_length(note) <= 500),
    status              TEXT        NOT NULL DEFAULT 'draft' CHECK (status IN ('draft','posted','cancelled')),
    posted_at           TIMESTAMPTZ,
    created_by          UUID        REFERENCES auth.users(id) ON DELETE SET NULL,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK ((status = 'posted') = (posted_at IS NOT NULL))
);
CREATE INDEX stock_receipts_business_idx ON inventory.stock_receipts (business_id, received_on DESC);

CREATE TABLE inventory.stock_receipt_items (
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    receipt_id  UUID        NOT NULL REFERENCES inventory.stock_receipts(id) ON DELETE CASCADE,
    variant_id  UUID        NOT NULL REFERENCES catalog.product_variants(id) ON DELETE RESTRICT,
    quantity    INT         NOT NULL CHECK (quantity > 0),
    unit_cost   NUMERIC(12,2) CHECK (unit_cost IS NULL OR unit_cost >= 0),   -- purchase price, ex-GST
    UNIQUE (receipt_id, variant_id)
);

-- The ledger. Append-only: one row per change to on_hand or reserved, with the
-- balance after the change, so any number on screen can be explained line by
-- line ("why do I have 37?").
CREATE TABLE inventory.stock_movements (
    id              UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    variant_id      UUID        NOT NULL,
    warehouse_id    UUID        NOT NULL,
    kind            TEXT        NOT NULL CHECK (kind IN (
                        'opening',      -- first count when the seller starts using the app
                        'receipt',      -- stock-in posted              on_hand  +
                        'adjustment',   -- damaged, lost, found, recount on_hand  +/-
                        'reserve',      -- order placed                 reserved +
                        'release',      -- order rejected/cancelled     reserved -
                        'dispatch',     -- order dispatched             on_hand -, reserved -
                        'return'        -- goods came back              on_hand  +
                    )),
    qty_on_hand     INT         NOT NULL DEFAULT 0,      -- delta
    qty_reserved    INT         NOT NULL DEFAULT 0,      -- delta
    on_hand_after   INT         NOT NULL CHECK (on_hand_after  >= 0),
    reserved_after  INT         NOT NULL CHECK (reserved_after >= 0),
    reason          TEXT        CHECK (reason IN ('damaged','expired','lost','found','count_correction','other')),
    unit_cost       NUMERIC(12,2) CHECK (unit_cost IS NULL OR unit_cost >= 0),
    ref_type        TEXT        CHECK (ref_type IN ('receipt','order','manual')),
    ref_id          UUID,
    note            TEXT        CHECK (note IS NULL OR char_length(note) <= 300),
    created_by      UUID        REFERENCES auth.users(id) ON DELETE SET NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),

    FOREIGN KEY (variant_id, warehouse_id) REFERENCES inventory.stock_levels (variant_id, warehouse_id) ON DELETE RESTRICT,
    CHECK (qty_on_hand <> 0 OR qty_reserved <> 0),
    CHECK ((kind = 'adjustment') = (reason IS NOT NULL)),
    CHECK ((ref_type IS NULL) = (ref_id IS NULL)),
    -- the sign of each delta must match the kind
    CHECK (kind NOT IN ('opening','receipt','return') OR (qty_on_hand > 0 AND qty_reserved = 0)),
    CHECK (kind <> 'reserve'  OR (qty_reserved > 0 AND qty_on_hand = 0)),
    CHECK (kind <> 'release'  OR (qty_reserved < 0 AND qty_on_hand = 0)),
    CHECK (kind <> 'dispatch' OR (qty_on_hand < 0 AND qty_reserved = qty_on_hand)),
    CHECK (kind <> 'adjustment' OR qty_reserved = 0)
);
CREATE INDEX stock_movements_level_idx ON inventory.stock_movements (variant_id, warehouse_id, created_at DESC);
CREATE INDEX stock_movements_ref_idx   ON inventory.stock_movements (ref_type, ref_id) WHERE ref_id IS NOT NULL;

CREATE FUNCTION inventory.forbid_ledger_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'inventory.stock_movements is append-only; write a correcting movement instead';
END $$;
CREATE TRIGGER stock_movements_append_only
    BEFORE UPDATE OR DELETE ON inventory.stock_movements
    FOR EACH ROW EXECUTE FUNCTION inventory.forbid_ledger_change();

-- What a connected buyer is shown: a status, never exact counts.
-- Sums every active warehouse, because an order can be filled from several.
CREATE VIEW inventory.variant_availability AS
SELECT v.id AS variant_id,
       v.track_stock,
       COALESCE(SUM(l.on_hand - l.reserved), 0)::INT AS available,   -- seller-only
       CASE
           WHEN NOT v.track_stock                                       THEN 'in_stock'
           WHEN COALESCE(SUM(l.on_hand - l.reserved), 0) <= 0           THEN 'out_of_stock'
           WHEN COALESCE(SUM(l.on_hand - l.reserved), 0)
                <= COALESCE(SUM(l.reorder_level), 0)                    THEN 'low_stock'
           ELSE 'in_stock'
       END AS stock_status
FROM   catalog.product_variants v
LEFT   JOIN (SELECT l.*
             FROM   inventory.stock_levels l
             JOIN   inventory.warehouses  w ON w.id = l.warehouse_id
             WHERE  w.is_active AND w.deleted_at IS NULL) l ON l.variant_id = v.id
WHERE  v.deleted_at IS NULL
GROUP  BY v.id, v.track_stock;
