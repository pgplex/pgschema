CREATE TABLE country (
    id integer PRIMARY KEY,
    code text NOT NULL UNIQUE
);

CREATE TABLE city (
    id integer PRIMARY KEY,
    country_id integer NOT NULL REFERENCES country(id),
    name text NOT NULL UNIQUE
);

-- Both rows come back under a new key with their unique value, so the old row
-- of each table is deleted before the inserts: the city first, since it
-- references the country.
INSERT INTO country (id, code) VALUES (1, 'IL'), (20, 'US');
INSERT INTO city (id, country_id, name) VALUES (1, 1, 'Haifa'), (50, 20, 'Austin');
