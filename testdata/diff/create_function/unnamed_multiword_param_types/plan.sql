DROP FUNCTION IF EXISTS named_like_types(integer, text, boolean, integer, date);

DROP FUNCTION IF EXISTS is_active(boolean, timestamptz);

CREATE OR REPLACE FUNCTION since(
    timestamptz,
    double precision
)
RETURNS timestamptz
LANGUAGE sql
VOLATILE
AS $_$ SELECT $1
$_$;

COMMENT ON FUNCTION since(timestamptz, double precision) IS 'Start of the window';

COMMENT ON FUNCTION mask(bit varying, time without time zone, timestamp without time zone[]) IS 'Number of flags';

DROP FUNCTION IF EXISTS scale(double precision, varchar);

CREATE OR REPLACE FUNCTION scale(
    double precision,
    varchar
)
RETURNS numeric
LANGUAGE sql
VOLATILE
AS $_$ SELECT ($1 * length($2))::numeric
$_$;

DROP PROCEDURE IF EXISTS log_at(IN timestamptz, IN timetz);

CREATE OR REPLACE PROCEDURE log_at(
    IN timestamptz,
    IN timetz
)
LANGUAGE sql
AS $$ SELECT 2 
$$;

COMMENT ON PROCEDURE log_at(timestamptz, timetz) IS 'Records the time';
