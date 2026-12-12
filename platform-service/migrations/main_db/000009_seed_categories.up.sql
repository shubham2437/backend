-- 000009_seed_categories.up.sql — a starter top-level category list.
--
-- catalog.categories is a global tree shared by every store, and a product
-- cannot be created without a category. There is no admin API for categories
-- yet, so seed a starter set; add more (or children) with later migrations.
INSERT INTO catalog.categories (name, slug, path, depth, sort_order) VALUES
    ('Groceries & Staples',      'groceries-staples',  '/', 0, 10),
    ('Beverages',                'beverages',          '/', 0, 20),
    ('Snacks & Confectionery',   'snacks-confectionery','/', 0, 30),
    ('Personal Care',            'personal-care',      '/', 0, 40),
    ('Household & Cleaning',     'household-cleaning', '/', 0, 50),
    ('Stationery & Office',      'stationery-office',  '/', 0, 60),
    ('Hardware & Tools',         'hardware-tools',     '/', 0, 70),
    ('Electrical & Lighting',    'electrical-lighting','/', 0, 80),
    ('Electronics & Accessories','electronics',        '/', 0, 90),
    ('Apparel & Textiles',       'apparel-textiles',   '/', 0, 100),
    ('Pharma & Wellness',        'pharma-wellness',    '/', 0, 110),
    ('Other',                    'other',              '/', 0, 999);
-- path is '/<id>/' for the node itself; set it from the generated ids.
UPDATE catalog.categories SET path = '/' || id::text || '/' WHERE path = '/';
