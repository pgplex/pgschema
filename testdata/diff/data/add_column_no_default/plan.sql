ALTER TABLE country ADD COLUMN region text;

INSERT INTO country (code, name, region) VALUES ('FR', 'France', NULL);

UPDATE country SET region = 'Oceania' WHERE code = 'NZ';

DELETE FROM country WHERE code = 'XX';
