CREATE ROLE anon NOLOGIN;
CREATE ROLE authenticated NOLOGIN;

ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT EXECUTE ON FUNCTIONS TO anon;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO anon;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT USAGE ON SEQUENCES TO anon;

CREATE FUNCTION is_root_user() RETURNS boolean LANGUAGE sql STABLE AS $$ SELECT false; $$;
REVOKE EXECUTE ON FUNCTION is_root_user() FROM PUBLIC, anon;
GRANT EXECUTE ON FUNCTION is_root_user() TO authenticated;

CREATE FUNCTION is_visible() RETURNS boolean LANGUAGE sql STABLE AS $$ SELECT true; $$;

CREATE PROCEDURE restricted_action() LANGUAGE sql AS $$
SELECT 1;
$$;
REVOKE EXECUTE ON PROCEDURE restricted_action() FROM PUBLIC, anon;
GRANT EXECUTE ON PROCEDURE restricted_action() TO authenticated;

CREATE AGGREGATE "Private (Sum)"(integer) (SFUNC = int4pl, STYPE = integer, INITCOND = '0');
REVOKE EXECUTE ON FUNCTION "Private (Sum)"(integer) FROM PUBLIC, anon;
GRANT EXECUTE ON FUNCTION "Private (Sum)"(integer) TO authenticated;

CREATE AGGREGATE visible_sum(integer) (SFUNC = int4pl, STYPE = integer, INITCOND = '0');
GRANT EXECUTE ON FUNCTION visible_sum(integer) TO anon WITH GRANT OPTION;

CREATE AGGREGATE visible_count(*) (SFUNC = int8inc, STYPE = bigint, INITCOND = '0');
CREATE AGGREGATE ordered_sum(ORDER BY integer) (SFUNC = int4pl, STYPE = integer, INITCOND = '0');

CREATE TABLE private_data (id integer);
REVOKE SELECT ON private_data FROM anon;
GRANT SELECT ON private_data TO authenticated;

CREATE SEQUENCE private_ids;
REVOKE USAGE ON SEQUENCE private_ids FROM anon;
GRANT USAGE ON SEQUENCE private_ids TO authenticated;
