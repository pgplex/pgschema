CREATE POLICY user_write ON users FOR INSERT TO "App_Admin" WITH CHECK (true);

ALTER POLICY user_read ON users TO "App_Admin", "app-reader";

ALTER POLICY user_tenant_isolation ON users TO testuser;
