CREATE TABLE name (
    id bigint PRIMARY KEY,
    full_name text
);

CREATE FUNCTION nc_core(nm public.name) RETURNS text
LANGUAGE sql AS $$ SELECT nm.full_name $$;

CREATE FUNCTION nc_list(nms public.name[]) RETURNS SETOF public.name
LANGUAGE sql AS $$ SELECT * FROM unnest(nms) $$;

CREATE FUNCTION nc_builtin(n name) RETURNS name
LANGUAGE sql AS $$ SELECT n $$;

-- A default cast to the shadowed type keeps its qualifier too (#701 follow-up).
CREATE FUNCTION nc_default(nm public.name DEFAULT '(1,main)') RETURNS text
LANGUAGE sql AS $$ SELECT nm.full_name $$;

CREATE PROCEDURE nc_proc(nm public.name DEFAULT '(2,other)')
LANGUAGE sql AS $$ SELECT 1 $$;

REVOKE ALL ON FUNCTION nc_core(public.name) FROM PUBLIC;
