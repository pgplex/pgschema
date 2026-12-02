--
-- pgschema database dump
--

-- Dumped from database version PostgreSQL 18.7
-- Dumped by pgschema version 2.0.0


--
-- Name: private_ids; Type: SEQUENCE; Schema: -; Owner: -
--

CREATE SEQUENCE IF NOT EXISTS private_ids;

--
-- Name: private_data; Type: TABLE; Schema: -; Owner: -
--

CREATE TABLE IF NOT EXISTS private_data (
    id integer
);

--
-- Name: is_root_user(); Type: FUNCTION; Schema: -; Owner: -
--

CREATE OR REPLACE FUNCTION is_root_user()
RETURNS boolean
LANGUAGE sql
STABLE
AS $$ SELECT false;
$$;

--
-- Name: is_visible(); Type: FUNCTION; Schema: -; Owner: -
--

CREATE OR REPLACE FUNCTION is_visible()
RETURNS boolean
LANGUAGE sql
STABLE
AS $$ SELECT true;
$$;

--
-- Name: restricted_action(); Type: PROCEDURE; Schema: -; Owner: -
--

CREATE OR REPLACE PROCEDURE restricted_action()
LANGUAGE sql
AS $$
SELECT 1;
$$;

--
-- Name: Private (Sum)(integer); Type: AGGREGATE; Schema: -; Owner: -
--

CREATE AGGREGATE "Private (Sum)"(integer) (
    SFUNC = pg_catalog.int4pl,
    STYPE = integer,
    INITCOND = '0'
);

--
-- Name: ordered_sum(ORDER BY integer); Type: AGGREGATE; Schema: -; Owner: -
--

CREATE AGGREGATE ordered_sum(ORDER BY integer) (
    SFUNC = pg_catalog.int4pl,
    STYPE = integer,
    FINALFUNC_MODIFY = READ_WRITE,
    INITCOND = '0',
    MFINALFUNC_MODIFY = READ_WRITE
);

--
-- Name: visible_count(*); Type: AGGREGATE; Schema: -; Owner: -
--

CREATE AGGREGATE visible_count(*) (
    SFUNC = pg_catalog.int8inc,
    STYPE = bigint,
    INITCOND = '0'
);

--
-- Name: visible_sum(integer); Type: AGGREGATE; Schema: -; Owner: -
--

CREATE AGGREGATE visible_sum(integer) (
    SFUNC = pg_catalog.int4pl,
    STYPE = integer,
    INITCOND = '0'
);

--
-- Name: private_data; Type: PRIVILEGE; Schema: privileges; Owner: -
--

REVOKE SELECT ON TABLE private_data FROM anon;

--
-- Name: "Private (Sum)"(integer); Type: REVOKED_DEFAULT_PRIVILEGE; Schema: revoked_default; Owner: -
--

REVOKE EXECUTE ON FUNCTION "Private (Sum)"(integer) FROM PUBLIC;

--
-- Name: is_root_user(); Type: REVOKED_DEFAULT_PRIVILEGE; Schema: revoked_default; Owner: -
--

REVOKE EXECUTE ON FUNCTION is_root_user() FROM PUBLIC;

--
-- Name: restricted_action(); Type: REVOKED_DEFAULT_PRIVILEGE; Schema: revoked_default; Owner: -
--

REVOKE EXECUTE ON PROCEDURE restricted_action() FROM PUBLIC;

--
-- Name: "Private (Sum)"(integer); Type: PRIVILEGE; Schema: privileges; Owner: -
--

GRANT EXECUTE ON FUNCTION "Private (Sum)"(integer) TO authenticated;

--
-- Name: ordered_sum(integer); Type: PRIVILEGE; Schema: privileges; Owner: -
--

GRANT EXECUTE ON FUNCTION ordered_sum(integer) TO anon;

--
-- Name: visible_count(); Type: PRIVILEGE; Schema: privileges; Owner: -
--

GRANT EXECUTE ON FUNCTION visible_count() TO anon;

--
-- Name: visible_sum(integer); Type: PRIVILEGE; Schema: privileges; Owner: -
--

GRANT EXECUTE ON FUNCTION visible_sum(integer) TO anon WITH GRANT OPTION;

--
-- Name: is_root_user(); Type: PRIVILEGE; Schema: privileges; Owner: -
--

GRANT EXECUTE ON FUNCTION is_root_user() TO authenticated;

--
-- Name: is_visible(); Type: PRIVILEGE; Schema: privileges; Owner: -
--

GRANT EXECUTE ON FUNCTION is_visible() TO anon;

--
-- Name: restricted_action(); Type: PRIVILEGE; Schema: privileges; Owner: -
--

GRANT EXECUTE ON PROCEDURE restricted_action() TO authenticated;

--
-- Name: private_ids; Type: PRIVILEGE; Schema: privileges; Owner: -
--

GRANT USAGE ON SEQUENCE private_ids TO authenticated;

--
-- Name: private_data; Type: PRIVILEGE; Schema: privileges; Owner: -
--

GRANT SELECT ON TABLE private_data TO authenticated;

--
-- Name: testuser:FUNCTIONS:anon; Type: DEFAULT_PRIVILEGE; Schema: default_privileges; Owner: -
--

ALTER DEFAULT PRIVILEGES FOR ROLE testuser IN SCHEMA public GRANT EXECUTE ON FUNCTIONS TO anon;

--
-- Name: testuser:SEQUENCES:anon; Type: DEFAULT_PRIVILEGE; Schema: default_privileges; Owner: -
--

ALTER DEFAULT PRIVILEGES FOR ROLE testuser IN SCHEMA public GRANT USAGE ON SEQUENCES TO anon;

--
-- Name: testuser:TABLES:anon; Type: DEFAULT_PRIVILEGE; Schema: default_privileges; Owner: -
--

ALTER DEFAULT PRIVILEGES FOR ROLE testuser IN SCHEMA public GRANT SELECT ON TABLES TO anon;

