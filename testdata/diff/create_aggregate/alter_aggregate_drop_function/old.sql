CREATE FUNCTION add_old(integer, integer) RETURNS integer
    LANGUAGE sql
    AS $_$select $1 + $2$_$;

CREATE AGGREGATE total(integer) (
    SFUNC = add_old,
    STYPE = integer
);
