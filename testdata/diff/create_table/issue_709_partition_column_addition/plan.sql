ALTER TABLE events DETACH PARTITION events_2026_03;

ALTER TABLE events ADD COLUMN payload text;

ALTER TABLE archive ADD CONSTRAINT archive_payload_not_null NOT NULL payload NOT VALID;

ALTER TABLE archive VALIDATE CONSTRAINT archive_payload_not_null;

ALTER TABLE ONLY archive ALTER COLUMN payload SET DEFAULT 'archive';

COMMENT ON COLUMN archive_early.payload IS 'Archived event payload';

ALTER TABLE ONLY archive_early ALTER COLUMN payload SET DEFAULT 'archive';

ALTER TABLE events_2026_03 ADD COLUMN payload text;

ALTER TABLE events ATTACH PARTITION events_2026_03 FOR VALUES FROM ('2026-03-01') TO ('2026-04-01');

CREATE OR REPLACE VIEW archived_payloads AS
 SELECT payload
   FROM archive_early;
