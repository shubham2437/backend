-- name: CreateBusiness :one
INSERT INTO business.businesses (owner_id, business_type, legal_name, display_name, gstin, pan, business_phone)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: GetBusinessByOwner :one
SELECT * FROM business.businesses
WHERE owner_id = $1 AND deleted_at IS NULL;

-- name: UpdateBusiness :one
-- Changing the GSTIN voids an earlier verification: the new number has not
-- been checked by anyone yet.
UPDATE business.businesses
SET legal_name          = $2,
    display_name        = $3,
    gstin               = $4,
    pan                 = $5,
    business_phone      = $6,
    verification_status = CASE WHEN gstin IS DISTINCT FROM $4::text THEN 'pending' ELSE verification_status END,
    verified_at         = CASE WHEN gstin IS DISTINCT FROM $4::text THEN NULL ELSE verified_at END,
    verified_by         = CASE WHEN gstin IS DISTINCT FROM $4::text THEN NULL ELSE verified_by END,
    rejection_reason    = CASE WHEN gstin IS DISTINCT FROM $4::text THEN NULL ELSE rejection_reason END,
    updated_at          = now()
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- name: CreatePrimaryBusinessAddress :one
INSERT INTO business.business_addresses (business_id, address_type, line1, line2, landmark, city, state, pincode, is_primary)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, true)
RETURNING *;

-- name: GetPrimaryBusinessAddress :one
SELECT * FROM business.business_addresses
WHERE business_id = $1 AND is_primary AND deleted_at IS NULL;

-- name: UpdatePrimaryBusinessAddress :one
UPDATE business.business_addresses
SET line1 = $2, line2 = $3, landmark = $4, city = $5, state = $6, pincode = $7,
    updated_at = now()
WHERE business_id = $1 AND is_primary AND deleted_at IS NULL
RETURNING *;
