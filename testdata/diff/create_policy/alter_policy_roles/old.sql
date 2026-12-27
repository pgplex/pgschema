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

CREATE POLICY user_tenant_isolation ON users
    FOR ALL
    TO PUBLIC
    USING (tenant_id = current_setting('app.current_tenant')::INTEGER);

CREATE POLICY user_read ON users
    FOR SELECT
    TO "app-reader"
    USING (true);
