DROP AGGREGATE IF EXISTS total(integer);

DROP FUNCTION IF EXISTS add_old(integer, integer);

CREATE OR REPLACE FUNCTION add_new(
    integer,
    integer
)
RETURNS integer
LANGUAGE sql
VOLATILE
AS $_$select $1 + $2
$_$;

CREATE AGGREGATE total(integer) (
    SFUNC = add_new,
    STYPE = integer
);
