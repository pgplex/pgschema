CREATE OR REPLACE FUNCTION "a'b'c"()
RETURNS integer
LANGUAGE sql
IMMUTABLE
AS $$ SELECT 1
$$;

CREATE TABLE IF NOT EXISTS items (
    id integer,
    n integer DEFAULT "a'b'c"()
);
