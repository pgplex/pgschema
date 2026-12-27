--
-- pgschema database dump
--

-- Dumped from database version PostgreSQL 19.0
-- Dumped by pgschema version 2.1.0


--
-- Name: positive_int; Type: DOMAIN; Schema: -; Owner: -
--

CREATE DOMAIN positive_int AS integer
  CONSTRAINT positive_int_max CHECK (VALUE < 1000000);
ALTER DOMAIN positive_int ADD CONSTRAINT positive_int_check CHECK (VALUE > 0) NOT VALID;

--
-- Name: orders; Type: TABLE; Schema: -; Owner: -
--

CREATE TABLE IF NOT EXISTS orders (
    id integer,
    quantity positive_int,
    CONSTRAINT orders_pkey PRIMARY KEY (id)
);

