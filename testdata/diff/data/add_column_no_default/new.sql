CREATE TABLE country (
    code text PRIMARY KEY,
    name text NOT NULL,
    region text
);

-- A new column without a default is NULL in every row of the database, so AU
-- needs no statement.
INSERT INTO country (code, name, region) VALUES
    ('AU', 'Australia', NULL),
    ('FR', 'France', NULL),
    ('NZ', 'New Zealand', 'Oceania');
