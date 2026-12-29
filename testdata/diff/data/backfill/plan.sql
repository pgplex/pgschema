UPDATE product SET name = 'Bucket' WHERE id = 1;

DELETE FROM product WHERE id = 2;

ALTER TABLE product ADD CONSTRAINT product_name_not_null NOT NULL name NOT VALID;

ALTER TABLE product VALIDATE CONSTRAINT product_name_not_null;
