DROP AGGREGATE IF EXISTS total(integer);

CREATE AGGREGATE total(integer) (
    SFUNC = add_capped,
    STYPE = integer,
    INITCOND = '0'
);

REVOKE EXECUTE ON FUNCTION total(integer) FROM PUBLIC;

GRANT EXECUTE ON FUNCTION total(integer) TO app_user;
