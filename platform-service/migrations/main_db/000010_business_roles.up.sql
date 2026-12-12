-- 000010_business_roles.up.sql — a business is a seller or a buyer (or both).
--
-- Replaces the wholesaler / retailer wording. Existing rows are converted:
--   wholesaler -> seller      retailer -> buyer      both -> both
ALTER TABLE business.businesses DROP CONSTRAINT businesses_business_type_check;

UPDATE business.businesses SET business_type = 'seller' WHERE business_type = 'wholesaler';
UPDATE business.businesses SET business_type = 'buyer'  WHERE business_type = 'retailer';

ALTER TABLE business.businesses
    ADD CONSTRAINT businesses_business_type_check CHECK (business_type IN ('buyer', 'seller', 'both')),
    ALTER COLUMN business_type SET DEFAULT 'buyer';
