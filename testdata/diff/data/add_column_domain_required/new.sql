CREATE DOMAIN status AS text DEFAULT 'new' NOT NULL;

-- The domain rejects NULL, so the column can only be added to a table with
-- rows because the default of the domain fills it.
CREATE TABLE country (
    code text PRIMARY KEY,
    name text,
    state status NOT NULL
);

INSERT INTO country (code, name, state) VALUES
    ('AU', 'Australia', 'old'),
    ('NZ', 'New Zealand', 'new');
