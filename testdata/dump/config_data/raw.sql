CREATE TABLE country (code text PRIMARY KEY, name text);
-- The child sorts before its parent by name.
CREATE TABLE city (id int PRIMARY KEY, country_code text REFERENCES country);
CREATE TABLE tax_rate (city_id int PRIMARY KEY REFERENCES city, rate int, updated_at timestamptz);
CREATE TABLE empty_table (id int PRIMARY KEY);
CREATE TABLE users (id int PRIMARY KEY, name text);

INSERT INTO country VALUES ('NZ', 'New Zealand'), ('CI', 'Côte d''Ivoire');
INSERT INTO city VALUES (10, 'NZ'), (2, 'CI');
INSERT INTO tax_rate VALUES (2, 18, '2020-01-01 UTC'), (10, NULL, NULL);
INSERT INTO users VALUES (1, 'unlisted user');
