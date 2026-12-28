DELETE FROM city WHERE id = 5;

DELETE FROM country WHERE id = 2;

INSERT INTO country (id, code) VALUES (20, 'US');

INSERT INTO city (id, country_id, name) VALUES (50, 20, 'Austin');
