ALTER TYPE feature_status ADD VALUE 'deprecated' AFTER 'inactive';

INSERT INTO feature (code, status) VALUES ('legacy_api', 'deprecated');

UPDATE feature SET status = 'deprecated' WHERE code = 'export';
