CREATE TABLE name (
    id bigint PRIMARY KEY,
    full_name text
);

CREATE FUNCTION nc_core(nm name) RETURNS text
LANGUAGE sql AS $$ SELECT nm::text $$;

CREATE FUNCTION nc_builtin(n name) RETURNS name
LANGUAGE sql AS $$ SELECT n $$;
