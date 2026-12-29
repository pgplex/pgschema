ALTER TABLE country ADD COLUMN state status;

UPDATE country SET state = 'old' WHERE code = 'AU';

UPDATE country SET state = 'new' WHERE code = 'NZ';

ALTER TABLE country ADD CONSTRAINT country_state_not_null NOT NULL state NOT VALID;

ALTER TABLE country VALIDATE CONSTRAINT country_state_not_null;
