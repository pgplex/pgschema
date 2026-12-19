CREATE TABLE IF NOT EXISTS events_new PARTITION OF events FOR VALUES FROM (10) TO (20) WITH (fillfactor='90');

CREATE UNLOGGED TABLE IF NOT EXISTS staging (
    payload text
) WITH (fillfactor='75', toast.autovacuum_enabled='false');

ALTER TABLE events_old RESET (fillfactor);

ALTER TABLE orders SET (autovacuum_vacuum_scale_factor='0.01', fillfactor='80', toast.autovacuum_enabled='true');

ALTER TABLE orders RESET (autovacuum_enabled);
