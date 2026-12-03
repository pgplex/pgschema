CREATE TABLE public.events (
    id bigint NOT NULL,
    created_at date NOT NULL
) PARTITION BY RANGE (created_at);

CREATE TABLE public.events_2026_01 PARTITION OF public.events
    FOR VALUES FROM ('2026-01-01') TO ('2026-02-01');

CREATE TABLE public.archive PARTITION OF public.events
    FOR VALUES FROM ('2026-02-01') TO ('2026-03-01') PARTITION BY RANGE (created_at);

CREATE TABLE public.archive_early PARTITION OF public.archive
    FOR VALUES FROM ('2026-02-01') TO ('2026-02-15');

CREATE TABLE public.events_2026_03 PARTITION OF public.events
    FOR VALUES FROM ('2026-03-01') TO ('2026-03-15');
