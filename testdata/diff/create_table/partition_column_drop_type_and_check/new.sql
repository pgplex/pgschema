CREATE TABLE public.metrics (
    id integer NOT NULL,
    amount bigint DEFAULT 1,
    CONSTRAINT metrics_amount_check CHECK (amount >= 1),
    CONSTRAINT metrics_id_check CHECK (id >= 0)
) PARTITION BY RANGE (id);

-- Sorts before its parent, and has a partition of its own.
CREATE TABLE public.a_metrics PARTITION OF public.metrics
    FOR VALUES FROM (0) TO (100) PARTITION BY RANGE (id);

CREATE TABLE public.a_metrics_low PARTITION OF public.a_metrics FOR VALUES FROM (0) TO (50);

-- The new type and default come from the parent, then the partition sets its own default.
ALTER TABLE ONLY public.a_metrics_low ALTER COLUMN amount SET DEFAULT 5;
