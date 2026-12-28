CREATE TABLE country (
    id integer PRIMARY KEY,
    code text UNIQUE NOT NULL
);
CREATE TABLE city (
    id integer PRIMARY KEY,
    country_code text REFERENCES country(code)
);

-- Both the insert and the first update need another update to free a code.
-- Replacing X also needs the old city removed before its country.
INSERT INTO country VALUES (1, 'B'), (2, 'C'), (4, 'A'), (5, 'X');
INSERT INTO city VALUES (2, 'C');
