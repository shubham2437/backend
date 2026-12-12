-- 000006_catalog.up.sql — categories, products, variants, pricing, media.
-- Products belong to a store. There is no moderation queue: the store is
-- private, so the seller publishes directly (draft -> active).

CREATE TABLE catalog.categories (            -- global tree, shared by all stores
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    parent_id   UUID        REFERENCES catalog.categories(id) ON DELETE RESTRICT,
    name        TEXT        NOT NULL CHECK (char_length(name) BETWEEN 2 AND 100),
    slug        TEXT        NOT NULL CHECK (slug ~ '^[a-z0-9]+(-[a-z0-9]+)*$'),
    path        TEXT        NOT NULL,        -- '/<id>/<id>/', maintained by the service
    depth       SMALLINT    NOT NULL DEFAULT 0 CHECK (depth BETWEEN 0 AND 5),
    is_active   BOOLEAN     NOT NULL DEFAULT true,
    sort_order  INT         NOT NULL DEFAULT 0,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at  TIMESTAMPTZ
);
CREATE UNIQUE INDEX categories_slug_unique_idx ON catalog.categories (parent_id, slug) NULLS NOT DISTINCT WHERE deleted_at IS NULL;
CREATE INDEX categories_path_idx ON catalog.categories (path text_pattern_ops);

CREATE TABLE catalog.products (
    id              UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    store_id        UUID        NOT NULL REFERENCES store.stores(id) ON DELETE RESTRICT,
    section_id      UUID        REFERENCES store.sections(id) ON DELETE SET NULL,
    category_id     UUID        NOT NULL REFERENCES catalog.categories(id) ON DELETE RESTRICT,
    title           TEXT        NOT NULL CHECK (char_length(title) BETWEEN 3 AND 150),
    slug            TEXT        NOT NULL,
    description     TEXT        CHECK (description IS NULL OR char_length(description) <= 5000),
    brand           TEXT        CHECK (brand IS NULL OR char_length(brand) <= 100),
    hsn_code        TEXT        CHECK (hsn_code IS NULL OR hsn_code ~ '^[0-9]{4,8}$'),
    gst_rate        NUMERIC(4,2) CHECK (gst_rate IS NULL OR gst_rate IN (0, 0.25, 3, 5, 12, 18, 28)),
    unit            TEXT        NOT NULL DEFAULT 'piece'
                                CHECK (unit IN ('piece','kg','g','litre','ml','metre','box','carton','dozen','pack')),
    moq             INT         NOT NULL DEFAULT 1 CHECK (moq >= 1),
    lead_time_days  SMALLINT    CHECK (lead_time_days IS NULL OR lead_time_days BETWEEN 0 AND 365),
    status          TEXT        NOT NULL DEFAULT 'draft'
                                CHECK (status IN ('draft','active','paused','archived')),
    published_at    TIMESTAMPTZ,
    sort_order      INT         NOT NULL DEFAULT 0,
    search_text     TSVECTOR GENERATED ALWAYS AS (
                        to_tsvector('simple', coalesce(title,'') || ' ' || coalesce(brand,'') || ' ' || coalesce(description,''))
                    ) STORED,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at      TIMESTAMPTZ,

    CHECK (status <> 'active' OR published_at IS NOT NULL)
);
CREATE UNIQUE INDEX products_slug_unique_idx ON catalog.products (store_id, slug) WHERE deleted_at IS NULL;
-- the buyer's storefront read: active products of one store
CREATE INDEX products_store_active_idx ON catalog.products (store_id, section_id, sort_order)
    WHERE status = 'active' AND deleted_at IS NULL;
-- the seller's own list, all statuses
CREATE INDEX products_store_all_idx ON catalog.products (store_id, status, updated_at DESC) WHERE deleted_at IS NULL;
CREATE INDEX products_search_idx    ON catalog.products USING GIN (search_text);

-- variants: the sellable SKU. Every product has exactly one default variant,
-- so price and stock logic never branches on "has variants".
CREATE TABLE catalog.product_variants (
    id           UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    product_id   UUID        NOT NULL REFERENCES catalog.products(id) ON DELETE CASCADE,
    sku          TEXT        NOT NULL CHECK (char_length(sku) BETWEEN 1 AND 64),
    options      JSONB       NOT NULL DEFAULT '{}'::jsonb,     -- {"size":"1HP","color":"blue"}
    mrp          NUMERIC(12,2) CHECK (mrp IS NULL OR mrp >= 0),
    base_price   NUMERIC(12,2) NOT NULL CHECK (base_price >= 0), -- per `unit`, ex-GST
    is_default   BOOLEAN     NOT NULL DEFAULT false,
    is_active    BOOLEAN     NOT NULL DEFAULT true,
    track_stock  BOOLEAN     NOT NULL DEFAULT true,    -- false = make-to-order, always orderable
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at   TIMESTAMPTZ,

    CHECK (mrp IS NULL OR base_price <= mrp)
);
CREATE UNIQUE INDEX variants_sku_unique_idx  ON catalog.product_variants (product_id, sku) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX variants_one_default_idx ON catalog.product_variants (product_id) WHERE is_default AND deleted_at IS NULL;

-- bulk price tiers per variant: 1-49 @100, 50-199 @92, 200+ @85
CREATE TABLE catalog.product_price_tiers (
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    variant_id  UUID        NOT NULL REFERENCES catalog.product_variants(id) ON DELETE CASCADE,
    min_qty     INT         NOT NULL CHECK (min_qty >= 1),
    price       NUMERIC(12,2) NOT NULL CHECK (price >= 0),
    UNIQUE (variant_id, min_qty)
);

-- Special price for one connected buyer. Overrides base_price and tiers.
-- Applies only while the connection is active; no cleanup needed on disconnect.
CREATE TABLE catalog.iam_binding_prices (
    binding_id    UUID        NOT NULL REFERENCES network.iam_binding(id) ON DELETE CASCADE,
    variant_id    UUID        NOT NULL REFERENCES catalog.product_variants(id) ON DELETE CASCADE,
    price         NUMERIC(12,2) NOT NULL CHECK (price >= 0),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (binding_id, variant_id)
);

CREATE TABLE catalog.product_media (
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    product_id  UUID        NOT NULL REFERENCES catalog.products(id) ON DELETE CASCADE,
    media_type  TEXT        NOT NULL CHECK (media_type IN ('image','video','pdf')),
    file_key    TEXT        NOT NULL,   -- PRIVATE bucket; serve only via short-lived signed URLs after the access check
    sort_order  SMALLINT    NOT NULL DEFAULT 0,
    is_cover    BOOLEAN     NOT NULL DEFAULT false,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at  TIMESTAMPTZ
);
CREATE UNIQUE INDEX product_media_one_cover_idx ON catalog.product_media (product_id) WHERE is_cover AND deleted_at IS NULL;

CREATE TABLE catalog.product_attributes (
    -- spec table: Material=Steel, Power=5 HP
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    product_id  UUID        NOT NULL REFERENCES catalog.products(id) ON DELETE CASCADE,
    attr_key    TEXT        NOT NULL CHECK (char_length(attr_key) BETWEEN 1 AND 60),
    attr_value  TEXT        NOT NULL CHECK (char_length(attr_value) BETWEEN 1 AND 200),
    sort_order  SMALLINT    NOT NULL DEFAULT 0,
    UNIQUE (product_id, attr_key)
);
