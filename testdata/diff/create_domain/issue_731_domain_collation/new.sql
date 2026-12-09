DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'app_role') THEN
        CREATE ROLE app_role;
    END IF;
END $$;

CREATE DOMAIN short_code AS varchar(8) COLLATE "C" DEFAULT 'xx' NOT NULL CHECK (length(VALUE) > 1);
COMMENT ON DOMAIN short_code IS 'Short codes for lookup keys.';
GRANT USAGE ON DOMAIN short_code TO app_role;
REVOKE USAGE ON DOMAIN short_code FROM PUBLIC;
