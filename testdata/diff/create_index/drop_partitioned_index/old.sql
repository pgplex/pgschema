CREATE TABLE z_event (
    id integer NOT NULL,
    kind integer NOT NULL
) PARTITION BY LIST (kind);

CREATE TABLE a_event_1 PARTITION OF z_event FOR VALUES IN (1);

CREATE INDEX z_event_id_idx ON z_event (id);
