CREATE TABLE product (id integer PRIMARY KEY, price numeric(10,2) NOT NULL);
INSERT INTO product VALUES (1, 20.00), (2, 30.00);
CREATE VIEW prices AS SELECT price FROM product;
