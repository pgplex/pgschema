-- public.lower(text) shadows pg_catalog.lower(text): pg_catalog is searched
-- first, so only a schema-qualified call reaches the function below.
CREATE FUNCTION public.lower(text) RETURNS text
    LANGUAGE sql IMMUTABLE
    AS $$ SELECT upper($1) $$;

CREATE TABLE public.places (
    id integer,
    city text,
    zip text
);

CREATE STATISTICS public.places_city ON public.lower(city), zip FROM public.places;
CREATE STATISTICS public.places_zip ON public.lower(zip), city FROM public.places;
CREATE STATISTICS public.places_builtin ON pg_catalog.lower(zip), id FROM public.places;
