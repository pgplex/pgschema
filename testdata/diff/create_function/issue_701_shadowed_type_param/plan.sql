DROP FUNCTION IF EXISTS nc_core(name);

CREATE OR REPLACE FUNCTION nc_core(
    nm public.name
)
RETURNS text
LANGUAGE sql
VOLATILE
AS $$ SELECT nm.full_name
$$;

CREATE OR REPLACE FUNCTION nc_default(
    nm public.name DEFAULT '(1,main)'::public.name
)
RETURNS text
LANGUAGE sql
VOLATILE
AS $$ SELECT nm.full_name
$$;

CREATE OR REPLACE FUNCTION nc_list(
    nms public.name[]
)
RETURNS SETOF public.name
LANGUAGE sql
VOLATILE
AS $$ SELECT * FROM unnest(nms)
$$;

CREATE OR REPLACE PROCEDURE nc_proc(
    IN nm public.name DEFAULT '(2,other)'::public.name
)
LANGUAGE sql
AS $$ SELECT 1 
$$;

REVOKE EXECUTE ON FUNCTION nc_core(nm public.name) FROM PUBLIC;
