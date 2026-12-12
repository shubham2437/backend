-- 000002_business.up.sql — business profile (wholesaler/retailer), addresses, KYC documents.
--
-- Runs as main_owner; schema `business` is created by the init script. A
-- business belongs to an auth.users row (cross-schema FK inside one database).

-- ---------------------------------------------------------------------------
-- businesses: the retailer/wholesaler entity a user owns.
-- ---------------------------------------------------------------------------
CREATE TABLE business.businesses (
    id                    UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id              UUID        NOT NULL REFERENCES auth.users(id) ON DELETE RESTRICT,
    business_type         TEXT        NOT NULL DEFAULT 'retailer'
                                      CHECK (business_type IN ('retailer', 'wholesaler', 'both')),
    legal_name            TEXT        NOT NULL CHECK (char_length(legal_name) BETWEEN 2 AND 200),
    display_name          TEXT        NOT NULL CHECK (char_length(display_name) BETWEEN 2 AND 100),
    gstin                 TEXT        CHECK (gstin IS NULL OR gstin ~ '^[0-9]{2}[A-Z]{5}[0-9]{4}[A-Z][1-9A-Z]Z[0-9A-Z]$'),
    pan                   TEXT        CHECK (pan IS NULL OR pan ~ '^[A-Z]{5}[0-9]{4}[A-Z]$'),
    business_email        CITEXT      CHECK (business_email IS NULL OR char_length(business_email) <= 254),
    business_phone        TEXT        CHECK (business_phone IS NULL OR business_phone ~ '^\+[1-9][0-9]{7,14}$'), -- E.164
    website               TEXT        CHECK (website IS NULL OR char_length(website) <= 255),
    description           TEXT        CHECK (description IS NULL OR char_length(description) <= 2000),
    logo_key              TEXT,                     -- storage key (S3/R2), not a public URL
    year_established      SMALLINT    CHECK (year_established IS NULL OR year_established BETWEEN 1800 AND 2100),
    verification_status   TEXT        NOT NULL DEFAULT 'pending'
                                      CHECK (verification_status IN ('pending', 'verified', 'rejected')),
    verified_at           TIMESTAMPTZ,
    verified_by           UUID        REFERENCES auth.users(id) ON DELETE SET NULL,     -- admin who verified
    rejection_reason      TEXT        CHECK (rejection_reason IS NULL OR char_length(rejection_reason) <= 500),
    status                TEXT        NOT NULL DEFAULT 'active'
                                      CHECK (status IN ('active', 'suspended', 'closed')),
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at            TIMESTAMPTZ,

    -- PAN is embedded in GSTIN (characters 3–12); they must match if both are given
    CHECK (gstin IS NULL OR pan IS NULL OR substring(gstin FROM 3 FOR 10) = pan),
    -- verified businesses must have verification details
    CHECK (verification_status <> 'verified' OR (verified_at IS NOT NULL AND verified_by IS NOT NULL)),
    -- rejected businesses must have a reason
    CHECK (verification_status <> 'rejected' OR rejection_reason IS NOT NULL)
);
CREATE INDEX businesses_owner_idx ON business.businesses (owner_id);
CREATE INDEX businesses_type_idx  ON business.businesses (business_type) WHERE status = 'active' AND deleted_at IS NULL;
-- gstin uniqueness must exclude soft-deleted businesses
CREATE UNIQUE INDEX businesses_gstin_unique_idx ON business.businesses (gstin) WHERE deleted_at IS NULL AND gstin IS NOT NULL;

-- ---------------------------------------------------------------------------
-- business_addresses: office/warehouse/shop/billing addresses for a business.
-- ---------------------------------------------------------------------------
CREATE TABLE business.business_addresses (
    id                    UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id           UUID        NOT NULL REFERENCES business.businesses(id) ON DELETE CASCADE,
    address_type          TEXT        NOT NULL DEFAULT 'office'
                                      CHECK (address_type IN ('office', 'warehouse', 'shop', 'billing')),
    line1                 TEXT        NOT NULL CHECK (char_length(line1) BETWEEN 3 AND 200),
    line2                 TEXT        CHECK (line2 IS NULL OR char_length(line2) <= 200),
    landmark              TEXT        CHECK (landmark IS NULL OR char_length(landmark) <= 100),
    city                  TEXT        NOT NULL CHECK (char_length(city) BETWEEN 2 AND 100),
    state                 TEXT        NOT NULL CHECK (char_length(state) BETWEEN 2 AND 100),
    pincode               TEXT        NOT NULL CHECK (pincode ~ '^[1-9][0-9]{5}$'),
    country_code          CHAR(2)     NOT NULL DEFAULT 'IN',
    latitude              NUMERIC(9,6) CHECK (latitude  IS NULL OR latitude  BETWEEN -90  AND 90),
    longitude             NUMERIC(9,6) CHECK (longitude IS NULL OR longitude BETWEEN -180 AND 180),
    is_primary            BOOLEAN     NOT NULL DEFAULT false,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at            TIMESTAMPTZ
);
CREATE INDEX business_addresses_business_idx ON business.business_addresses (business_id);
CREATE INDEX business_addresses_city_idx     ON business.business_addresses (city, pincode);
-- only one primary address per business
CREATE UNIQUE INDEX business_addresses_one_primary
    ON business.business_addresses (business_id) WHERE is_primary AND deleted_at IS NULL;

-- ---------------------------------------------------------------------------
-- business_documents: KYC documents uploaded for a business.
-- ---------------------------------------------------------------------------
CREATE TABLE business.business_documents (
    id                    UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id           UUID        NOT NULL REFERENCES business.businesses(id) ON DELETE CASCADE,
    doc_type              TEXT        NOT NULL
                                      CHECK (doc_type IN ('gst_certificate', 'pan_card', 'trade_license',
                                                          'shop_act', 'udyam', 'cancelled_cheque')),
    file_key              TEXT        NOT NULL,     -- private storage key; serve via signed URLs
    status                TEXT        NOT NULL DEFAULT 'pending'
                                      CHECK (status IN ('pending', 'approved', 'rejected')),
    reviewed_by           UUID        REFERENCES auth.users(id) ON DELETE SET NULL,
    reviewed_at           TIMESTAMPTZ,
    rejection_reason      TEXT        CHECK (rejection_reason IS NULL OR char_length(rejection_reason) <= 500),
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at            TIMESTAMPTZ,
    CHECK (status = 'pending' OR (reviewed_by IS NOT NULL AND reviewed_at IS NOT NULL)),
    CHECK (status <> 'rejected' OR rejection_reason IS NOT NULL)
);
CREATE INDEX business_documents_business_idx ON business.business_documents (business_id);
-- only one active (non-rejected) document per type; re-upload allowed after rejection
CREATE UNIQUE INDEX business_documents_one_active
    ON business.business_documents (business_id, doc_type) WHERE status <> 'rejected' AND deleted_at IS NULL;
-- One business per owner: a user picks a role once and cannot switch (the
-- app's sign-up rule), so enforce it here, not just in the UI.
CREATE UNIQUE INDEX businesses_one_per_owner_idx ON business.businesses (owner_id) WHERE deleted_at IS NULL;
