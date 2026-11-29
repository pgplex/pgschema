--
-- Test case for GitHub issue #701: a function parameter or return type that is
-- a user-defined type shadowing a pg_catalog type must stay schema-qualified.
--
-- The table "name" has a row type public.name; an unqualified "name" resolves
-- to pg_catalog.name, so the qualifier is load-bearing.
--

CREATE TABLE name (
    id bigint PRIMARY KEY,
    full_name text
);

-- Parameter typed as the row type
CREATE FUNCTION nc_core(nm public.name) RETURNS text
LANGUAGE sql AS $$ SELECT nm.full_name $$;

-- Return type, SETOF and array forms
CREATE FUNCTION nc_get(p_id bigint) RETURNS public.name
LANGUAGE sql AS $$ SELECT * FROM public.name WHERE id = p_id $$;

CREATE FUNCTION nc_list(nms public.name[]) RETURNS SETOF public.name
LANGUAGE sql AS $$ SELECT * FROM unnest(nms) $$;

CREATE FUNCTION nc_table() RETURNS TABLE(n public.name, label name)
LANGUAGE sql AS $$ SELECT NULL::public.name, 'x'::name $$;

-- The built-in name type stays unqualified
CREATE FUNCTION nc_builtin(n name) RETURNS name
LANGUAGE sql AS $$ SELECT n $$;

-- Procedure parameter
CREATE PROCEDURE nc_proc(nm public.name)
LANGUAGE sql AS $$ SELECT 1 $$;

-- Overload on the built-in type, and a revoke that targets only the
-- public.name overload
CREATE FUNCTION nc_core(nm name) RETURNS text
LANGUAGE sql AS $$ SELECT nm::text $$;

REVOKE ALL ON FUNCTION nc_core(public.name) FROM PUBLIC;
