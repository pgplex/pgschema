CREATE TABLE public.regions (
    id integer
);

-- Functions of the managed schema are created before the table that needs them.
CREATE FUNCTION public.bucket(id integer) RETURNS integer
LANGUAGE sql IMMUTABLE
AS $$ SELECT id % 10 $$;

CREATE TABLE public.accounts (
    id integer NOT NULL,
    email text NOT NULL
) PARTITION BY HASH (lower(email));

CREATE TABLE public.accounts_0 PARTITION OF public.accounts FOR VALUES WITH (modulus 2, remainder 0);

CREATE TABLE public.buckets (
    id integer NOT NULL
) PARTITION BY LIST (public.bucket(id));

-- Has to wait for its parent, which waits for the function.
CREATE TABLE public.a_bucket PARTITION OF public.buckets FOR VALUES IN (0);

CREATE TABLE public.events (
    region integer NOT NULL,
    created_at timestamptz NOT NULL
) PARTITION BY RANGE (region, date_trunc('day', created_at AT TIME ZONE 'UTC'));

CREATE TABLE public.events_1 PARTITION OF public.events
    FOR VALUES FROM (1, '2026-01-01') TO (1, '2026-01-02');

CREATE TABLE public.names (
    first text NOT NULL,
    last text NOT NULL
) PARTITION BY RANGE (last COLLATE "C", first text_pattern_ops);
