CREATE TABLE country (
    id integer PRIMARY KEY,
    code text UNIQUE NOT NULL
);
CREATE TABLE city (
    id integer PRIMARY KEY,
    country_code text REFERENCES country(code)
);

INSERT INTO country VALUES (1, 'A'), (2, 'B'), (3, 'X');
INSERT INTO city VALUES (1, 'X');
