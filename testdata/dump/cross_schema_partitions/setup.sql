-- A partitioned table in "app" with one partition in its own schema and two
-- in "app_parts", the layout of hierarchies that keep partitions out of the
-- main schema. Every index family spans both schemas.
CREATE SCHEMA app;
CREATE SCHEMA app_parts;

CREATE TABLE app.events (
    id bigint NOT NULL,
    kind text NOT NULL,
    created_at timestamptz NOT NULL,
    CONSTRAINT events_pkey PRIMARY KEY (id),
    CONSTRAINT events_kind_id_key UNIQUE (kind, id)
) PARTITION BY RANGE (id);

CREATE INDEX events_created_at_idx ON app.events (created_at);

CREATE TABLE app.events_p0 PARTITION OF app.events FOR VALUES FROM (0) TO (100);
CREATE TABLE app_parts.events_p1 PARTITION OF app.events FOR VALUES FROM (100) TO (200);
CREATE TABLE app_parts.events_p2 PARTITION OF app.events FOR VALUES FROM (200) TO (300);

-- An index of the partition's own, not attached to any parent index.
CREATE INDEX events_p2_kind_idx ON app_parts.events_p2 (kind);
