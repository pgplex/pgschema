package util

import (
	"cmp"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

// GetEnvWithDefault returns the value of an environment variable or a default value if not set
func GetEnvWithDefault(envVar, defaultValue string) string {
	if value := os.Getenv(envVar); value != "" {
		return value
	}
	return defaultValue
}

// GetEnvIntWithDefault returns the value of an environment variable as int or a default value if not set
func GetEnvIntWithDefault(envVar string, defaultValue int) int {
	if value := os.Getenv(envVar); value != "" {
		if intValue, err := strconv.Atoi(value); err == nil {
			return intValue
		}
	}
	return defaultValue
}

// PreRunEWithEnvVars creates a PreRunE function that validates required database connection parameters
// It checks environment variables if the corresponding flags weren't explicitly set
func PreRunEWithEnvVars(dbPtr, userPtr *string) func(*cobra.Command, []string) error {
	return PreRunEWithEnvVarsAndConnection(dbPtr, userPtr, nil, nil)
}

// PreRunEWithEnvVarsAndConnection creates a PreRunE function that validates database connection parameters
// It checks environment variables if the corresponding flags weren't explicitly set
// This version also handles optional host, port, and application name parameters
func PreRunEWithEnvVarsAndConnection(dbPtr, userPtr *string, hostPtr *string, portPtr *int) func(*cobra.Command, []string) error {
	return PreRunEWithEnvVarsAndConnectionAndApp(dbPtr, userPtr, hostPtr, portPtr, nil)
}

// PreRunEWithEnvVarsAndConnectionAndApp creates a PreRunE function that validates database connection parameters
// It checks environment variables if the corresponding flags weren't explicitly set
// This version handles all optional connection parameters including application name
func PreRunEWithEnvVarsAndConnectionAndApp(dbPtr, userPtr *string, hostPtr *string, portPtr *int, appNamePtr *string) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		// Check if required values are available from environment variables
		if GetEnvWithDefault("PGDATABASE", "") != "" && !cmd.Flags().Changed("db") {
			*dbPtr = GetEnvWithDefault("PGDATABASE", "")
		}
		if GetEnvWithDefault("PGUSER", "") != "" && !cmd.Flags().Changed("user") {
			*userPtr = GetEnvWithDefault("PGUSER", "")
		}

		// Check optional host and port if pointers provided
		if hostPtr != nil && GetEnvWithDefault("PGHOST", "") != "" && !cmd.Flags().Changed("host") {
			*hostPtr = GetEnvWithDefault("PGHOST", "")
		}
		if portPtr != nil && GetEnvIntWithDefault("PGPORT", 0) != 0 && !cmd.Flags().Changed("port") {
			*portPtr = GetEnvIntWithDefault("PGPORT", 0)
		}

		// Check optional application name if pointer provided
		if appNamePtr != nil && GetEnvWithDefault("PGAPPNAME", "") != "" && !cmd.Flags().Changed("application-name") {
			*appNamePtr = GetEnvWithDefault("PGAPPNAME", "")
		}

		// Now validate that we have the required values
		if *dbPtr == "" {
			return fmt.Errorf("database name is required (use --db flag or PGDATABASE environment variable)")
		}
		if *userPtr == "" {
			return fmt.Errorf("database user is required (use --user flag or PGUSER environment variable)")
		}

		return nil
	}
}

// ApplyPlanDBEnvVars applies environment variables to plan database connection parameters
// This is used in the plan command to populate plan-* flags from PGSCHEMA_PLAN_* environment variables
func ApplyPlanDBEnvVars(cmd *cobra.Command, hostPtr, dbPtr, userPtr, passwordPtr *string, portPtr *int, sslmodePtr *string) {
	if cmd == nil {
		cmd = &cobra.Command{}
	}
	// Apply environment variables if flags were not explicitly set
	if GetEnvWithDefault("PGSCHEMA_PLAN_HOST", "") != "" && !cmd.Flags().Changed("plan-host") {
		*hostPtr = GetEnvWithDefault("PGSCHEMA_PLAN_HOST", "")
	}
	if GetEnvIntWithDefault("PGSCHEMA_PLAN_PORT", 0) != 0 && !cmd.Flags().Changed("plan-port") {
		*portPtr = GetEnvIntWithDefault("PGSCHEMA_PLAN_PORT", 0)
	}
	if GetEnvWithDefault("PGSCHEMA_PLAN_DB", "") != "" && !cmd.Flags().Changed("plan-db") {
		*dbPtr = GetEnvWithDefault("PGSCHEMA_PLAN_DB", "")
	}
	if GetEnvWithDefault("PGSCHEMA_PLAN_USER", "") != "" && !cmd.Flags().Changed("plan-user") {
		*userPtr = GetEnvWithDefault("PGSCHEMA_PLAN_USER", "")
	}
	if GetEnvWithDefault("PGSCHEMA_PLAN_PASSWORD", "") != "" && !cmd.Flags().Changed("plan-password") {
		*passwordPtr = GetEnvWithDefault("PGSCHEMA_PLAN_PASSWORD", "")
	}
	if GetEnvWithDefault("PGSCHEMA_PLAN_SSLMODE", "") != "" && !cmd.Flags().Changed("plan-sslmode") {
		*sslmodePtr = GetEnvWithDefault("PGSCHEMA_PLAN_SSLMODE", "")
	}
}

// ValidatePlanDBFlags validates plan database flags when plan-host is provided
// Ensures required flags are present for external database usage
func ValidatePlanDBFlags(planHost, planDB, planUser string) error {
	if planHost != "" {
		// If plan-host is provided, require plan-db and plan-user
		if planDB == "" {
			return fmt.Errorf("--plan-db is required when --plan-host is provided (or use PGSCHEMA_PLAN_DB)")
		}
		if planUser == "" {
			return fmt.Errorf("--plan-user is required when --plan-host is provided (or use PGSCHEMA_PLAN_USER)")
		}
	}
	return nil
}

// AddCertificateFlags registers the libpq certificate paths for a target or plan database.
func AddCertificateFlags(cmd *cobra.Command, prefix, envPrefix string) {
	flags := cmd.Flags()
	flags.String(prefix+"sslcert", "", "Client certificate path (env: "+envPrefix+"SSLCERT)")
	flags.String(prefix+"sslkey", "", "Client private key path (env: "+envPrefix+"SSLKEY)")
	flags.String(prefix+"sslrootcert", "", "Root CA certificate path (env: "+envPrefix+"SSLROOTCERT)")
}

// certificatePaths resolves each flag independently, including explicit empty values.
func certificatePaths(cmd *cobra.Command, prefix, envPrefix string) (cert, key, root string) {
	path := func(name string) string {
		if cmd != nil && cmd.Flags().Changed(prefix+name) {
			return cmd.Flags().Lookup(prefix + name).Value.String()
		}
		return os.Getenv(envPrefix + strings.ToUpper(name))
	}
	return path("sslcert"), path("sslkey"), path("sslrootcert")
}

// WithTargetEnv preserves the credential defaults used by legacy target helpers.
func (c ConnectionConfig) WithTargetEnv() ConnectionConfig {
	return c.targetCredentials(nil)
}

func (c ConnectionConfig) targetCredentials(cmd *cobra.Command) ConnectionConfig {
	c.Password = cmp.Or(c.Password, os.Getenv("PGPASSWORD"))
	cert, key, root := certificatePaths(cmd, "", "PG")
	c.SSLCert = cmp.Or(c.SSLCert, cert)
	c.SSLKey = cmp.Or(c.SSLKey, key)
	c.SSLRootCert = cmp.Or(c.SSLRootCert, root)
	return c
}

// TargetFromFlags resolves target credentials and SSL mode for dump, plan and apply.
func TargetFromFlags(cmd *cobra.Command, c ConnectionConfig) (*ConnectionConfig, error) {
	if cmd == nil || !cmd.Flags().Changed("sslmode") {
		c.SSLMode = GetEnvWithDefault("PGSSLMODE", c.SSLMode)
	}
	if err := ValidateSSLMode(c.SSLMode); err != nil {
		return nil, err
	}
	c = c.targetCredentials(cmd)
	return &c, nil
}

// PlanDBFromFlags returns nil when the command uses embedded PostgreSQL.
func PlanDBFromFlags(cmd *cobra.Command, c ConnectionConfig) (*ConnectionConfig, error) {
	ApplyPlanDBEnvVars(cmd, &c.Host, &c.Database, &c.User, &c.Password, &c.Port, &c.SSLMode)
	if c.Host == "" {
		return nil, nil
	}
	if err := ValidatePlanDBFlags(c.Host, c.Database, c.User); err != nil {
		return nil, err
	}
	if err := ValidateSSLMode(c.SSLMode); err != nil {
		return nil, fmt.Errorf("plan database: %w", err)
	}
	c.SSLCert, c.SSLKey, c.SSLRootCert = certificatePaths(cmd, "plan-", "PGSCHEMA_PLAN_")
	return &c, nil
}
