CREATE TABLE country (
    code text PRIMARY KEY,
    name text NOT NULL
);

-- An index on a table that exists is created concurrently, outside a
-- transaction. The row changes follow in the last group of the plan.
CREATE INDEX country_name_idx ON country (name);

INSERT INTO country (code, name) VALUES
    ('FR', 'France'),
    ('IL', 'State of Israel'),
    ('US', 'United States');
