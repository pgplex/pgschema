CREATE TABLE public.events (
    id bigint NOT NULL,
    payload text,
    created_at date NOT NULL
) PARTITION BY RANGE (created_at);

CREATE TABLE public.events_2026_01 PARTITION OF public.events
    FOR VALUES FROM ('2026-01-01') TO ('2026-02-01');

CREATE TABLE public.archive PARTITION OF public.events (
    payload DEFAULT 'archive' NOT NULL
) FOR VALUES FROM ('2026-02-01') TO ('2026-03-01') PARTITION BY RANGE (created_at);

CREATE TABLE public.archive_early PARTITION OF public.archive
    FOR VALUES FROM ('2026-02-01') TO ('2026-02-15');

COMMENT ON COLUMN public.archive_early.payload IS 'Archived event payload';
CREATE VIEW public.archived_payloads AS SELECT payload FROM public.archive_early;

-- The changed bound requires detach and attach. While detached, this table
-- needs its own ADD COLUMN so its columns match the parent at attach time.
CREATE TABLE public.events_2026_03 PARTITION OF public.events
    FOR VALUES FROM ('2026-03-01') TO ('2026-04-01');
