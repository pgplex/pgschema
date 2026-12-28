CREATE OR REPLACE PROCEDURE example_procedure(
    IN input_value integer,
    OUT output_value integer
)
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = public, pg_temp
SET work_mem = '4MB'
AS $$
BEGIN
    RAISE NOTICE 'Input value is: %', input_value;
    output_value := input_value + 1;
END;
$$;

CREATE OR REPLACE PROCEDURE validate_input(
    IN input_value integer
)
LANGUAGE sql
BEGIN ATOMIC
 SELECT (input_value * 2);
END;
