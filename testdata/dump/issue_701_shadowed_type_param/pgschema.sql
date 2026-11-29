--
-- pgschema database dump
--

-- Dumped from database version PostgreSQL 18.7
-- Dumped by pgschema version 2.0.0


--
-- Name: name; Type: TABLE; Schema: -; Owner: -
--

CREATE TABLE IF NOT EXISTS name (
    id bigint,
    full_name text,
    CONSTRAINT name_pkey PRIMARY KEY (id)
);

--
-- Name: nc_builtin(name); Type: FUNCTION; Schema: -; Owner: -
--

CREATE OR REPLACE FUNCTION nc_builtin(
    n name
)
RETURNS name
LANGUAGE sql
VOLATILE
AS $$ SELECT n
$$;

--
-- Name: nc_core(name); Type: FUNCTION; Schema: -; Owner: -
--

CREATE OR REPLACE FUNCTION nc_core(
    nm name
)
RETURNS text
LANGUAGE sql
VOLATILE
AS $$ SELECT nm::text
$$;

--
-- Name: nc_core(public.name); Type: FUNCTION; Schema: -; Owner: -
--

CREATE OR REPLACE FUNCTION nc_core(
    nm public.name
)
RETURNS text
LANGUAGE sql
VOLATILE
AS $$ SELECT nm.full_name
$$;

--
-- Name: nc_get(bigint); Type: FUNCTION; Schema: -; Owner: -
--

CREATE OR REPLACE FUNCTION nc_get(
    p_id bigint
)
RETURNS public.name
LANGUAGE sql
VOLATILE
AS $$ SELECT * FROM public.name WHERE id = p_id
$$;

--
-- Name: nc_list(public.name[]); Type: FUNCTION; Schema: -; Owner: -
--

CREATE OR REPLACE FUNCTION nc_list(
    nms public.name[]
)
RETURNS SETOF public.name
LANGUAGE sql
VOLATILE
AS $$ SELECT * FROM unnest(nms)
$$;

--
-- Name: nc_table(); Type: FUNCTION; Schema: -; Owner: -
--

CREATE OR REPLACE FUNCTION nc_table()
RETURNS TABLE(n public.name, label name)
LANGUAGE sql
VOLATILE
AS $$ SELECT NULL::public.name, 'x'::name
$$;

--
-- Name: nc_proc(public.name); Type: PROCEDURE; Schema: -; Owner: -
--

CREATE OR REPLACE PROCEDURE nc_proc(
    IN nm public.name
)
LANGUAGE sql
AS $$ SELECT 1 
$$;

--
-- Name: nc_core(nm public.name); Type: REVOKED_DEFAULT_PRIVILEGE; Schema: revoked_default; Owner: -
--

REVOKE EXECUTE ON FUNCTION nc_core(nm public.name) FROM PUBLIC;

