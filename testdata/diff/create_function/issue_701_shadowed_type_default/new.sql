CREATE TYPE name AS ENUM ('main', 'other');

CREATE FUNCTION pick(p public.name DEFAULT 'main') RETURNS text
LANGUAGE sql AS $$ SELECT p::text $$;

CREATE PROCEDURE pick_proc(p public.name DEFAULT 'other')
LANGUAGE sql AS $$ SELECT 1 $$;

