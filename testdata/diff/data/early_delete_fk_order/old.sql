CREATE TABLE country (
    id integer PRIMARY KEY,
    code text NOT NULL UNIQUE
);

CREATE TABLE city (
    id integer PRIMARY KEY,
    country_id integer NOT NULL REFERENCES country(id),
    name text NOT NULL UNIQUE
);

INSERT INTO country (id, code) VALUES (1, 'IL'), (2, 'US');
INSERT INTO city (id, country_id, name) VALUES (1, 1, 'Haifa'), (5, 2, 'Austin');
