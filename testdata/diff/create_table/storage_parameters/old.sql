CREATE TABLE orders (id integer, note text)
    WITH (fillfactor=70, autovacuum_enabled=false, toast.autovacuum_enabled=false);
CREATE TABLE unchanged (id integer) WITH (fillfactor=85, parallel_workers=2);
CREATE TABLE events (id integer) PARTITION BY RANGE (id);
CREATE TABLE events_old PARTITION OF events FOR VALUES FROM (0) TO (10) WITH (fillfactor=75);
