CREATE DOMAIN status AS text DEFAULT 'new' NOT NULL;

CREATE TABLE country (
    code text PRIMARY KEY,
    name text
);

INSERT INTO country (code, name) VALUES
    ('AU', 'Australia'),
    ('NZ', 'New Zealand');
