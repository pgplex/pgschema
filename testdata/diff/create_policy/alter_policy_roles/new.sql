DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'app-reader') THEN
        CREATE ROLE "app-reader";
    END IF;
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'App_Admin') THEN
        CREATE ROLE "App_Admin";
    END IF;
END $$;

CREATE TABLE users (
    id SERIAL PRIMARY KEY,
    name VARCHAR(100) NOT NULL,
    tenant_id INTEGER NOT NULL
);

ALTER TABLE users ENABLE ROW LEVEL SECURITY;

-- Changed the roles from PUBLIC to specific roles
CREATE POLICY user_tenant_isolation ON users
    FOR ALL
    TO testuser
    USING (tenant_id = current_setting('app.current_tenant')::INTEGER);

-- Role names that need quoting
CREATE POLICY user_read ON users
    FOR SELECT
    TO "App_Admin", "app-reader"
    USING (true);

CREATE POLICY user_write ON users
    FOR INSERT
    TO "App_Admin"
    WITH CHECK (true);
