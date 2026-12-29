CREATE TABLE country (
    code text PRIMARY KEY,
    name text NOT NULL
);

INSERT INTO country (code, name) VALUES
    ('AU', 'Australia'),
    ('NZ', 'New Zealand'),
    ('XX', 'Neutral Zone');
