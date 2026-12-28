-- lower(text), abs(integer) and shout(text) are dropped.

-- The return type changes: dropped and created again
CREATE FUNCTION upper(text) RETURNS varchar
LANGUAGE sql IMMUTABLE AS $$ SELECT $1 $$;

-- The body changes: a procedure is dropped and created again
CREATE PROCEDURE length(text)
LANGUAGE sql AS $$ SELECT 2 $$;
