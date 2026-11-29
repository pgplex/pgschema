--
-- PostgreSQL database dump
--


-- Dumped from database version 18.7 (Ubuntu 18.7-1.pgdg22.04+5)
-- Dumped by pg_dump version 18.7 (Ubuntu 18.7-1.pgdg22.04+5)

SET statement_timeout = 0;
SET lock_timeout = 0;
SET idle_in_transaction_session_timeout = 0;
-- SET transaction_timeout = 0;
SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;
SELECT pg_catalog.set_config('search_path', '', false);
SET check_function_bodies = false;
SET xmloption = content;
SET client_min_messages = warning;
SET row_security = off;

--
-- Name: nc_builtin(name); Type: FUNCTION; Schema: public; Owner: -
--

CREATE FUNCTION public.nc_builtin(n name) RETURNS name
    LANGUAGE sql
    AS $$ SELECT n $$;


SET default_tablespace = '';

SET default_table_access_method = heap;

--
-- Name: name; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.name (
    id bigint NOT NULL,
    full_name text
);


--
-- Name: nc_core(public.name); Type: FUNCTION; Schema: public; Owner: -
--

CREATE FUNCTION public.nc_core(nm public.name) RETURNS text
    LANGUAGE sql
    AS $$ SELECT nm.full_name $$;


--
-- Name: nc_core(name); Type: FUNCTION; Schema: public; Owner: -
--

CREATE FUNCTION public.nc_core(nm name) RETURNS text
    LANGUAGE sql
    AS $$ SELECT nm::text $$;


--
-- Name: nc_get(bigint); Type: FUNCTION; Schema: public; Owner: -
--

CREATE FUNCTION public.nc_get(p_id bigint) RETURNS public.name
    LANGUAGE sql
    AS $$ SELECT * FROM public.name WHERE id = p_id $$;


--
-- Name: nc_list(public.name[]); Type: FUNCTION; Schema: public; Owner: -
--

CREATE FUNCTION public.nc_list(nms public.name[]) RETURNS SETOF public.name
    LANGUAGE sql
    AS $$ SELECT * FROM unnest(nms) $$;


--
-- Name: nc_proc(public.name); Type: PROCEDURE; Schema: public; Owner: -
--

CREATE PROCEDURE public.nc_proc(IN nm public.name)
    LANGUAGE sql
    AS $$ SELECT 1 $$;


--
-- Name: nc_table(); Type: FUNCTION; Schema: public; Owner: -
--

CREATE FUNCTION public.nc_table() RETURNS TABLE(n public.name, label name)
    LANGUAGE sql
    AS $$ SELECT NULL::public.name, 'x'::name $$;


--
-- Name: name name_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.name
    ADD CONSTRAINT name_pkey PRIMARY KEY (id);


--
-- Name: FUNCTION nc_core(nm public.name); Type: ACL; Schema: public; Owner: -
--

REVOKE ALL ON FUNCTION public.nc_core(nm public.name) FROM PUBLIC;


--
-- PostgreSQL database dump complete
--


