-- Unnamed parameters whose type name has several words

-- Dropped
CREATE FUNCTION is_active(boolean, timestamptz) RETURNS boolean
LANGUAGE sql AS $$ SELECT $1 AND $2 IS NOT NULL $$;

-- Return type changes: dropped and created again
CREATE FUNCTION scale(double precision, character varying) RETURNS double precision
LANGUAGE sql AS $$ SELECT $1 * length($2) $$;

-- Gets a comment; one named parameter among the unnamed ones
CREATE FUNCTION mask(flags bit varying, time without time zone, timestamp without time zone[]) RETURNS integer
LANGUAGE sql AS $$ SELECT length(flags) $$;

-- Parameter default removed: dropped and created again
CREATE PROCEDURE log_at(timestamptz, time with time zone DEFAULT NULL)
LANGUAGE sql AS $$ SELECT 1 $$;

-- Parameter names that are also the first word of such a type: dropped
CREATE FUNCTION named_like_types(double integer, "time" text, "timestamp" boolean, "bit" integer, "character" date) RETURNS integer
LANGUAGE sql AS $$ SELECT double $$;
