# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

`pgschema` is a CLI tool that brings Terraform-style declarative schema migration workflow to PostgreSQL. It provides a dump/edit/plan/apply workflow for database schema changes:

- **Dump**: Extract current schema in a developer-friendly format with support for all common objects
- **Edit**: Modify schema files to represent desired state
- **Plan**: Compare desired state with current database and generate migration plan
- **Apply**: Execute the migration with safety features like concurrent change detection, transaction-adaptive execution, and lock timeout control

The tool is written in Go 1.26.0 (toolchain go1.26.12) and uses:

- Cobra for CLI commands
- embedded-postgres v1.34.0 for plan command (temporary instances) and testing (no Docker required)
- pgx/v5 v5.14.0 for database connections
- BurntSushi/toml for TOML parsing (`pgschema.toml` project config)
- Supports PostgreSQL versions 15-19 (the range lives in `internal/postgres/version.go`)

Key differentiators:

- Comprehensive Postgres support for virtually all schema-level objects
- State-based Terraform-like workflow (no migration history table)
- Schema-level focus for single-schema apps to multi-tenant architectures
- No shadow database required - works directly with schema files and target database

## Skills

This project includes specialized skills for development workflows. Use these skills when working on pgschema:

- **pg_dump Reference** - Consult PostgreSQL's pg_dump implementation for system catalog queries and schema extraction patterns
- **PostgreSQL Syntax Reference** - Understand PostgreSQL's parser and grammar (gram.y) for SQL syntax and DDL structure
- **Validate with Database** - Connect to live PostgreSQL to validate assumptions, compare pg_dump vs pgschema, and query system catalogs
- **Run Tests** - Execute automated Go tests to validate diff logic, plan generation, and dump functionality
- **Fix Bug** - Fix a bug from a GitHub issue using TDD (analyze, create reproducing test, implement fix, verify)
- **Refactor Pass** - Perform a refactor pass focused on simplicity after recent changes

Skills are located in `.claude/skills/` and provide detailed workflows for common development tasks.

## Quick Start Commands

### Build

```bash
# Standard build
go build -o pgschema .

# Build with version info (used in CI/Docker)
go build -ldflags="-w -s -X github.com/pgplex/pgschema/cmd.GitCommit=... -X 'github.com/pgplex/pgschema/cmd.BuildDate=...'" -o pgschema .
```

### Testing

For detailed testing workflows, see the **Run Tests** skill (`.claude/skills/run_tests/SKILL.md`).

```bash
# Quick validation - diff tests only (fast, no database)
PGSCHEMA_TEST_FILTER="create_trigger/" go test -v ./internal/diff -run TestDiffFromFiles

# Full integration test
PGSCHEMA_TEST_FILTER="create_trigger/" go test -v ./cmd -run TestPlanAndApply

# All tests
go test -v ./...
```

### Database Validation

For interactive database validation, see the **Validate with Database** skill (`.claude/skills/validate_db/SKILL.md`).

Connection details are in `.env` (configure as needed):

```
PGHOST=localhost
PGPORT=5432
PGDATABASE=<your_database>
PGUSER=postgres
PGPASSWORD=<your_password>
PGAPPNAME=pgschema
```

## Architecture

### Core Components

**CLI Commands** (`cmd/`):

- `dump/` - Schema extraction from live database
- `plan/` - Migration planning by comparing schemas
- `apply/` - Migration execution with safety checks
- `util/` - Shared utilities (connection, env, `pgschema.toml` config loading, SQL logging)
- `root.go` - Main CLI setup with Cobra
- `main_test.go` - Helpers of the integration tests (`newTargetDB`); `*_integration_test.go` - the suites

**Core Packages**:

- `ir/` - Intermediate Representation (IR) package
  - Schema objects (tables, indexes, functions, procedures, triggers, policies, etc.)
  - Database inspector using pgx (queries pg_catalog for schema extraction)
  - Schema normalizer
  - Identifier quoting utilities
  - Ignore configuration for filtering database objects (`ignore.go`)
  - `queries/` subdirectory with sqlc-generated code for type-safe SQL queries
  - Note: Parser removed in favor of embedded-postgres approach

**Internal Packages** (`internal/`):

- `diff/` - Schema comparison and migration DDL generation
- `plan/` - Migration plan structures, execution, and plan rewriting (`rewrite.go`)
- `dump/` - Schema dump formatting and output
- `fingerprint/` - Schema fingerprinting and comparison for change detection
- `include/` - Include file processing for modular schemas
- `postgres/` - Database provider implementations (embedded and external)
  - `desired_state.go` - DesiredStateProvider interface
  - `embedded.go` - Embedded PostgreSQL implementation
  - `external.go` - External database implementation
  - `version.go` - Supported PostgreSQL major versions; `testutil.LatestPostgresVersion` follows it. Adding a version: edit this file, then the CI lists (`release.yml`, `docker-latest.yml`) and the docs
- `color/` - Terminal output colorization
- `logger/` - Structured logging using slog
- `version/` - Version information

**PostgreSQL Reference Sources** (`internal/`):

- `gram.y` - Local copy of PostgreSQL's Yacc/Bison grammar for SQL syntax reference
- `scan.l` - Local copy of PostgreSQL's Flex lexer for tokenization reference

**Test Utilities** (`testutil/`):

- `postgres.go` - Shared test utilities for setting up embedded PostgreSQL
- `shared_postgres.go` - One server per test package (`SharedPostgres`) and a database per test (`NewDatabase`)
- `flags.go` - `ResetFlags` gives a command's flags their defaults back between runs
- `session_settings.go` - A schema and settings (`SessionSettingsSchema`, `SessionSettings`, `Database.SetDefault`) to check that inspection does not depend on the session
- `skip_list.go` - PostgreSQL version-specific test skip lists

### Key Architecture Patterns

**Schema Representation**: Uses an Intermediate Representation (IR) to normalize schema objects from database introspection. For schema objects, inspection of the plan and target databases supplies the desired and current state respectively.

**Embedded Postgres for Desired State**: The `plan` command spins up a temporary embedded PostgreSQL instance (by default) or connects to an external database (if `--plan-host` is provided), applies the schema-scoped SQL to it, then inspects that database to get the desired state IR. This ensures both desired and current states come from the same source (database inspection), eliminating parser/inspector format differences. External database support is useful for environments where embedded postgres has limitations (e.g., ARM architectures, containerized environments).

**Migration Planning**: The `diff` package compares IR representations to generate a sequence of migration steps with proper dependency ordering (topological sort).

**Database Integration**: Uses `pgx/v5` for database connections and `embedded-postgres` (v1.34.0) for both the plan command (temporary instances) and integration testing (no Docker required).

**Inspection boundary**: Use PostgreSQL inspection for schema objects. A temporary schema cannot isolate cluster roles, database ownership or database-wide default privileges. Compare these with the target catalogs directly. Executing their declarations on a shared planning host could change privileges outside the temporary schema (#627).

**External Database for Plan Generation**: As an alternative to embedded postgres, users can provide an external PostgreSQL database using `--plan-host` flags or `PGSCHEMA_PLAN_*` environment variables. The external database approach:

- Creates temporary schemas with timestamp suffixes (e.g., `pgschema_tmp_20251030_154501_123456789`)
- Validates major version compatibility with target database (exact match required)
- Cleans up temporary schemas after use (best effort)
- Useful for environments where embedded postgres has limitations (ARM architectures, containerized environments)
- Its `public` schema is real and on the search path, so a statement of the schema files must not find its target there. `qualifyWriteTargets` (both providers) names the temporary schema in the target of DML. `qualifyDDLTargets` (`internal/postgres/ddl_targets.go`, external only) does the same for the object of `ALTER`, `DROP`, `COMMENT`, `SECURITY LABEL`, `GRANT`, `REVOKE` and `REFRESH`, an attached or detached partition, and the table of `CREATE INDEX`, `TRIGGER`, `POLICY`, `RULE` and `STATISTICS`. Names that are only read stay on the search path. `hintMissingTarget` explains the `does not exist` that results. Bodies of `DO` blocks and functions are not rewritten

## Common Development Workflows

### Adding New Schema Object Support

1. Add IR representation in `ir/ir.go`
2. Add database introspection logic in `ir/inspector.go` (consult **pg_dump Reference** skill for system catalog queries)
3. Add diff logic in `internal/diff/`
4. Add test cases in `testdata/diff/create_[object_type]/` (see **Run Tests** skill)
5. Validate with live database (see **Validate with Database** skill)

Use inspection for new schema-level objects. Keep the separate handling of database-wide defaults limited to statements that cannot safely run in the temporary schema.

### Debugging Schema Extraction

1. Consult **pg_dump Reference** skill to understand correct system catalog queries
2. Use **Validate with Database** skill to test queries against live PostgreSQL
3. Compare pg_dump output with pgschema output using workflows in **Validate with Database** skill

### Testing Changes

1. Use **Run Tests** skill for comprehensive testing workflows
2. Start with fast diff tests: `PGSCHEMA_TEST_FILTER="..." go test -v ./internal/diff -run TestDiffFromFiles`
3. Run integration tests: `PGSCHEMA_TEST_FILTER="..." go test -v ./cmd -run TestPlanAndApply`
4. Validate with live database using **Validate with Database** skill

## Supported Schema Objects

The tool supports comprehensive PostgreSQL schema objects (see `ir/ir.go` for complete data structures):

- **Tables**: Columns, identity columns, generated columns, partitioning, inheritance (INHERITS), LIKE clauses
- **Constraints**: Primary keys, foreign keys, unique constraints, check constraints, NOT VALID
- **Indexes**: Regular, unique, partial, functional/expression indexes, concurrent creation
- **Views**: Regular views and materialized views with indexes
- **Functions**: Parameters, return types, volatility, STRICT, SECURITY DEFINER
- **Procedures**: Parameters, signatures, language
- **Triggers**: Timing, events, levels, WHEN conditions, constraint triggers, REFERENCING OLD/NEW TABLE
- **Sequences**: Start, increment, min/max, cycle, cache, owned by tracking
- **Types**: Enum, composite, domain types with constraints, range types (subtype, operator class, collation, subtype_diff, multirange name)
- **Policies**: Row-level security with commands, roles, USING/WITH CHECK expressions
- **Aggregates**: Custom aggregates with the full option set (transition/final/combine/serial/deserial functions, moving-aggregate support, SSPACE, SORTOP, PARALLEL, ordered-set/hypothetical-set)
- **Privileges**: GRANT/REVOKE for tables, functions, procedures, aggregates, sequences, types
- **Default Privileges**: ALTER DEFAULT PRIVILEGES for grantor-level access control
- **Comments**: On all supported object types

## Environment Variables

- **Target database connection**: `PGHOST`, `PGPORT`, `PGUSER`, `PGPASSWORD`, `PGDATABASE`
- **Target session settings**: `PGOPTIONS` (e.g. `-c role=app_owner`) reaches the target only. `ConnectionConfig.Options` carries it, `util.parseConfig` drops it from plan database connections, and `startWithoutTargetOptions` keeps it out of the environment while embedded-postgres starts
- **Inspection output settings**: `inspectOnce` (`cmd/util/connection.go`) pins `ir.InspectionSettings` (`TimeZone`, `DateStyle`, `IntervalStyle`, `bytea_output`, `extra_float_digits`) on every session that inspects the target or the plan database, so both print the same constants. The sessions that load schema files and run `apply` keep their own settings. `TestSessionSettingsOfTheTarget` covers it
- **Running as another role**: `--role` on `dump`, `plan` and `apply`. `ConnectionConfig.Role` makes `pinSessionSettings` run `SET ROLE` on every target session, never on the plan database. `Plan.Role` records it, and `roleForPlan` (`cmd/apply/apply.go`) applies a saved plan as that role and refuses another. `TestSetRole` covers it
- **Inspection does not depend on privileges**: the queries of `ir/queries/queries.sql` that list tables, columns, functions and procedures read `pg_catalog`, not the `information_schema` views. Those views list only what the current role owns or has a privilege on, so a role without one saw an existing table as missing and planned to create it. Where a query needs the columns of such a view, it carries the view's expressions in a subquery without the privilege filter. Reading the rows of a `[data]` table still needs `SELECT` on all of its columns (`checkDataTableRead`). `TestSetRole_ObjectsOfAnotherRole` covers it
- **Plan database connection** (optional - for external database instead of embedded postgres):
  - `PGSCHEMA_PLAN_HOST` - If set, uses external database for plan generation
  - `PGSCHEMA_PLAN_PORT` - Plan database port (default: 5432)
  - `PGSCHEMA_PLAN_DB` - Plan database name (required if PGSCHEMA_PLAN_HOST is set)
  - `PGSCHEMA_PLAN_USER` - Plan database user (required if PGSCHEMA_PLAN_HOST is set)
  - `PGSCHEMA_PLAN_PASSWORD` - Plan database password
- **Environment files**: `.env` - automatically loaded by main.go
- **Test filtering**: `PGSCHEMA_TEST_FILTER` - run specific test cases (e.g., `"create_table/"` or `"create_table/add_column"`)
- **Postgres version**: `PGSCHEMA_POSTGRES_VERSION` - test against specific versions (15, 16, 17, 18, 19; defaults to the latest)

## Important Implementation Notes

**Trigger Features**:

- Full support for WHEN conditions using `pg_get_expr(t.tgqual, t.tgrelid, false)` from `pg_catalog.pg_trigger`
- Constraint triggers with deferrable options
- REFERENCING OLD TABLE / NEW TABLE for statement-level triggers

**Aggregate privileges**:

- A privilege names an aggregate `quote_ident(name)(argument types)` with object type `AGGREGATE` and is written `ON FUNCTION`. `aggregatePrivilegeKey` and `privilegeRoutineKey` (`internal/diff/aggregate.go`) match the two, ignoring quotes and type schemas: the privilege and the aggregate are read with a different search_path
- A changed aggregate is dropped and created, and so is one that pins a recreated view. `recreated` in `generateMigration` replays their grants and PUBLIC revokes after the `CREATE AGGREGATE`. `TestAggregatePrivileges` covers it

**Online Migration Support**:

- `--lock-timeout` on `dump`, `plan` and `apply`: `ConnectionConfig.LockTimeout` sets `lock_timeout` on every target session (`pinSessionSettings`), never on the plan database. `util.LockRetry` (`cmd/util/lock_retry.go`) retries a blocked inspection (`Config.inspect`) and, in `apply`, a blocked group
- CREATE INDEX CONCURRENTLY for non-blocking index creation
- ALTER TABLE ... ADD CONSTRAINT ... NOT VALID for online constraint addition
- Proper transaction handling - some operations must run outside transactions

**Project Config (`pgschema.toml`)**:

- Loaded by `util.LoadConfig(path)` in dump, plan, and apply; optional in the current directory, but a file named with `--config` must exist
- `[ignore]` holds one key per object type (`tables = ["temp_*"]`) and decodes straight into `ir.IgnoreConfig`
- `[schema] owner` manages only the schema itself. Existing objects keep their owners and new objects belong to the creating role.
- `[database] owner` names the role that owns the database the run targets; unset means it is not managed
- `[database] default_privileges` lists the creators whose database-wide defaults are managed through explicit `ALTER DEFAULT PRIVILEGES FOR ROLE` statements without `IN SCHEMA`. Omitted SQL restores built-in defaults. Removing a creator stops management.
- `[cluster.roles.<name>]` declares a role pgschema manages (attributes, `members` and `member_of`). Removing the section stops management and leaves the role in place.
- `[data] tables` lists the tables whose rows are part of the schema. `plan` compares them (`cmd/plan/data.go`, `internal/plan/data.go`) and `apply` checks the rows and incoming foreign keys under lock in the transaction that changes them (`cmd/apply/data_guard.go`). `dump` writes the rows as `INSERT` statements after the schema objects (`internal/dump/data.go`), in `data/` with `--multi-file`
- Unknown tables/keys are rejected; add a new config block as a field on `util.Config`

**Ownership (`[schema] owner`)**:

- `Config.InspectTarget` reads the schema owner and the database owner it may follow through `pg_database_owner` when the key is set. Object owners are used separately when dumping default privilege exceptions.
- `cmd/plan/plan.go` sets the desired schema owner. `internal/diff/owner.go` emits `ALTER SCHEMA ... OWNER TO` before other schema changes when needed.
- `TestSchemaOwner` covers mixed owners, grants to the schema owner and the execution identity of security definer functions.
- The plan database's login owns every desired object, and a grant to an owner leaves no ACL entry. `keepPlanRoleGrants` (`cmd/plan/owner.go`) drops the target's object grants to that role from the comparison so they are never revoked. `warnPlanRoleGrants` (`cmd/plan/no_effect.go`) warns about each such `GRANT` in the schema files, found by `postgres.GrantsToRole`. Column grants stay compared.
- A new sequence `OWNED BY` a column of a table another role owns gets `ALTER SEQUENCE ... OWNER TO` that role before it is attached (`Schema.OtherTableOwner`, read on the target only and kept out of the fingerprint). Existing sequences are never transferred.
- Before executing any group, `cmd/apply/role_check.go` rejects saved plans with legacy object ownership steps. `cmd/apply/owner_check.go` checks database and schema transfers.

**Database owner (`[database] owner`)**:

- `Config.InspectTarget` reads the database's name and owner into `IR.Database` only when the key is set, and both then join the fingerprint: `ALTER DATABASE` works from a session in any database, so a saved plan must be refused on another one
- `internal/diff/database.go` (`GenerateDatabaseMigration`) emits `ALTER DATABASE ... OWNER TO` after the role steps and before the schema's
- A `public` schema owned by `pg_database_owner` follows the database, so `cmd/plan/plan.go` sets `Schema.DatabaseOwner` to the configured owner before the schema diff compares it

**Database-wide defaults (`[database] default_privileges`)**:

- `splitPlanStatements` removes global statements before loading either plan provider. `ParseGlobalDefault` accepts the bounded SQL form with an explicit creator. `GlobalDefaults.Desired` evaluates it from PostgreSQL's built-in ACLs. The target inspector reads `pg_default_acl` with namespace zero. Preserve unselected object owners’ and the deployment role’s defaults for object ACL comparison only. For private routines and types owned by another role, keep matching PUBLIC restrictions across ownership transfers independently of the schema owner. Dump and database-level changes stay scoped to the selected creators. `TestGlobalDefaultsMatchPostgres` compares the interpretation against native execution in a test database.
- Object-level grants still come from inspection. `MarkDefaultExceptions` lets PostgreSQL resolve individual objects and overloads that would otherwise show no ACL change under the plan database's built-in defaults. `Collect` converts the temporary marker ACLs into exceptions before the diff.

**Roles (`[cluster]`)**:

- `ir.ClusterConfig` in `ir/cluster.go` declares the desired roles. `Config.InspectTarget` reads the managed roles and all their direct memberships into `IR.Cluster`, which joins the fingerprint only when `[cluster]` is present. With global management enabled, an external plan database must already have the roles needed to load the schema SQL. Only embedded planning can create placeholders in this mode.
- `GenerateClusterMigration` in `internal/diff/role.go` schedules `CREATE ROLE`, `ALTER ROLE` and membership increases before schema changes. Defer option reductions until after dependent revokes. Omitted attributes take PostgreSQL defaults. Omitting `members` means an empty list. Omit the role section to leave the role unmanaged.
- `members` accepts names and inline tables with `role` and optional `admin`, `inherit`, `set` booleans. An entry describes the whole grant: `plainGrantDefaults` (`internal/diff/membership.go`) fills omitted options with those of a plain `GRANT` (`admin` false, `set` true, `inherit` following the member's `INHERIT` attribute, from its section or from `Cluster.ExternalNoInherit`). `Cluster.NoInheritMembers` fingerprints that attribute only for external members with an existing grant that omits `inherit`, since an alter spells it out while a new plain `GRANT` follows it at apply. A pair with a protected creator grant always wants ADMIN, so another grantor's ADMIN on it is left alone. PostgreSQL 15 supports only `admin`. On 16+, compare each option across direct grants and target existing rows with `GRANTED BY`. Plan option changes as `role.membership` alters and revoke dependent grants before removing ADMIN.
- `member_of` is the complete list of roles without a section (predefined, provider or another team's) that the role is directly in; naming a role with a section there is a config error, since that grant belongs in its `members`. `ClusterConfig.Memberships` and `MembershipOptions` merge both lists into role and member pairs, and everything after works on pairs. The target read covers both sides: every direct grant of a managed role and every grant to one. Grants a managed role made between two roles without a section are `Cluster.Dependents`, never changed, and block the loss of that grantor's ADMIN at plan time. `ExternalPaths` starts at the external roles managed roles are directly in, because the first link is now revocable.
- Unlisted members lose direct grants including `ADMIN OPTION`, even if they have no role section. A role with a section likewise loses its grants in roles without one unless `member_of` lists them. Preserve PostgreSQL 16+ automatic ADMIN-only creator grants from the bootstrap superuser. A member holding only that protected grant gets a separate access grant `GRANTED BY` itself. A manual ADMIN-only grant from the bootstrap superuser looks the same.
- Check that saved role and membership steps still match the managed role sections and the `members` and `member_of` lists before executing the first group. A never-created role leaves no catalog row in the fingerprint.
- Plan and apply both refuse to alter the role running them. Before the first group, `cmd/apply/role_check.go` checks authority in plan order. Check SET access to each new owner, inherited privileges of each current owner and the applying role's `CREATE` privilege on the database for schema transfers or `CREATEDB` for database transfers. For database-wide defaults, check creator membership on PostgreSQL 15 and inheritance on 16+.
- Never plan `DROP ROLE`. Before the first group, reject legacy saved `role` steps with operation `drop`. Membership revokes still use `role.membership` with operation `drop`.
- Role statements in schema files are stripped with a warning by `internal/postgres/no_effect.go` (`NoEffectRole`), like `OWNER TO` on any kind of object (`NoEffectOwner`)
- So is a switch of the session role (`NoEffectSetRole`: `SET ROLE`, `SET SESSION AUTHORIZATION`, either as a setting, and their `RESET`), which only ever ran on the plan database; the warning names `--role`
- A role the target lacks and no `[cluster.roles]` section creates is reported with `diff.MissingRoleError`, one wording for owners, default privilege creators, memberships and roles the schema files grant to
- So are statements on a schema or a database itself (`NoEffectSchema`, `NoEffectDatabase`): `GRANT`/`REVOKE`/`COMMENT`/`SECURITY LABEL ... ON SCHEMA` or `ON DATABASE`, `ALTER SCHEMA ... RENAME` and every `ALTER DATABASE`. They are not managed, and on an external plan database they would change a real schema or database. `NoEffectPrivilege` covers `GRANT`/`REVOKE` on the other kinds in `unmanagedGrantTargets` (parameter, tablespace, language, foreign-data wrapper or server, large object), and `NoEffectTablespace` every `CREATE`, `ALTER`, `DROP`, `COMMENT` and `SECURITY LABEL` on a tablespace

**pgschema Directives**:

- Special SQL comments control behavior: `--pgschema-lock-timeout`, `--pgschema-no-transaction`
- Handled in `cmd/apply/directive.go`

**Applying to a schema other than `public`**:

- Apply runs the plan with `search_path = <schema>, public`, and the plan leaves its own objects unqualified. `qualifyDrops` (`cmd/apply/drop_scope.go`) names the target schema in each `DROP` as it runs, so a drop of something an earlier statement already removed (an index with its column, a sequence with its table) is skipped or fails instead of reaching `public`. The plan itself stays unqualified, and a hand-added step (one with no `type`) runs as written, since its `DROP` may mean a temporary table. `TestTenantApplyLeavesPublicAlone` covers it

**Reference Implementations**:

- PostgreSQL's pg_dump serves as reference for system catalog queries (see **pg_dump Reference** skill)
- PostgreSQL's gram.y defines canonical SQL syntax (see **PostgreSQL Syntax Reference** skill)
- Local copies of PostgreSQL parser sources are available at `internal/gram.y` and `internal/scan.l` for quick reference

## Key Files Reference

**Entry Point & CLI**:

- `main.go` - Entry point, loads .env and calls cmd.Execute()
- `cmd/root.go` - Root CLI with global flags

**IR Package** (`./ir`):

- `ir/ir.go` - Core IR data structures for all schema objects
- `ir/inspector.go` - Database introspection using pgx (queries pg_catalog)
- `ir/normalize.go` - Schema normalization (version-specific differences, type mappings)
- `ir/quote.go` - Identifier quoting utilities
- `ir/ignore.go` - IgnoreConfig for filtering database objects with glob patterns (the `[ignore]` table of `pgschema.toml`)
- `ir/owners.go` - Reads configured schema and database ownership and collects object owners for dump ACL comparisons
- `ir/cluster.go` - `[cluster]` config types and validation, and the read of managed roles and memberships from the target
- `cmd/util/config.go` - `pgschema.toml` loader; each top-level TOML table is a field on `util.Config`
- `ir/queries/` - sqlc-generated code for type-safe SQL queries (`queries.sql`, `queries.sql.go`, `models.sql.go`, `dml.sql.go`, `sqlc.yaml`)

**Diff Package** (`internal/diff/`):

- `diff.go` - Main diff logic, schema comparison
- `table.go`, `column.go`, `constraint.go`, `index.go`, `trigger.go`, `view.go`, `function.go`, `procedure.go`, `sequence.go`, `type.go`, `policy.go` - Object-specific diff operations
- `privilege.go`, `column_privilege.go`, `default_privilege.go` - Permission management (GRANT/REVOKE, column-level privileges)
- `owner.go` - Schema ownership step for `[schema] owner` (`ALTER SCHEMA ... OWNER TO`)
- `database.go` - The database owner step for `[database] owner` (`ALTER DATABASE ... OWNER TO`)
- `role.go` - Role and membership steps for `[cluster]` (`CREATE`/`ALTER ROLE`, `GRANT role TO member`, `REVOKE role FROM member`)
- `collector.go` - SQL collection with context
- `topological.go` - Dependency sorting for migration ordering

**Testing**:

- `cmd/migrate_integration_test.go` - Main integration test suite (TestPlanAndApply)
- `cmd/schema_integration_test.go` - Schema-level integration tests
- `cmd/include_integration_test.go` - Include file processing tests
- `cmd/ignore_integration_test.go` - Ignore configuration tests
- `testdata/diff/` - 150+ diff test cases covering all schema object types
- `testdata/dump/` - Dump test suites (schema examples and issue-specific regressions)
- `testdata/include/` - Include file tests (domains, functions, materialized views, procedures, sequences, tables, types, views)
- See **Run Tests** skill for complete testing workflows

## Test Data Structure

### Diff Tests (`testdata/diff/`)

Tests are organized by object type (150+ test cases):

- `comment/` (12), `create_aggregate/` (4), `create_domain/` (5), `create_function/` (8), `create_index/` (2)
- `create_materialized_view/` (3), `create_policy/` (10), `create_procedure/` (3), `create_sequence/` (3)
- `create_table/` (59), `create_trigger/` (7), `create_type/` (3), `create_view/` (4)
- `default_privilege/` (9), `privilege/` (20)
- `dependency/` (13), `online/` (15), `migrate/` (5)

Each test case contains: `old.sql` (starting state), `new.sql` (desired state), `diff.sql` (expected migration DDL), plus `plan.json`, `plan.sql`, `plan.txt` (plan output formats)

### Dump Tests (`testdata/dump/`)

One directory per suite, with `manifest.json`, `raw.sql`, `pgdump.sql`, `pgschema.sql`:

- Schema examples: `bytebase/`, `employee/`, `inherits/`, `sakila/`, `tenant/`
- Issue regressions: `issue_125_*`, `issue_133_*`, `issue_183_*`, `issue_191_*`, `issue_252_*`, `issue_275_*`, `issue_307_*`, `issue_318_*`, `issue_320_*`, `issue_78_*`, `issue_80_*`, `issue_82_*`, `issue_83_*`

**pgdump.sql version gotcha**: `pgdump.sql` files are executed against all supported PostgreSQL versions (15-19). Version-specific SET parameters like `SET transaction_timeout = 0;` (PG 17+) must be commented out, e.g. `-- SET transaction_timeout = 0;`, or the test will fail on older versions.

### Include Tests (`testdata/include/`)

8 categories: `domains/`, `functions/`, `materialized_views/`, `procedures/`, `sequences/`, `tables/`, `types/`, `views/`

For detailed test workflows, filtering, and regeneration, see the **Run Tests** skill.
