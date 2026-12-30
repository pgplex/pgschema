CREATE FUNCTION add_new(integer, integer) RETURNS integer
    LANGUAGE sql
    AS $_$select $1 + $2$_$;

CREATE AGGREGATE total(integer) (
    SFUNC = add_new,
    STYPE = integer
);
