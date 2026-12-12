DROP VIEW IF EXISTS inventory.variant_availability;
DROP TRIGGER IF EXISTS stock_movements_append_only ON inventory.stock_movements;
DROP FUNCTION IF EXISTS inventory.forbid_ledger_change();
DROP TABLE IF EXISTS inventory.stock_movements;
DROP TABLE IF EXISTS inventory.stock_receipt_items;
DROP TABLE IF EXISTS inventory.stock_receipts;
DROP TABLE IF EXISTS inventory.stock_levels;
DROP TABLE IF EXISTS inventory.warehouses;
