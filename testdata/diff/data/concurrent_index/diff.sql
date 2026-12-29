CREATE INDEX IF NOT EXISTS country_name_idx ON country (name);

INSERT INTO country (code, name) VALUES ('FR', 'France');

UPDATE country SET name = 'State of Israel' WHERE code = 'IL';

DELETE FROM country WHERE code = 'XX';
