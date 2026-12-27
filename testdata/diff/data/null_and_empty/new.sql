CREATE TABLE country (
    code text PRIMARY KEY,
    name text NOT NULL,
    region text
);

INSERT INTO country (code, name, region) VALUES
    ('AU', 'Australia', NULL),
    ('CI', 'Côte d''Ivoire', ''),
    ('FR', 'France', ''),
    ('NZ', 'New Zealand', NULL);
