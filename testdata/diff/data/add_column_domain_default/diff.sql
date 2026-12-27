CREATE DOMAIN region_name AS text
  DEFAULT 'Unknown';

ALTER TABLE country ADD COLUMN region region_name;

UPDATE country SET region = NULL WHERE code = 'AU';

UPDATE country SET region = 'Unknown' WHERE code = 'NZ';
