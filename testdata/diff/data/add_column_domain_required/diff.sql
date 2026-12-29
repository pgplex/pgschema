ALTER TABLE country ADD COLUMN state status;

UPDATE country SET state = 'old' WHERE code = 'AU';

UPDATE country SET state = 'new' WHERE code = 'NZ';

ALTER TABLE country ALTER COLUMN state SET NOT NULL;
