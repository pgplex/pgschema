DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'app_user') THEN
        CREATE ROLE app_user;
    END IF;
END $$;

CREATE FUNCTION add_first(integer, integer) RETURNS integer
    LANGUAGE sql IMMUTABLE
    AS $$ SELECT $1 + $2 $$;

CREATE FUNCTION add_capped(integer, integer) RETURNS integer
    LANGUAGE sql IMMUTABLE
    AS $$ SELECT least($1 + $2, 1000) $$;

CREATE AGGREGATE total(integer) (
    SFUNC = add_first,
    STYPE = integer,
    INITCOND = '0'
);

-- A privilege names an aggregate with FUNCTION, by its argument types.
REVOKE EXECUTE ON FUNCTION total(integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION total(integer) TO app_user;

-- A new aggregate gets its grants right after it is created.
CREATE AGGREGATE "Capped Total"(amount integer) (
    SFUNC = add_capped,
    STYPE = integer,
    INITCOND = '0'
);

GRANT EXECUTE ON FUNCTION "Capped Total"(integer) TO app_user WITH GRANT OPTION;
