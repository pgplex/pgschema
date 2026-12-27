CREATE TABLE product (
    sku text PRIMARY KEY,
    name text NOT NULL,
    price numeric(10,2) NOT NULL
);

-- The values are the ones the database has. A column whose type the plan
-- changes is written for every row all the same.
INSERT INTO product (sku, name, price) VALUES
    ('A1', 'Anvil', 20),
    ('B2', 'Bucket', 5);
