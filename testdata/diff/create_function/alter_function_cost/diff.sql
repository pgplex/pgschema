ALTER FUNCTION geo_distance(numeric, numeric) COST 10000;

ALTER FUNCTION normalize_name(text) COST 100;

CREATE OR REPLACE FUNCTION score(
    value integer
)
RETURNS integer
LANGUAGE sql
VOLATILE
COST 0.5
AS $$
    SELECT value + 1;
$$;

ALTER FUNCTION text_length(text) COST 1;
