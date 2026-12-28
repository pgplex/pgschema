-- lower(text), abs(integer) and shout(text) are dropped.

-- The return type changes: dropped and created again
CREATE FUNCTION upper(text) RETURNS varchar
LANGUAGE sql IMMUTABLE AS $$ SELECT $1 $$;

-- Removing a parameter default requires dropping and recreating the procedure.
CREATE PROCEDURE length(text)
LANGUAGE sql AS $$ SELECT 2 $$;
