CREATE OR REPLACE FUNCTION pick(
    p public.name DEFAULT 'main'::public.name
)
RETURNS text
LANGUAGE sql
VOLATILE
AS $$ SELECT p::text
$$;

CREATE OR REPLACE PROCEDURE pick_proc(
    IN p public.name DEFAULT 'other'::public.name
)
LANGUAGE sql
AS $$ SELECT 1 
$$;
