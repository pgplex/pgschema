CREATE DOMAIN region_name AS text DEFAULT 'Unknown';

CREATE TABLE country (
    code text PRIMARY KEY,
    name text NOT NULL,
    region region_name
);

-- The column has no default of its own, and the rows of the database get the
-- default of its domain, which only the schema files have: AU has to be
-- written to hold NULL.
INSERT INTO country (code, name, region) VALUES
    ('AU', 'Australia', NULL),
    ('NZ', 'New Zealand', 'Unknown');
