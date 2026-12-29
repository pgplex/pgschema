ALTER TABLE product ALTER COLUMN price TYPE numeric;

UPDATE product SET price = 20.00 WHERE sku = 'A1';

UPDATE product SET price = 5.00 WHERE sku = 'B2';

ALTER TABLE product ALTER COLUMN price TYPE numeric(10,2);
