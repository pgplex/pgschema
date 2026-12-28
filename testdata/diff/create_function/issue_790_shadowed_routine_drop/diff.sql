DROP FUNCTION IF EXISTS shout(text);

DROP FUNCTION IF EXISTS public.lower(text);

DROP PROCEDURE IF EXISTS public.abs(IN integer);

DROP FUNCTION IF EXISTS public.upper(text);

CREATE OR REPLACE FUNCTION upper(
    text
)
RETURNS varchar
LANGUAGE sql
IMMUTABLE
AS $_$ SELECT $1
$_$;

DROP PROCEDURE IF EXISTS public.length(IN text);

CREATE OR REPLACE PROCEDURE length(
    IN text
)
LANGUAGE sql
AS $$ SELECT 2 
$$;
