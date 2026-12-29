CREATE TABLE public.regions (
    id integer
);

-- The key, the CHECK, the default and the index depend on the functions, so
-- the functions can only be dropped after the tables.
CREATE FUNCTION public.bucket(id integer) RETURNS integer
LANGUAGE sql IMMUTABLE
AS $$ SELECT id % 10 $$;

CREATE FUNCTION public.is_code(code text) RETURNS boolean
LANGUAGE sql IMMUTABLE
AS $$ SELECT length(code) = 3 $$;

CREATE FUNCTION public.new_code() RETURNS text
LANGUAGE sql
AS $$ SELECT 'abc'::text $$;

CREATE FUNCTION public.fold(code text) RETURNS text
LANGUAGE sql IMMUTABLE
AS $$ SELECT upper(code) $$;

CREATE TABLE public.buckets (
    id integer NOT NULL
) PARTITION BY LIST (public.bucket(id));

CREATE TABLE public.a_bucket PARTITION OF public.buckets FOR VALUES IN (0);

CREATE TABLE public.codes (
    code text NOT NULL DEFAULT public.new_code(),
    CONSTRAINT codes_check CHECK (public.is_code(code))
);

CREATE INDEX codes_fold ON public.codes (public.fold(code));

-- This overload takes the row type of the table, so it goes before the table.
CREATE FUNCTION public.fold(c public.codes) RETURNS text
LANGUAGE sql IMMUTABLE
AS $$ SELECT upper(c.code) $$;
