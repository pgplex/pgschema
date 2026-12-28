INSERT INTO country (code, name) VALUES ('FR', 'France');

UPDATE country SET name = 'State of Israel' WHERE code = 'IL';

UPDATE plan_tier SET internal_note = 'new note' WHERE id = 'free';

DELETE FROM country WHERE code = 'XX';
