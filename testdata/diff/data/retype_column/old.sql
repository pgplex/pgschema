CREATE TABLE product (
    sku text PRIMARY KEY,
    name text NOT NULL,
    price numeric(10,0) NOT NULL
);

INSERT INTO product (sku, name, price) VALUES
    ('A1', 'Anvil', 20),
    ('B2', 'Bucket', 5);
