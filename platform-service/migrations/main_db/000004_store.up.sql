-- 000004_store.up.sql — a seller's private store and its sections.
--
-- The schemas used by migrations 004-008 (store, network, catalog, inventory,
-- commerce) are created by deploy/postgres/init/03_grants_main_db.sh.

CREATE TABLE store.stores (
    id              UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id     UUID        NOT NULL REFERENCES business.businesses(id) ON DELETE RESTRICT,
    name            TEXT        NOT NULL CHECK (char_length(name) BETWEEN 2 AND 100),
    slug            TEXT        NOT NULL CHECK (slug ~ '^[a-z0-9]+(-[a-z0-9]+)*$'),
    -- logo, phone, email, description, GSTIN come from business.businesses; not duplicated here
    tagline         TEXT        CHECK (tagline IS NULL OR char_length(tagline) <= 150),
    banner_key      TEXT,                     -- storage key, same as business.logo_key
    min_order_value NUMERIC(12,2) CHECK (min_order_value IS NULL OR min_order_value >= 0),
    accepts_orders  BOOLEAN     NOT NULL DEFAULT true,
    status          TEXT        NOT NULL DEFAULT 'draft'
                                CHECK (status IN ('draft','active','paused','closed')),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at      TIMESTAMPTZ
);
-- one live store per business
CREATE UNIQUE INDEX stores_one_per_business_idx ON store.stores (business_id) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX stores_slug_unique_idx      ON store.stores (slug)        WHERE deleted_at IS NULL;

-- Seller-defined shelves inside the store ("Pumps", "Spare parts").
-- Separate from the global catalog.categories tree.
CREATE TABLE store.sections (
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    store_id    UUID        NOT NULL REFERENCES store.stores(id) ON DELETE CASCADE,
    name        TEXT        NOT NULL CHECK (char_length(name) BETWEEN 1 AND 80),
    sort_order  SMALLINT    NOT NULL DEFAULT 0,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at  TIMESTAMPTZ
);
CREATE UNIQUE INDEX sections_name_unique_idx ON store.sections (store_id, lower(name)) WHERE deleted_at IS NULL;
