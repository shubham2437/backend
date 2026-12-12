ALTER TABLE business.businesses DROP CONSTRAINT businesses_business_type_check;

UPDATE business.businesses SET business_type = 'wholesaler' WHERE business_type = 'seller';
UPDATE business.businesses SET business_type = 'retailer'  WHERE business_type = 'buyer';

ALTER TABLE business.businesses
    ADD CONSTRAINT businesses_business_type_check CHECK (business_type IN ('retailer', 'wholesaler', 'both')),
    ALTER COLUMN business_type SET DEFAULT 'retailer';
