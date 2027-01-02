> [!NOTE]
> pgplex: The Postgres Toolchain for Humans and Agents - [pgconsole](https://github.com/pgplex/pgconsole) · **pgschema** · [pgtui](https://github.com/pgplex/pgtui) · [pgparser](https://github.com/pgplex/pgparser)
> 
> Brought to you by [Bytebase](https://www.bytebase.com/), open-source database governance platform.

[![Try SQLBat, the best companion for pgschema. Catch risky schema changes before you merge.](docs/images/sqlbat.webp)](https://sqlbat.com/docs/integrations/pgschema)

<a href="https://www.star-history.com/?repos=pgplex%2Fpgschema&type=date&legend=top-left">
 <picture>
   <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/chart?repos=pgplex/pgschema&type=date&theme=dark&legend=top-left" />
   <source media="(prefers-color-scheme: light)" srcset="https://api.star-history.com/chart?repos=pgplex/pgschema&type=date&legend=top-left" />
   <img alt="Star History Chart" src="https://api.star-history.com/chart?repos=pgplex/pgschema&type=date&legend=top-left" />
 </picture>
</a>

**pgschema** is a CLI tool that brings Terraform-style declarative schema migration to PostgreSQL. Instead of writing migration files by hand, you declare the desired schema state and pgschema generates the migration plan automatically.

```
pgschema dump → edit schema.sql → pgschema plan → pgschema apply
```

- **Dump**: Extract the current database schema as SQL files
- **Plan**: Diff your edited schema against the live database, generate migration DDL
- **Apply**: Execute with concurrent change detection, transaction-adaptive execution, and lock timeout control

See more details in the [introduction blog post](https://www.pgschema.com/blog/pgschema-postgres-declarative-schema-migration-like-terraform).

![Dump the schema, add a name column to users in schema.sql, then preview and apply the change with pgschema.](docs/images/workflow.svg)

## Why pgschema

### State-based, not migration-file-based

Tools like Flyway and Liquibase require you to write and number migration files manually. pgschema works like Terraform: you declare what the schema *should look like*, and it figures out the SQL to get there. No migration history table, no manual sequencing.

### Deep Postgres support

pgschema is Postgres-only, which means it handles Postgres-specific objects that generic tools skip: row-level security policies, partitioned tables, partial indexes, constraint triggers, identity columns, domain types, default privileges, and column-level grants. See the full list [below](#supported-schema-objects).

### No shadow database required

Most state-based tools spin up a temporary "shadow" database to validate migrations. pgschema uses an embedded Postgres instance internally and cleans up after itself — no extra infrastructure needed.

### When to choose pgschema

- You want a fully free and open-source tool with no feature gating
- You want to version-control your schema as plain SQL and apply changes declaratively
- You need Postgres-specific features (RLS, partitioning, complex triggers) tracked in migrations
- You want migration validation without provisioning a separate shadow database
- You want a plan/preview step before applying changes, like `terraform plan`
- You're migrating from a manual SQL workflow and want structure without an ORM

### How it compares

| | pgschema | Flyway / Liquibase | Atlas |
|---|---|---|---|
| **Pricing** | **Free and open source (Apache 2.0)** | Free tier; advanced features paid | Free tier; advanced features paid |
| Workflow | State-based (desired state) | Migration-file-based | State-based |
| Database support | PostgreSQL only | Multi-database | Multi-database |
| Postgres-specific objects | Auto-detected and diffed (RLS, partitioning, triggers, …) | You write the migration SQL manually | Auto-detected and diffed |
| Shadow database | Not required | Not required | Required by default |
| Migration history table | Not required | Required | Not required |

### Why is it free?

Fair question. We have no current plans to charge for pgschema.

pgschema is sponsored by [Bytebase](https://www.bytebase.com), a commercial database Governance platform. Bytebase covers the needs of teams that require controls beyond schema migration — data access control, data masking, audit logging, and multi-database management across an organization.

## Supported Schema Objects

pgschema covers all the schema objects developers use in real-world Postgres applications, across versions 15-19:

| Object | Key Features |
|--------|-------------|
| **Tables** | Columns, identity/generated columns, partitioning (RANGE/LIST/HASH), LIKE clauses, inline and table-level constraints |
| **Constraints** | Primary keys, foreign keys (with ON DELETE/ON UPDATE), unique, check, NOT VALID, DEFERRABLE |
| **Indexes** | Regular, UNIQUE, partial, functional/expression; all methods (btree, hash, gist, spgist, gin, brin); CONCURRENTLY |
| **Views** | CREATE OR REPLACE, dependency-ordered migrations |
| **Materialized Views** | WITH [NO] DATA, indexes on materialized views |
| **Functions** | IN/OUT/INOUT parameters with defaults, SETOF/TABLE return types, SECURITY DEFINER, IMMUTABLE/STABLE/VOLATILE, STRICT |
| **Procedures** | IN/OUT/INOUT parameters with defaults, all procedural languages |
| **Aggregates** | SFUNC/STYPE/FINALFUNC/INITCOND, COMBINEFUNC and SERIALFUNC/DESERIALFUNC, moving-aggregate support, SORTOP, PARALLEL, ordered-set/hypothetical-set |
| **Triggers** | BEFORE/AFTER/INSTEAD OF, INSERT/UPDATE/DELETE/TRUNCATE, ROW/STATEMENT level, WHEN conditions, constraint triggers, REFERENCING OLD/NEW TABLE |
| **Sequences** | START WITH, INCREMENT BY, MINVALUE/MAXVALUE, CYCLE, CACHE, OWNED BY |
| **Types** | ENUM (add values in-place), composite types, range types |
| **Domains** | Base type, DEFAULT, NOT NULL, named and anonymous CHECK constraints |
| **Policies** | Row-level security (RLS), PERMISSIVE/RESTRICTIVE, ALL/SELECT/INSERT/UPDATE/DELETE commands, USING/WITH CHECK expressions, ENABLE/DISABLE/FORCE ROW LEVEL SECURITY |
| **Privileges** | GRANT/REVOKE for tables (including column-level), sequences, functions, procedures, aggregates, types/domains; WITH GRANT OPTION |
| **Default Privileges** | ALTER DEFAULT PRIVILEGES for tables, sequences, functions, types; per schema, or database-wide for the creator roles you list |
| **Comments** | COMMENT ON for tables, columns, constraints, views, materialized views, functions, procedures, aggregates, indexes |

See [Unsupported](https://www.pgschema.com/docs/syntax/unsupported) for objects that are explicitly out of scope.

### Beyond schema objects

A project can opt in to more through [`pgschema.toml`](https://www.pgschema.com/docs/cli/config). Nothing below is managed unless you configure it:

| Setting | What it manages |
|---------|-----------------|
| [`[ignore]`](https://www.pgschema.com/docs/cli/ignore) | Objects to leave out of dump, plan and apply |
| [`[data]`](https://www.pgschema.com/docs/workflow/config-data) | Rows of the lookup tables you list, such as countries or plan tiers |
| [`[cluster.roles]`](https://www.pgschema.com/docs/cli/roles-memberships) | Role attributes and memberships |
| [`[schema] owner`, `[database] owner`](https://www.pgschema.com/docs/cli/schema-database-owner) | The owner of the schema and of the database |
| [`[database] default_privileges`](https://www.pgschema.com/docs/syntax/alter_default_privileges#database-wide-defaults) | Database-wide default privileges of the creator roles you list |

## Installation

Visit https://www.pgschema.com/docs/installation

> [!NOTE]
> Windows is not supported. Please use WSL (Windows Subsystem for Linux) or a Linux VM.

### Nix (flake)

```bash
nix build
nix run
```

To pass arguments, use `--`:

```bash
nix run . -- plan
```

If the build fails with a `vendorHash` mismatch, update `nix/pgschema.nix` with the hash printed by Nix.

## Getting help

- [Docs](https://www.pgschema.com/docs)
- [GitHub issues](https://github.com/pgplex/pgschema/issues)

## Quick example

### Step 1: Dump schema

```bash
# Dump current schema
$ PGPASSWORD=testpwd1 pgschema dump \
    --host localhost \
    --db testdb \
    --user postgres \
    --schema public > schema.sql
```

### Step 2: Edit schema

```bash
# Edit schema file declaratively
--- a/schema.sql
+++ b/schema.sql
@@ -13,6 +13,7 @@
 CREATE TABLE IF NOT EXISTS users (
     id SERIAL,
     username varchar(50) NOT NULL,
+    age INT NOT NULL,
     CONSTRAINT users_pkey PRIMARY KEY (id),
     CONSTRAINT users_username_key UNIQUE (username)
 );
```

### Step 3: Generate plan

```bash
$ PGPASSWORD=testpwd1 pgschema plan \
    --host localhost \
    --db testdb \
    --user postgres \
    --schema public \
    --file schema.sql \
    --output-human stdout \
    --output-json plan.json

Plan: 1 to modify.

Summary by type:
  tables: 1 to modify

Tables:
  ~ users
    + age (column)

SQL to be executed:
--------------------------------------------------

ALTER TABLE users ADD COLUMN age integer NOT NULL;
```

### Step 4: Apply plan with confirmation

```bash
# Or use --auto-approve to skip confirmation
$ PGPASSWORD=testpwd1 pgschema apply \
    --host localhost \
    --db testdb \
    --user postgres \
    --schema public \
    --plan plan.json

Plan: 1 to modify.

Summary by type:
  tables: 1 to modify

Tables:
  ~ users
    + age (column)

SQL to be executed:
--------------------------------------------------

ALTER TABLE users ADD COLUMN age integer NOT NULL;

Do you want to apply these changes? (yes/no): yes

Applying changes...

Executing group 1/1...
  Executing 1 statements in implicit transaction
Changes applied successfully!
```

## LLM / AI Integration

pgschema is designed to work well in AI-assisted workflows:

- **[llms.txt](https://www.pgschema.com/llms.txt)** — concise machine-readable summary of pgschema capabilities
- **[llms-full.txt](https://www.pgschema.com/llms-full.txt)** — full documentation in a single file optimized for LLM context windows

These files follow the [llms.txt standard](https://llmstxt.org/) and are suitable for including in agent tool definitions, RAG pipelines, or system prompts when building AI-assisted database tooling.

![_](https://raw.githubusercontent.com/pgplex/pgschema/main/docs/images/copy-page.webp)

## Development

> [!NOTE] > **For external contributors**: If you require any features, please create a GitHub issue to discuss first instead of creating a PR directly.

### Build

```bash
git clone https://github.com/pgplex/pgschema.git
cd pgschema
go mod tidy
go build -o pgschema .
```

### Run tests

```bash
# Run unit tests only
go test -short -v ./...

# Run all tests including integration tests (starts embedded PostgreSQL, no Docker required)
go test -v ./...
```

## Sponsor

[Bytebase](https://www.bytebase.com?utm_sourcepgschema) - open source, web-based database DevSecOps platform.

<a href="https://www.bytebase.com?utm_sourcepgschema"><img src="https://raw.githubusercontent.com/pgplex/pgschema/main/docs/images/bytebase.webp" /></a>
