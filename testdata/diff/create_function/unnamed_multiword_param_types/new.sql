-- Unnamed parameters whose type name has several words

CREATE FUNCTION scale(double precision, character varying) RETURNS numeric
LANGUAGE sql AS $$ SELECT ($1 * length($2))::numeric $$;

CREATE FUNCTION mask(flags bit varying, time without time zone, timestamp without time zone[]) RETURNS integer
LANGUAGE sql AS $$ SELECT length(flags) $$;

COMMENT ON FUNCTION mask(bit varying, time without time zone, timestamp without time zone[]) IS 'Number of flags';

CREATE PROCEDURE log_at(timestamptz, time with time zone)
LANGUAGE sql AS $$ SELECT 2 $$;

COMMENT ON PROCEDURE log_at(timestamptz, time with time zone) IS 'Records the time';

-- Added
CREATE FUNCTION since(timestamptz, double precision) RETURNS timestamptz
LANGUAGE sql AS $$ SELECT $1 $$;

COMMENT ON FUNCTION since(timestamptz, double precision) IS 'Start of the window';
