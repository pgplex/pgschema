DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'app_user') THEN
        CREATE ROLE app_user;
    END IF;
END $$;

CREATE FUNCTION get_items()
RETURNS TABLE (id integer)
LANGUAGE sql AS $$ SELECT 1 $$;

REVOKE EXECUTE ON FUNCTION get_items() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION get_items() TO app_user;
