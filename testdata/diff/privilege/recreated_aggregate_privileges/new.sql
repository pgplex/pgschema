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

-- An aggregate cannot be replaced in place: the new transition function
-- drops and creates it, which discards its ACL. The unchanged revoke and
-- grant are issued again. Those of the aggregate that stays are left alone.
CREATE AGGREGATE total(integer) (
    SFUNC = add_capped,
    STYPE = integer,
    INITCOND = '0'
);

CREATE AGGREGATE untouched(integer) (
    SFUNC = add_first,
    STYPE = integer,
    INITCOND = '0'
);

REVOKE EXECUTE ON FUNCTION total(integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION total(integer) TO app_user;
REVOKE EXECUTE ON FUNCTION untouched(integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION untouched(integer) TO app_user;
