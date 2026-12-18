CREATE TABLE orders (id integer, note text) WITH (fillfactor=80, toast.autovacuum_enabled=true);
ALTER TABLE orders SET (autovacuum_vacuum_scale_factor=0.01);
CREATE TABLE unchanged (id integer) WITH (parallel_workers=2, fillfactor=85);
CREATE TABLE events (id integer) PARTITION BY RANGE (id);
CREATE TABLE events_old PARTITION OF events FOR VALUES FROM (0) TO (10);
CREATE TABLE events_new PARTITION OF events FOR VALUES FROM (10) TO (20) WITH (fillfactor=90);
CREATE UNLOGGED TABLE staging (payload text) WITH (fillfactor=75, toast.autovacuum_enabled=false);
