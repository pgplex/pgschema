--
-- pgschema database dump
--

-- Dumped from database version PostgreSQL 18.3
-- Dumped by pgschema version 2.0.0


--
-- Name: short_code; Type: DOMAIN; Schema: -; Owner: -
--

CREATE DOMAIN short_code AS character varying(8) COLLATE "C"
  DEFAULT 'xx'::character varying
  NOT NULL
  CONSTRAINT short_code_check CHECK (length(VALUE::text) > 1);

--
-- Name: t; Type: TABLE; Schema: -; Owner: -
--

CREATE TABLE IF NOT EXISTS t (
    code short_code,
    CONSTRAINT t_pkey PRIMARY KEY (code)
);

