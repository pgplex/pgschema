-- Each routine has the name and argument types of a pg_catalog function.
-- pg_catalog is searched first, so a bare name in DROP FUNCTION or DROP
-- PROCEDURE resolves to the built-in (issue #790).
CREATE FUNCTION lower(text) RETURNS text
LANGUAGE sql IMMUTABLE AS $$ SELECT upper($1) $$;

CREATE FUNCTION upper(text) RETURNS text
LANGUAGE sql IMMUTABLE AS $$ SELECT $1 $$;

CREATE PROCEDURE abs(integer)
LANGUAGE sql AS $$ SELECT 1 $$;

CREATE PROCEDURE length(text DEFAULT '')
LANGUAGE sql AS $$ SELECT 1 $$;

-- Not shadowed: its drop stays unqualified
CREATE FUNCTION shout(text) RETURNS text
LANGUAGE sql IMMUTABLE AS $$ SELECT upper($1) $$;
