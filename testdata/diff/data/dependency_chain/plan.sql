UPDATE country SET code = 'C' WHERE id = 2;

UPDATE country SET code = 'B' WHERE id = 1;

INSERT INTO country (id, code) VALUES (4, 'A');

DELETE FROM city WHERE id = 1;

DELETE FROM country WHERE id = 3;

INSERT INTO country (id, code) VALUES (5, 'X');

INSERT INTO city (id, country_code) VALUES (2, 'C');
