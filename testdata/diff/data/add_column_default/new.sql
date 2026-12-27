CREATE TABLE country (
    code text PRIMARY KEY,
    name text NOT NULL,
    active boolean DEFAULT true
);

-- Adding the column gives every row of the database the default, so each row
-- that stays is written: AU must lose the default again, and NZ is written
-- with the value it already has by then.
INSERT INTO country (code, name, active) VALUES
    ('AU', 'Australia', NULL),
    ('FR', 'France', false),
    ('NZ', 'New Zealand', true);
