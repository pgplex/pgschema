CREATE TABLE product (id integer PRIMARY KEY, price numeric(3,2) NOT NULL);
INSERT INTO product VALUES (1, 2.00), (3, 3.00);
CREATE VIEW prices AS SELECT price FROM product;
