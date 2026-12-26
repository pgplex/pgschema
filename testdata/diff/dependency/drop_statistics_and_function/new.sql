CREATE TABLE public.addresses (
    id integer,
    city text,
    zip text
);

CREATE MATERIALIZED VIEW public.address_cities AS
SELECT city, zip FROM public.addresses;
