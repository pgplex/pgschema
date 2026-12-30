CREATE AGGREGATE "Capped Total"(amount integer) (
    SFUNC = add_capped,
    STYPE = integer,
    INITCOND = '0'
);

REVOKE EXECUTE ON FUNCTION total(integer) FROM PUBLIC;

GRANT EXECUTE ON FUNCTION "Capped Total"(integer) TO app_user WITH GRANT OPTION;

GRANT EXECUTE ON FUNCTION total(integer) TO app_user;
