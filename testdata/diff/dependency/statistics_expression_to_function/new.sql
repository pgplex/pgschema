CREATE FUNCTION public.normalize_zip(text)
RETURNS text AS $$
BEGIN
    RETURN upper(btrim($1));
END;
$$ LANGUAGE plpgsql IMMUTABLE;

CREATE TABLE public.addresses (
    id integer,
    city text,
    zip text
);

CREATE STATISTICS public.addresses_city_zip ON city, normalize_zip(zip) FROM public.addresses;
