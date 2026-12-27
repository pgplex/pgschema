CREATE TABLE public.metrics (
    id integer NOT NULL,
    amount integer DEFAULT 0,
    legacy text,
    CONSTRAINT metrics_amount_check CHECK (amount >= 0),
    CONSTRAINT metrics_legacy_check CHECK (legacy <> '')
) PARTITION BY RANGE (id);

-- Sorts before its parent, and has a partition of its own.
CREATE TABLE public.a_metrics PARTITION OF public.metrics
    FOR VALUES FROM (0) TO (100) PARTITION BY RANGE (id);

CREATE TABLE public.a_metrics_low PARTITION OF public.a_metrics FOR VALUES FROM (0) TO (50);
