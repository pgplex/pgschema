ALTER TABLE country ADD COLUMN active boolean DEFAULT true;

INSERT INTO country (code, name, active) VALUES ('FR', 'France', false);

UPDATE country SET active = NULL WHERE code = 'AU';

UPDATE country SET active = true WHERE code = 'NZ';

DELETE FROM country WHERE code = 'XX';
