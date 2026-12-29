CREATE TABLE IF NOT EXISTS events (
    region integer NOT NULL,
    created_at timestamptz NOT NULL
) PARTITION BY RANGE (region, date_trunc('day'::text, (created_at AT TIME ZONE 'UTC'::text)));

CREATE TABLE IF NOT EXISTS events_1 PARTITION OF events FOR VALUES FROM (1, '2026-01-01 00:00:00') TO (1, '2026-01-02 00:00:00');

CREATE TABLE IF NOT EXISTS names (
    first text NOT NULL,
    last text NOT NULL
) PARTITION BY RANGE (last COLLATE "C", first text_pattern_ops);

CREATE OR REPLACE FUNCTION bucket(
    id integer
)
RETURNS integer
LANGUAGE sql
IMMUTABLE
AS $$ SELECT id % 10
$$;

CREATE OR REPLACE FUNCTION lower(
    text
)
RETURNS text
LANGUAGE sql
IMMUTABLE
AS $_$ SELECT upper($1)
$_$;

CREATE TABLE IF NOT EXISTS accounts (
    id integer NOT NULL,
    email text NOT NULL
) PARTITION BY HASH (lower(email));

CREATE TABLE IF NOT EXISTS accounts_0 PARTITION OF accounts FOR VALUES WITH (modulus 2, remainder 0);

CREATE TABLE IF NOT EXISTS buckets (
    id integer NOT NULL
) PARTITION BY LIST (bucket(id));

CREATE TABLE IF NOT EXISTS a_bucket PARTITION OF buckets FOR VALUES IN (0);

CREATE TABLE IF NOT EXISTS shadowed (
    name text NOT NULL
) PARTITION BY LIST (public.lower(name));

CREATE TABLE IF NOT EXISTS shadowed_a PARTITION OF shadowed FOR VALUES IN ('A');
