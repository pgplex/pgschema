DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'app_user') THEN
        CREATE ROLE app_user;
    END IF;
END $$;

-- Issue #753: the return type change drops and recreates the function, which
-- discards its ACL, so the unchanged grant and revoke must be re-issued.
CREATE FUNCTION get_items()
RETURNS TABLE (id integer, name text)
LANGUAGE sql AS $$ SELECT 1, 'a' $$;

REVOKE EXECUTE ON FUNCTION get_items() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION get_items() TO app_user;
