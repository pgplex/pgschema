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

CREATE STATISTICS public.places_city ON pg_catalog.lower(city), zip FROM public.places;
