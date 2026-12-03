CREATE TYPE payload AS (value text);

CREATE TABLE IF NOT EXISTS example (
    id integer,
    CONSTRAINT example_pkey PRIMARY KEY (id)
);

CREATE TABLE IF NOT EXISTS text (
    id integer
);

ALTER TYPE replay_result ADD ATTRIBUTE rows example[];

ALTER TYPE replay_result ADD ATTRIBUTE label text;

ALTER TYPE stored_result ALTER ATTRIBUTE row_data TYPE example;

CREATE OR REPLACE FUNCTION check_payload(
    p payload
)
RETURNS boolean
LANGUAGE sql
IMMUTABLE
AS $$ SELECT p.value IS NOT NULL
$$;

CREATE TABLE IF NOT EXISTS holder (
    p payload,
    CONSTRAINT holder_p_check CHECK (check_payload(p))
);

CREATE TABLE IF NOT EXISTS stored_results (
    result stored_result
);

ALTER TYPE holder_result ADD ATTRIBUTE row_data holder;

CREATE OR REPLACE FUNCTION has_holder(
    r holder_result
)
RETURNS boolean
LANGUAGE sql
VOLATILE
RETURN ((r).row_data IS NOT NULL);

CREATE TYPE example_result AS (rows example[]);

CREATE TABLE IF NOT EXISTS holder_audit (
    present boolean DEFAULT has_holder(NULL)
);

CREATE TABLE IF NOT EXISTS "replay.archive" (
    result example_result
);

ALTER TYPE archive_result ALTER ATTRIBUTE row_data TYPE "replay.archive";

CREATE OR REPLACE FUNCTION collect_examples()
RETURNS example_result
LANGUAGE sql
STABLE
AS $$ SELECT ARRAY(SELECT e FROM example e)
$$;

CREATE OR REPLACE FUNCTION has_archive(
    r archive_result
)
RETURNS boolean
LANGUAGE sql
VOLATILE
RETURN ((r).row_data.result IS NOT NULL);

CREATE OR REPLACE PROCEDURE consume_examples(
    IN r example_result
)
LANGUAGE plpgsql
AS $$ BEGIN NULL; END 
$$;
