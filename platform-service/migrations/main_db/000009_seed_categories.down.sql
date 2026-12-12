DELETE FROM catalog.categories
WHERE slug IN ('groceries-staples','beverages','snacks-confectionery','personal-care','household-cleaning',
               'stationery-office','hardware-tools','electrical-lighting','electronics','apparel-textiles',
               'pharma-wellness','other')
  AND parent_id IS NULL;
