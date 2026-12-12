-- 000008_commerce.up.sql — orders, line items, status history, and the
-- inventory reservations that point at order lines.

CREATE SEQUENCE commerce.order_no_seq;

CREATE TABLE commerce.orders (
    id               UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    order_no         BIGINT      NOT NULL DEFAULT nextval('commerce.order_no_seq'),  -- human-friendly number
    store_id         UUID        NOT NULL REFERENCES store.stores(id) ON DELETE RESTRICT,
    seller_id        UUID        NOT NULL REFERENCES business.businesses(id) ON DELETE RESTRICT,
    buyer_id         UUID        NOT NULL REFERENCES business.businesses(id) ON DELETE RESTRICT,
    binding_id       UUID        NOT NULL REFERENCES network.iam_binding(id) ON DELETE RESTRICT,
    placed_by        UUID        REFERENCES auth.users(id) ON DELETE SET NULL,
    status           TEXT        NOT NULL DEFAULT 'placed'
                                 CHECK (status IN ('placed','accepted','rejected','packed','dispatched','delivered','cancelled')),
    subtotal         NUMERIC(14,2) NOT NULL CHECK (subtotal  >= 0),   -- ex-GST
    gst_total        NUMERIC(14,2) NOT NULL CHECK (gst_total >= 0),
    total            NUMERIC(14,2) NOT NULL CHECK (total     >= 0),
    delivery_address_id UUID     REFERENCES business.business_addresses(id) ON DELETE SET NULL, -- buyer's saved address
    delivery_address JSONB       NOT NULL,      -- snapshot of that address; buyer may edit or delete it later
    buyer_note       TEXT        CHECK (buyer_note  IS NULL OR char_length(buyer_note)  <= 1000),
    seller_note      TEXT        CHECK (seller_note IS NULL OR char_length(seller_note) <= 1000),
    cancel_reason    TEXT        CHECK (cancel_reason IS NULL OR char_length(cancel_reason) <= 300),
    placed_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),

    CHECK (seller_id <> buyer_id),
    CHECK (total = subtotal + gst_total),
    CHECK (status NOT IN ('rejected','cancelled') OR cancel_reason IS NOT NULL)
);
CREATE UNIQUE INDEX orders_no_idx      ON commerce.orders (order_no);
CREATE INDEX        orders_seller_idx  ON commerce.orders (seller_id, status, placed_at DESC);
CREATE INDEX        orders_buyer_idx   ON commerce.orders (buyer_id, placed_at DESC);
CREATE INDEX        orders_binding_idx ON commerce.orders (binding_id, placed_at DESC);

-- Line items are SNAPSHOTS: title/sku/price at the moment of ordering, so
-- editing or deleting a product never changes an old order.
CREATE TABLE commerce.order_items (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    order_id       UUID        NOT NULL REFERENCES commerce.orders(id) ON DELETE CASCADE,
    variant_id     UUID        REFERENCES catalog.product_variants(id) ON DELETE SET NULL,
    product_title  TEXT        NOT NULL,
    sku            TEXT        NOT NULL,
    options        JSONB       NOT NULL DEFAULT '{}'::jsonb,
    unit           TEXT        NOT NULL,
    quantity       INT         NOT NULL CHECK (quantity > 0),     -- INT to match stock_levels
    unit_price     NUMERIC(12,2) NOT NULL CHECK (unit_price >= 0),
    gst_rate       NUMERIC(4,2) NOT NULL DEFAULT 0 CHECK (gst_rate >= 0),
    line_subtotal  NUMERIC(14,2) NOT NULL CHECK (line_subtotal >= 0),

    CHECK (line_subtotal = quantity * unit_price)
);
CREATE INDEX order_items_order_idx ON commerce.order_items (order_id);

CREATE TABLE commerce.order_events (       -- status history
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    order_id    UUID        NOT NULL REFERENCES commerce.orders(id) ON DELETE CASCADE,
    from_status TEXT,
    to_status   TEXT        NOT NULL,
    actor_user  UUID        REFERENCES auth.users(id) ON DELETE SET NULL,
    note        TEXT        CHECK (note IS NULL OR char_length(note) <= 300),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX order_events_order_idx ON commerce.order_events (order_id, created_at);

-- Inventory reservations: one row per (order line, warehouse) the line was
-- filled from. A line can be split across warehouses when no single one has
-- enough.
--   placed             -> reserved   (stock_levels.reserved +)
--   rejected/cancelled -> released   (stock_levels.reserved -)
--   dispatched         -> consumed   (on_hand -, reserved -)
-- Invariant (checked by a reconcile job):
--   stock_levels.reserved = SUM(quantity) of 'reserved' rows for that level
CREATE TABLE inventory.reservations (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    order_id       UUID        NOT NULL REFERENCES commerce.orders(id)      ON DELETE RESTRICT,
    order_item_id  UUID        NOT NULL REFERENCES commerce.order_items(id) ON DELETE RESTRICT,
    variant_id     UUID        NOT NULL,
    warehouse_id   UUID        NOT NULL,
    quantity       INT         NOT NULL CHECK (quantity > 0),
    status         TEXT        NOT NULL DEFAULT 'reserved' CHECK (status IN ('reserved','released','consumed')),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    closed_at      TIMESTAMPTZ,
    FOREIGN KEY (variant_id, warehouse_id) REFERENCES inventory.stock_levels (variant_id, warehouse_id) ON DELETE RESTRICT,
    UNIQUE (order_item_id, warehouse_id),
    CHECK ((status = 'reserved') = (closed_at IS NULL))
);
CREATE INDEX reservations_order_idx  ON inventory.reservations (order_id);
CREATE INDEX reservations_active_idx ON inventory.reservations (variant_id, warehouse_id) WHERE status = 'reserved';
