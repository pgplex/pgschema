-- Default cost that gets an estimate
CREATE FUNCTION geo_distance(a numeric, b numeric)
RETURNS numeric
LANGUAGE plpgsql
AS $$
BEGIN
    RETURN abs(a - b);
END;
$$;

-- Cost that goes back to the default of the language (100)
CREATE FUNCTION normalize_name(name text)
RETURNS text
LANGUAGE sql
COST 5
AS $$
    SELECT lower(name);
$$;

-- Cost that goes back to the default of the language (1)
CREATE FUNCTION text_length(value text)
RETURNS integer
LANGUAGE internal
COST 20
AS 'textlen';

-- Only the body changes
CREATE FUNCTION score(value integer)
RETURNS integer
LANGUAGE sql
COST 0.5
AS $$
    SELECT value;
$$;
