CREATE OR REPLACE FUNCTION normalize_zip(
    text
)
RETURNS text
LANGUAGE plpgsql
IMMUTABLE
AS $_$
BEGIN
    RETURN upper(btrim($1));
END;
$_$;

CREATE TABLE IF NOT EXISTS addresses (
    id integer,
    city text,
    zip text
);

CREATE STATISTICS IF NOT EXISTS addresses_city_zip ON city, normalize_zip(zip) FROM addresses;
