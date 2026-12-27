package apply

import (
	"context"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	planCmd "github.com/pgplex/pgschema/cmd/plan"
	"github.com/pgplex/pgschema/cmd/util"
	"github.com/pgplex/pgschema/internal/plan"
	"github.com/pgplex/pgschema/internal/postgres"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	// sharedEmbeddedPG is a shared embedded PostgreSQL instance used across all integration tests
	// to significantly improve test performance by avoiding repeated startup/teardown
	sharedEmbeddedPG *postgres.EmbeddedPostgres
)

// TestMain sets up shared resources for all tests in this package
func TestMain(m *testing.M) {
	// Create shared embedded postgres instance for all integration tests
	// This dramatically improves test performance by reusing the same instance
	sharedEmbeddedPG = testutil.SetupPostgres(nil)
	defer sharedEmbeddedPG.Stop()

	m.Run()
}

// TestApplyCommand_TransactionRollback verifies that the apply command uses proper
// transaction mode. If any statement fails in the middle of execution, the entire
// transaction should be rolled back and no partial changes should be applied.
//
// The test:
// 1. Generates a valid migration plan from a valid desired state schema
// 2. Manually injects a failing SQL statement (invalid foreign key) into the plan
// 3. Applies the modified plan, which should fail and trigger rollback
// 4. Verifies all changes in the transaction group were rolled back
//
// The migration contains multiple statements that should all run in a single transaction:
// - ALTER TABLE users ADD COLUMN email (valid)
// - ALTER TABLE users ADD COLUMN status (valid)
// - CREATE TABLE posts with valid foreign key to users (valid)
// - CREATE TABLE products with valid foreign key to users (valid)
// - ALTER TABLE products ADD CONSTRAINT (invalid FK - injected, causes failure)
//
// When the last statement fails, all statements in the transaction group should be rolled back,
// including the successful column additions and table creations.
func TestApplyCommand_TransactionRollback(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	ctx := context.Background()
	var err error

	// Start PostgreSQL container
	embeddedPG := testutil.SetupPostgres(t)
	defer embeddedPG.Stop()
	conn, host, port, dbname, user, password := testutil.ConnectToPostgres(t, embeddedPG)
	defer conn.Close()

	// Create container struct to match old API for minimal changes
	container := &struct {
		Conn     *sql.DB
		Host     string
		Port     int
		DBName   string
		User     string
		Password string
	}{
		Conn:     conn,
		Host:     host,
		Port:     port,
		DBName:   dbname,
		User:     user,
		Password: password,
	}

	// Setup database with initial schema

	initialSQL := `
		CREATE TABLE users (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL
		);

		INSERT INTO users (name) VALUES ('Alice'), ('Bob');
	`
	_, err = conn.ExecContext(ctx, initialSQL)
	if err != nil {
		t.Fatalf("Failed to setup initial schema: %v", err)
	}

	// Verify no email column exists initially
	var emailColumnExists bool
	err = conn.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'users' AND column_name = 'email'
		)
	`).Scan(&emailColumnExists)
	if err != nil {
		t.Fatalf("Failed to check if email column exists: %v", err)
	}
	if emailColumnExists {
		t.Fatal("Email column should not exist initially")
	}

	// Create desired state schema file that will generate a valid migration
	// We'll manually inject a failing statement into the plan later to test rollback
	tmpDir := t.TempDir()
	desiredStateFile := filepath.Join(tmpDir, "desired_state.sql")
	// This desired state will generate a migration that:
	// 1. Adds email column to users (valid)
	// 2. Adds status column to users (valid)
	// 3. Creates posts table with valid foreign key to users (valid)
	// 4. Creates products table with valid foreign key to users (valid)
	desiredStateSQL := `
		CREATE TABLE users (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			email VARCHAR(255),
			status VARCHAR(50) DEFAULT 'active'
		);

		CREATE TABLE posts (
			id SERIAL PRIMARY KEY,
			title VARCHAR(255) NOT NULL,
			user_id INTEGER REFERENCES users(id)
		);

		CREATE TABLE products (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			user_id INTEGER REFERENCES users(id)
		);
	`
	err = os.WriteFile(desiredStateFile, []byte(desiredStateSQL), 0644)
	if err != nil {
		t.Fatalf("Failed to write desired state file: %v", err)
	}

	// Get container connection details
	containerHost := container.Host
	portMapped := container.Port

	// First, generate and verify the migration plan
	planConfig := &planCmd.PlanConfig{
		Host:            containerHost,
		Port:            portMapped,
		DB:              container.DBName,
		User:            container.User,
		Password:        container.Password,
		Schema:          "public",
		File:            desiredStateFile,
		ApplicationName: "pgschema",
	}

	migrationPlan, err := planCmd.GeneratePlan(planConfig, sharedEmbeddedPG)
	if err != nil {
		t.Fatalf("Failed to generate migration plan: %v", err)
	}

	// Verify the planned SQL contains the expected valid statements
	plannedSQL := migrationPlan.ToSQL(plan.SQLFormatRaw)

	// Verify that the planned SQL contains our expected statements
	if !strings.Contains(plannedSQL, "ALTER TABLE users ADD COLUMN email") {
		t.Fatalf("Expected migration to contain 'ALTER TABLE users ADD COLUMN email', got: %s", plannedSQL)
	}
	if !strings.Contains(plannedSQL, "ALTER TABLE users ADD COLUMN status") {
		t.Fatalf("Expected migration to contain 'ALTER TABLE users ADD COLUMN status', got: %s", plannedSQL)
	}
	if !strings.Contains(plannedSQL, "CREATE TABLE IF NOT EXISTS posts") {
		t.Fatalf("Expected migration to contain 'CREATE TABLE IF NOT EXISTS posts', got: %s", plannedSQL)
	}
	if !strings.Contains(plannedSQL, "CREATE TABLE IF NOT EXISTS products") {
		t.Fatalf("Expected migration to contain 'CREATE TABLE IF NOT EXISTS products', got: %s", plannedSQL)
	}

	t.Log("Valid migration plan generated - now injecting failing statement to test rollback")

	// Manually inject a failing SQL statement to test transaction rollback
	// We inject an invalid foreign key constraint that references a nonexistent table
	// This ensures the plan generation succeeds (valid desired state) but apply fails (rollback test)
	if len(migrationPlan.Groups) == 0 {
		t.Fatal("Expected at least one execution group in the migration plan")
	}

	// Add the failing statement to the last execution group
	// This will cause the entire transaction group to roll back when it fails
	lastGroupIdx := len(migrationPlan.Groups) - 1
	failingStep := plan.Step{
		SQL:       "ALTER TABLE products ADD CONSTRAINT products_invalid_fk FOREIGN KEY (user_id) REFERENCES nonexistent_users (id);",
		Type:      "table",
		Operation: "alter",
		Path:      "public.products",
	}
	migrationPlan.Groups[lastGroupIdx].Steps = append(
		migrationPlan.Groups[lastGroupIdx].Steps,
		failingStep,
	)

	t.Log("Injected failing statement into migration plan")

	// Apply the modified plan directly using ApplyMigration
	applyConfig := &ApplyConfig{
		Host:            containerHost,
		Port:            portMapped,
		DB:              container.DBName,
		User:            container.User,
		Password:        container.Password,
		Schema:          "public",
		Plan:            migrationPlan, // Use pre-generated plan with injected failure
		AutoApprove:     true,
		NoColor:         false,
		Quiet:           true, // Suppress output in tests
		LockTimeout:     "",
		ApplicationName: "pgschema",
	}

	// Call ApplyMigration directly (no need for JSON file or embedded postgres)
	err = ApplyMigration(applyConfig, nil)
	if err == nil {
		t.Fatal("Expected apply command to fail due to invalid DDL, but it succeeded")
	}

	// Verify that ALL changes in the same transaction group were rolled back
	// Check that email column was NOT added to users table (should be rolled back)
	err = conn.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'users' AND column_name = 'email'
		)
	`).Scan(&emailColumnExists)
	if err != nil {
		t.Fatalf("Failed to check if email column exists after failed apply: %v", err)
	}
	if emailColumnExists {
		t.Fatal("Email column should not exist after failed transaction - rollback did not work properly")
	}

	// Check that status column was NOT added to users table (should be rolled back)
	var statusColumnExists bool
	err = conn.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'users' AND column_name = 'status'
		)
	`).Scan(&statusColumnExists)
	if err != nil {
		t.Fatalf("Failed to check if status column exists after failed apply: %v", err)
	}
	if statusColumnExists {
		t.Fatal("Status column should not exist after failed transaction - rollback did not work properly")
	}

	// Verify posts table was NOT created (should be rolled back)
	var postsTableExists bool
	err = conn.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.tables
			WHERE table_name = 'posts'
		)
	`).Scan(&postsTableExists)
	if err != nil {
		t.Fatalf("Failed to check if posts table exists after failed apply: %v", err)
	}
	if postsTableExists {
		t.Fatal("Posts table should not exist after failed transaction - rollback did not work properly")
	}

	// Verify products table was NOT created (this was the failing statement)
	var productsTableExists bool
	err = conn.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.tables
			WHERE table_name = 'products'
		)
	`).Scan(&productsTableExists)
	if err != nil {
		t.Fatalf("Failed to check if products table exists after failed apply: %v", err)
	}
	if productsTableExists {
		t.Fatal("Products table should not exist after failed transaction")
	}

	// Verify the database is exactly in its original state
	var userColumnCount int
	err = conn.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM information_schema.columns
		WHERE table_name = 'users'
	`).Scan(&userColumnCount)
	if err != nil {
		t.Fatalf("Failed to count columns in users table: %v", err)
	}
	if userColumnCount != 2 {
		t.Fatalf("Expected users table to have exactly 2 columns (id, name), but found %d", userColumnCount)
	}

	var tableCount int
	err = conn.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM information_schema.tables
		WHERE table_schema = 'public' AND table_type = 'BASE TABLE'
	`).Scan(&tableCount)
	if err != nil {
		t.Fatalf("Failed to count tables: %v", err)
	}
	if tableCount != 1 {
		t.Fatalf("Expected exactly 1 table (users), but found %d", tableCount)
	}

	t.Log("Transaction rollback verified successfully")
}

// TestApplyCommand_CreateIndexConcurrently verifies that CREATE INDEX CONCURRENTLY
// works correctly when mixed with other DDL statements.
//
// The plan detects non-transactional DDL (CREATE INDEX CONCURRENTLY) and executes
// all statements individually to avoid PostgreSQL's implicit transaction block.
//
// This test verifies that mixed transactional and non-transactional DDL can be
// applied successfully without the "cannot run inside a transaction block" error.
func TestApplyCommand_CreateIndexConcurrently(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	ctx := context.Background()
	var err error

	// Start PostgreSQL container
	embeddedPG := testutil.SetupPostgres(t)
	defer embeddedPG.Stop()
	conn, host, port, dbname, user, password := testutil.ConnectToPostgres(t, embeddedPG)
	defer conn.Close()

	// Create container struct to match old API for minimal changes
	container := &struct {
		Conn     *sql.DB
		Host     string
		Port     int
		DBName   string
		User     string
		Password string
	}{
		Conn:     conn,
		Host:     host,
		Port:     port,
		DBName:   dbname,
		User:     user,
		Password: password,
	}

	// Setup database with initial schema

	initialSQL := `
		CREATE TABLE users (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL
		);

		INSERT INTO users (name) VALUES ('Alice'), ('Bob'), ('Charlie');
	`
	_, err = conn.ExecContext(ctx, initialSQL)
	if err != nil {
		t.Fatalf("Failed to setup initial schema: %v", err)
	}

	// Create desired state schema file that will generate a migration with mixed DDL
	tmpDir := t.TempDir()
	desiredStateFile := filepath.Join(tmpDir, "desired_state.sql")
	// This desired state will generate a migration that contains:
	// 1. ALTER TABLE to add email column (transactional)
	// 2. CREATE INDEX CONCURRENTLY on the email column (non-transactional)
	// 3. CREATE TABLE for products (transactional)
	desiredStateSQL := `
		CREATE TABLE users (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			email VARCHAR(255),
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
		);

		CREATE INDEX idx_users_email ON public.users USING btree (email);
		CREATE INDEX idx_users_created_at ON public.users USING btree (created_at);

		CREATE TABLE products (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			price DECIMAL(10, 2)
		);
	`
	err = os.WriteFile(desiredStateFile, []byte(desiredStateSQL), 0644)
	if err != nil {
		t.Fatalf("Failed to write desired state file: %v", err)
	}

	// Get container connection details
	containerHost := container.Host
	portMapped := container.Port

	// First, generate and verify the migration plan
	planConfig := &planCmd.PlanConfig{
		Host:            containerHost,
		Port:            portMapped,
		DB:              container.DBName,
		User:            container.User,
		Password:        container.Password,
		Schema:          "public",
		File:            desiredStateFile,
		ApplicationName: "pgschema",
	}

	migrationPlan, err := planCmd.GeneratePlan(planConfig, sharedEmbeddedPG)
	if err != nil {
		t.Fatalf("Failed to generate migration plan: %v", err)
	}

	// Verify the planned SQL contains the expected statements
	plannedSQL := migrationPlan.ToSQL(plan.SQLFormatRaw)

	// Verify that the planned SQL contains our expected statements
	if !strings.Contains(plannedSQL, "ALTER TABLE users ADD COLUMN email") {
		t.Fatalf("Expected migration to contain 'ALTER TABLE users ADD COLUMN email', got: %s", plannedSQL)
	}
	if !strings.Contains(plannedSQL, "ALTER TABLE users ADD COLUMN created_at") {
		t.Fatalf("Expected migration to contain 'ALTER TABLE users ADD COLUMN created_at', got: %s", plannedSQL)
	}
	if !strings.Contains(plannedSQL, "CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_users_email") {
		t.Fatalf("Expected migration to contain 'CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_users_email', got: %s", plannedSQL)
	}
	if !strings.Contains(plannedSQL, "CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_users_created_at") {
		t.Fatalf("Expected migration to contain 'CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_users_created_at', got: %s", plannedSQL)
	}
	if !strings.Contains(plannedSQL, "CREATE TABLE IF NOT EXISTS products") {
		t.Fatalf("Expected migration to contain 'CREATE TABLE IF NOT EXISTS products', got: %s", plannedSQL)
	}

	t.Log("Migration plan verified - contains mixed transactional and non-transactional DDL")

	// Apply the plan directly using ApplyMigration
	applyConfig := &ApplyConfig{
		Host:            containerHost,
		Port:            portMapped,
		DB:              container.DBName,
		User:            container.User,
		Password:        container.Password,
		Schema:          "public",
		Plan:            migrationPlan, // Use pre-generated plan
		AutoApprove:     true,
		NoColor:         false,
		Quiet:           true, // Suppress output in tests
		LockTimeout:     "",
		ApplicationName: "pgschema",
	}

	// Call ApplyMigration directly (no need for JSON file or additional embedded postgres)
	err = ApplyMigration(applyConfig, nil)
	if err != nil {
		t.Fatalf("Expected apply command to succeed, but it failed with error: %v", err)
	}

	t.Log("Apply command succeeded - CREATE INDEX CONCURRENTLY now works!")

	// Verify that all changes were applied successfully
	// Check that email column was added to users table
	var emailColumnExists bool
	err = conn.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'users' AND column_name = 'email'
		)
	`).Scan(&emailColumnExists)
	if err != nil {
		t.Fatalf("Failed to check if email column exists after apply: %v", err)
	}
	if !emailColumnExists {
		t.Fatal("Email column should exist after successful apply")
	}

	// Verify created_at column was added
	var createdAtColumnExists bool
	err = conn.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'users' AND column_name = 'created_at'
		)
	`).Scan(&createdAtColumnExists)
	if err != nil {
		t.Fatalf("Failed to check if created_at column exists: %v", err)
	}
	if !createdAtColumnExists {
		t.Fatal("created_at column should exist after successful apply")
	}

	// Verify products table was created
	var tableExists bool
	err = conn.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.tables
			WHERE table_name = 'products'
		)
	`).Scan(&tableExists)
	if err != nil {
		t.Fatalf("Failed to check if products table exists: %v", err)
	}
	if !tableExists {
		t.Fatal("products table should exist after successful apply")
	}

	// Verify indexes were created with CONCURRENTLY
	var indexCount int
	err = conn.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM pg_indexes
		WHERE tablename = 'users' AND indexname LIKE 'idx_users_%'
	`).Scan(&indexCount)
	if err != nil {
		t.Fatalf("Failed to check index count: %v", err)
	}
	if indexCount != 2 {
		t.Fatalf("Expected 2 indexes to be created, but found %d", indexCount)
	}

	// Verify we can insert data using the new columns
	_, err = conn.ExecContext(ctx, `
		INSERT INTO users (name, email, created_at)
		VALUES ('Test User', 'test@example.com', NOW())
	`)
	if err != nil {
		t.Fatalf("Failed to insert data with new columns: %v", err)
	}
}

// TestApplyCommand_WithPlanFile verifies that the apply command can apply changes
// from a pre-generated JSON plan file using the --plan flag.
//
// This test simulates a workflow where:
// 1. A plan is generated and saved to a JSON file
// 2. The plan file is later applied using `apply --plan`
//
// This workflow is common in CI/CD pipelines where plan generation and
// application happen in separate stages for review and approval.
func TestApplyCommand_WithPlanFile(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	ctx := context.Background()
	var err error

	// Start PostgreSQL container
	embeddedPG := testutil.SetupPostgres(t)
	defer embeddedPG.Stop()
	conn, host, port, dbname, user, password := testutil.ConnectToPostgres(t, embeddedPG)
	defer conn.Close()

	// Create container struct to match old API for minimal changes
	container := &struct {
		Conn     *sql.DB
		Host     string
		Port     int
		DBName   string
		User     string
		Password string
	}{
		Conn:     conn,
		Host:     host,
		Port:     port,
		DBName:   dbname,
		User:     user,
		Password: password,
	}

	// Setup database with initial schema

	initialSQL := `
		CREATE TABLE users (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL
		);
	`
	_, err = conn.ExecContext(ctx, initialSQL)
	if err != nil {
		t.Fatalf("Failed to setup initial schema: %v", err)
	}

	// Create desired state schema file
	tmpDir := t.TempDir()
	desiredStateFile := filepath.Join(tmpDir, "desired_state.sql")
	desiredStateSQL := `
		CREATE TABLE users (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			email VARCHAR(255),
			created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
		);

		CREATE INDEX idx_users_email ON public.users USING btree (email);

		CREATE TABLE products (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			price DECIMAL(10, 2)
		);
	`
	err = os.WriteFile(desiredStateFile, []byte(desiredStateSQL), 0644)
	if err != nil {
		t.Fatalf("Failed to write desired state file: %v", err)
	}

	// Get container connection details
	containerHost := container.Host
	portMapped := container.Port

	// Step 1: Generate plan and save to JSON file
	planConfig := &planCmd.PlanConfig{
		Host:            containerHost,
		Port:            portMapped,
		DB:              container.DBName,
		User:            container.User,
		Password:        container.Password,
		Schema:          "public",
		File:            desiredStateFile,
		ApplicationName: "pgschema",
	}

	migrationPlan, err := planCmd.GeneratePlan(planConfig, sharedEmbeddedPG)
	if err != nil {
		t.Fatalf("Failed to generate migration plan: %v", err)
	}

	// Step 2: Apply the plan directly using ApplyMigration
	applyConfig := &ApplyConfig{
		Host:            containerHost,
		Port:            portMapped,
		DB:              container.DBName,
		User:            container.User,
		Password:        container.Password,
		Schema:          "public",
		Plan:            migrationPlan, // Use pre-generated plan
		AutoApprove:     true,
		NoColor:         false,
		Quiet:           true, // Suppress output in tests
		LockTimeout:     "",
		ApplicationName: "pgschema",
	}

	// Call ApplyMigration directly (no need for JSON file)
	err = ApplyMigration(applyConfig, nil)
	if err != nil {
		t.Fatalf("Failed to apply plan from file: %v", err)
	}

	t.Log("Plan applied successfully from JSON file")

	// Step 3: Verify all changes were applied
	// Check that email column was added
	var emailColumnExists bool
	err = conn.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'users' AND column_name = 'email'
		)
	`).Scan(&emailColumnExists)
	if err != nil {
		t.Fatalf("Failed to check if email column exists: %v", err)
	}
	if !emailColumnExists {
		t.Fatal("Email column should exist after applying plan")
	}

	// Check that created_at column was added
	var createdAtColumnExists bool
	err = conn.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'users' AND column_name = 'created_at'
		)
	`).Scan(&createdAtColumnExists)
	if err != nil {
		t.Fatalf("Failed to check if created_at column exists: %v", err)
	}
	if !createdAtColumnExists {
		t.Fatal("created_at column should exist after applying plan")
	}

	// Check that products table was created
	var productsTableExists bool
	err = conn.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.tables
			WHERE table_name = 'products'
		)
	`).Scan(&productsTableExists)
	if err != nil {
		t.Fatalf("Failed to check if products table exists: %v", err)
	}
	if !productsTableExists {
		t.Fatal("products table should exist after applying plan")
	}

	// Check that index was created
	var indexExists bool
	err = conn.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM pg_indexes
			WHERE tablename = 'users' AND indexname = 'idx_users_email'
		)
	`).Scan(&indexExists)
	if err != nil {
		t.Fatalf("Failed to check if index exists: %v", err)
	}
	if !indexExists {
		t.Fatal("idx_users_email index should exist after applying plan")
	}

	t.Log("All schema changes from plan file applied and verified successfully")
}

// TestApplyCommand_FingerprintMismatch verifies that the apply command correctly
// detects and rejects plans when the database schema has been modified after plan generation.
//
// The test simulates this scenario:
// 1. Create initial schema with users table
// 2. Generate a plan to add email column
// 3. Make out-of-band change (add phone column) to simulate concurrent modification
// 4. Try to apply the original plan - should fail with fingerprint mismatch
//
// This ensures that plans are not applied to databases that have been modified
// since the plan was generated, preventing potential conflicts.
func TestApplyCommand_FingerprintMismatch(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	ctx := context.Background()
	var err error

	// Start PostgreSQL container
	embeddedPG := testutil.SetupPostgres(t)
	defer embeddedPG.Stop()
	conn, host, port, dbname, user, password := testutil.ConnectToPostgres(t, embeddedPG)
	defer conn.Close()

	// Create container struct to match old API for minimal changes
	container := &struct {
		Conn     *sql.DB
		Host     string
		Port     int
		DBName   string
		User     string
		Password string
	}{
		Conn:     conn,
		Host:     host,
		Port:     port,
		DBName:   dbname,
		User:     user,
		Password: password,
	}

	// Setup database with initial schema

	initialSQL := `
		CREATE TABLE users (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL
		);

		INSERT INTO users (name) VALUES ('Alice'), ('Bob');
	`
	_, err = conn.ExecContext(ctx, initialSQL)
	if err != nil {
		t.Fatalf("Failed to setup initial schema: %v", err)
	}

	// Verify initial state - only id and name columns
	var columnCount int
	err = conn.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM information_schema.columns
		WHERE table_name = 'users'
	`).Scan(&columnCount)
	if err != nil {
		t.Fatalf("Failed to count initial columns: %v", err)
	}
	if columnCount != 2 {
		t.Fatalf("Expected 2 columns initially, got %d", columnCount)
	}

	// Create desired state schema file that will add email column
	tmpDir := t.TempDir()
	desiredStateFile := filepath.Join(tmpDir, "desired_state.sql")
	desiredStateSQL := `
		CREATE TABLE users (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			email VARCHAR(255)
		);
	`
	err = os.WriteFile(desiredStateFile, []byte(desiredStateSQL), 0644)
	if err != nil {
		t.Fatalf("Failed to write desired state file: %v", err)
	}

	// Get container connection details
	containerHost := container.Host
	portMapped := container.Port

	// Generate migration plan to add email column
	planConfig := &planCmd.PlanConfig{
		Host:            containerHost,
		Port:            portMapped,
		DB:              container.DBName,
		User:            container.User,
		Password:        container.Password,
		Schema:          "public",
		File:            desiredStateFile,
		ApplicationName: "pgschema",
	}

	migrationPlan, err := planCmd.GeneratePlan(planConfig, sharedEmbeddedPG)
	if err != nil {
		t.Fatalf("Failed to generate migration plan: %v", err)
	}

	// Verify the plan includes fingerprint and contains expected changes
	if migrationPlan.SourceFingerprint == nil {
		t.Fatal("Expected plan to include source fingerprint, but it was nil")
	}

	plannedSQL := migrationPlan.ToSQL(plan.SQLFormatRaw)
	if !strings.Contains(plannedSQL, "ALTER TABLE users ADD COLUMN email") {
		t.Fatalf("Expected migration to contain 'ALTER TABLE users ADD COLUMN email', got: %s", plannedSQL)
	}

	t.Log("Migration plan generated successfully with fingerprint")

	// Make out-of-band schema change to simulate concurrent modification
	// This will change the database schema and invalidate the plan's fingerprint
	outOfBandSQL := `ALTER TABLE users ADD COLUMN phone VARCHAR(20);`
	_, err = conn.ExecContext(ctx, outOfBandSQL)
	if err != nil {
		t.Fatalf("Failed to apply out-of-band schema change: %v", err)
	}

	// Verify phone column was added
	var phoneColumnExists bool
	err = conn.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'users' AND column_name = 'phone'
		)
	`).Scan(&phoneColumnExists)
	if err != nil {
		t.Fatalf("Failed to check if phone column exists: %v", err)
	}
	if !phoneColumnExists {
		t.Fatal("Phone column should exist after out-of-band change")
	}

	t.Log("Out-of-band schema change applied successfully (added phone column)")

	// Attempt to apply the plan directly - should fail with fingerprint mismatch
	applyConfig := &ApplyConfig{
		Host:            containerHost,
		Port:            portMapped,
		DB:              container.DBName,
		User:            container.User,
		Password:        container.Password,
		Schema:          "public",
		Plan:            migrationPlan, // Use pre-generated plan with old fingerprint
		AutoApprove:     true,
		NoColor:         false,
		Quiet:           true, // Suppress output in tests
		LockTimeout:     "",
		ApplicationName: "pgschema",
	}

	// Call ApplyMigration - should fail due to fingerprint mismatch
	err = ApplyMigration(applyConfig, nil)
	if err == nil {
		t.Fatal("Expected apply command to fail due to fingerprint mismatch, but it succeeded")
	}

	// Verify error message mentions fingerprint mismatch
	errorMsg := err.Error()
	if !strings.Contains(errorMsg, "fingerprint mismatch") {
		t.Fatalf("Expected error to mention 'fingerprint mismatch', got: %s", errorMsg)
	}
	if !strings.Contains(errorMsg, "schema fingerprint mismatch") {
		t.Fatalf("Expected error to mention 'schema fingerprint mismatch', got: %s", errorMsg)
	}

	// Verify that the database is in the expected state:
	// - phone column exists (from out-of-band change)
	// - email column does NOT exist (original plan was not applied)
	err = conn.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'users' AND column_name = 'phone'
		)
	`).Scan(&phoneColumnExists)
	if err != nil {
		t.Fatalf("Failed to check phone column after failed apply: %v", err)
	}
	if !phoneColumnExists {
		t.Fatal("Phone column should still exist after failed apply")
	}

	var emailColumnExists bool
	err = conn.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'users' AND column_name = 'email'
		)
	`).Scan(&emailColumnExists)
	if err != nil {
		t.Fatalf("Failed to check email column after failed apply: %v", err)
	}
	if emailColumnExists {
		t.Fatal("Email column should NOT exist after failed apply due to fingerprint mismatch")
	}

	// Verify we now have 3 columns (id, name, phone)
	err = conn.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM information_schema.columns
		WHERE table_name = 'users'
	`).Scan(&columnCount)
	if err != nil {
		t.Fatalf("Failed to count columns after failed apply: %v", err)
	}
	if columnCount != 3 {
		t.Fatalf("Expected 3 columns after failed apply (id, name, phone), got %d", columnCount)
	}

	t.Log("Fingerprint validation successfully prevented applying outdated plan to modified database")
}

// TestApplyCommand_FingerprintMismatchOnRows applies a plan file after the
// rows of a table listed under [data] changed. The plan shows each row it
// changes with the values it read, so a row that is no longer what the plan
// read makes the plan stale like a changed schema does: apply must stop on
// the fingerprint, before it runs anything.
func TestApplyCommand_FingerprintMismatchOnRows(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	embeddedPG := testutil.SetupPostgres(t)
	defer embeddedPG.Stop()
	conn, host, port, dbname, user, password := testutil.ConnectToPostgres(t, embeddedPG)
	defer conn.Close()

	const (
		listed       = "[data]\ntables = ['country']\n"
		ignoringNote = "[data]\ntables = ['country']\nignore_columns = ['note']\n"
		ignoringName = "[data]\ntables = ['country']\nignore_columns = ['name']\n"

		// The target database and the schema files, unless a case has its own.
		current = `
			CREATE TABLE country (code text PRIMARY KEY, name text, note text);
			INSERT INTO country VALUES ('NZ', 'New Zealand', 'n'), ('CI', 'Ivory Coast', 'n'), ('AU', 'Australia', 'n');`
		desired = `
			CREATE TABLE country (code text PRIMARY KEY, name text, note text);
			INSERT INTO country VALUES ('NZ', 'Aotearoa New Zealand', 'n'), ('FR', 'France', 'n'), ('AU', 'Australia', 'n');`
		rowChanges = "  rows: 1 to add, 1 to modify, 1 to drop\n"
	)
	var (
		columns   = []string{"country.code", "country.name", "country.note"}
		untouched = []string{"AU=Australia/n", "CI=Ivory Coast/n", "NZ=New Zealand/n"}
	)

	tests := []struct {
		name string
		// current is the target database before plan and desired the schema
		// files; wantPlan is in the summary and wantSQL among the statements.
		current, desired  string
		wantPlan, wantSQL string
		// planConfig and applyConfig are the pgschema.toml of plan and of apply.
		planConfig, applyConfig string
		// mutate runs on another connection between plan and apply.
		mutate string
		// wantError is empty when apply must succeed. Otherwise the error has
		// to contain it, and the database must be what mutate left: wantColumns
		// are the columns of the schema, wantRows the rows of country.
		wantError   string
		wantColumns []string
		wantRows    []string
	}{
		{
			// The plan changes the schema too, so that what did not run
			// includes a statement that is not a row change.
			name:    "a row the plan changes was changed and a row was added",
			current: current,
			desired: `
				CREATE TABLE country (code text PRIMARY KEY, name text, note text, active boolean);
				INSERT INTO country (code, name, note) VALUES ('NZ', 'Aotearoa New Zealand', 'n'), ('FR', 'France', 'n'), ('AU', 'Australia', 'n');`,
			wantPlan: rowChanges, wantSQL: "ALTER TABLE country ADD COLUMN active boolean;",
			planConfig: listed, applyConfig: listed,
			mutate: `UPDATE country SET name = 'Changed By Someone Else', note = 'edited after plan' WHERE code = 'NZ';
				INSERT INTO country VALUES ('DE', 'Germany', 'added after plan');`,
			wantError:   "schema fingerprint mismatch",
			wantColumns: columns,
			wantRows:    []string{"AU=Australia/n", "CI=Ivory Coast/n", "DE=Germany/added after plan", "NZ=Changed By Someone Else/edited after plan"},
		},
		{
			name:    "only a row the plan leaves alone was changed",
			current: current, desired: desired, wantPlan: rowChanges,
			planConfig: listed, applyConfig: listed,
			mutate:      `UPDATE country SET note = 'edited after plan' WHERE code = 'AU';`,
			wantError:   "schema fingerprint mismatch",
			wantColumns: columns,
			wantRows:    []string{"AU=Australia/edited after plan", "CI=Ivory Coast/n", "NZ=New Zealand/n"},
		},
		{
			name:    "nothing was changed",
			current: current, desired: desired, wantPlan: rowChanges,
			planConfig: listed, applyConfig: listed,
			wantColumns: columns,
			wantRows:    []string{"AU=Australia/n", "FR=France/n", "NZ=Aotearoa New Zealand/n"},
		},
		{
			name:    "only an ignored column was changed",
			current: current, desired: desired, wantPlan: rowChanges,
			planConfig: ignoringNote, applyConfig: ignoringNote,
			mutate:      `UPDATE country SET note = 'edited after plan' WHERE code IN ('AU', 'NZ');`,
			wantColumns: columns,
			wantRows:    []string{"AU=Australia/edited after plan", "FR=France/", "NZ=Aotearoa New Zealand/edited after plan"},
		},
		{
			name:    "apply runs without the [data] table of the plan",
			current: current, desired: desired, wantPlan: rowChanges,
			planConfig: listed, applyConfig: "",
			wantError:   "Run plan and apply with the pgschema.toml that the plan was made with (see --config); a plan made without it would leave the rows alone.",
			wantColumns: columns,
			wantRows:    untouched,
		},
		{
			// The table is not there when the plan is made, so the fingerprint
			// of the plan has no rows in it, and it is the new table that makes
			// it differ. Apply with the right pgschema.toml would stop as well:
			// what the note says to do has to work here too.
			name:    "apply runs without [data] for a plan that creates the table, after the schema changed",
			current: "", desired: desired, wantPlan: "  rows: 3 to add\n",
			planConfig: listed, applyConfig: "",
			mutate:      `CREATE TABLE audit_log (id integer);`,
			wantError:   "Run plan and apply with the pgschema.toml that the plan was made with (see --config); a plan made without it would leave the rows alone.",
			wantColumns: []string{"audit_log.id"},
		},
		{
			// Plan read (code, name) and apply reads (code, note), which hold
			// the same values in every row: the fingerprints differ only by the
			// names of the columns hashed with the rows. The sentence asserted
			// is in every mismatch under a configuration that lists a table;
			// the case is about apply stopping at all. The unit case "another
			// column ignored, with the same values" shows the same on the hash.
			name: "apply ignores another column than the plan, with the same values",
			current: `
				CREATE TABLE country (code text PRIMARY KEY, name text, note text);
				INSERT INTO country VALUES ('NZ', 'n', 'n'), ('CI', 'n', 'n'), ('AU', 'n', 'n');`,
			desired: `
				CREATE TABLE country (code text PRIMARY KEY, name text, note text);
				INSERT INTO country VALUES ('NZ', 'Aotearoa New Zealand', 'n'), ('FR', 'France', 'n'), ('AU', 'n', 'n');`,
			wantPlan:   rowChanges,
			planConfig: ignoringNote, applyConfig: ignoringName,
			wantError:   "or when [data] is not what it was for the plan",
			wantColumns: columns,
			wantRows:    []string{"AU=n/n", "CI=n/n", "NZ=n/n"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := conn.Exec("DROP SCHEMA public CASCADE; CREATE SCHEMA public;" + tt.current)
			require.NoError(t, err)

			tmpDir := t.TempDir()
			schemaFile := filepath.Join(tmpDir, "schema.sql")
			require.NoError(t, os.WriteFile(schemaFile, []byte(tt.desired), 0644))
			planConfigFile := filepath.Join(tmpDir, "plan.toml")
			require.NoError(t, os.WriteFile(planConfigFile, []byte(tt.planConfig), 0644))
			applyConfigFile := filepath.Join(tmpDir, "apply.toml")
			require.NoError(t, os.WriteFile(applyConfigFile, []byte(tt.applyConfig), 0644))

			generatedPlan, err := planCmd.GeneratePlan(&planCmd.PlanConfig{
				Host: host, Port: port, DB: dbname, User: user, Password: password,
				Schema: "public", File: schemaFile, ConfigFile: planConfigFile, ApplicationName: "pgschema-test",
			}, sharedEmbeddedPG)
			require.NoError(t, err, "should generate plan")
			require.Contains(t, generatedPlan.HumanColored(false), tt.wantPlan)
			require.Contains(t, generatedPlan.ToSQL(plan.SQLFormatRaw), tt.wantSQL)

			// Through a plan file, as apply --plan reads it.
			planJSON, err := generatedPlan.ToJSON()
			require.NoError(t, err)
			planFile := filepath.Join(tmpDir, "plan.json")
			require.NoError(t, os.WriteFile(planFile, []byte(planJSON), 0644))
			planData, err := os.ReadFile(planFile)
			require.NoError(t, err)
			loadedPlan, err := plan.FromJSON(planData)
			require.NoError(t, err, "should load plan from JSON")

			if tt.mutate != "" {
				_, err = conn.Exec(tt.mutate)
				require.NoError(t, err)
			}

			err = ApplyMigration(&ApplyConfig{
				Host: host, Port: port, DB: dbname, User: user, Password: password,
				Schema: "public", Plan: loadedPlan, ConfigFile: applyConfigFile,
				AutoApprove: true, NoColor: true, Quiet: true, ApplicationName: "pgschema-test",
			}, nil)
			if tt.wantError == "" {
				require.NoError(t, err, "apply from the plan file should succeed")
			} else {
				require.Error(t, err, "apply must stop: the database is not the one the plan read")
				require.Contains(t, err.Error(), "schema fingerprint mismatch")
				require.Contains(t, err.Error(), tt.wantError)
				t.Logf("apply stopped with:\n%v", err)
			}

			queryStrings := func(query string) []string {
				rows, err := conn.Query(query)
				require.NoError(t, err)
				defer rows.Close()
				var values []string
				for rows.Next() {
					var value string
					require.NoError(t, rows.Scan(&value))
					values = append(values, value)
				}
				require.NoError(t, rows.Err())
				return values
			}
			gotColumns := queryStrings(`SELECT table_name || '.' || column_name FROM information_schema.columns
				WHERE table_schema = 'public' ORDER BY table_name, ordinal_position`)
			require.Equal(t, tt.wantColumns, gotColumns)
			var gotRows []string
			if slices.Contains(gotColumns, "country.code") {
				gotRows = queryStrings("SELECT code || '=' || name || '/' || coalesce(note, '') FROM country ORDER BY code")
			}
			require.Equal(t, tt.wantRows, gotRows)
		})
	}
}

// TestApplyCommand_WaitDirective verifies that wait directives work correctly
// with concurrent index creation and provide progress monitoring.
func TestApplyCommand_WaitDirective(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	ctx := context.Background()
	var err error

	// Start PostgreSQL container
	embeddedPG := testutil.SetupPostgres(t)
	defer embeddedPG.Stop()
	conn, host, port, dbname, user, password := testutil.ConnectToPostgres(t, embeddedPG)
	defer conn.Close()

	// Create container struct to match old API for minimal changes
	container := &struct {
		Conn     *sql.DB
		Host     string
		Port     int
		DBName   string
		User     string
		Password string
	}{
		Conn:     conn,
		Host:     host,
		Port:     port,
		DBName:   dbname,
		User:     user,
		Password: password,
	}

	// Setup database with initial schema and data

	initialSQL := `
		CREATE TABLE users (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			email VARCHAR(255),
			status VARCHAR(50) DEFAULT 'active'
		);

		-- Insert a decent amount of data to make index creation take some time
		INSERT INTO users (name, email, status)
		SELECT
			'User ' || i,
			'user' || i || '@example.com',
			CASE WHEN i % 3 = 0 THEN 'inactive' ELSE 'active' END
		FROM generate_series(1, 50000) i;
	`
	_, err = conn.ExecContext(ctx, initialSQL)
	if err != nil {
		t.Fatalf("Failed to setup initial schema: %v", err)
	}

	// Create desired state schema file that will generate a concurrent index
	tmpDir := t.TempDir()
	desiredStateFile := filepath.Join(tmpDir, "desired_state.sql")
	desiredStateSQL := `
		CREATE TABLE users (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			email VARCHAR(255),
			status VARCHAR(50) DEFAULT 'active'
		);

		-- This will trigger a CREATE INDEX CONCURRENTLY with wait directive
		CREATE INDEX idx_users_email_status ON users (email, status);
	`

	err = os.WriteFile(desiredStateFile, []byte(desiredStateSQL), 0644)
	if err != nil {
		t.Fatalf("Failed to write desired state file: %v", err)
	}

	// Generate plan using sharedEmbeddedPG to avoid creating another embedded postgres instance
	planConfig := &planCmd.PlanConfig{
		Host:            container.Host,
		Port:            container.Port,
		DB:              container.DBName,
		User:            container.User,
		Password:        container.Password,
		Schema:          "public",
		File:            desiredStateFile,
		ApplicationName: "pgschema",
	}

	migrationPlan, err := planCmd.GeneratePlan(planConfig, sharedEmbeddedPG)
	if err != nil {
		t.Fatalf("Failed to generate plan: %v", err)
	}

	// Apply the plan directly using ApplyMigration
	applyConfig := &ApplyConfig{
		Host:            container.Host,
		Port:            container.Port,
		DB:              container.DBName,
		User:            container.User,
		Password:        container.Password,
		Schema:          "public",
		Plan:            migrationPlan, // Use pre-generated plan
		AutoApprove:     true,
		NoColor:         false,
		Quiet:           true, // Suppress output in tests
		LockTimeout:     "",
		ApplicationName: "pgschema",
	}

	// Call ApplyMigration directly (no need for JSON file)
	err = ApplyMigration(applyConfig, nil)
	if err != nil {
		t.Fatalf("Expected apply command to succeed, but it failed with error: %v", err)
	}

	// Verify that the index was created successfully
	var indexExists bool
	err = conn.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM pg_indexes
			WHERE indexname = 'idx_users_email_status'
		)
	`).Scan(&indexExists)
	if err != nil {
		t.Fatalf("Failed to check if index exists: %v", err)
	}
	if !indexExists {
		t.Fatal("Index idx_users_email_status should exist after successful apply")
	}

	// Verify that the index is valid (concurrent creation completed successfully)
	var indexValid bool
	err = conn.QueryRowContext(ctx, `
		SELECT i.indisvalid
		FROM pg_class c
		JOIN pg_index i ON c.oid = i.indexrelid
		WHERE c.relname = 'idx_users_email_status'
	`).Scan(&indexValid)
	if err != nil {
		t.Fatalf("Failed to check if index is valid: %v", err)
	}
	if !indexValid {
		t.Fatal("Index idx_users_email_status should be valid after wait directive completion")
	}
}

// TestApplyCommand_WithExternalPlanDatabase tests that apply command works with external plan database
func TestApplyCommand_WithExternalPlanDatabase(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	// Setup: Create two embedded postgres instances
	// One is the target database, one is the external plan database
	targetDB := testutil.SetupPostgres(t)
	defer targetDB.Stop()

	externalPlanDB := testutil.SetupPostgres(t)
	defer externalPlanDB.Stop()

	// Get connection details
	targetConn, targetHost, targetPort, targetDatabase, targetUser, targetPassword := testutil.ConnectToPostgres(t, targetDB)
	defer targetConn.Close()

	planHost, planPort, planDatabase, planUser, planPassword := externalPlanDB.GetConnectionDetails()

	// Create test schema file
	schemaSQL := `
CREATE TABLE departments (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX idx_departments_name ON departments(name);

CREATE TABLE employees (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL,
    department_id INTEGER REFERENCES departments(id),
    hired_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);
`

	tmpDir := t.TempDir()
	schemaFile := filepath.Join(tmpDir, "schema.sql")
	err := os.WriteFile(schemaFile, []byte(schemaSQL), 0644)
	if err != nil {
		t.Fatalf("Failed to write schema file: %v", err)
	}

	// Create plan config with external database
	planConfig := &planCmd.PlanConfig{
		Host:            targetHost,
		Port:            targetPort,
		DB:              targetDatabase,
		User:            targetUser,
		Password:        targetPassword,
		Schema:          "public",
		File:            schemaFile,
		ApplicationName: "pgschema-test",
		// External database configuration
		PlanDBHost:     planHost,
		PlanDBPort:     planPort,
		PlanDBDatabase: planDatabase,
		PlanDBUser:     planUser,
		PlanDBPassword: planPassword,
	}

	// Create external database provider
	provider, err := planCmd.CreateDesiredStateProvider(planConfig)
	if err != nil {
		t.Fatalf("Failed to create external database provider: %v", err)
	}
	defer provider.Stop()

	// Verify it's using external database (not embedded)
	_, ok := provider.(*postgres.ExternalDatabase)
	if !ok {
		t.Fatal("Provider should be ExternalDatabase when plan-host is provided")
	}

	// Create apply config
	applyConfig := &ApplyConfig{
		Host:            targetHost,
		Port:            targetPort,
		DB:              targetDatabase,
		User:            targetUser,
		Password:        targetPassword,
		Schema:          "public",
		File:            schemaFile,
		AutoApprove:     true, // Auto-approve for testing
		NoColor:         true,
		Quiet:           true, // Suppress output in tests
		ApplicationName: "pgschema-test",
	}

	// Apply migration using external database provider
	err = ApplyMigration(applyConfig, provider)
	if err != nil {
		t.Fatalf("Failed to apply migration: %v", err)
	}

	// Verify changes were applied to target database
	// Check that departments table exists
	var tableName string
	err = targetConn.QueryRow("SELECT tablename FROM pg_tables WHERE schemaname = 'public' AND tablename = 'departments'").Scan(&tableName)
	if err != nil {
		t.Fatalf("Failed to query departments table: %v", err)
	}
	if tableName != "departments" {
		t.Errorf("Expected table 'departments', got '%s'", tableName)
	}

	// Check that index exists
	var indexName string
	err = targetConn.QueryRow("SELECT indexname FROM pg_indexes WHERE schemaname = 'public' AND indexname = 'idx_departments_name'").Scan(&indexName)
	if err != nil {
		t.Fatalf("Failed to query index: %v", err)
	}
	if indexName != "idx_departments_name" {
		t.Errorf("Expected index 'idx_departments_name', got '%s'", indexName)
	}

	// Check that employees table exists with foreign key
	var employeeTableName string
	err = targetConn.QueryRow("SELECT tablename FROM pg_tables WHERE schemaname = 'public' AND tablename = 'employees'").Scan(&employeeTableName)
	if err != nil {
		t.Fatalf("Failed to query employees table: %v", err)
	}
	if employeeTableName != "employees" {
		t.Errorf("Expected table 'employees', got '%s'", employeeTableName)
	}

	// Verify foreign key constraint exists
	var constraintName string
	err = targetConn.QueryRow(`
		SELECT conname
		FROM pg_constraint
		WHERE conrelid = 'public.employees'::regclass
		AND contype = 'f'
	`).Scan(&constraintName)
	if err != nil {
		t.Fatalf("Failed to query foreign key constraint: %v", err)
	}
	if constraintName == "" {
		t.Error("Expected foreign key constraint on employees table")
	}
}

// TestApplyCommand_PlanMode_IgnoresPlanDBFlags tests that Plan Mode doesn't validate plan database flags
func TestApplyCommand_PlanMode_IgnoresPlanDBFlags(t *testing.T) {
	// Skip in short mode
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	// Setup target database
	targetDB := testutil.SetupPostgres(t)
	defer targetDB.Stop()

	targetHost, targetPort, targetDatabase, targetUser, targetPassword := targetDB.GetConnectionDetails()

	// Create a simple schema file
	schemaSQL := `
CREATE TABLE users (
    id SERIAL PRIMARY KEY,
    name TEXT NOT NULL
);
`

	tmpDir := t.TempDir()
	schemaFile := filepath.Join(tmpDir, "schema.sql")
	err := os.WriteFile(schemaFile, []byte(schemaSQL), 0644)
	require.NoError(t, err)

	// First, generate a plan using file mode (without external plan database)
	planConfig := &planCmd.PlanConfig{
		Host:            targetHost,
		Port:            targetPort,
		DB:              targetDatabase,
		User:            targetUser,
		Password:        targetPassword,
		Schema:          "public",
		File:            schemaFile,
		ApplicationName: "pgschema-test",
	}

	provider, err := planCmd.CreateDesiredStateProvider(planConfig)
	require.NoError(t, err, "should create provider")
	defer provider.Stop()

	generatedPlan, err := planCmd.GeneratePlan(planConfig, provider)
	require.NoError(t, err, "should generate plan")

	// Save plan to JSON file
	planJSON, err := generatedPlan.ToJSON()
	require.NoError(t, err, "should serialize plan to JSON")

	planFile := filepath.Join(tmpDir, "plan.json")
	err = os.WriteFile(planFile, []byte(planJSON), 0644)
	require.NoError(t, err, "should write plan file")

	// Now apply using Plan Mode with INVALID plan database flags set
	// This should NOT fail because Plan Mode shouldn't validate plan database flags
	config := &ApplyConfig{
		Host:            targetHost,
		Port:            targetPort,
		DB:              targetDatabase,
		User:            targetUser,
		Password:        targetPassword,
		Schema:          "public",
		AutoApprove:     true,
		NoColor:         true,
		Quiet:           true, // Suppress output in tests
		ApplicationName: "pgschema-test",
	}

	// Load the plan
	planData, err := os.ReadFile(planFile)
	require.NoError(t, err, "should read plan file")

	migrationPlan, err := plan.FromJSON(planData)
	require.NoError(t, err, "should load plan from JSON")

	config.Plan = migrationPlan

	// Set environment variables with INVALID plan database configuration
	// This would normally fail validation, but should be ignored in Plan Mode
	os.Setenv("PGSCHEMA_PLAN_HOST", "invalid-host-that-does-not-exist")
	os.Setenv("PGSCHEMA_PLAN_DB", "") // Missing required field - would fail validation
	defer func() {
		os.Unsetenv("PGSCHEMA_PLAN_HOST")
		os.Unsetenv("PGSCHEMA_PLAN_DB")
	}()

	// Apply should succeed because Plan Mode doesn't validate plan database flags
	err = ApplyMigration(config, nil)
	require.NoError(t, err, "apply with plan mode should ignore invalid plan database flags")

	// Verify the table was created
	connConfig := &util.ConnectionConfig{
		Host:            targetHost,
		Port:            targetPort,
		Database:        targetDatabase,
		User:            targetUser,
		Password:        targetPassword,
		SSLMode:         "prefer",
		ApplicationName: "pgschema-test",
	}

	targetConn, err := util.Connect(connConfig)
	require.NoError(t, err, "should connect to target database")
	defer targetConn.Close()

	var tableName string
	err = targetConn.QueryRow("SELECT tablename FROM pg_tables WHERE schemaname = 'public' AND tablename = 'users'").Scan(&tableName)
	require.NoError(t, err, "should find users table")
	assert.Equal(t, "users", tableName, "table should be created")
}

// withLockRetryTuning shrinks the package-level lock retry defaults for the
// duration of a test so integration tests don't have to wait out the real
// production backoff schedule (up to lockRetryMaxBackoff between retries).
func withLockRetryTuning(t *testing.T, maxAttempts int, initialBackoff time.Duration) {
	t.Helper()
	origMaxAttempts := lockRetryMaxAttempts
	origInitialBackoff := lockRetryInitialBackoff
	lockRetryMaxAttempts = maxAttempts
	lockRetryInitialBackoff = initialBackoff
	t.Cleanup(func() {
		lockRetryMaxAttempts = origMaxAttempts
		lockRetryInitialBackoff = origInitialBackoff
	})
}

// TestApplyCommand_LockTimeoutRetrySucceeds verifies that a statement blocked
// by a lock held by another session eventually succeeds once the automatic
// lock-timeout retry (exponential backoff, enabled whenever --lock-timeout is
// set) gives it enough attempts to outlast the blocker, per the zero-downtime
// migration pattern of a short --lock-timeout combined with retries (see
// https://github.com/pgplex/pgschema/issues/557).
func TestApplyCommand_LockTimeoutRetrySucceeds(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	withLockRetryTuning(t, 10, 100*time.Millisecond)

	ctx := context.Background()

	embeddedPG := testutil.SetupPostgres(t)
	defer embeddedPG.Stop()
	conn, host, port, dbname, user, password := testutil.ConnectToPostgres(t, embeddedPG)
	defer conn.Close()

	_, err := conn.ExecContext(ctx, `CREATE TABLE items (id SERIAL PRIMARY KEY, name VARCHAR(255) NOT NULL)`)
	require.NoError(t, err, "should create initial schema")

	tmpDir := t.TempDir()
	desiredStateFile := filepath.Join(tmpDir, "desired_state.sql")
	desiredStateSQL := `
		CREATE TABLE items (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			price DECIMAL(10, 2)
		);
	`
	require.NoError(t, os.WriteFile(desiredStateFile, []byte(desiredStateSQL), 0644))

	planConfig := &planCmd.PlanConfig{
		Host:            host,
		Port:            port,
		DB:              dbname,
		User:            user,
		Password:        password,
		Schema:          "public",
		File:            desiredStateFile,
		ApplicationName: "pgschema",
	}
	migrationPlan, err := planCmd.GeneratePlan(planConfig, sharedEmbeddedPG)
	require.NoError(t, err, "should generate migration plan")
	require.Contains(t, migrationPlan.ToSQL(plan.SQLFormatRaw), "ALTER TABLE items ADD COLUMN price")

	// Open a second connection and hold a conflicting lock on items so the
	// upcoming ALTER TABLE (which needs ACCESS EXCLUSIVE) cannot proceed
	// immediately.
	blockerConn, err := util.Connect(&util.ConnectionConfig{
		Host: host, Port: port, Database: dbname, User: user, Password: password,
		SSLMode: "prefer", ApplicationName: "pgschema-test-blocker",
	})
	require.NoError(t, err)
	defer blockerConn.Close()

	blockerTx, err := blockerConn.BeginTx(ctx, nil)
	require.NoError(t, err)
	_, err = blockerTx.ExecContext(ctx, `SELECT * FROM items`)
	require.NoError(t, err, "should acquire a lock on items via the blocking transaction")

	// Release the lock partway through the retry budget so the first attempt
	// (and possibly a few retries) fail, but a later retry succeeds.
	releaseAfter := 700 * time.Millisecond
	go func() {
		time.Sleep(releaseAfter)
		_ = blockerTx.Commit()
	}()

	applyConfig := &ApplyConfig{
		Host: host, Port: port, DB: dbname, User: user, Password: password,
		Schema:          "public",
		Plan:            migrationPlan,
		AutoApprove:     true,
		Quiet:           true,
		LockTimeout:     "200ms",
		ApplicationName: "pgschema",
	}

	err = ApplyMigration(applyConfig, nil)
	require.NoError(t, err, "apply should retry past the lock timeout and eventually succeed")

	var priceColumnExists bool
	err = conn.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'items' AND column_name = 'price'
		)
	`).Scan(&priceColumnExists)
	require.NoError(t, err)
	assert.True(t, priceColumnExists, "price column should exist once the retried apply succeeds")
}

// TestApplyCommand_LockTimeoutRetryExhausted verifies that once the automatic
// retries are exhausted without acquiring the lock, ApplyMigration surfaces
// the lock timeout error and does not apply any change.
func TestApplyCommand_LockTimeoutRetryExhausted(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	withLockRetryTuning(t, 2, 50*time.Millisecond)

	ctx := context.Background()

	embeddedPG := testutil.SetupPostgres(t)
	defer embeddedPG.Stop()
	conn, host, port, dbname, user, password := testutil.ConnectToPostgres(t, embeddedPG)
	defer conn.Close()

	_, err := conn.ExecContext(ctx, `CREATE TABLE items (id SERIAL PRIMARY KEY, name VARCHAR(255) NOT NULL)`)
	require.NoError(t, err, "should create initial schema")

	tmpDir := t.TempDir()
	desiredStateFile := filepath.Join(tmpDir, "desired_state.sql")
	desiredStateSQL := `
		CREATE TABLE items (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			price DECIMAL(10, 2)
		);
	`
	require.NoError(t, os.WriteFile(desiredStateFile, []byte(desiredStateSQL), 0644))

	planConfig := &planCmd.PlanConfig{
		Host:            host,
		Port:            port,
		DB:              dbname,
		User:            user,
		Password:        password,
		Schema:          "public",
		File:            desiredStateFile,
		ApplicationName: "pgschema",
	}
	migrationPlan, err := planCmd.GeneratePlan(planConfig, sharedEmbeddedPG)
	require.NoError(t, err, "should generate migration plan")

	blockerConn, err := util.Connect(&util.ConnectionConfig{
		Host: host, Port: port, Database: dbname, User: user, Password: password,
		SSLMode: "prefer", ApplicationName: "pgschema-test-blocker",
	})
	require.NoError(t, err)
	defer blockerConn.Close()

	blockerTx, err := blockerConn.BeginTx(ctx, nil)
	require.NoError(t, err)
	_, err = blockerTx.ExecContext(ctx, `SELECT * FROM items`)
	require.NoError(t, err, "should acquire a lock on items via the blocking transaction")
	defer blockerTx.Rollback()

	applyConfig := &ApplyConfig{
		Host: host, Port: port, DB: dbname, User: user, Password: password,
		Schema:          "public",
		Plan:            migrationPlan,
		AutoApprove:     true,
		Quiet:           true,
		LockTimeout:     "150ms",
		ApplicationName: "pgschema",
	}

	err = ApplyMigration(applyConfig, nil)
	require.Error(t, err, "apply should fail once retries are exhausted while the lock is still held")
	assert.Contains(t, err.Error(), "lock", "error should mention the lock timeout")

	var priceColumnExists bool
	scanErr := conn.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'items' AND column_name = 'price'
		)
	`).Scan(&priceColumnExists)
	require.NoError(t, scanErr)
	assert.False(t, priceColumnExists, "price column should not exist after the apply failed")
}

// TestApplyCommand_LockTimeoutRetryNotAppliedToConcurrentIndex verifies that
// lock-timeout retries are NOT applied to statements executed individually
// outside a transaction, such as CREATE INDEX CONCURRENTLY. Those statements
// run with "IF NOT EXISTS", so blindly retrying after a partial failure could
// silently skip rebuilding a leftover invalid index instead of surfacing the
// failure. The apply should fail after a single lock-timeout attempt rather
// than retrying.
func TestApplyCommand_LockTimeoutRetryNotAppliedToConcurrentIndex(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	// A large backoff: if this statement were mistakenly retried, the test
	// would blow past the elapsed-time assertion below instead of passing
	// vacuously.
	withLockRetryTuning(t, 5, 5*time.Second)

	ctx := context.Background()

	embeddedPG := testutil.SetupPostgres(t)
	defer embeddedPG.Stop()
	conn, host, port, dbname, user, password := testutil.ConnectToPostgres(t, embeddedPG)
	defer conn.Close()

	_, err := conn.ExecContext(ctx, `CREATE TABLE items (id SERIAL PRIMARY KEY, name VARCHAR(255) NOT NULL)`)
	require.NoError(t, err, "should create initial schema")

	tmpDir := t.TempDir()
	desiredStateFile := filepath.Join(tmpDir, "desired_state.sql")
	desiredStateSQL := `
		CREATE TABLE items (
			id SERIAL PRIMARY KEY,
			name VARCHAR(255) NOT NULL
		);

		CREATE INDEX idx_items_name ON public.items USING btree (name);
	`
	require.NoError(t, os.WriteFile(desiredStateFile, []byte(desiredStateSQL), 0644))

	planConfig := &planCmd.PlanConfig{
		Host:            host,
		Port:            port,
		DB:              dbname,
		User:            user,
		Password:        password,
		Schema:          "public",
		File:            desiredStateFile,
		ApplicationName: "pgschema",
	}
	migrationPlan, err := planCmd.GeneratePlan(planConfig, sharedEmbeddedPG)
	require.NoError(t, err, "should generate migration plan")
	require.Contains(t, migrationPlan.ToSQL(plan.SQLFormatRaw), "CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_items_name")

	// Hold a lock strong enough to block CREATE INDEX CONCURRENTLY's initial
	// lock acquisition, and never release it during the test.
	blockerConn, err := util.Connect(&util.ConnectionConfig{
		Host: host, Port: port, Database: dbname, User: user, Password: password,
		SSLMode: "prefer", ApplicationName: "pgschema-test-blocker",
	})
	require.NoError(t, err)
	defer blockerConn.Close()

	blockerTx, err := blockerConn.BeginTx(ctx, nil)
	require.NoError(t, err)
	_, err = blockerTx.ExecContext(ctx, `LOCK TABLE items IN SHARE UPDATE EXCLUSIVE MODE`)
	require.NoError(t, err, "should acquire a conflicting lock on items")
	defer blockerTx.Rollback()

	applyConfig := &ApplyConfig{
		Host: host, Port: port, DB: dbname, User: user, Password: password,
		Schema:          "public",
		Plan:            migrationPlan,
		AutoApprove:     true,
		Quiet:           true,
		LockTimeout:     "150ms",
		ApplicationName: "pgschema",
	}

	start := time.Now()
	err = ApplyMigration(applyConfig, nil)
	elapsed := time.Since(start)

	require.Error(t, err, "apply should fail since the lock is never released")
	assert.Less(t, elapsed, 1*time.Second, "apply should fail after a single lock-timeout attempt, not after waiting out any retry-interval")
}

// TestApplyCommand_LostSessionFails verifies that apply stops when its database
// session is lost partway through. Reconnecting would drop the search_path set
// at the start, so later unqualified DDL would land in public instead of the
// target schema (https://github.com/pgplex/pgschema/issues/768).
func TestApplyCommand_LostSessionFails(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	const appName = "pgschema-test-lost-session"

	conn, host, port, dbname, user, password := testutil.ConnectToPostgres(t, sharedEmbeddedPG)
	defer conn.Close()

	_, err := conn.Exec("CREATE SCHEMA lost_session")
	require.NoError(t, err)
	defer conn.Exec(`
		DROP SCHEMA lost_session CASCADE;
		DROP TABLE IF EXISTS public.lost_session_marker;
		DROP TABLE IF EXISTS public.lost_session_items;
	`)

	// The wait completes only once the marker exists, and the marker is created
	// only after apply's session is terminated, so apply always has to use the
	// lost session again before it can reach the second group.
	migrationPlan := &plan.Plan{Groups: []plan.ExecutionGroup{
		{Steps: []plan.Step{{
			SQL:       "SELECT to_regclass('public.lost_session_marker') IS NOT NULL AS done",
			Directive: &plan.Directive{Type: "wait", Message: "waiting for marker"},
		}}},
		{Steps: []plan.Step{{
			SQL:       "CREATE TABLE lost_session_items (id integer)",
			Type:      "table",
			Operation: "create",
			Path:      "lost_session.lost_session_items",
		}}},
	}}

	applyErr := make(chan error, 1)
	go func() {
		applyErr <- ApplyMigration(&ApplyConfig{
			Host: host, Port: port, DB: dbname, User: user, Password: password,
			Schema:          "lost_session",
			Plan:            migrationPlan,
			AutoApprove:     true,
			Quiet:           true,
			ApplicationName: appName,
		}, nil)
	}()

	// Terminate the session once it has run the wait query.
	require.Eventually(t, func() bool {
		var terminated int
		err := conn.QueryRow(`
			SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity
			WHERE application_name = $1 AND state = 'idle' AND query LIKE '%lost_session_marker%'
		`, appName).Scan(&terminated)
		return err == nil && terminated == 1
	}, 10*time.Second, 20*time.Millisecond, "should terminate apply's session")

	_, err = conn.Exec("CREATE TABLE public.lost_session_marker ()")
	require.NoError(t, err)

	select {
	case err := <-applyErr:
		assert.Error(t, err, "apply should fail when its session is lost")
	case <-time.After(30 * time.Second):
		t.Fatal("apply did not return after its session was lost")
	}

	var created int
	err = conn.QueryRow("SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename = 'lost_session_items'").Scan(&created)
	require.NoError(t, err)
	assert.Zero(t, created, "table must not be created in public")
}

// captureStdout returns what fn prints to standard output.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	original := os.Stdout
	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	os.Stdout = writer
	printed := make(chan string)
	go func() {
		data, _ := io.ReadAll(reader)
		printed <- string(data)
	}()
	func() {
		defer func() {
			os.Stdout = original
			writer.Close()
		}()
		fn()
	}()
	return <-printed
}

// TestApplyCommand_PlanFileWithRowChanges applies a plan of row changes from
// a plan file, as apply --plan does. The file has no source diffs, so what
// apply shows before it asks for approval comes from the steps alone: it must
// be what plan showed, the rows with their old and new values included.
func TestApplyCommand_PlanFileWithRowChanges(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	embeddedPG := testutil.SetupPostgres(t)
	defer embeddedPG.Stop()
	conn, host, port, dbname, user, password := testutil.ConnectToPostgres(t, embeddedPG)
	defer conn.Close()

	_, err := conn.Exec(`
		CREATE TABLE country (code text PRIMARY KEY, name text NOT NULL);
		INSERT INTO country VALUES ('CI', 'Ivory Coast'), ('NZ', 'New Zealand');
	`)
	require.NoError(t, err)

	tmpDir := t.TempDir()
	schemaFile := filepath.Join(tmpDir, "schema.sql")
	require.NoError(t, os.WriteFile(schemaFile, []byte(`
		CREATE TABLE country (code text PRIMARY KEY, name text NOT NULL);
		INSERT INTO country VALUES ('NZ', 'Aotearoa New Zealand'), ('FR', 'France');
	`), 0644))
	configFile := filepath.Join(tmpDir, "pgschema.toml")
	require.NoError(t, os.WriteFile(configFile, []byte("[data]\ntables = ['country']\n"), 0644))

	planConfig := &planCmd.PlanConfig{
		Host: host, Port: port, DB: dbname, User: user, Password: password,
		Schema: "public", File: schemaFile, ConfigFile: configFile, ApplicationName: "pgschema-test",
	}
	generatedPlan, err := planCmd.GeneratePlan(planConfig, sharedEmbeddedPG)
	require.NoError(t, err, "should generate plan")
	planned := generatedPlan.HumanColored(false)
	require.Contains(t, planned, `  tables: 1 to modify
  rows: 1 to add, 1 to modify, 1 to drop

Tables:
  ~ country
    - CI (row)
    + FR (row)
    ~ NZ (row)
        name: 'New Zealand' → 'Aotearoa New Zealand'

`)

	planJSON, err := generatedPlan.ToJSON()
	require.NoError(t, err)
	planFile := filepath.Join(tmpDir, "plan.json")
	require.NoError(t, os.WriteFile(planFile, []byte(planJSON), 0644))
	planData, err := os.ReadFile(planFile)
	require.NoError(t, err)
	loadedPlan, err := plan.FromJSON(planData)
	require.NoError(t, err, "should load plan from JSON")
	require.Empty(t, loadedPlan.SourceDiffs)

	printed := captureStdout(t, func() {
		err = ApplyMigration(&ApplyConfig{
			Host: host, Port: port, DB: dbname, User: user, Password: password,
			Schema: "public", Plan: loadedPlan, ConfigFile: configFile,
			AutoApprove: true, NoColor: true, ApplicationName: "pgschema-test",
		}, nil)
	})
	require.NoError(t, err, "apply from the plan file should succeed")
	require.True(t, strings.HasPrefix(printed, planned), "apply should show the plan that plan showed.\nplan:\n%s\napply:\n%s", planned, printed)

	rows, err := conn.Query("SELECT code || '=' || name FROM country ORDER BY code")
	require.NoError(t, err)
	defer rows.Close()
	var countries []string
	for rows.Next() {
		var country string
		require.NoError(t, rows.Scan(&country))
		countries = append(countries, country)
	}
	require.NoError(t, rows.Err())
	require.Equal(t, []string{"FR=France", "NZ=Aotearoa New Zealand"}, countries)

	nextPlan, err := planCmd.GeneratePlan(planConfig, sharedEmbeddedPG)
	require.NoError(t, err)
	require.False(t, nextPlan.HasAnyChanges(), "the next plan should be empty, got:\n%s", nextPlan.HumanColored(false))
}
