-- Issue #626: a composite type whose attribute is a table's row type (or an
-- array of it) must be created after that table, even though it is listed
-- first in the file.
CREATE TABLE example (
    id integer PRIMARY KEY
);

CREATE TYPE example_result AS (
    rows example[]
);

-- Issue #705: an existing composite gains an attribute of the new row type.
CREATE TYPE replay_result AS (
    rows example[],
    label text
);

-- PostgreSQL requires the attribute type change before the first table
-- column that stores the composite.
CREATE TYPE stored_result AS (row_data example);
CREATE TABLE stored_results (result stored_result);

-- A function returning the composite waits for it as well.
CREATE FUNCTION collect_examples() RETURNS example_result
    LANGUAGE sql STABLE
    AS $$ SELECT ARRAY(SELECT e FROM example e) $$;

-- A procedure taking the composite as a parameter waits for it too.
CREATE PROCEDURE consume_examples(IN r example_result)
    LANGUAGE plpgsql
    AS $$ BEGIN NULL; END $$;

-- A new table named like a built-in type must not be mistaken for the type:
-- payload's attribute is pg_catalog.text, so payload needs no deferral and
-- the function and table built on it keep their usual order.
CREATE TABLE text (
    id integer
);

CREATE TYPE payload AS (
    value text
);

CREATE FUNCTION check_payload(p payload) RETURNS boolean
    LANGUAGE sql IMMUTABLE
    AS $$ SELECT p.value IS NOT NULL $$;

CREATE TABLE holder (
    p payload CHECK (check_payload(p))
);

-- The holder row type is created in the second table batch. The reader needs
-- the new attribute before it can be used by the new table's default.
CREATE TYPE holder_result AS (row_data holder);

CREATE FUNCTION has_holder(r holder_result) RETURNS boolean
    LANGUAGE sql
    RETURN (r).row_data IS NOT NULL;

CREATE TABLE holder_audit (
    present boolean DEFAULT has_holder(NULL::holder_result)
);

-- This table waits for example_result. Its row type is available only after
-- the third table batch, and the attribute changes type in place.
CREATE TABLE "replay.archive" (
    result example_result
);

CREATE TYPE archive_result AS (row_data "replay.archive");

CREATE FUNCTION has_archive(r archive_result) RETURNS boolean
    LANGUAGE sql
    RETURN ((r).row_data).result IS NOT NULL;
