DROP VIEW IF EXISTS prices RESTRICT;

INSERT INTO product (id, price) VALUES (3, 3.00);

UPDATE product SET price = 2.00 WHERE id = 1;

DELETE FROM product WHERE id = 2;

ALTER TABLE product ALTER COLUMN price TYPE numeric(3,2);

CREATE OR REPLACE VIEW prices AS
 SELECT price
   FROM product;
