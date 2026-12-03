ALTER TABLE events DETACH PARTITION events_2026_03;

CREATE SEQUENCE IF NOT EXISTS events_2026_01_ingest_id_seq AS integer;

ALTER TABLE events ADD COLUMN payload text;

ALTER TABLE events ADD COLUMN ingest_id integer;

ALTER TABLE archive ALTER COLUMN payload SET NOT NULL;

ALTER TABLE ONLY archive ALTER COLUMN payload SET DEFAULT 'archive';

COMMENT ON COLUMN archive_early.payload IS 'Archived event payload';

ALTER TABLE ONLY archive_early ALTER COLUMN payload SET DEFAULT 'archive';

ALTER TABLE ONLY events_2026_01 ALTER COLUMN ingest_id SET DEFAULT nextval('events_2026_01_ingest_id_seq'::regclass);

ALTER TABLE events_2026_03 ADD COLUMN payload text;

ALTER TABLE events_2026_03 ADD COLUMN ingest_id integer;

ALTER SEQUENCE events_2026_01_ingest_id_seq OWNED BY events_2026_01.ingest_id;

ALTER TABLE events ATTACH PARTITION events_2026_03 FOR VALUES FROM ('2026-03-01') TO ('2026-04-01');

CREATE OR REPLACE VIEW archived_payloads AS
 SELECT payload
   FROM archive_early;
