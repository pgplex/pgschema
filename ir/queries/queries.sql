-- Extension members are identified by their full pg_depend catalog identity.
-- Only deptype 'e' denotes membership; ordinary dependencies (including 'x',
-- AUTO_EXTENSION) must stay managed. Definitions and member ACLs are excluded
-- consistently for dump and both sides of planning. Schemas themselves remain
-- inspectable because an extension schema can also contain application objects.

-- GetSchemas retrieves all user-defined schemas
-- name: GetSchemas :many
SELECT 
    schema_name
FROM information_schema.schemata
WHERE 
    schema_name NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
    AND schema_name NOT LIKE 'pg_temp_%'
    AND schema_name NOT LIKE 'pg_toast_temp_%'
ORDER BY schema_name;

-- GetSchema retrieves a specific schema by name
-- name: GetSchema :one
SELECT 
    schema_name
FROM information_schema.schemata
WHERE 
    schema_name = $1
    AND schema_name NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
    AND schema_name NOT LIKE 'pg_temp_%'
    AND schema_name NOT LIKE 'pg_toast_temp_%';

-- GetTables retrieves all tables in the database with metadata
-- name: GetTables :many
SELECT
    t.table_schema,
    t.table_name,
    t.table_type,
    COALESCE(d.description, '') AS table_comment,
    c.relpersistence::text AS relpersistence
FROM information_schema.tables t
LEFT JOIN pg_namespace n ON n.nspname = t.table_schema
LEFT JOIN pg_class c ON c.relname = t.table_name AND c.relnamespace = n.oid
LEFT JOIN pg_description d ON d.objoid = c.oid AND d.classoid = 'pg_class'::regclass AND d.objsubid = 0
WHERE
    t.table_schema NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
    AND t.table_schema NOT LIKE 'pg_temp_%'
    AND t.table_schema NOT LIKE 'pg_toast_temp_%'
    AND t.table_type IN ('BASE TABLE', 'VIEW')
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_class'::regclass
            AND dep.objid = c.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY t.table_schema, t.table_name;

-- GetTablesForSchema retrieves all tables in a specific schema with metadata
-- name: GetTablesForSchema :many
SELECT
    t.table_schema,
    t.table_name,
    t.table_type,
    COALESCE(d.description, '') AS table_comment,
    c.relpersistence::text AS relpersistence,
    ARRAY(
        SELECT format('%I=%L', option_name, option_value)
        FROM pg_catalog.pg_options_to_table(c.reloptions)
        UNION ALL
        SELECT format('toast.%I=%L', option_name, option_value)
        FROM pg_catalog.pg_options_to_table(toast.reloptions)
    )::text[] AS storage_parameters
FROM (
    -- information_schema.tables without its privilege filter. The view lists
    -- only the tables the current role owns or has a privilege on, so under
    -- --role an existing table of another role was planned as a new one.
    SELECT
        nc.nspname::information_schema.sql_identifier AS table_schema,
        rel.relname::information_schema.sql_identifier AS table_name,
        (CASE WHEN rel.relkind IN ('r', 'p') THEN 'BASE TABLE'
              WHEN rel.relkind = 'v' THEN 'VIEW'
         END)::information_schema.character_data AS table_type
    FROM pg_catalog.pg_class rel
    JOIN pg_catalog.pg_namespace nc ON nc.oid = rel.relnamespace
    WHERE rel.relkind IN ('r', 'p', 'v')
) t
LEFT JOIN pg_namespace n ON n.nspname = t.table_schema
LEFT JOIN pg_class c ON c.relname = t.table_name AND c.relnamespace = n.oid
LEFT JOIN pg_class toast ON toast.oid = c.reltoastrelid
LEFT JOIN pg_description d ON d.objoid = c.oid AND d.classoid = 'pg_class'::regclass AND d.objsubid = 0
WHERE
    t.table_schema = $1
    AND t.table_type IN ('BASE TABLE', 'VIEW')
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_class'::regclass
            AND dep.objid = c.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY t.table_name;

-- GetColumns retrieves all columns for all tables
-- name: GetColumns :many
WITH column_base AS (
    SELECT
        c.table_schema,
        c.table_name,
        c.column_name,
        c.ordinal_position,
        c.column_default,
        c.is_nullable,
        c.data_type,
        c.character_maximum_length,
        c.numeric_precision,
        c.numeric_scale,
        c.udt_name,
        COALESCE(d.description, '') AS column_comment,
        -- Name of a NOT NULL constraint on this column that was added NOT VALID
        -- and never validated (PostgreSQL 18+; contype 'n' does not exist before
        -- that, so the join simply yields ''). attnotnull is already set for such
        -- a column, so this is the only signal that VALIDATE CONSTRAINT is still
        -- pending (issue #564).
        COALESCE(nn.conname, '') AS invalid_not_null_constraint,
        -- Explicit column collation, only when it differs from the data type's
        -- default collation (same rule as pg_dump). Always schema-qualified unless
        -- the collation lives in pg_catalog; like column types, the target-schema
        -- prefix is stripped at comparison/render time (issue #593).
        COALESCE(
            CASE
                WHEN colln.nspname = 'pg_catalog' THEN quote_ident(coll.collname)
                ELSE quote_ident(colln.nspname) || '.' || quote_ident(coll.collname)
            END,
            ''
        ) AS column_collation,
        CASE
            WHEN dt.typtype = 'd' THEN
                quote_ident(dn.nspname) || '.' || quote_ident(dt.typname)
            WHEN dt.typtype = 'e' OR dt.typtype = 'c' THEN
                quote_ident(dn.nspname) || '.' || quote_ident(dt.typname)
            WHEN dt.typtype = 'b' AND dt.typcategory = 'A' THEN
                -- Array types: apply same schema qualification logic to element type
                -- Use typcategory = 'A' rather than typelem <> 0; the latter is true
                -- for non-array fixed-length types like name (typelem points to char).
                -- Use format_type to preserve typmod for element types (e.g., varchar(128)[] for character varying(128)[])
                CASE
                    WHEN et.oid = '"char"'::regtype THEN '"char"'  -- unquoted, char means character(1)
                    WHEN en.nspname = 'pg_catalog' THEN et.typname::text
                    ELSE quote_ident(en.nspname) || '.' || quote_ident(et.typname)
                END || COALESCE(substring(format_type(a.atttypid, a.atttypmod) FROM '\([^)]*\)'), '') || '[]'
            WHEN dt.typtype = 'b' THEN
                -- Non-array base types: qualify if not in pg_catalog or table's schema
                -- Use format_type to preserve typmod for extension types (e.g., vector(384) for pgvector)
                CASE
                    -- Date/time and bit-string typmods are not exposed through
                    -- character_maximum_length/numeric_precision, so take them from
                    -- format_type (issue #699), e.g. timestamp(3), bit(3),
                    -- interval hour to minute
                    WHEN dn.nspname = 'pg_catalog' AND a.atttypmod >= 0 AND dt.typname = 'interval' THEN
                        format_type(a.atttypid, a.atttypmod)
                    WHEN dn.nspname = 'pg_catalog' AND a.atttypmod >= 0 AND dt.typname IN ('timestamp', 'timestamptz', 'time', 'timetz', 'bit', 'varbit') THEN
                        c.udt_name::text || COALESCE(substring(format_type(a.atttypid, a.atttypmod) FROM '\([^)]*\)'), '')
                    WHEN dt.oid = '"char"'::regtype THEN '"char"'  -- unquoted, char means character(1)
                    WHEN dn.nspname = 'pg_catalog' THEN c.udt_name::text
                    WHEN dn.nspname = c.table_schema THEN
                        quote_ident(dt.typname) || COALESCE(substring(format_type(a.atttypid, a.atttypmod) FROM '\([^)]*\)'), '')
                    ELSE
                        quote_ident(dn.nspname) || '.' || quote_ident(dt.typname) || COALESCE(substring(format_type(a.atttypid, a.atttypmod) FROM '\([^)]*\)'), '')
                END
            WHEN dt.typtype IN ('r', 'm') THEN
                -- Range and multirange types: built-in ones (int4range, int4multirange)
                -- stay bare, user-defined ones are schema-qualified like enums
                CASE
                    WHEN dn.nspname = 'pg_catalog' THEN dt.typname::text
                    ELSE quote_ident(dn.nspname) || '.' || quote_ident(dt.typname)
                END
            ELSE c.udt_name::text
        END AS resolved_type,
        c.is_identity,
        c.identity_generation,
        c.identity_start,
        c.identity_increment,
        c.identity_maximum,
        c.identity_minimum,
        c.identity_cycle,
        a.attgenerated,
        ad.adbin,
        ad.adrelid
    FROM information_schema.columns c
    LEFT JOIN pg_namespace n ON n.nspname = c.table_schema
    LEFT JOIN pg_class cl ON cl.relname = c.table_name AND cl.relnamespace = n.oid
    LEFT JOIN pg_description d ON d.objoid = cl.oid AND d.classoid = 'pg_class'::regclass AND d.objsubid = c.ordinal_position
    LEFT JOIN pg_attribute a ON a.attrelid = cl.oid AND a.attname = c.column_name
    LEFT JOIN pg_attrdef ad ON ad.adrelid = a.attrelid AND ad.adnum = a.attnum
    LEFT JOIN pg_type dt ON dt.oid = a.atttypid
    LEFT JOIN pg_namespace dn ON dt.typnamespace = dn.oid
    LEFT JOIN pg_type et ON dt.typelem = et.oid
    LEFT JOIN pg_namespace en ON et.typnamespace = en.oid
    LEFT JOIN pg_constraint nn ON nn.conrelid = cl.oid AND nn.contype = 'n' AND NOT nn.convalidated AND a.attnum = ANY(nn.conkey)
    LEFT JOIN pg_collation coll ON coll.oid = a.attcollation AND a.attcollation <> dt.typcollation
    LEFT JOIN pg_namespace colln ON colln.oid = coll.collnamespace
    WHERE
        c.table_schema NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
        AND c.table_schema NOT LIKE 'pg_temp_%'
        AND c.table_schema NOT LIKE 'pg_toast_temp_%'
        AND NOT EXISTS (
            SELECT 1 FROM pg_catalog.pg_depend dep
            WHERE dep.classid = 'pg_catalog.pg_class'::regclass
                AND dep.objid = cl.oid
                AND dep.objsubid = 0
                AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
                AND dep.refobjsubid = 0
                AND dep.deptype = 'e'
        )
)
SELECT
    cb.table_schema,
    cb.table_name,
    cb.column_name,
    cb.ordinal_position,
    -- Use the column_default from LATERAL join which has proper search_path set
    ge.column_default,
    cb.is_nullable,
    cb.data_type,
    cb.character_maximum_length,
    cb.numeric_precision,
    cb.numeric_scale,
    cb.udt_name,
    cb.column_comment,
    cb.invalid_not_null_constraint,
    cb.column_collation,
    cb.resolved_type,
    cb.is_identity,
    cb.identity_generation,
    cb.identity_start,
    cb.identity_increment,
    cb.identity_maximum,
    cb.identity_minimum,
    cb.identity_cycle,
    cb.attgenerated,
    -- Use LATERAL join to guarantee execution order:
    -- 1. set_config sets search_path to only the table's schema
    -- 2. pg_get_expr then uses that search_path
    -- This ensures cross-schema type references in column defaults and generated columns
    -- are properly qualified (Issue #218)
    ge.generated_expr
FROM column_base cb
LEFT JOIN LATERAL (
    SELECT
        -- Set search_path to only pg_catalog to force pg_get_expr to include schema qualifiers
        -- for all user-defined types and functions. The normalization code will then strip
        -- same-schema function qualifiers while preserving type qualifiers (Issue #218)
        set_config('search_path', 'pg_catalog', true) as dummy,
        CASE
            WHEN cb.attgenerated IN ('s', 'v') THEN NULL  -- Generated columns don't have defaults
            ELSE COALESCE(pg_get_expr(cb.adbin, cb.adrelid), cb.column_default)
        END as column_default,
        CASE
            WHEN cb.attgenerated IN ('s', 'v') THEN pg_get_expr(cb.adbin, cb.adrelid)
            ELSE NULL
        END as generated_expr
) ge ON true
ORDER BY cb.table_schema, cb.table_name, cb.ordinal_position;

-- GetColumnsForSchema retrieves all columns for tables in a specific schema
-- name: GetColumnsForSchema :many
WITH column_base AS (
    SELECT
        c.table_schema,
        c.table_name,
        c.column_name,
        c.ordinal_position,
        c.column_default,
        c.is_nullable,
        c.data_type,
        c.character_maximum_length,
        c.numeric_precision,
        c.numeric_scale,
        c.udt_name,
        COALESCE(d.description, '') AS column_comment,
        -- Name of a NOT NULL constraint on this column that was added NOT VALID
        -- and never validated (PostgreSQL 18+; contype 'n' does not exist before
        -- that, so the join simply yields ''). attnotnull is already set for such
        -- a column, so this is the only signal that VALIDATE CONSTRAINT is still
        -- pending (issue #564).
        COALESCE(nn.conname, '') AS invalid_not_null_constraint,
        -- Explicit column collation, only when it differs from the data type's
        -- default collation (same rule as pg_dump). Always schema-qualified unless
        -- the collation lives in pg_catalog; like column types, the target-schema
        -- prefix is stripped at comparison/render time (issue #593).
        COALESCE(
            CASE
                WHEN colln.nspname = 'pg_catalog' THEN quote_ident(coll.collname)
                ELSE quote_ident(colln.nspname) || '.' || quote_ident(coll.collname)
            END,
            ''
        ) AS column_collation,
        CASE
            WHEN dt.typtype = 'd' THEN
                quote_ident(dn.nspname) || '.' || quote_ident(dt.typname)
            WHEN dt.typtype = 'e' OR dt.typtype = 'c' THEN
                quote_ident(dn.nspname) || '.' || quote_ident(dt.typname)
            WHEN dt.typtype = 'b' AND dt.typcategory = 'A' THEN
                -- Array types: apply same schema qualification logic to element type
                -- Use typcategory = 'A' rather than typelem <> 0; the latter is true
                -- for non-array fixed-length types like name (typelem points to char).
                -- Use format_type to preserve typmod for element types (e.g., varchar(128)[] for character varying(128)[])
                CASE
                    WHEN et.oid = '"char"'::regtype THEN '"char"'  -- unquoted, char means character(1)
                    WHEN en.nspname = 'pg_catalog' THEN et.typname::text
                    ELSE quote_ident(en.nspname) || '.' || quote_ident(et.typname)
                END || COALESCE(substring(format_type(a.atttypid, a.atttypmod) FROM '\([^)]*\)'), '') || '[]'
            WHEN dt.typtype = 'b' THEN
                -- Non-array base types: qualify if not in pg_catalog or table's schema
                -- Use format_type to preserve typmod for extension types (e.g., vector(384) for pgvector)
                CASE
                    -- Date/time and bit-string typmods are not exposed through
                    -- character_maximum_length/numeric_precision, so take them from
                    -- format_type (issue #699), e.g. timestamp(3), bit(3),
                    -- interval hour to minute
                    WHEN dn.nspname = 'pg_catalog' AND a.atttypmod >= 0 AND dt.typname = 'interval' THEN
                        format_type(a.atttypid, a.atttypmod)
                    WHEN dn.nspname = 'pg_catalog' AND a.atttypmod >= 0 AND dt.typname IN ('timestamp', 'timestamptz', 'time', 'timetz', 'bit', 'varbit') THEN
                        c.udt_name::text || COALESCE(substring(format_type(a.atttypid, a.atttypmod) FROM '\([^)]*\)'), '')
                    WHEN dt.oid = '"char"'::regtype THEN '"char"'  -- unquoted, char means character(1)
                    WHEN dn.nspname = 'pg_catalog' THEN c.udt_name::text
                    WHEN dn.nspname = c.table_schema THEN
                        quote_ident(dt.typname) || COALESCE(substring(format_type(a.atttypid, a.atttypmod) FROM '\([^)]*\)'), '')
                    ELSE
                        quote_ident(dn.nspname) || '.' || quote_ident(dt.typname) || COALESCE(substring(format_type(a.atttypid, a.atttypmod) FROM '\([^)]*\)'), '')
                END
            WHEN dt.typtype IN ('r', 'm') THEN
                -- Range and multirange types: built-in ones (int4range, int4multirange)
                -- stay bare, user-defined ones are schema-qualified like enums
                CASE
                    WHEN dn.nspname = 'pg_catalog' THEN dt.typname::text
                    ELSE quote_ident(dn.nspname) || '.' || quote_ident(dt.typname)
                END
            ELSE c.udt_name::text
        END AS resolved_type,
        c.is_identity,
        c.identity_generation,
        c.identity_start,
        c.identity_increment,
        c.identity_maximum,
        c.identity_minimum,
        c.identity_cycle,
        a.attgenerated,
        ad.adbin,
        ad.adrelid,
        cl.oid AS table_oid
    FROM (
        -- The columns of information_schema.columns that are read here, with
        -- the expressions of the view and without its privilege filter. The
        -- view lists only the columns the current role may read or write, so
        -- a role without a privilege on a table saw none of its columns.
        SELECT
            nc.nspname::information_schema.sql_identifier AS table_schema,
            rel.relname::information_schema.sql_identifier AS table_name,
            att.attname::information_schema.sql_identifier AS column_name,
            att.attnum::information_schema.cardinal_number AS ordinal_position,
            (CASE WHEN att.attgenerated = '' THEN pg_get_expr(def.adbin, def.adrelid) END)::information_schema.character_data AS column_default,
            (CASE WHEN att.attnotnull OR (typ.typtype = 'd' AND typ.typnotnull) THEN 'NO' ELSE 'YES' END)::information_schema.yes_or_no AS is_nullable,
            (CASE WHEN typ.typtype = 'd' THEN
                CASE WHEN bt.typelem <> 0 AND bt.typlen = -1 THEN 'ARRAY'
                     WHEN nbt.nspname = 'pg_catalog' THEN format_type(typ.typbasetype, null)
                     ELSE 'USER-DEFINED' END
             ELSE
                CASE WHEN typ.typelem <> 0 AND typ.typlen = -1 THEN 'ARRAY'
                     WHEN nt.nspname = 'pg_catalog' THEN format_type(att.atttypid, null)
                     ELSE 'USER-DEFINED' END
             END)::information_schema.character_data AS data_type,
            information_schema._pg_char_max_length(information_schema._pg_truetypid(att, typ), information_schema._pg_truetypmod(att, typ))::information_schema.cardinal_number AS character_maximum_length,
            information_schema._pg_numeric_precision(information_schema._pg_truetypid(att, typ), information_schema._pg_truetypmod(att, typ))::information_schema.cardinal_number AS numeric_precision,
            information_schema._pg_numeric_scale(information_schema._pg_truetypid(att, typ), information_schema._pg_truetypmod(att, typ))::information_schema.cardinal_number AS numeric_scale,
            COALESCE(bt.typname, typ.typname)::information_schema.sql_identifier AS udt_name,
            (CASE WHEN att.attidentity IN ('a', 'd') THEN 'YES' ELSE 'NO' END)::information_schema.yes_or_no AS is_identity,
            (CASE att.attidentity WHEN 'a' THEN 'ALWAYS' WHEN 'd' THEN 'BY DEFAULT' END)::information_schema.character_data AS identity_generation,
            seq.seqstart::information_schema.character_data AS identity_start,
            seq.seqincrement::information_schema.character_data AS identity_increment,
            seq.seqmax::information_schema.character_data AS identity_maximum,
            seq.seqmin::information_schema.character_data AS identity_minimum,
            (CASE WHEN seq.seqcycle THEN 'YES' ELSE 'NO' END)::information_schema.yes_or_no AS identity_cycle
        FROM (pg_catalog.pg_attribute att LEFT JOIN pg_catalog.pg_attrdef def ON att.attrelid = def.adrelid AND att.attnum = def.adnum)
        JOIN (pg_catalog.pg_class rel JOIN pg_catalog.pg_namespace nc ON rel.relnamespace = nc.oid) ON att.attrelid = rel.oid
        JOIN (pg_catalog.pg_type typ JOIN pg_catalog.pg_namespace nt ON typ.typnamespace = nt.oid) ON att.atttypid = typ.oid
        LEFT JOIN (pg_catalog.pg_type bt JOIN pg_catalog.pg_namespace nbt ON bt.typnamespace = nbt.oid)
            ON typ.typtype = 'd' AND typ.typbasetype = bt.oid
        LEFT JOIN (pg_catalog.pg_depend seqdep JOIN pg_catalog.pg_sequence seq ON seqdep.classid = 'pg_catalog.pg_class'::regclass AND seqdep.objid = seq.seqrelid AND seqdep.deptype = 'i')
            ON seqdep.refclassid = 'pg_catalog.pg_class'::regclass AND seqdep.refobjid = rel.oid AND seqdep.refobjsubid = att.attnum
        WHERE att.attnum > 0
            AND NOT att.attisdropped
            AND rel.relkind IN ('r', 'v', 'f', 'p')
    ) c
    LEFT JOIN pg_namespace n ON n.nspname = c.table_schema
    LEFT JOIN pg_class cl ON cl.relname = c.table_name AND cl.relnamespace = n.oid
    LEFT JOIN pg_description d ON d.objoid = cl.oid AND d.classoid = 'pg_class'::regclass AND d.objsubid = c.ordinal_position
    LEFT JOIN pg_attribute a ON a.attrelid = cl.oid AND a.attname = c.column_name
    LEFT JOIN pg_attrdef ad ON ad.adrelid = a.attrelid AND ad.adnum = a.attnum
    LEFT JOIN pg_type dt ON dt.oid = a.atttypid
    LEFT JOIN pg_namespace dn ON dt.typnamespace = dn.oid
    LEFT JOIN pg_type et ON dt.typelem = et.oid
    LEFT JOIN pg_namespace en ON et.typnamespace = en.oid
    LEFT JOIN pg_constraint nn ON nn.conrelid = cl.oid AND nn.contype = 'n' AND NOT nn.convalidated AND a.attnum = ANY(nn.conkey)
    LEFT JOIN pg_collation coll ON coll.oid = a.attcollation AND a.attcollation <> dt.typcollation
    LEFT JOIN pg_namespace colln ON colln.oid = coll.collnamespace
    WHERE
        c.table_schema = $1
        AND NOT EXISTS (
            SELECT 1 FROM pg_catalog.pg_depend dep
            WHERE dep.classid = 'pg_catalog.pg_class'::regclass
                AND dep.objid = cl.oid
                AND dep.objsubid = 0
                AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
                AND dep.refobjsubid = 0
                AND dep.deptype = 'e'
        )
)
SELECT
    cb.table_schema,
    cb.table_name,
    cb.column_name,
    cb.ordinal_position,
    -- Use the column_default from LATERAL join which has proper search_path set
    ge.column_default,
    cb.is_nullable,
    cb.data_type,
    cb.character_maximum_length,
    cb.numeric_precision,
    cb.numeric_scale,
    cb.udt_name,
    cb.column_comment,
    cb.invalid_not_null_constraint,
    cb.column_collation,
    cb.resolved_type,
    cb.is_identity,
    cb.identity_generation,
    cb.identity_start,
    cb.identity_increment,
    cb.identity_maximum,
    cb.identity_minimum,
    cb.identity_cycle,
    cb.attgenerated,
    -- Use LATERAL join to guarantee execution order:
    -- 1. set_config sets search_path to only pg_catalog
    -- 2. pg_get_expr then uses that search_path and includes schema qualifiers for user types
    -- This ensures type references in column defaults and generated columns are properly
    -- qualified (Issue #218). The normalization code strips same-schema function qualifiers.
    --
    -- NOTE: The 'dummy' column in the LATERAL subquery forces set_config to execute
    -- before pg_get_expr. PostgreSQL evaluates SELECT columns left-to-right within
    -- a single query level. The LATERAL join guarantees this happens row-by-row,
    -- and 'ON true' in the join condition ensures the LATERAL subquery executes for every row.
    -- This pattern mirrors GetViewsForSchema (line 959-963) for consistency.
    --
    -- Alternative considered: Create a custom PostgreSQL function wrapping pg_get_expr
    -- with search_path control. Rejected because:
    -- 1. Requires creating database objects (function) on target database
    -- 2. pgschema operates in read-only inspection mode
    -- 3. LATERAL join pattern is PostgreSQL-native and well-documented
    ge.generated_expr
FROM column_base cb
LEFT JOIN LATERAL (
    SELECT
        -- Set search_path to only pg_catalog to force pg_get_expr to include schema qualifiers
        -- for all user-defined types and functions. The normalization code will then strip
        -- same-schema function qualifiers while preserving type qualifiers (Issue #218)
        set_config('search_path', 'pg_catalog', true) as dummy,
        CASE
            WHEN cb.attgenerated IN ('s', 'v') THEN NULL  -- Generated columns don't have defaults
            ELSE COALESCE(pg_get_expr(cb.adbin, cb.adrelid), cb.column_default)
        END as column_default,
        CASE
            WHEN cb.attgenerated IN ('s', 'v') THEN pg_get_expr(cb.adbin, cb.adrelid)
            ELSE NULL
        END as generated_expr
) ge ON true
ORDER BY cb.table_name, cb.ordinal_position;

-- GetConstraints retrieves all table constraints  
-- name: GetConstraints :many
SELECT 
    n.nspname AS table_schema,
    cl.relname AS table_name,
    c.conname AS constraint_name,
    CASE c.contype
        WHEN 'c' THEN 'CHECK'
        WHEN 'f' THEN 'FOREIGN KEY'
        WHEN 'p' THEN 'PRIMARY KEY'
        WHEN 'u' THEN 'UNIQUE'
        WHEN 'x' THEN 'EXCLUDE'
        ELSE 'UNKNOWN'
    END AS constraint_type,
    COALESCE(a.attname, '') AS column_name,
    COALESCE(a.attnum, 0) AS ordinal_position,
    COALESCE(fn.nspname, '') AS foreign_table_schema,
    COALESCE(fcl.relname, '') AS foreign_table_name,
    COALESCE(fa.attname, '') AS foreign_column_name,
    COALESCE(fa.attnum, 0) AS foreign_ordinal_position,
    cd.check_clause,
    cd.exclusion_definition,
    CASE c.confdeltype
        WHEN 'a' THEN 'NO ACTION'
        WHEN 'r' THEN 'RESTRICT'
        WHEN 'c' THEN 'CASCADE'
        WHEN 'n' THEN 'SET NULL'
        WHEN 'd' THEN 'SET DEFAULT'
        ELSE NULL
    END AS delete_rule,
    CASE c.confupdtype
        WHEN 'a' THEN 'NO ACTION'
        WHEN 'r' THEN 'RESTRICT'
        WHEN 'c' THEN 'CASCADE'
        WHEN 'n' THEN 'SET NULL'
        WHEN 'd' THEN 'SET DEFAULT'
        ELSE NULL
    END AS update_rule,
    c.condeferrable AS deferrable,
    c.condeferred AS initially_deferred,
    c.convalidated AS is_valid,
    COALESCE((to_jsonb(c) ->> 'conperiod')::boolean, false) AS is_period,
    c.connoinherit AS no_inherit,
    -- MATCH FULL (pg_constraint.confmatchtype = 'f'); only foreign keys can set it.
    (c.confmatchtype = 'f') AS match_full,
    -- ON DELETE SET NULL/SET DEFAULT (column list), PG15+ (pg_constraint.confdelsetcols).
    -- Rendered as a JSON array of column names so it survives the per-column row fan-out
    -- and stays a single scalar on PG14 (where the attribute does not exist). Issue #589.
    COALESCE(ds.delete_set_columns, '') AS delete_set_columns,
    -- COMMENT ON CONSTRAINT (issue #674)
    COALESCE(obj_description(c.oid, 'pg_constraint'), '') AS constraint_comment,
    ARRAY(
        SELECT ia.attname::text
        FROM unnest(i.indkey) WITH ORDINALITY AS k(attnum, ord)
        JOIN pg_attribute ia ON ia.attrelid = c.conrelid AND ia.attnum = k.attnum
        WHERE c.contype IN ('p', 'u') AND k.ord > i.indnkeyatts
        ORDER BY k.ord
    )::text[] AS include_columns
FROM pg_constraint c
JOIN pg_class cl ON c.conrelid = cl.oid
JOIN pg_namespace n ON cl.relnamespace = n.oid
LEFT JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = ANY(c.conkey)
LEFT JOIN pg_class fcl ON c.confrelid = fcl.oid
LEFT JOIN pg_namespace fn ON fcl.relnamespace = fn.oid
LEFT JOIN pg_attribute fa ON fa.attrelid = c.confrelid AND fa.attnum = c.confkey[array_position(c.conkey, a.attnum)]
LEFT JOIN pg_index i ON i.indexrelid = c.conindid
LEFT JOIN LATERAL (
    SELECT jsonb_agg(da.attname ORDER BY e.ord)::text AS delete_set_columns
    FROM jsonb_array_elements_text(
        CASE WHEN jsonb_typeof(to_jsonb(c) -> 'confdelsetcols') = 'array'
             THEN to_jsonb(c) -> 'confdelsetcols'
             ELSE '[]'::jsonb END
    ) WITH ORDINALITY AS e(attnum, ord)
    JOIN pg_attribute da ON da.attrelid = c.conrelid AND da.attnum = e.attnum::int
) ds ON true
LEFT JOIN LATERAL (
    SELECT
        -- Render with search_path set to the table's own schema so same-schema
        -- type/function references come out unqualified while cross-schema
        -- references stay qualified. This matches how the desired state renders
        -- in its temporary schema, keeping both sides comparable (issue #449).
        set_config('search_path', quote_ident(n.nspname), true) AS dummy,
        CASE WHEN c.contype = 'c' THEN pg_get_constraintdef(c.oid, true) ELSE NULL END AS check_clause,
        CASE WHEN c.contype = 'x' THEN pg_get_constraintdef(c.oid, true) ELSE NULL END AS exclusion_definition
) cd ON true
WHERE n.nspname NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
    AND n.nspname NOT LIKE 'pg_temp_%'
    AND n.nspname NOT LIKE 'pg_toast_temp_%'
    -- Skip inherited per-partition constraint copies (conparentid != 0) that
    -- PostgreSQL auto-creates on partition children. pg_dump omits these;
    -- only root constraints (conparentid = 0) and child-specific constraints
    -- are dumpable. PARTITION OF auto-creates the inherited copies.
    AND c.conparentid = 0
    -- Skip the CHECK constraints an INHERITS child shares with a parent
    -- (coninhcount > 0; conparentid stays 0 outside partitioning), whether
    -- the child merely inherited the copy or also declared it. CREATE TABLE
    -- ... INHERITS and ALTER TABLE parent ADD CONSTRAINT recreate them.
    -- Partitions keep their copies: the partition code reconciles them on
    -- DETACH (issue #639).
    AND NOT (c.contype = 'c' AND c.coninhcount > 0 AND NOT cl.relispartition)
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_class'::regclass
            AND dep.objid = cl.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY n.nspname, cl.relname, c.contype, c.conname, a.attnum;

-- GetIndexes retrieves all indexes including regular and unique indexes created with CREATE INDEX
-- IMPORTANT: Uses LATERAL join with set_config to temporarily set search_path to empty
-- This ensures pg_get_expr() includes schema qualifiers for types in partial index predicates,
-- matching pg_dump's behavior and preventing false positives when comparing schemas
-- name: GetIndexes :many
WITH index_base AS (
    SELECT
        n.nspname as schemaname,
        t.relname as tablename,
        i.relname as indexname,
        idx.indisunique as is_unique,
        idx.indisprimary as is_primary,
        idx.indisvalid as is_valid,
        (idx.indpred IS NOT NULL) as is_partial,
        am.amname as method,
        pg_get_indexdef(idx.indexrelid) as indexdef,
        idx.indpred,
        idx.indrelid,
        CASE
            WHEN idx.indexprs IS NOT NULL THEN true
            ELSE false
        END as has_expressions
    FROM pg_index idx
    JOIN pg_class i ON i.oid = idx.indexrelid
    JOIN pg_class t ON t.oid = idx.indrelid
    JOIN pg_namespace n ON n.oid = t.relnamespace
    JOIN pg_am am ON am.oid = i.relam
    WHERE
        NOT idx.indisprimary
        AND NOT EXISTS (
            SELECT 1 FROM pg_constraint c
            WHERE c.conindid = idx.indexrelid
            AND c.contype IN ('u', 'p', 'x')
        )
        AND n.nspname NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
        AND n.nspname NOT LIKE 'pg_temp_%'
        AND n.nspname NOT LIKE 'pg_toast_temp_%'
        AND NOT EXISTS (
            SELECT 1 FROM pg_catalog.pg_depend dep
            WHERE dep.classid = 'pg_catalog.pg_class'::regclass
                AND dep.objid = t.oid
                AND dep.objsubid = 0
                AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
                AND dep.refobjsubid = 0
                AND dep.deptype = 'e'
        )
        AND NOT EXISTS (
            SELECT 1 FROM pg_catalog.pg_depend dep
            WHERE dep.classid = 'pg_catalog.pg_class'::regclass
                AND dep.objid = i.oid
                AND dep.objsubid = 0
                AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
                AND dep.refobjsubid = 0
                AND dep.deptype = 'e'
        )
)
SELECT
    ib.schemaname,
    ib.tablename,
    ib.indexname,
    ib.is_unique,
    ib.is_primary,
    ib.is_valid,
    ib.is_partial,
    ib.method,
    ib.indexdef,
    -- Use LATERAL join to guarantee execution order:
    -- 1. set_config sets search_path to empty (like pg_dump does)
    -- 2. pg_get_expr then uses that search_path
    -- This ensures type references are schema-qualified (e.g., 'value'::public.my_enum)
    sp.partial_predicate,
    ib.has_expressions
FROM index_base ib
CROSS JOIN LATERAL (
    SELECT
        set_config('search_path', '', true) as dummy,
        CASE
            WHEN ib.indpred IS NOT NULL THEN pg_get_expr(ib.indpred, ib.indrelid)
            ELSE NULL
        END as partial_predicate
) sp
ORDER BY ib.schemaname, ib.tablename, ib.indexname;

-- GetIndexesForSchema retrieves all indexes for a specific schema
-- IMPORTANT: Uses LATERAL join with set_config to temporarily set search_path to empty
-- This ensures pg_get_expr() includes schema qualifiers for types in partial index predicates,
-- matching pg_dump's behavior and preventing false positives when comparing schemas
-- name: GetIndexesForSchema :many
WITH index_base AS (
    SELECT
        n.nspname as schemaname,
        t.relname as tablename,
        i.relname as indexname,
        COALESCE(pi.relname, '') AS parent_index,
        COALESCE(pn.nspname, '') AS parent_index_schema,
        idx.indisunique as is_unique,
        idx.indisprimary as is_primary,
        idx.indisvalid as is_valid,
        (idx.indpred IS NOT NULL) as is_partial,
        am.amname as method,
        pg_get_indexdef(idx.indexrelid) as indexdef,
        idx.indpred,
        idx.indrelid,
        CASE
            WHEN idx.indexprs IS NOT NULL THEN true
            ELSE false
        END as has_expressions,
        COALESCE(d.description, '') AS index_comment,
        COALESCE(i.reloptions, '{}') AS reloptions,
        idx.indnkeyatts as num_key_columns,
        idx.indnatts as num_columns,
        ARRAY(
            SELECT pg_get_indexdef(idx.indexrelid, k::int, true)
            FROM generate_series(1, idx.indnkeyatts) k
        ) as column_definitions,
        ARRAY(
            SELECT
                CASE
                    WHEN (idx.indoption[k-1] & 1) = 1 THEN 'DESC'
                    ELSE 'ASC'
                END
            FROM generate_series(1, idx.indnkeyatts) k
        ) as column_directions,
        ARRAY(
            SELECT
                CASE
                    WHEN (idx.indoption[k-1] & 2) = 2 THEN 'NULLS FIRST'
                    ELSE 'NULLS LAST'
                END
            FROM generate_series(1, idx.indnkeyatts) k
        ) as column_null_orderings,
        ARRAY(
            SELECT CASE
                WHEN opc.opcdefault AND ia.attoptions IS NULL THEN ''  -- Omit default operator classes
                WHEN opn.nspname IN ('pg_catalog', n.nspname) THEN quote_ident(opc.opcname)
                ELSE quote_ident(opn.nspname) || '.' || quote_ident(opc.opcname)
            END || COALESCE(
                -- Operator class parameters, e.g. gist_trgm_ops (siglen='32')
                (SELECT ' (' || string_agg(quote_ident(option_name) || '=' || quote_literal(option_value), ', ' ORDER BY option_name) || ')'
                 FROM pg_options_to_table(ia.attoptions)),
                ''
            )
            FROM generate_series(1, idx.indnkeyatts) k
            LEFT JOIN pg_opclass opc ON opc.oid = idx.indclass[k-1]
            LEFT JOIN pg_namespace opn ON opn.oid = opc.opcnamespace
            LEFT JOIN pg_attribute ia ON ia.attrelid = idx.indexrelid AND ia.attnum = k
            ORDER BY k
        ) as column_opclasses,
        ARRAY(
            -- Explicit collation, only when it differs from the collation of the column
            -- or expression (same rule as pg_get_indexdef). The collation of an expression
            -- is not in the catalog, so look for the COLLATE that pg_get_indexdef prints.
            -- Schema-qualified unless it lives in pg_catalog, like column collations.
            SELECT CASE
                WHEN coll.oid IS NULL OR coll.oid = ta.attcollation THEN ''
                WHEN ta.attcollation IS NULL AND strpos(
                    pg_get_indexdef(idx.indexrelid, 0, true),
                    pg_get_indexdef(idx.indexrelid, k::int, true) || ' COLLATE ' ||
                    CASE WHEN pg_collation_is_visible(coll.oid) THEN '' ELSE quote_ident(colln.nspname) || '.' END ||
                    quote_ident(coll.collname)
                ) = 0 THEN ''
                WHEN colln.nspname = 'pg_catalog' THEN quote_ident(coll.collname)
                ELSE quote_ident(colln.nspname) || '.' || quote_ident(coll.collname)
            END
            FROM generate_series(1, idx.indnkeyatts) k
            LEFT JOIN pg_collation coll ON coll.oid = idx.indcollation[k-1]
            LEFT JOIN pg_namespace colln ON colln.oid = coll.collnamespace
            LEFT JOIN pg_attribute ta ON ta.attrelid = idx.indrelid AND ta.attnum = idx.indkey[k-1] AND ta.attnum <> 0
            ORDER BY k
        ) as column_collations,
        ARRAY(
            SELECT pg_get_indexdef(idx.indexrelid, k::int, true)
            FROM generate_series(idx.indnkeyatts + 1, idx.indnatts) k
        ) as include_columns
    FROM pg_index idx
    JOIN pg_class i ON i.oid = idx.indexrelid
    JOIN pg_class t ON t.oid = idx.indrelid
    JOIN pg_namespace n ON n.oid = t.relnamespace
    JOIN pg_am am ON am.oid = i.relam
    LEFT JOIN pg_description d ON d.objoid = i.oid AND d.objsubid = 0
    LEFT JOIN pg_inherits inh ON inh.inhrelid = i.oid
    LEFT JOIN pg_class pi ON pi.oid = inh.inhparent
    LEFT JOIN pg_namespace pn ON pn.oid = pi.relnamespace
    WHERE
        NOT idx.indisprimary
        AND NOT EXISTS (
            SELECT 1 FROM pg_constraint c
            WHERE c.conindid = idx.indexrelid
            AND c.contype IN ('u', 'p', 'x')
        )
        AND n.nspname = $1
        AND NOT EXISTS (
            SELECT 1 FROM pg_catalog.pg_depend dep
            WHERE dep.classid = 'pg_catalog.pg_class'::regclass
                AND dep.objid = t.oid
                AND dep.objsubid = 0
                AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
                AND dep.refobjsubid = 0
                AND dep.deptype = 'e'
        )
        AND NOT EXISTS (
            SELECT 1 FROM pg_catalog.pg_depend dep
            WHERE dep.classid = 'pg_catalog.pg_class'::regclass
                AND dep.objid = i.oid
                AND dep.objsubid = 0
                AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
                AND dep.refobjsubid = 0
                AND dep.deptype = 'e'
        )
)
SELECT
    ib.schemaname,
    ib.tablename,
    ib.indexname,
    ib.parent_index,
    ib.parent_index_schema,
    ib.is_unique,
    ib.is_primary,
    ib.is_valid,
    ib.is_partial,
    ib.method,
    ib.indexdef,
    -- Use LATERAL join to guarantee execution order:
    -- 1. set_config sets search_path to empty (like pg_dump does)
    -- 2. pg_get_expr then uses that search_path
    -- This ensures type references are schema-qualified (e.g., 'value'::public.my_enum)
    sp.partial_predicate,
    ib.has_expressions,
    ib.index_comment,
    ib.reloptions,
    ib.num_key_columns,
    ib.num_columns,
    ib.column_definitions,
    ib.column_directions,
    ib.column_null_orderings,
    ib.column_opclasses,
    ib.column_collations,
    ib.include_columns
FROM index_base ib
CROSS JOIN LATERAL (
    SELECT
        set_config('search_path', '', true) as dummy,
        CASE
            WHEN ib.indpred IS NOT NULL THEN pg_get_expr(ib.indpred, ib.indrelid)
            ELSE NULL
        END as partial_predicate
) sp
ORDER BY ib.schemaname, ib.tablename, ib.indexname;

-- GetSequences retrieves all sequences
-- name: GetSequences :many
SELECT 
    sequence_schema,
    sequence_name,
    data_type,
    start_value,
    minimum_value,
    maximum_value,
    increment,
    cycle_option
FROM information_schema.sequences s
JOIN pg_namespace n ON n.nspname = s.sequence_schema
JOIN pg_class c ON c.relnamespace = n.oid AND c.relname = s.sequence_name
WHERE 
    sequence_schema NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
    AND sequence_schema NOT LIKE 'pg_temp_%'
    AND sequence_schema NOT LIKE 'pg_toast_temp_%'
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_class'::regclass
            AND dep.objid = c.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
    -- SERIAL/identity sequences inherit the owning extension table's boundary.
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend owned
        JOIN pg_catalog.pg_depend ext ON ext.objid = owned.refobjid
            AND ext.classid = 'pg_catalog.pg_class'::regclass
            AND ext.objsubid = 0
            AND ext.refclassid = 'pg_catalog.pg_extension'::regclass
            AND ext.refobjsubid = 0
            AND ext.deptype = 'e'
        WHERE c.relkind = 'S'
            AND owned.classid = 'pg_catalog.pg_class'::regclass
            AND owned.objid = c.oid
            AND owned.objsubid = 0
            AND owned.refclassid = 'pg_catalog.pg_class'::regclass
            AND owned.refobjsubid > 0
            AND owned.deptype IN ('a', 'i')
    )
ORDER BY sequence_schema, sequence_name;

-- GetFunctions retrieves all user-defined functions (excluding extension members)
-- name: GetFunctions :many
SELECT
    r.routine_schema,
    r.routine_name,
    p.prosrc AS routine_definition,
    r.routine_type,
    COALESCE(pg_get_function_result(p.oid), r.data_type) AS data_type,
    r.external_language,
    COALESCE(desc_func.description, '') AS function_comment,
    oidvectortypes(p.proargtypes) AS function_arguments,
    pg_get_function_arguments(p.oid) AS function_signature,
    -- Identity form of the arguments, as the privilege queries name a function
    pg_get_function_identity_arguments(p.oid) AS function_identity_arguments,
    CASE p.provolatile
        WHEN 'i' THEN 'IMMUTABLE'
        WHEN 's' THEN 'STABLE'
        WHEN 'v' THEN 'VOLATILE'
        ELSE NULL
    END AS volatility,
    p.proisstrict AS is_strict,
    p.prosecdef AS is_security_definer
FROM information_schema.routines r
LEFT JOIN pg_proc p ON p.proname = r.routine_name
    AND p.pronamespace = (SELECT oid FROM pg_namespace WHERE nspname = r.routine_schema)
    AND p.oid = (regexp_match(r.specific_name, '_(\d+)$'))[1]::oid
LEFT JOIN pg_description desc_func ON desc_func.objoid = p.oid AND desc_func.classoid = 'pg_proc'::regclass
WHERE
    r.routine_schema NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
    AND r.routine_schema NOT LIKE 'pg_temp_%'
    AND r.routine_schema NOT LIKE 'pg_toast_temp_%'
    AND r.routine_type = 'FUNCTION'
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_proc'::regclass
            AND dep.objid = p.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
    -- Skip functions PostgreSQL created for another object (pg_dump does the same):
    -- a range type's constructors, for example, depend internally on the type
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_proc'::regclass
            AND dep.objid = p.oid
            AND dep.deptype = 'i'
    )
ORDER BY r.routine_schema, r.routine_name;

-- GetProcedures retrieves all user-defined procedures (excluding extension members)
-- name: GetProcedures :many
SELECT
    r.routine_schema,
    r.routine_name,
    p.prosrc AS routine_definition,
    r.routine_type,
    r.external_language,
    COALESCE(desc_proc.description, '') AS procedure_comment,
    oidvectortypes(p.proargtypes) AS procedure_arguments,
    pg_get_function_arguments(p.oid) AS procedure_signature,
    p.prosecdef AS is_security_definer,
    COALESCE(p.proconfig, '{}') AS set_config
FROM information_schema.routines r
LEFT JOIN pg_proc p ON p.proname = r.routine_name
    AND p.pronamespace = (SELECT oid FROM pg_namespace WHERE nspname = r.routine_schema)
    AND p.oid = (regexp_match(r.specific_name, '_(\d+)$'))[1]::oid
LEFT JOIN pg_description desc_proc ON desc_proc.objoid = p.oid AND desc_proc.classoid = 'pg_proc'::regclass
WHERE
    r.routine_schema NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
    AND r.routine_schema NOT LIKE 'pg_temp_%'
    AND r.routine_schema NOT LIKE 'pg_toast_temp_%'
    AND r.routine_type = 'PROCEDURE'
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_proc'::regclass
            AND dep.objid = p.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
    -- Skip functions PostgreSQL created for another object (pg_dump does the same):
    -- a range type's constructors, for example, depend internally on the type
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_proc'::regclass
            AND dep.objid = p.oid
            AND dep.deptype = 'i'
    )
ORDER BY r.routine_schema, r.routine_name;

-- GetAggregates retrieves all user-defined aggregates
-- name: GetAggregates :many
SELECT 
    n.nspname AS aggregate_schema,
    p.proname AS aggregate_name,
    pg_get_function_arguments(p.oid) AS aggregate_signature,
    oidvectortypes(p.proargtypes) AS aggregate_arguments,
    format_type(p.prorettype, NULL) AS aggregate_return_type,
    -- Get transition function
    COALESCE(tf.proname, '') AS transition_function,
    COALESCE(tfn.nspname, '') AS transition_function_schema,
    -- Get state type
    CASE
        WHEN stn.nspname IS NULL OR stn.nspname = 'pg_catalog' THEN
            format_type(a.aggtranstype, NULL)
        WHEN stt.typtype = 'b' AND stt.typcategory = 'A' THEN
            CASE
                WHEN sten.nspname = 'pg_catalog' THEN stet.typname::text
                ELSE quote_ident(sten.nspname) || '.' || quote_ident(stet.typname)
            END || COALESCE(substring(format_type(a.aggtranstype, NULL) FROM '\([^)]*\)'), '') || '[]'
        ELSE quote_ident(stn.nspname) || '.' || quote_ident(stt.typname)
    END AS state_type,
    -- Get initial condition
    a.agginitval AS initial_condition,
    -- Get final function if exists
    COALESCE(ff.proname, '') AS final_function,
    COALESCE(ffn.nspname, '') AS final_function_schema,
    -- Comment
    COALESCE(d.description, '') AS aggregate_comment
FROM pg_proc p
JOIN pg_namespace n ON p.pronamespace = n.oid
JOIN pg_aggregate a ON a.aggfnoid = p.oid
LEFT JOIN pg_type stt ON stt.oid = a.aggtranstype
LEFT JOIN pg_namespace stn ON stt.typnamespace = stn.oid
LEFT JOIN pg_type stet ON stt.typelem = stet.oid
LEFT JOIN pg_namespace sten ON stet.typnamespace = sten.oid
LEFT JOIN pg_proc tf ON a.aggtransfn = tf.oid
LEFT JOIN pg_namespace tfn ON tf.pronamespace = tfn.oid
LEFT JOIN pg_proc ff ON a.aggfinalfn = ff.oid
LEFT JOIN pg_namespace ffn ON ff.pronamespace = ffn.oid
LEFT JOIN pg_description d ON d.objoid = p.oid AND d.classoid = 'pg_proc'::regclass
WHERE p.prokind = 'a'  -- Only aggregates
    AND n.nspname NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
    AND n.nspname NOT LIKE 'pg_temp_%'
    AND n.nspname NOT LIKE 'pg_toast_temp_%'
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_proc'::regclass
            AND dep.objid = p.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
    -- Skip functions PostgreSQL created for another object (pg_dump does the same):
    -- a range type's constructors, for example, depend internally on the type
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_proc'::regclass
            AND dep.objid = p.oid
            AND dep.deptype = 'i'
    )
ORDER BY n.nspname, p.proname;

-- GetViews retrieves all views and materialized views
-- name: GetViews :many
SELECT 
    n.nspname AS table_schema,
    c.relname AS table_name,
    pg_get_viewdef(c.oid, true) AS view_definition,
    COALESCE(d.description, '') AS view_comment,
    (c.relkind = 'm') AS is_materialized
FROM pg_class c
JOIN pg_namespace n ON c.relnamespace = n.oid
LEFT JOIN pg_description d ON d.objoid = c.oid AND d.classoid = 'pg_class'::regclass AND d.objsubid = 0
WHERE 
    c.relkind IN ('v', 'm') -- views and materialized views
    AND n.nspname NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
    AND n.nspname NOT LIKE 'pg_temp_%'
    AND n.nspname NOT LIKE 'pg_toast_temp_%'
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_class'::regclass
            AND dep.objid = c.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY n.nspname, c.relname;


-- GetTypes retrieves all user-defined types (ENUM and composite types)
-- name: GetTypes :many
SELECT 
    n.nspname AS type_schema,
    t.typname AS type_name,
    CASE t.typtype
        WHEN 'e' THEN 'ENUM'
        WHEN 'c' THEN 'COMPOSITE'
        ELSE 'OTHER'
    END AS type_kind,
    COALESCE(d.description, '') AS type_comment
FROM pg_type t
JOIN pg_namespace n ON t.typnamespace = n.oid
LEFT JOIN pg_description d ON d.objoid = t.oid AND d.classoid = 'pg_type'::regclass
LEFT JOIN pg_class c ON t.typrelid = c.oid
WHERE t.typtype IN ('e', 'c')  -- ENUM and composite types only
    AND n.nspname NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
    AND n.nspname NOT LIKE 'pg_temp_%'
    AND n.nspname NOT LIKE 'pg_toast_temp_%'
    AND (t.typtype = 'e' OR (t.typtype = 'c' AND c.relkind = 'c'))  -- For composite types, only include true composite types (not table types)
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_type'::regclass
            AND dep.objid = t.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY n.nspname, t.typname;

-- GetEnumValues retrieves enum values for ENUM types
-- name: GetEnumValues :many
SELECT 
    n.nspname AS type_schema,
    t.typname AS type_name,
    e.enumlabel AS enum_value,
    e.enumsortorder AS enum_order
FROM pg_enum e
JOIN pg_type t ON e.enumtypid = t.oid
JOIN pg_namespace n ON t.typnamespace = n.oid
WHERE n.nspname NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
    AND n.nspname NOT LIKE 'pg_temp_%'
    AND n.nspname NOT LIKE 'pg_toast_temp_%'
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_type'::regclass
            AND dep.objid = t.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY n.nspname, t.typname, e.enumsortorder;

-- GetCompositeTypeColumns retrieves columns for composite types
-- name: GetCompositeTypeColumns :many
SELECT 
    n.nspname AS type_schema,
    t.typname AS type_name,
    a.attname AS column_name,
    a.attnum AS column_position,
    CASE
        WHEN atn.nspname IS NULL OR atn.nspname = 'pg_catalog' THEN
            format_type(a.atttypid, a.atttypmod)
        WHEN at.typtype = 'b' AND at.typcategory = 'A' THEN
            CASE
                WHEN aen.nspname = 'pg_catalog' THEN aet.typname::text
                ELSE quote_ident(aen.nspname) || '.' || quote_ident(aet.typname)
            END || COALESCE(substring(format_type(a.atttypid, a.atttypmod) FROM '\([^)]*\)'), '') || '[]'
        ELSE
            quote_ident(atn.nspname) || '.' || quote_ident(at.typname)
            || COALESCE(substring(format_type(a.atttypid, a.atttypmod) FROM '\([^)]*\)'), '')
    END AS column_type
FROM pg_type t
JOIN pg_namespace n ON t.typnamespace = n.oid
JOIN pg_class c ON t.typrelid = c.oid
JOIN pg_attribute a ON c.oid = a.attrelid
LEFT JOIN pg_type at ON at.oid = a.atttypid
LEFT JOIN pg_namespace atn ON at.typnamespace = atn.oid
LEFT JOIN pg_type aet ON at.typelem = aet.oid
LEFT JOIN pg_namespace aen ON aet.typnamespace = aen.oid
WHERE t.typtype = 'c'  -- composite types only
    AND c.relkind = 'c'  -- only true composite types, not table types
    AND a.attnum > 0  -- exclude system columns
    AND NOT a.attisdropped  -- exclude dropped columns
    AND n.nspname NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
    AND n.nspname NOT LIKE 'pg_temp_%'
    AND n.nspname NOT LIKE 'pg_toast_temp_%'
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_type'::regclass
            AND dep.objid = t.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY n.nspname, t.typname, a.attnum;

-- GetTriggers retrieves all triggers
-- name: GetTriggers :many
SELECT 
    trigger_schema,
    trigger_name,
    event_object_table,
    action_timing,
    event_manipulation,
    action_statement,
    action_condition,
    action_orientation
FROM information_schema.triggers it
JOIN pg_namespace n ON n.nspname = it.trigger_schema
JOIN pg_class c ON c.relnamespace = n.oid AND c.relname = it.event_object_table
JOIN pg_trigger t ON t.tgrelid = c.oid AND t.tgname = it.trigger_name
WHERE 
    trigger_schema NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
    AND trigger_schema NOT LIKE 'pg_temp_%'
    AND trigger_schema NOT LIKE 'pg_toast_temp_%'
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_class'::regclass
            AND dep.objid = c.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_trigger'::regclass
            AND dep.objid = t.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY trigger_schema, event_object_table, trigger_name;

-- GetViewDependencies retrieves view dependencies on tables and other views  
-- name: GetViewDependencies :many
SELECT DISTINCT
    vtu.view_schema AS dependent_schema,
    vtu.view_name AS dependent_name,
    vtu.table_schema AS source_schema,
    vtu.table_name AS source_name
FROM information_schema.view_table_usage vtu
WHERE 
    vtu.view_schema NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
    AND vtu.view_schema NOT LIKE 'pg_temp_%'
    AND vtu.view_schema NOT LIKE 'pg_toast_temp_%'
    AND vtu.table_schema NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
    AND vtu.table_schema NOT LIKE 'pg_temp_%'
    AND vtu.table_schema NOT LIKE 'pg_toast_temp_%'
ORDER BY vtu.view_schema, vtu.view_name, vtu.table_schema, vtu.table_name;

-- GetRLSTables retrieves tables with row level security enabled
-- name: GetRLSTables :many
SELECT
    n.nspname AS schemaname,
    c.relname AS tablename,
    c.relrowsecurity AS rowsecurity,
    c.relforcerowsecurity AS rowforced
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON c.relnamespace = n.oid
WHERE
    n.nspname NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
    AND n.nspname NOT LIKE 'pg_temp_%'
    AND n.nspname NOT LIKE 'pg_toast_temp_%'
    AND c.relkind IN ('r', 'p')  -- ordinary and partitioned tables (issue #471)
    AND c.relrowsecurity = true
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_class'::regclass
            AND dep.objid = c.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY n.nspname, c.relname;

-- GetRLSPolicies retrieves all row level security policies
-- This replicates the pg_policies system view but computes the qual/with_check
-- expressions with a forced search_path so qualification is deterministic:
-- 1. set_config sets search_path to only the table's own schema
-- 2. pg_get_expr then renders same-schema references unqualified while cross-schema
--    references (e.g. Supabase's auth.uid(), issue #427) stay qualified. Without this,
--    rendering depends on the session search_path and the current/desired states
--    compare differently (issue #449).
-- name: GetRLSPolicies :many
SELECT
    n.nspname AS schemaname,
    c.relname AS tablename,
    pol.polname AS policyname,
    CASE WHEN pol.polpermissive THEN 'PERMISSIVE' ELSE 'RESTRICTIVE' END AS permissive,
    CASE
        WHEN pol.polroles = '{0}'::oid[] THEN ARRAY['public']
        ELSE ARRAY(
            SELECT r.rolname
            FROM pg_catalog.pg_roles r
            WHERE r.oid = ANY (pol.polroles)
            ORDER BY r.rolname
        )
    END AS roles,
    CASE pol.polcmd
        WHEN 'r' THEN 'SELECT'
        WHEN 'a' THEN 'INSERT'
        WHEN 'w' THEN 'UPDATE'
        WHEN 'd' THEN 'DELETE'
        WHEN '*' THEN 'ALL'
    END AS cmd,
    CASE WHEN pol.polqual IS NULL THEN NULL ELSE e.qual END AS qual,
    CASE WHEN pol.polwithcheck IS NULL THEN NULL ELSE e.with_check END AS with_check
FROM pg_catalog.pg_policy pol
JOIN pg_catalog.pg_class c ON c.oid = pol.polrelid
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
LEFT JOIN LATERAL (
    SELECT
        set_config('search_path', quote_ident(n.nspname), true) AS dummy,
        pg_get_expr(pol.polqual, pol.polrelid) AS qual,
        pg_get_expr(pol.polwithcheck, pol.polrelid) AS with_check
) e ON true
WHERE
    n.nspname NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
    AND n.nspname NOT LIKE 'pg_temp_%'
    AND n.nspname NOT LIKE 'pg_toast_temp_%'
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_class'::regclass
            AND dep.objid = c.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY n.nspname, c.relname, pol.polname;

-- GetRLSTablesForSchema retrieves tables with row level security enabled for a specific schema
-- name: GetRLSTablesForSchema :many
SELECT
    n.nspname AS schemaname,
    c.relname AS tablename,
    c.relrowsecurity AS rowsecurity,
    c.relforcerowsecurity AS rowforced
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON c.relnamespace = n.oid
WHERE
    n.nspname = $1
    AND c.relkind IN ('r', 'p')  -- ordinary and partitioned tables (issue #471)
    AND c.relrowsecurity = true
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_class'::regclass
            AND dep.objid = c.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY n.nspname, c.relname;

-- GetRLSPoliciesForSchema retrieves all row level security policies for a specific schema
-- See GetRLSPolicies for why qual/with_check are computed under a forced pg_catalog
-- search_path (Issue #427).
-- name: GetRLSPoliciesForSchema :many
SELECT
    n.nspname AS schemaname,
    c.relname AS tablename,
    pol.polname AS policyname,
    CASE WHEN pol.polpermissive THEN 'PERMISSIVE' ELSE 'RESTRICTIVE' END AS permissive,
    CASE
        WHEN pol.polroles = '{0}'::oid[] THEN ARRAY['public']
        ELSE ARRAY(
            SELECT r.rolname
            FROM pg_catalog.pg_roles r
            WHERE r.oid = ANY (pol.polroles)
            ORDER BY r.rolname
        )
    END AS roles,
    CASE pol.polcmd
        WHEN 'r' THEN 'SELECT'
        WHEN 'a' THEN 'INSERT'
        WHEN 'w' THEN 'UPDATE'
        WHEN 'd' THEN 'DELETE'
        WHEN '*' THEN 'ALL'
    END AS cmd,
    CASE WHEN pol.polqual IS NULL THEN NULL ELSE e.qual END AS qual,
    CASE WHEN pol.polwithcheck IS NULL THEN NULL ELSE e.with_check END AS with_check
FROM pg_catalog.pg_policy pol
JOIN pg_catalog.pg_class c ON c.oid = pol.polrelid
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
LEFT JOIN LATERAL (
    SELECT
        -- Render with search_path set to the table's own schema so same-schema
        -- references come out unqualified while cross-schema references (e.g.
        -- Supabase's auth.uid(), issue #427) stay qualified. This matches how the
        -- desired state renders in its temporary schema, so both sides compare
        -- equal without regex-stripping qualifiers afterwards (issue #449).
        set_config('search_path', quote_ident(n.nspname), true) AS dummy,
        pg_get_expr(pol.polqual, pol.polrelid) AS qual,
        pg_get_expr(pol.polwithcheck, pol.polrelid) AS with_check
) e ON true
WHERE
    n.nspname = $1
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_class'::regclass
            AND dep.objid = c.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY n.nspname, c.relname, pol.polname;

-- GetDomains retrieves all user-defined domains
-- name: GetDomains :many
SELECT 
    n.nspname AS domain_schema,
    t.typname AS domain_name,
    CASE
        WHEN bn.nspname IS NULL OR bn.nspname = 'pg_catalog' THEN
            format_type(t.typbasetype, t.typtypmod)
        WHEN bt.typtype = 'b' AND bt.typcategory = 'A' THEN
            CASE
                WHEN ben.nspname = 'pg_catalog' THEN bet.typname::text
                ELSE quote_ident(ben.nspname) || '.' || quote_ident(bet.typname)
            END || COALESCE(substring(format_type(t.typbasetype, t.typtypmod) FROM '\([^)]*\)'), '') || '[]'
        ELSE
            quote_ident(bn.nspname) || '.' || quote_ident(bt.typname)
            || COALESCE(substring(format_type(t.typbasetype, t.typtypmod) FROM '\([^)]*\)'), '')
    END AS base_type,
    t.typnotnull AS not_null,
    t.typdefault AS default_value,
    COALESCE(d.description, '') AS domain_comment,
    -- Explicit domain collation, only when it differs from the base type's
    -- default collation (same rule as pg_dump and the column collation in
    -- issue #593). Always schema-qualified unless the collation lives in
    -- pg_catalog; like column types, the target-schema prefix is stripped
    -- at comparison/render time (issue #731).
    COALESCE(
        CASE
            WHEN t.typcollation <> 0 AND t.typcollation <> bt.typcollation THEN
                CASE
                    WHEN colln.nspname = 'pg_catalog' THEN quote_ident(coll.collname)
                    ELSE quote_ident(colln.nspname) || '.' || quote_ident(coll.collname)
                END
        END,
        ''
    ) AS domain_collation
FROM pg_type t
JOIN pg_namespace n ON t.typnamespace = n.oid
LEFT JOIN pg_type bt ON bt.oid = t.typbasetype
LEFT JOIN pg_namespace bn ON bt.typnamespace = bn.oid
LEFT JOIN pg_type bet ON bt.typelem = bet.oid
LEFT JOIN pg_namespace ben ON bet.typnamespace = ben.oid
LEFT JOIN pg_description d ON d.objoid = t.oid AND d.classoid = 'pg_type'::regclass
LEFT JOIN pg_collation coll ON coll.oid = t.typcollation
LEFT JOIN pg_namespace colln ON coll.collnamespace = colln.oid
WHERE t.typtype = 'd'  -- Domain types only
    AND n.nspname NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
    AND n.nspname NOT LIKE 'pg_temp_%'
    AND n.nspname NOT LIKE 'pg_toast_temp_%'
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_type'::regclass
            AND dep.objid = t.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY n.nspname, t.typname;

-- GetDomainConstraints retrieves constraints for domains
-- name: GetDomainConstraints :many
SELECT 
    n.nspname AS domain_schema,
    t.typname AS domain_name,
    c.conname AS constraint_name,
    pg_get_constraintdef(c.oid, true) AS constraint_definition
FROM pg_constraint c
JOIN pg_type t ON c.contypid = t.oid
JOIN pg_namespace n ON t.typnamespace = n.oid
WHERE t.typtype = 'd'  -- Domain types only
    AND n.nspname NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
    AND n.nspname NOT LIKE 'pg_temp_%'
    AND n.nspname NOT LIKE 'pg_toast_temp_%'
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_type'::regclass
            AND dep.objid = t.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY n.nspname, t.typname, c.conname;

-- GetPartitionedTablesForSchema retrieves partition information for partitioned tables in a specific schema
-- name: GetPartitionedTablesForSchema :many
SELECT 
    n.nspname AS table_schema,
    c.relname AS table_name,
    CASE pt.partstrat
        WHEN 'r' THEN 'RANGE'
        WHEN 'l' THEN 'LIST'
        WHEN 'h' THEN 'HASH'
        ELSE 'UNKNOWN'
    END AS partition_strategy,
    k.partition_key
FROM pg_partitioned_table pt
JOIN pg_class c ON pt.partrelid = c.oid
JOIN pg_namespace n ON c.relnamespace = n.oid
LEFT JOIN LATERAL (
    SELECT
        -- Render with search_path set to the table's own schema so names from
        -- other schemas are always qualified
        set_config('search_path', quote_ident(n.nspname), true) AS dummy,
        -- The key can hold expressions, collations and operator classes, so take the part
        -- between the parentheses of e.g. RANGE (region, lower(name) COLLATE "C")
        substring(pg_get_partkeydef(c.oid) FROM '^[A-Z]+ \((.*)\)$') AS partition_key
) k ON true
WHERE n.nspname = $1
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_class'::regclass
            AND dep.objid = c.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY n.nspname, c.relname;

-- GetPartitionChildren retrieves partition child tables and their attachment information
-- name: GetPartitionChildren :many
SELECT 
    pn.nspname AS parent_schema,
    pc.relname AS parent_table,
    cn.nspname AS child_schema,
    cc.relname AS child_table,
    pg_get_expr(cc.relpartbound, cc.oid) AS partition_bound
FROM pg_inherits inh
JOIN pg_class pc ON inh.inhparent = pc.oid
JOIN pg_namespace pn ON pc.relnamespace = pn.oid
JOIN pg_class cc ON inh.inhrelid = cc.oid
JOIN pg_namespace cn ON cc.relnamespace = cn.oid
WHERE pn.nspname NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
    AND pn.nspname NOT LIKE 'pg_temp_%'
    AND pn.nspname NOT LIKE 'pg_toast_temp_%'
    AND cn.nspname NOT IN ('information_schema', 'pg_catalog', 'pg_toast')
    AND cn.nspname NOT LIKE 'pg_temp_%'
    AND cn.nspname NOT LIKE 'pg_toast_temp_%'
    AND EXISTS (
        SELECT 1 FROM pg_partitioned_table pt 
        WHERE pt.partrelid = pc.oid
    )
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_class'::regclass
            AND dep.objid = cc.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY pn.nspname, pc.relname, cn.nspname, cc.relname;

-- Parent columns are comparison metadata for managed partitions whose parent
-- is not in the managed IR (for example, an extension member). Do not apply
-- extension-member filters here: these rows never become managed tables.
-- name: GetPartitionParentColumnsForSchema :many
SELECT
    cc.relname AS child_table,
    a.attname AS column_name,
    NOT (a.attnotnull OR (t.typtype = 'd' AND t.typnotnull)) AS is_nullable,
    ge.column_default
FROM pg_catalog.pg_inherits inh
JOIN pg_catalog.pg_class cc ON cc.oid = inh.inhrelid
JOIN pg_catalog.pg_namespace cn ON cn.oid = cc.relnamespace
JOIN pg_catalog.pg_attribute a ON a.attrelid = inh.inhparent
JOIN pg_catalog.pg_type t ON t.oid = a.atttypid
LEFT JOIN pg_catalog.pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
LEFT JOIN LATERAL (
    SELECT
        set_config('search_path', 'pg_catalog', true) AS dummy,
        CASE WHEN a.attgenerated IN ('s', 'v') THEN NULL
             ELSE pg_catalog.pg_get_expr(d.adbin, d.adrelid)
        END AS column_default
) ge ON true
WHERE cn.nspname = $1
    AND cc.relispartition
    AND a.attnum > 0
    AND NOT a.attisdropped
ORDER BY cc.relname, a.attnum;


-- GetConstraintsForSchema retrieves all table constraints for a specific schema
-- name: GetConstraintsForSchema :many
SELECT 
    n.nspname AS table_schema,
    cl.relname AS table_name,
    c.conname AS constraint_name,
    CASE c.contype
        WHEN 'c' THEN 'CHECK'
        WHEN 'f' THEN 'FOREIGN KEY'
        WHEN 'p' THEN 'PRIMARY KEY'
        WHEN 'u' THEN 'UNIQUE'
        WHEN 'x' THEN 'EXCLUDE'
        ELSE 'UNKNOWN'
    END AS constraint_type,
    COALESCE(a.attname, '') AS column_name,
    COALESCE(a.attnum, 0) AS ordinal_position,
    -- 1-based position of the column within the constraint key, for the key
    -- constraints whose column order matters. Computed here from conkey rather
    -- than with one information_schema.key_column_usage lookup per column,
    -- which also keyed on constraint name without the table and could return
    -- another table's position for a same-named foreign key (issue #644).
    (CASE WHEN c.contype IN ('p', 'u', 'f')
          THEN COALESCE(array_position(c.conkey, a.attnum), 0)
          ELSE 0 END)::int AS constraint_position,
    COALESCE(fn.nspname, '') AS foreign_table_schema,
    COALESCE(fcl.relname, '') AS foreign_table_name,
    COALESCE(fa.attname, '') AS foreign_column_name,
    COALESCE(fa.attnum, 0) AS foreign_ordinal_position,
    cd.check_clause,
    cd.exclusion_definition,
    CASE c.confdeltype
        WHEN 'a' THEN 'NO ACTION'
        WHEN 'r' THEN 'RESTRICT'
        WHEN 'c' THEN 'CASCADE'
        WHEN 'n' THEN 'SET NULL'
        WHEN 'd' THEN 'SET DEFAULT'
        ELSE NULL
    END AS delete_rule,
    CASE c.confupdtype
        WHEN 'a' THEN 'NO ACTION'
        WHEN 'r' THEN 'RESTRICT'
        WHEN 'c' THEN 'CASCADE'
        WHEN 'n' THEN 'SET NULL'
        WHEN 'd' THEN 'SET DEFAULT'
        ELSE NULL
    END AS update_rule,
    c.condeferrable AS deferrable,
    c.condeferred AS initially_deferred,
    c.convalidated AS is_valid,
    COALESCE((to_jsonb(c) ->> 'conperiod')::boolean, false) AS is_period,
    c.connoinherit AS no_inherit,
    -- pg_index.indnullsnotdistinct is PG15+. Use to_jsonb so the column reference
    -- doesn't fail to plan on PG14 (where the attribute does not exist on pg_index).
    COALESCE((to_jsonb(i) ->> 'indnullsnotdistinct')::boolean, false) AS nulls_not_distinct,
    -- MATCH FULL (pg_constraint.confmatchtype = 'f'); only foreign keys can set it.
    (c.confmatchtype = 'f') AS match_full,
    -- ON DELETE SET NULL/SET DEFAULT (column list), PG15+ (pg_constraint.confdelsetcols).
    -- Rendered as a JSON array of column names so it survives the per-column row fan-out
    -- and stays a single scalar on PG14 (where the attribute does not exist). Issue #589.
    COALESCE(ds.delete_set_columns, '') AS delete_set_columns,
    -- COMMENT ON CONSTRAINT (issue #674)
    COALESCE(obj_description(c.oid, 'pg_constraint'), '') AS constraint_comment,
    ARRAY(
        SELECT ia.attname::text
        FROM unnest(i.indkey) WITH ORDINALITY AS k(attnum, ord)
        JOIN pg_attribute ia ON ia.attrelid = c.conrelid AND ia.attnum = k.attnum
        WHERE c.contype IN ('p', 'u') AND k.ord > i.indnkeyatts
        ORDER BY k.ord
    )::text[] AS include_columns
FROM pg_constraint c
JOIN pg_class cl ON c.conrelid = cl.oid
JOIN pg_namespace n ON cl.relnamespace = n.oid
LEFT JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = ANY(c.conkey)
LEFT JOIN pg_class fcl ON c.confrelid = fcl.oid
LEFT JOIN pg_namespace fn ON fcl.relnamespace = fn.oid
LEFT JOIN pg_attribute fa ON fa.attrelid = c.confrelid AND fa.attnum = c.confkey[array_position(c.conkey, a.attnum)]
LEFT JOIN pg_index i ON i.indexrelid = c.conindid
LEFT JOIN LATERAL (
    SELECT jsonb_agg(da.attname ORDER BY e.ord)::text AS delete_set_columns
    FROM jsonb_array_elements_text(
        CASE WHEN jsonb_typeof(to_jsonb(c) -> 'confdelsetcols') = 'array'
             THEN to_jsonb(c) -> 'confdelsetcols'
             ELSE '[]'::jsonb END
    ) WITH ORDINALITY AS e(attnum, ord)
    JOIN pg_attribute da ON da.attrelid = c.conrelid AND da.attnum = e.attnum::int
) ds ON true
LEFT JOIN LATERAL (
    SELECT
        -- Render with search_path set to the table's own schema so same-schema
        -- type/function references come out unqualified while cross-schema
        -- references stay qualified. This matches how the desired state renders
        -- in its temporary schema, keeping both sides comparable (issue #449).
        set_config('search_path', quote_ident(n.nspname), true) AS dummy,
        CASE WHEN c.contype = 'c' THEN pg_get_constraintdef(c.oid, true) ELSE NULL END AS check_clause,
        CASE WHEN c.contype = 'x' THEN pg_get_constraintdef(c.oid, true) ELSE NULL END AS exclusion_definition
) cd ON true
WHERE n.nspname = $1
    -- Skip inherited per-partition constraint copies (conparentid != 0) that
    -- PostgreSQL auto-creates on partition children. pg_dump omits these;
    -- only root constraints (conparentid = 0) and child-specific constraints
    -- are dumpable. PARTITION OF auto-creates the inherited copies.
    AND c.conparentid = 0
    -- Skip the CHECK constraints an INHERITS child shares with a parent
    -- (coninhcount > 0; conparentid stays 0 outside partitioning), whether
    -- the child merely inherited the copy or also declared it. CREATE TABLE
    -- ... INHERITS and ALTER TABLE parent ADD CONSTRAINT recreate them.
    -- Partitions keep their copies: the partition code reconciles them on
    -- DETACH (issue #639).
    AND NOT (c.contype = 'c' AND c.coninhcount > 0 AND NOT cl.relispartition)
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_class'::regclass
            AND dep.objid = cl.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY n.nspname, cl.relname, c.contype, c.conname, a.attnum;

-- GetInheritanceParentsForSchema lists the parents of every regular inheritance
-- child (CREATE TABLE ... INHERITS) in a schema, in inhseqno order, plus the
-- children of every parent in the schema. Partitions are excluded; they are
-- read by GetPartitionChildren. Parents and children may live in other schemas.
-- name: GetInheritanceParentsForSchema :many
SELECT
    cn.nspname AS child_schema,
    cc.relname AS child_table,
    pn.nspname AS parent_schema,
    pc.relname AS parent_table,
    inh.inhseqno
FROM pg_catalog.pg_inherits inh
JOIN pg_catalog.pg_class cc ON cc.oid = inh.inhrelid
JOIN pg_catalog.pg_namespace cn ON cn.oid = cc.relnamespace
JOIN pg_catalog.pg_class pc ON pc.oid = inh.inhparent
JOIN pg_catalog.pg_namespace pn ON pn.oid = pc.relnamespace
WHERE NOT cc.relispartition
    AND cc.relkind = 'r'
    AND (cn.nspname = $1 OR pn.nspname = $1)
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_class'::regclass
            AND dep.objid = cc.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY cn.nspname, cc.relname, inh.inhseqno;

-- GetInheritedColumnsForSchema lists the columns that regular inheritance
-- children in a schema share with a parent (attinhcount > 0), whether purely
-- inherited or also declared in the child (attislocal) and merged with the
-- parent's definition. Partitions are excluded.
-- name: GetInheritedColumnsForSchema :many
SELECT
    cc.relname AS table_name,
    a.attname AS column_name,
    a.attislocal AS is_local
FROM pg_catalog.pg_attribute a
JOIN pg_catalog.pg_class cc ON cc.oid = a.attrelid
JOIN pg_catalog.pg_namespace cn ON cn.oid = cc.relnamespace
WHERE cn.nspname = $1
    AND cc.relkind = 'r'
    AND NOT cc.relispartition
    AND a.attnum > 0
    AND NOT a.attisdropped
    AND a.attinhcount > 0
ORDER BY cc.relname, a.attnum;

-- GetInheritedChecksForSchema lists the CHECK constraints that regular
-- inheritance children in a schema share with a parent (coninhcount > 0),
-- which GetConstraintsForSchema leaves out, and whether the child also
-- declares them itself (conislocal): such a copy survives the parent's DROP
-- CONSTRAINT as a local constraint. Their names still occupy the table's
-- constraint namespace. Partitions are excluded.
-- name: GetInheritedChecksForSchema :many
SELECT
    cl.relname AS table_name,
    c.conname AS constraint_name,
    c.conislocal AS is_local
FROM pg_catalog.pg_constraint c
JOIN pg_catalog.pg_class cl ON cl.oid = c.conrelid
JOIN pg_catalog.pg_namespace n ON n.oid = cl.relnamespace
WHERE n.nspname = $1
    AND cl.relkind = 'r'
    AND NOT cl.relispartition
    AND c.contype = 'c'
    AND c.coninhcount > 0
ORDER BY cl.relname, c.conname;

-- GetLocalNotNullColumnsForSchema lists the columns of regular inheritance
-- children in a schema whose NOT NULL constraint the child declares itself
-- (PostgreSQL 18+, where NOT NULL is a pg_constraint row with conislocal).
-- Such a NOT NULL survives the parent's DROP NOT NULL; before 18 the
-- recursion clears it regardless, and the query returns nothing.
-- name: GetLocalNotNullColumnsForSchema :many
SELECT
    cl.relname AS table_name,
    a.attname AS column_name
FROM pg_catalog.pg_constraint c
JOIN pg_catalog.pg_class cl ON cl.oid = c.conrelid
JOIN pg_catalog.pg_namespace n ON n.oid = cl.relnamespace
JOIN pg_catalog.pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = c.conkey[1]
WHERE n.nspname = $1
    AND cl.relkind = 'r'
    AND NOT cl.relispartition
    AND c.contype = 'n'
    AND c.conislocal
ORDER BY cl.relname, a.attnum;

-- GetInheritedPartitionConstraintsForSchema lists the PRIMARY KEY, UNIQUE and
-- FOREIGN KEY constraints PostgreSQL copied onto partitions from their parent's
-- constraints (conparentid != 0), with the parent constraint each one derives
-- from. GetConstraintsForSchema skips these copies because PARTITION OF
-- recreates them, but their catalog names are needed to recreate them
-- explicitly when a generated name would otherwise take a standalone index's
-- name (issue #653), and to reconcile the copies DETACH PARTITION leaves on
-- the child as local constraints (issue #639). The pg_inherits join keeps only
-- copies on a partition of the parent constraint's table: a foreign key that
-- references a partitioned table also owns one internal sub-constraint per
-- referenced partition, on the same table and with conparentid set, which is
-- no inherited copy.
-- name: GetInheritedPartitionConstraintsForSchema :many
SELECT
    n.nspname AS table_schema,
    cl.relname AS table_name,
    c.conname AS constraint_name,
    pn.nspname AS parent_schema,
    pcl.relname AS parent_table,
    pc.conname AS parent_constraint_name,
    -- The copy's own comment; PostgreSQL does not propagate the parent's (issue #674)
    COALESCE(obj_description(c.oid, 'pg_constraint'), '') AS constraint_comment
FROM pg_constraint c
JOIN pg_class cl ON c.conrelid = cl.oid
JOIN pg_namespace n ON cl.relnamespace = n.oid
JOIN pg_constraint pc ON pc.oid = c.conparentid
JOIN pg_class pcl ON pc.conrelid = pcl.oid
JOIN pg_namespace pn ON pcl.relnamespace = pn.oid
JOIN pg_inherits i ON i.inhrelid = c.conrelid AND i.inhparent = pc.conrelid
WHERE n.nspname = $1
    AND c.contype IN ('p', 'u', 'f')
    AND c.conparentid <> 0
ORDER BY n.nspname, cl.relname, c.conname;

-- GetSequencesForSchema retrieves all sequences for a specific schema
-- name: GetSequencesForSchema :many
SELECT 
    s.schemaname AS sequence_schema,
    s.sequencename AS sequence_name,
    s.data_type,
    s.start_value,
    s.min_value AS minimum_value,
    s.max_value AS maximum_value,
    s.increment_by AS increment,
    s.cycle AS cycle_option,
    s.cache_size,
    COALESCE(dep_table.relname, '') AS owned_by_table,
    COALESCE(dep_col.attname, '') AS owned_by_column,
    -- Whether the owning column is an identity column, so identity-backed
    -- sequences are skipped without a per-sequence lookup (issue #644).
    COALESCE(dep_col.attidentity IN ('a', 'd'), false)::boolean AS owned_by_identity,
    COALESCE(obj_description(c.oid, 'pg_class'), '') AS sequence_comment
FROM pg_sequences s
LEFT JOIN pg_namespace n ON n.nspname = s.schemaname
LEFT JOIN pg_class c ON c.relname = s.sequencename AND c.relnamespace = n.oid
-- Ownership comes only from pg_depend (SERIAL / OWNED BY / identity). A
-- sequence merely referenced by a column DEFAULT nextval() is not owned by
-- that column and must be dumped and created explicitly (issue #573).
LEFT JOIN pg_depend d ON d.objid = c.oid AND d.classid = 'pg_class'::regclass AND d.deptype IN ('a', 'i')
LEFT JOIN pg_class dep_table ON d.refobjid = dep_table.oid
LEFT JOIN pg_attribute dep_col ON dep_col.attrelid = dep_table.oid AND dep_col.attnum = d.refobjsubid
WHERE s.schemaname = $1
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_class'::regclass
            AND dep.objid = c.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
    -- SERIAL/identity sequences inherit the owning extension table's boundary.
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend owned
        JOIN pg_catalog.pg_depend ext ON ext.objid = owned.refobjid
            AND ext.classid = 'pg_catalog.pg_class'::regclass
            AND ext.objsubid = 0
            AND ext.refclassid = 'pg_catalog.pg_extension'::regclass
            AND ext.refobjsubid = 0
            AND ext.deptype = 'e'
        WHERE c.relkind = 'S'
            AND owned.classid = 'pg_catalog.pg_class'::regclass
            AND owned.objid = c.oid
            AND owned.objsubid = 0
            AND owned.refclassid = 'pg_catalog.pg_class'::regclass
            AND owned.refobjsubid > 0
            AND owned.deptype IN ('a', 'i')
    )
ORDER BY s.schemaname, s.sequencename;

-- GetFunctionsForSchema retrieves all user-defined functions for a specific schema
-- name: GetFunctionsForSchema :many
SELECT
    r.routine_schema,
    r.routine_name,
    -- Use pg_get_function_sqlbody for RETURN clause syntax (PG14+)
    -- Fall back to prosrc for traditional AS $$ ... $$ syntax
    COALESCE(
        pg_get_function_sqlbody(deparse.oid),
        CASE WHEN p.prosrc ~ E'\n$' THEN p.prosrc ELSE p.prosrc || E'\n' END
    ) AS routine_definition,
    deparse.qualified_body::text AS qualified_routine_definition,
    r.routine_type,
    COALESCE(pg_get_function_result(deparse.oid), r.data_type) AS data_type,
    r.external_language,
    COALESCE(desc_func.description, '') AS function_comment,
    deparse.arguments AS function_arguments,
    pg_get_function_arguments(deparse.oid) AS function_signature,
    -- Identity form of the arguments, as the privilege queries name a function
    pg_get_function_identity_arguments(deparse.oid) AS function_identity_arguments,
    -- Used when dumping default privilege exceptions
    COALESCE(pg_get_userbyid(p.proowner), '')::text AS function_owner,
    CASE p.provolatile
        WHEN 'i' THEN 'IMMUTABLE'
        WHEN 's' THEN 'STABLE'
        WHEN 'v' THEN 'VOLATILE'
        ELSE NULL
    END AS volatility,
    p.proisstrict AS is_strict,
    p.prosecdef AS is_security_definer,
    p.proleakproof AS is_leakproof,
    p.proparallel AS parallel_mode,
    p.proretset AS returns_set,
    -- Planner row estimate for set-returning functions (ROWS n); text so it round-trips as pg_dump prints it
    p.prorows::text AS result_rows,
    -- Planner cost estimate (COST n), text for the same reason
    p.procost::text AS execution_cost,
    COALESCE(p.proconfig, '{}') AS set_config
FROM (
    -- The columns of information_schema.routines that are read here, without
    -- the privilege filter of the view, which leaves out a routine the
    -- current role neither owns nor may execute.
    SELECT
        nameconcatoid(pr.proname, pr.oid)::information_schema.sql_identifier AS specific_name,
        rn.nspname::information_schema.sql_identifier AS routine_schema,
        pr.proname::information_schema.sql_identifier AS routine_name,
        (CASE pr.prokind WHEN 'f' THEN 'FUNCTION' WHEN 'p' THEN 'PROCEDURE' END)::information_schema.character_data AS routine_type,
        (CASE WHEN pr.prokind = 'p' THEN NULL
              WHEN rt.typelem <> 0 AND rt.typlen = -1 THEN 'ARRAY'
              WHEN rtn.nspname = 'pg_catalog' THEN format_type(rt.oid, null)
              ELSE 'USER-DEFINED' END)::information_schema.character_data AS data_type,
        upper(lang.lanname)::information_schema.character_data AS external_language
    FROM pg_catalog.pg_namespace rn
    JOIN pg_catalog.pg_proc pr ON rn.oid = pr.pronamespace
    JOIN pg_catalog.pg_language lang ON pr.prolang = lang.oid
    LEFT JOIN (pg_catalog.pg_type rt JOIN pg_catalog.pg_namespace rtn ON rt.typnamespace = rtn.oid)
        ON pr.prorettype = rt.oid AND pr.prokind <> 'p'
) r
LEFT JOIN pg_proc p ON p.proname = r.routine_name
    AND p.pronamespace = (SELECT oid FROM pg_namespace WHERE nspname = r.routine_schema)
    AND p.oid = (regexp_match(r.specific_name, '_(\d+)$'))[1]::oid
LEFT JOIN pg_description desc_func ON desc_func.objoid = p.oid AND desc_func.classoid = 'pg_proc'::regclass
JOIN LATERAL (
    -- Compare parsed bodies with user-defined objects fully qualified.
    SELECT pg_get_function_sqlbody(
        CASE WHEN p.prosqlbody IS NOT NULL
              AND set_config('search_path', 'pg_catalog', true) IS NOT NULL
             THEN p.oid END
    ) AS definition
    OFFSET 0
) qualified ON true
JOIN LATERAL (
    -- Keep local objects visible in the emitted body so it can be replayed.
    SELECT p.oid, oidvectortypes(p.proargtypes) AS arguments, qualified.definition AS qualified_body
    WHERE set_config('search_path', quote_ident(r.routine_schema), true) IS NOT NULL
    OFFSET 0
) deparse ON true
WHERE r.routine_schema = $1
    AND r.routine_type = 'FUNCTION'
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_proc'::regclass
            AND dep.objid = p.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
    -- Skip functions PostgreSQL created for another object (pg_dump does the same):
    -- a range type's constructors, for example, depend internally on the type
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_proc'::regclass
            AND dep.objid = p.oid
            AND dep.deptype = 'i'
    )
ORDER BY r.routine_schema, r.routine_name;

-- GetProceduresForSchema retrieves all user-defined procedures for a specific schema
-- name: GetProceduresForSchema :many
SELECT
    r.routine_schema,
    r.routine_name,
    -- Use pg_get_function_sqlbody for RETURN clause syntax (PG14+)
    -- Fall back to prosrc for traditional AS $$ ... $$ syntax
    COALESCE(
        pg_get_function_sqlbody(deparse.oid),
        CASE WHEN p.prosrc ~ E'\n$' THEN p.prosrc ELSE p.prosrc || E'\n' END
    ) AS routine_definition,
    deparse.qualified_body::text AS qualified_routine_definition,
    r.routine_type,
    r.external_language,
    COALESCE(desc_proc.description, '') AS procedure_comment,
    deparse.arguments AS procedure_arguments,
    pg_get_function_arguments(deparse.oid) AS procedure_signature,
    pg_get_function_identity_arguments(deparse.oid) AS procedure_identity_arguments,
    -- Used when dumping default privilege exceptions
    COALESCE(pg_get_userbyid(p.proowner), '')::text AS procedure_owner,
    p.prosecdef AS is_security_definer,
    COALESCE(p.proconfig, '{}') AS set_config
FROM (
    -- The columns of information_schema.routines that are read here, without
    -- the privilege filter of the view, which leaves out a routine the
    -- current role neither owns nor may execute.
    SELECT
        nameconcatoid(pr.proname, pr.oid)::information_schema.sql_identifier AS specific_name,
        rn.nspname::information_schema.sql_identifier AS routine_schema,
        pr.proname::information_schema.sql_identifier AS routine_name,
        (CASE pr.prokind WHEN 'f' THEN 'FUNCTION' WHEN 'p' THEN 'PROCEDURE' END)::information_schema.character_data AS routine_type,
        (CASE WHEN pr.prokind = 'p' THEN NULL
              WHEN rt.typelem <> 0 AND rt.typlen = -1 THEN 'ARRAY'
              WHEN rtn.nspname = 'pg_catalog' THEN format_type(rt.oid, null)
              ELSE 'USER-DEFINED' END)::information_schema.character_data AS data_type,
        upper(lang.lanname)::information_schema.character_data AS external_language
    FROM pg_catalog.pg_namespace rn
    JOIN pg_catalog.pg_proc pr ON rn.oid = pr.pronamespace
    JOIN pg_catalog.pg_language lang ON pr.prolang = lang.oid
    LEFT JOIN (pg_catalog.pg_type rt JOIN pg_catalog.pg_namespace rtn ON rt.typnamespace = rtn.oid)
        ON pr.prorettype = rt.oid AND pr.prokind <> 'p'
) r
LEFT JOIN pg_proc p ON p.proname = r.routine_name
    AND p.pronamespace = (SELECT oid FROM pg_namespace WHERE nspname = r.routine_schema)
    AND p.oid = (regexp_match(r.specific_name, '_(\d+)$'))[1]::oid
LEFT JOIN pg_description desc_proc ON desc_proc.objoid = p.oid AND desc_proc.classoid = 'pg_proc'::regclass
JOIN LATERAL (
    -- Compare parsed bodies with user-defined objects fully qualified.
    SELECT pg_get_function_sqlbody(
        CASE WHEN p.prosqlbody IS NOT NULL
              AND set_config('search_path', 'pg_catalog', true) IS NOT NULL
             THEN p.oid END
    ) AS definition
    OFFSET 0
) qualified ON true
JOIN LATERAL (
    -- Keep local objects visible in the emitted body so it can be replayed.
    SELECT p.oid, oidvectortypes(p.proargtypes) AS arguments, qualified.definition AS qualified_body
    WHERE set_config('search_path', quote_ident(r.routine_schema), true) IS NOT NULL
    OFFSET 0
) deparse ON true
WHERE r.routine_schema = $1
    AND r.routine_type = 'PROCEDURE'
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_proc'::regclass
            AND dep.objid = p.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
    -- Skip functions PostgreSQL created for another object (pg_dump does the same):
    -- a range type's constructors, for example, depend internally on the type
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_proc'::regclass
            AND dep.objid = p.oid
            AND dep.deptype = 'i'
    )
ORDER BY r.routine_schema, r.routine_name;

-- GetAggregatesForSchema retrieves all user-defined aggregates for a specific schema.
-- Support-function references (SFUNC, FINALFUNC, COMBINEFUNC, ...) are pre-quoted and
-- schema-qualified only when they live in a different schema than the aggregate, so the
-- desired/current IR keys line up and the plan normalizer never has to rewrite them.
-- name: GetAggregatesForSchema :many
SELECT
    n.nspname AS aggregate_schema,
    p.proname AS aggregate_name,
    a.aggkind AS aggregate_kind,                                  -- 'n' normal, 'o' ordered-set, 'h' hypothetical-set
    pg_get_function_arguments(p.oid) AS aggregate_signature,      -- aggregate-aware: emits ORDER BY for ordered/hypothetical
    pg_get_function_identity_arguments(p.oid) AS aggregate_identity_args,
    oidvectortypes(p.proargtypes) AS aggregate_argument_types,     -- types only, as GRANT ... ON FUNCTION names an aggregate
    COALESCE(pg_get_userbyid(p.proowner), '')::text AS aggregate_owner,
    format_type(p.prorettype, NULL) AS aggregate_return_type,
    p.proparallel AS parallel,                                    -- 's' safe, 'r' restricted, 'u' unsafe (default)
    -- Transition function and state
    CASE WHEN tfn.nspname = n.nspname THEN quote_ident(tf.proname)
         ELSE quote_ident(tfn.nspname) || '.' || quote_ident(tf.proname) END AS transition_function,
    CASE
        WHEN stn.nspname IS NULL OR stn.nspname = 'pg_catalog' THEN
            format_type(a.aggtranstype, NULL)
        WHEN stt.typtype = 'b' AND stt.typcategory = 'A' THEN
            CASE
                WHEN sten.nspname = 'pg_catalog' THEN stet.typname::text
                ELSE quote_ident(sten.nspname) || '.' || quote_ident(stet.typname)
            END || COALESCE(substring(format_type(a.aggtranstype, NULL) FROM '\([^)]*\)'), '') || '[]'
        ELSE quote_ident(stn.nspname) || '.' || quote_ident(stt.typname)
    END AS state_type,
    a.aggtransspace AS state_space,
    a.agginitval AS initial_condition,
    -- Final function
    CASE WHEN a.aggfinalfn = 0 THEN ''
         WHEN ffn.nspname = n.nspname THEN quote_ident(ff.proname)
         ELSE quote_ident(ffn.nspname) || '.' || quote_ident(ff.proname) END AS final_function,
    a.aggfinalextra AS final_func_extra,
    a.aggfinalmodify AS final_func_modify,                        -- 'r' read_only (default), 's' shareable, 'w' read_write
    -- Parallel-aggregation support functions
    CASE WHEN a.aggcombinefn = 0 THEN ''
         WHEN cfn.nspname = n.nspname THEN quote_ident(cf.proname)
         ELSE quote_ident(cfn.nspname) || '.' || quote_ident(cf.proname) END AS combine_function,
    CASE WHEN a.aggserialfn = 0 THEN ''
         WHEN sfn.nspname = n.nspname THEN quote_ident(sf.proname)
         ELSE quote_ident(sfn.nspname) || '.' || quote_ident(sf.proname) END AS serial_function,
    CASE WHEN a.aggdeserialfn = 0 THEN ''
         WHEN dfn.nspname = n.nspname THEN quote_ident(df.proname)
         ELSE quote_ident(dfn.nspname) || '.' || quote_ident(df.proname) END AS deserial_function,
    -- Moving-aggregate support functions and state
    CASE WHEN a.aggmtransfn = 0 THEN ''
         WHEN mtfn.nspname = n.nspname THEN quote_ident(mtf.proname)
         ELSE quote_ident(mtfn.nspname) || '.' || quote_ident(mtf.proname) END AS mtransition_function,
    CASE WHEN a.aggminvtransfn = 0 THEN ''
         WHEN mitfn.nspname = n.nspname THEN quote_ident(mitf.proname)
         ELSE quote_ident(mitfn.nspname) || '.' || quote_ident(mitf.proname) END AS minv_transition_function,
    CASE WHEN a.aggmtransfn = 0 THEN ''
         WHEN mstn.nspname IS NULL OR mstn.nspname = 'pg_catalog' THEN
            format_type(a.aggmtranstype, NULL)
         WHEN mstt.typtype = 'b' AND mstt.typcategory = 'A' THEN
            CASE
                WHEN msten.nspname = 'pg_catalog' THEN mstet.typname::text
                ELSE quote_ident(msten.nspname) || '.' || quote_ident(mstet.typname)
            END || COALESCE(substring(format_type(a.aggmtranstype, NULL) FROM '\([^)]*\)'), '') || '[]'
         ELSE quote_ident(mstn.nspname) || '.' || quote_ident(mstt.typname)
    END AS mstate_type,
    a.aggmtransspace AS mstate_space,
    CASE WHEN a.aggmfinalfn = 0 THEN ''
         WHEN mffn.nspname = n.nspname THEN quote_ident(mff.proname)
         ELSE quote_ident(mffn.nspname) || '.' || quote_ident(mff.proname) END AS mfinal_function,
    a.aggmfinalextra AS mfinal_func_extra,
    a.aggmfinalmodify AS mfinal_func_modify,
    a.aggminitval AS minitial_condition,
    -- Sort operator (only meaningful for normal aggregates)
    CASE WHEN a.aggsortop = 0 THEN ''
         WHEN opn.nspname = n.nspname THEN format('OPERATOR(%s)', op.oprname)
         ELSE format('OPERATOR(%s.%s)', quote_ident(opn.nspname), op.oprname) END AS sort_operator,
    COALESCE(d.description, '') AS aggregate_comment
FROM pg_proc p
JOIN pg_namespace n ON p.pronamespace = n.oid
JOIN pg_aggregate a ON a.aggfnoid = p.oid
LEFT JOIN pg_type stt ON stt.oid = a.aggtranstype
LEFT JOIN pg_namespace stn ON stt.typnamespace = stn.oid
LEFT JOIN pg_type stet ON stt.typelem = stet.oid
LEFT JOIN pg_namespace sten ON stet.typnamespace = sten.oid
LEFT JOIN pg_proc tf ON a.aggtransfn = tf.oid
LEFT JOIN pg_namespace tfn ON tf.pronamespace = tfn.oid
LEFT JOIN pg_proc ff ON a.aggfinalfn = ff.oid
LEFT JOIN pg_namespace ffn ON ff.pronamespace = ffn.oid
LEFT JOIN pg_proc cf ON a.aggcombinefn = cf.oid
LEFT JOIN pg_namespace cfn ON cf.pronamespace = cfn.oid
LEFT JOIN pg_proc sf ON a.aggserialfn = sf.oid
LEFT JOIN pg_namespace sfn ON sf.pronamespace = sfn.oid
LEFT JOIN pg_proc df ON a.aggdeserialfn = df.oid
LEFT JOIN pg_namespace dfn ON df.pronamespace = dfn.oid
LEFT JOIN pg_proc mtf ON a.aggmtransfn = mtf.oid
LEFT JOIN pg_namespace mtfn ON mtf.pronamespace = mtfn.oid
LEFT JOIN pg_proc mitf ON a.aggminvtransfn = mitf.oid
LEFT JOIN pg_namespace mitfn ON mitf.pronamespace = mitfn.oid
LEFT JOIN pg_proc mff ON a.aggmfinalfn = mff.oid
LEFT JOIN pg_namespace mffn ON mff.pronamespace = mffn.oid
LEFT JOIN pg_type mstt ON mstt.oid = a.aggmtranstype
LEFT JOIN pg_namespace mstn ON mstt.typnamespace = mstn.oid
LEFT JOIN pg_type mstet ON mstt.typelem = mstet.oid
LEFT JOIN pg_namespace msten ON mstet.typnamespace = msten.oid
LEFT JOIN pg_operator op ON op.oid = a.aggsortop
LEFT JOIN pg_namespace opn ON op.oprnamespace = opn.oid
LEFT JOIN pg_description d ON d.objoid = p.oid AND d.classoid = 'pg_proc'::regclass AND d.objsubid = 0
WHERE p.prokind = 'a'  -- Only aggregates
    AND n.nspname = $1
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_proc'::regclass
            AND dep.objid = p.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
    -- Skip functions PostgreSQL created for another object (pg_dump does the same):
    -- a range type's constructors, for example, depend internally on the type
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_proc'::regclass
            AND dep.objid = p.oid
            AND dep.deptype = 'i'
    )
ORDER BY n.nspname, p.proname;

-- GetViewsForSchema retrieves all views and materialized views for a specific schema
-- IMPORTANT: Uses LATERAL join with set_config to temporarily set search_path to only the view's schema
-- This ensures pg_get_viewdef() includes schema qualifiers for cross-schema references
-- The LATERAL join guarantees set_config executes before pg_get_viewdef in the same row context
-- name: GetViewsForSchema :many
WITH view_definitions AS (
    SELECT
        n.nspname AS table_schema,
        c.relname AS table_name,
        c.oid AS view_oid,
        COALESCE(d.description, '') AS view_comment,
        (c.relkind = 'm') AS is_materialized,
        n.nspname AS view_schema,
        c.reloptions AS reloptions
    FROM pg_class c
    JOIN pg_namespace n ON c.relnamespace = n.oid
    LEFT JOIN pg_description d ON d.objoid = c.oid AND d.classoid = 'pg_class'::regclass AND d.objsubid = 0
    WHERE
        c.relkind IN ('v', 'm') -- views and materialized views
        AND n.nspname = $1
        AND NOT EXISTS (
            SELECT 1 FROM pg_catalog.pg_depend dep
            WHERE dep.classid = 'pg_catalog.pg_class'::regclass
                AND dep.objid = c.oid
                AND dep.objsubid = 0
                AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
                AND dep.refobjsubid = 0
                AND dep.deptype = 'e'
        )
)
SELECT
    vd.table_schema,
    vd.table_name,
    -- Use LATERAL join to guarantee execution order:
    -- 1. set_config sets search_path to only the view's schema
    -- 2. pg_get_viewdef then uses that search_path
    -- This ensures cross-schema table references are qualified with schema names
    sp.view_def AS view_definition,
    vd.view_comment,
    vd.is_materialized,
    vd.reloptions,
    -- Column names and types in attnum order, folded in here rather than
    -- fetched with one pg_attribute query per view (issue #644). The types
    -- tell a column type change apart from a same-named column, which CREATE
    -- OR REPLACE VIEW rejects (issue #687).
    COALESCE(cols.column_names, '{}'::text[])::text[] AS column_names,
    COALESCE(cols.column_types, '{}'::text[])::text[] AS column_types,
    COALESCE(cols.column_comments, '{}'::text[])::text[] AS column_comments
FROM view_definitions vd
CROSS JOIN LATERAL (
    SELECT
        set_config('search_path', vd.view_schema || ', pg_catalog', true) as dummy,
        pg_get_viewdef(vd.view_oid, true) as view_def
) sp
LEFT JOIN LATERAL (
    SELECT
        array_agg(a.attname::text ORDER BY a.attnum) AS column_names,
        array_agg(format_type(a.atttypid, a.atttypmod) ORDER BY a.attnum) AS column_types,
        array_agg(COALESCE(col_description(vd.view_oid, a.attnum), '') ORDER BY a.attnum) AS column_comments
    FROM pg_attribute a
    WHERE a.attrelid = vd.view_oid
      AND a.attnum > 0
      AND NOT a.attisdropped
) cols ON true
ORDER BY vd.table_schema, vd.table_name;

-- GetTriggersForSchema retrieves all triggers for a specific schema
-- Uses pg_trigger catalog to include all trigger types (including TRUNCATE)
-- which are not visible in information_schema.triggers
--
-- The trigger definition is rendered with a forced search_path so qualification is
-- deterministic (mirrors GetRLSPoliciesForSchema):
-- 1. set_config sets search_path to only the trigger's own schema
-- 2. pg_get_triggerdef then renders same-schema type casts and function references in
--    the WHEN clause unqualified (e.g. 'VIDEO'::media_type), while cross-schema
--    references stay qualified. Without this, qualification depends on the session
--    search_path: in a non-public schema the current state comes back qualified
--    ('VIDEO'::content.media_type) while the desired state is unqualified, so a repeat
--    plan keeps recreating the trigger (issue #481).
-- name: GetTriggersForSchema :many
SELECT
    n.nspname AS trigger_schema,
    c.relname AS event_object_table,
    t.tgname AS trigger_name,
    t.tgtype AS trigger_type,
    t.tgenabled AS trigger_enabled,
    t.tgdeferrable AS trigger_deferrable,
    t.tginitdeferred AS trigger_initdeferred,
    t.tgconstraint AS trigger_constraint_oid,
    COALESCE(def.trigger_definition, '') AS trigger_definition,
    COALESCE(t.tgoldtable, '') AS old_table,
    COALESCE(t.tgnewtable, '') AS new_table,
    p.proname AS function_name,
    pn.nspname AS function_schema,
    COALESCE(d.description, '') AS trigger_comment
FROM pg_catalog.pg_trigger t
JOIN pg_catalog.pg_class c ON t.tgrelid = c.oid
JOIN pg_catalog.pg_namespace n ON c.relnamespace = n.oid
JOIN pg_catalog.pg_proc p ON t.tgfoid = p.oid
JOIN pg_catalog.pg_namespace pn ON p.pronamespace = pn.oid
LEFT JOIN pg_description d ON d.objoid = t.oid AND d.classoid = 'pg_trigger'::regclass
LEFT JOIN LATERAL (
    SELECT
        -- Set search_path to the trigger's own schema so same-schema references render
        -- unqualified; the dummy column forces set_config to execute before pg_get_triggerdef.
        set_config('search_path', quote_ident(n.nspname), true) AS dummy,
        pg_catalog.pg_get_triggerdef(t.oid) AS trigger_definition
) def ON true
WHERE n.nspname = $1
    AND NOT t.tgisinternal  -- Exclude internal triggers
    -- Skip partition-clone child triggers (tgparentid != 0) that PostgreSQL
    -- automatically creates on every partition when a FOR EACH ROW trigger is
    -- defined on a partitioned parent; pg_dump emits only the top-level trigger
    -- on the parent (tgparentid = 0).
    AND t.tgparentid = 0
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_class'::regclass
            AND dep.objid = c.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_trigger'::regclass
            AND dep.objid = t.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY n.nspname, c.relname, t.tgname;

-- GetTypesForSchema retrieves all user-defined types for a specific schema
-- name: GetTypesForSchema :many
SELECT 
    n.nspname AS type_schema,
    t.typname AS type_name,
    CASE t.typtype
        WHEN 'e' THEN 'ENUM'
        WHEN 'c' THEN 'COMPOSITE'
        ELSE 'OTHER'
    END AS type_kind,
    COALESCE(d.description, '') AS type_comment
FROM pg_type t
JOIN pg_namespace n ON t.typnamespace = n.oid
LEFT JOIN pg_description d ON d.objoid = t.oid AND d.classoid = 'pg_type'::regclass
LEFT JOIN pg_class c ON t.typrelid = c.oid
WHERE t.typtype IN ('e', 'c')  -- ENUM and composite types only
    AND n.nspname = $1
    AND (t.typtype = 'e' OR (t.typtype = 'c' AND c.relkind = 'c'))  -- For composite types, only include true composite types (not table types)
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_type'::regclass
            AND dep.objid = t.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY n.nspname, t.typname;

-- GetDomainsForSchema retrieves all user-defined domains for a specific schema
-- name: GetDomainsForSchema :many
SELECT 
    n.nspname AS domain_schema,
    t.typname AS domain_name,
    CASE
        WHEN bn.nspname IS NULL OR bn.nspname = 'pg_catalog' THEN
            format_type(t.typbasetype, t.typtypmod)
        WHEN bt.typtype = 'b' AND bt.typcategory = 'A' THEN
            CASE
                WHEN ben.nspname = 'pg_catalog' THEN bet.typname::text
                ELSE quote_ident(ben.nspname) || '.' || quote_ident(bet.typname)
            END || COALESCE(substring(format_type(t.typbasetype, t.typtypmod) FROM '\([^)]*\)'), '') || '[]'
        ELSE
            quote_ident(bn.nspname) || '.' || quote_ident(bt.typname)
            || COALESCE(substring(format_type(t.typbasetype, t.typtypmod) FROM '\([^)]*\)'), '')
    END AS base_type,
    t.typnotnull AS not_null,
    t.typdefault AS default_value,
    COALESCE(d.description, '') AS domain_comment,
    -- Explicit domain collation, only when it differs from the base type's
    -- default collation (same rule as pg_dump and the column collation in
    -- issue #593). Always schema-qualified unless the collation lives in
    -- pg_catalog; like column types, the target-schema prefix is stripped
    -- at comparison/render time (issue #731).
    COALESCE(
        CASE
            WHEN t.typcollation <> 0 AND t.typcollation <> bt.typcollation THEN
                CASE
                    WHEN colln.nspname = 'pg_catalog' THEN quote_ident(coll.collname)
                    ELSE quote_ident(colln.nspname) || '.' || quote_ident(coll.collname)
                END
        END,
        ''
    ) AS domain_collation
FROM pg_type t
JOIN pg_namespace n ON t.typnamespace = n.oid
LEFT JOIN pg_type bt ON bt.oid = t.typbasetype
LEFT JOIN pg_namespace bn ON bt.typnamespace = bn.oid
LEFT JOIN pg_type bet ON bt.typelem = bet.oid
LEFT JOIN pg_namespace ben ON bet.typnamespace = ben.oid
LEFT JOIN pg_description d ON d.objoid = t.oid AND d.classoid = 'pg_type'::regclass
LEFT JOIN pg_collation coll ON coll.oid = t.typcollation
LEFT JOIN pg_namespace colln ON coll.collnamespace = colln.oid
WHERE t.typtype = 'd'  -- Domain types only
    AND n.nspname = $1
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_type'::regclass
            AND dep.objid = t.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY n.nspname, t.typname;

-- GetDomainConstraintsForSchema retrieves constraints for domains in a specific schema
-- name: GetDomainConstraintsForSchema :many
SELECT 
    n.nspname AS domain_schema,
    t.typname AS domain_name,
    c.conname AS constraint_name,
    pg_get_constraintdef(c.oid, true) AS constraint_definition
FROM pg_constraint c
JOIN pg_type t ON c.contypid = t.oid
JOIN pg_namespace n ON t.typnamespace = n.oid
WHERE t.typtype = 'd'  -- Domain types only
    AND n.nspname = $1
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_type'::regclass
            AND dep.objid = t.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY n.nspname, t.typname, c.conname;

-- GetRangeTypesForSchema retrieves all user-defined range types for a specific schema.
-- The subtype column follows the GetDomainsForSchema base_type convention;
-- function references are bare when they live in the range's own schema and
-- qualified otherwise (as for aggregates); subtype_opclass and collation are
-- empty when they are the subtype's defaults, which is what pg_dump prints.
-- name: GetRangeTypesForSchema :many
SELECT
    n.nspname AS type_schema,
    t.typname AS type_name,
    CASE
        WHEN sn.nspname = 'pg_catalog' THEN
            format_type(r.rngsubtype, NULL)
        WHEN st.typtype = 'b' AND st.typcategory = 'A' THEN
            CASE
                WHEN seln.nspname = 'pg_catalog' THEN sel.typname::text
                ELSE quote_ident(seln.nspname) || '.' || quote_ident(sel.typname)
            END || '[]'
        ELSE
            quote_ident(sn.nspname) || '.' || quote_ident(st.typname)
    END AS subtype,
    CASE
        WHEN opc.opcdefault THEN ''
        ELSE quote_ident(opcn.nspname) || '.' || quote_ident(opc.opcname)
    END AS subtype_opclass,
    CASE
        WHEN r.rngcollation = 0 OR r.rngcollation = st.typcollation THEN ''
        WHEN colln.nspname = 'pg_catalog' THEN quote_ident(coll.collname)
        ELSE quote_ident(colln.nspname) || '.' || quote_ident(coll.collname)
    END AS collation,
    CASE
        WHEN canon.oid IS NULL THEN ''
        WHEN canonn.nspname = n.nspname THEN quote_ident(canon.proname)
        ELSE quote_ident(canonn.nspname) || '.' || quote_ident(canon.proname)
    END AS canonical,
    CASE
        WHEN sdiff.oid IS NULL THEN ''
        WHEN sdiffn.nspname = n.nspname THEN quote_ident(sdiff.proname)
        ELSE quote_ident(sdiffn.nspname) || '.' || quote_ident(sdiff.proname)
    END AS subtype_diff,
    CASE
        WHEN mn.nspname = n.nspname THEN quote_ident(mt.typname)
        ELSE quote_ident(mn.nspname) || '.' || quote_ident(mt.typname)
    END AS multirange_type_name,
    COALESCE(d.description, '') AS type_comment
FROM pg_range r
JOIN pg_type t ON t.oid = r.rngtypid
JOIN pg_namespace n ON t.typnamespace = n.oid
JOIN pg_type st ON st.oid = r.rngsubtype
JOIN pg_namespace sn ON st.typnamespace = sn.oid
LEFT JOIN pg_type sel ON st.typelem = sel.oid
LEFT JOIN pg_namespace seln ON sel.typnamespace = seln.oid
JOIN pg_opclass opc ON opc.oid = r.rngsubopc
JOIN pg_namespace opcn ON opc.opcnamespace = opcn.oid
LEFT JOIN pg_collation coll ON coll.oid = r.rngcollation
LEFT JOIN pg_namespace colln ON coll.collnamespace = colln.oid
LEFT JOIN pg_proc canon ON canon.oid = r.rngcanonical
LEFT JOIN pg_namespace canonn ON canon.pronamespace = canonn.oid
LEFT JOIN pg_proc sdiff ON sdiff.oid = r.rngsubdiff
LEFT JOIN pg_namespace sdiffn ON sdiff.pronamespace = sdiffn.oid
JOIN pg_type mt ON mt.oid = r.rngmultitypid
JOIN pg_namespace mn ON mt.typnamespace = mn.oid
LEFT JOIN pg_description d ON d.objoid = t.oid AND d.classoid = 'pg_type'::regclass
WHERE t.typtype = 'r'
    AND n.nspname = $1
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_type'::regclass
            AND dep.objid = t.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY n.nspname, t.typname;

-- GetEnumValuesForSchema retrieves enum values for ENUM types in a specific schema
-- name: GetEnumValuesForSchema :many
SELECT 
    n.nspname AS type_schema,
    t.typname AS type_name,
    e.enumlabel AS enum_value,
    e.enumsortorder AS enum_order
FROM pg_enum e
JOIN pg_type t ON e.enumtypid = t.oid
JOIN pg_namespace n ON t.typnamespace = n.oid
WHERE n.nspname = $1
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_type'::regclass
            AND dep.objid = t.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY n.nspname, t.typname, e.enumsortorder;

-- GetCompositeTypeColumnsForSchema retrieves columns for composite types in a specific schema
-- name: GetCompositeTypeColumnsForSchema :many
SELECT 
    n.nspname AS type_schema,
    t.typname AS type_name,
    a.attname AS column_name,
    a.attnum AS column_position,
    CASE
        WHEN atn.nspname IS NULL OR atn.nspname = 'pg_catalog' THEN
            format_type(a.atttypid, a.atttypmod)
        WHEN at.typtype = 'b' AND at.typcategory = 'A' THEN
            CASE
                WHEN aen.nspname = 'pg_catalog' THEN aet.typname::text
                ELSE quote_ident(aen.nspname) || '.' || quote_ident(aet.typname)
            END || COALESCE(substring(format_type(a.atttypid, a.atttypmod) FROM '\([^)]*\)'), '') || '[]'
        ELSE
            quote_ident(atn.nspname) || '.' || quote_ident(at.typname)
            || COALESCE(substring(format_type(a.atttypid, a.atttypmod) FROM '\([^)]*\)'), '')
    END AS column_type
FROM pg_type t
JOIN pg_namespace n ON t.typnamespace = n.oid
JOIN pg_class c ON t.typrelid = c.oid
JOIN pg_attribute a ON c.oid = a.attrelid
LEFT JOIN pg_type at ON at.oid = a.atttypid
LEFT JOIN pg_namespace atn ON at.typnamespace = atn.oid
LEFT JOIN pg_type aet ON at.typelem = aet.oid
LEFT JOIN pg_namespace aen ON aet.typnamespace = aen.oid
WHERE t.typtype = 'c'  -- composite types only
    AND c.relkind = 'c'  -- only true composite types, not table types
    AND a.attnum > 0  -- exclude system columns
    AND NOT a.attisdropped  -- exclude dropped columns
    AND n.nspname = $1
    AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend dep
        WHERE dep.classid = 'pg_catalog.pg_type'::regclass
            AND dep.objid = t.oid
            AND dep.objsubid = 0
            AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
            AND dep.refobjsubid = 0
            AND dep.deptype = 'e'
    )
ORDER BY n.nspname, t.typname, a.attnum;

-- GetDefaultPrivilegesForSchema retrieves default privileges for a specific schema
-- name: GetDefaultPrivilegesForSchema :many
WITH acl_expanded AS (
    SELECT
        d.defaclrole,
        d.defaclobjtype,
        (aclexplode(d.defaclacl)).grantee AS grantee_oid,
        (aclexplode(d.defaclacl)).privilege_type AS privilege_type,
        (aclexplode(d.defaclacl)).is_grantable AS is_grantable
    FROM pg_default_acl d
    JOIN pg_namespace n ON d.defaclnamespace = n.oid
    WHERE n.nspname = $1
        -- Only include privileges for roles the current user can manage.
        -- pg_has_role returns true for superusers (who can manage any role)
        -- and for roles the current user is a member of. This prevents
        -- generating diffs for system roles (e.g., supabase_admin) that
        -- the current user cannot actually modify via ALTER DEFAULT PRIVILEGES.
        AND pg_has_role(current_user, d.defaclrole, 'MEMBER')
)
SELECT
    pg_get_userbyid(a.defaclrole) AS owner_role,
    CASE a.defaclobjtype
        WHEN 'r' THEN 'TABLES'
        WHEN 'S' THEN 'SEQUENCES'
        WHEN 'f' THEN 'FUNCTIONS'
        WHEN 'T' THEN 'TYPES'
        WHEN 'n' THEN 'SCHEMAS'
    END AS object_type,
    COALESCE(r.rolname, 'PUBLIC') AS grantee,
    (a.grantee_oid = 0)::boolean AS is_public,
    a.privilege_type,
    a.is_grantable
FROM acl_expanded a
LEFT JOIN pg_roles r ON a.grantee_oid = r.oid
ORDER BY owner_role, object_type, grantee, privilege_type;

-- GetPrivilegesForSchema retrieves explicit privilege grants for objects in a specific schema
-- name: GetPrivilegesForSchema :many
WITH acl_data AS (
    -- Tables and Views
    SELECT
        n.nspname AS schema_name,
        c.relname::text AS object_name,
        CASE c.relkind
            WHEN 'r' THEN 'TABLE'
            WHEN 'p' THEN 'TABLE'
            WHEN 'v' THEN 'VIEW'
            WHEN 'm' THEN 'VIEW'
            WHEN 'S' THEN 'SEQUENCE'
        END AS object_type,
        c.relacl AS acl,
        pg_get_userbyid(c.relowner) AS owner
    FROM pg_class c
    JOIN pg_namespace n ON c.relnamespace = n.oid
    WHERE n.nspname = $1
        AND NOT EXISTS (
            SELECT 1 FROM pg_catalog.pg_depend dep
            WHERE dep.classid = 'pg_catalog.pg_class'::regclass
                AND dep.objid = c.oid
                AND dep.objsubid = 0
                AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
                AND dep.refobjsubid = 0
                AND dep.deptype = 'e'
        )
        AND c.relkind IN ('r', 'p', 'v', 'm', 'S')
        AND c.relacl IS NOT NULL
        -- SERIAL/identity sequences inherit the owning extension table's boundary.
        AND NOT EXISTS (
            SELECT 1 FROM pg_catalog.pg_depend owned
            JOIN pg_catalog.pg_depend ext ON ext.objid = owned.refobjid
                AND ext.classid = 'pg_catalog.pg_class'::regclass
                AND ext.objsubid = 0
                AND ext.refclassid = 'pg_catalog.pg_extension'::regclass
                AND ext.refobjsubid = 0
                AND ext.deptype = 'e'
            WHERE c.relkind = 'S'
                AND owned.classid = 'pg_catalog.pg_class'::regclass
                AND owned.objid = c.oid
                AND owned.objsubid = 0
                AND owned.refclassid = 'pg_catalog.pg_class'::regclass
                AND owned.refobjsubid > 0
                AND owned.deptype IN ('a', 'i')
        )

    UNION ALL

    -- Functions and aggregates (aggregate ACLs use FUNCTION syntax, as in pg_dump)
    SELECT
        n.nspname AS schema_name,
        CASE WHEN p.prokind = 'a' THEN quote_ident(p.proname) ELSE p.proname::text END || '(' || CASE
            WHEN set_config('search_path', quote_ident(n.nspname), true) IS NOT NULL THEN
                CASE WHEN p.prokind = 'a' THEN oidvectortypes(p.proargtypes)
                     ELSE pg_get_function_identity_arguments(p.oid) END
        END || ')' AS object_name,
        CASE WHEN p.prokind = 'a' THEN 'AGGREGATE' ELSE 'FUNCTION' END AS object_type,
        p.proacl AS acl,
        pg_get_userbyid(p.proowner) AS owner
    FROM pg_proc p
    JOIN pg_namespace n ON p.pronamespace = n.oid
    WHERE n.nspname = $1
        AND NOT EXISTS (
            SELECT 1 FROM pg_catalog.pg_depend dep
            WHERE dep.classid = 'pg_catalog.pg_proc'::regclass
                AND dep.objid = p.oid
                AND dep.objsubid = 0
                AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
                AND dep.refobjsubid = 0
                AND dep.deptype = 'e'
        )
        -- Skip functions PostgreSQL created for another object (pg_dump does the same):
        -- a range type's constructors, for example, depend internally on the type
        AND NOT EXISTS (
            SELECT 1 FROM pg_catalog.pg_depend dep
            WHERE dep.classid = 'pg_catalog.pg_proc'::regclass
                AND dep.objid = p.oid
                AND dep.deptype = 'i'
        )
        AND p.prokind IN ('f', 'a')
        AND p.proacl IS NOT NULL

    UNION ALL

    -- Procedures
    SELECT
        n.nspname AS schema_name,
        p.proname || '(' || pg_get_function_identity_arguments(
            CASE WHEN set_config('search_path', quote_ident(n.nspname), true) IS NOT NULL THEN p.oid END
        ) || ')' AS object_name,
        'PROCEDURE' AS object_type,
        p.proacl AS acl,
        pg_get_userbyid(p.proowner) AS owner
    FROM pg_proc p
    JOIN pg_namespace n ON p.pronamespace = n.oid
    WHERE n.nspname = $1
        AND NOT EXISTS (
            SELECT 1 FROM pg_catalog.pg_depend dep
            WHERE dep.classid = 'pg_catalog.pg_proc'::regclass
                AND dep.objid = p.oid
                AND dep.objsubid = 0
                AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
                AND dep.refobjsubid = 0
                AND dep.deptype = 'e'
        )
        -- Skip functions PostgreSQL created for another object (pg_dump does the same):
        -- a range type's constructors, for example, depend internally on the type
        AND NOT EXISTS (
            SELECT 1 FROM pg_catalog.pg_depend dep
            WHERE dep.classid = 'pg_catalog.pg_proc'::regclass
                AND dep.objid = p.oid
                AND dep.deptype = 'i'
        )
        AND p.prokind = 'p'
        AND p.proacl IS NOT NULL

    UNION ALL

    -- Types (ENUM, COMPOSITE, DOMAIN)
    SELECT
        n.nspname AS schema_name,
        t.typname::text AS object_name,
        'TYPE' AS object_type,
        t.typacl AS acl,
        pg_get_userbyid(t.typowner) AS owner
    FROM pg_type t
    JOIN pg_namespace n ON t.typnamespace = n.oid
    WHERE n.nspname = $1
        AND NOT EXISTS (
            SELECT 1 FROM pg_catalog.pg_depend dep
            WHERE dep.classid = 'pg_catalog.pg_type'::regclass
                AND dep.objid = t.oid
                AND dep.objsubid = 0
                AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
                AND dep.refobjsubid = 0
                AND dep.deptype = 'e'
        )
        AND t.typtype IN ('e', 'c', 'd', 'r')
        AND NOT EXISTS (
            SELECT 1 FROM pg_catalog.pg_depend dep
            WHERE dep.classid = 'pg_catalog.pg_class'::regclass
                AND dep.objid = t.typrelid
                AND dep.objsubid = 0
                AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
                AND dep.refobjsubid = 0
                AND dep.deptype = 'e'
        )
        AND t.typacl IS NOT NULL
)
, exploded AS (
    SELECT
        schema_name,
        object_name,
        object_type,
        owner,
        (aclexplode(acl)).grantee AS grantee,
        (aclexplode(acl)).privilege_type AS privilege_type,
        (aclexplode(acl)).is_grantable AS is_grantable
    FROM acl_data
)
SELECT
    e.schema_name,
    e.object_name,
    e.object_type,
    -- Grantee resolved here rather than with one pg_roles lookup per row
    -- (issue #644). Empty when the grantee role no longer exists.
    COALESCE(CASE WHEN e.grantee = 0 THEN 'PUBLIC' ELSE r.rolname END, '')::text AS grantee_name,
    (e.grantee = 0)::boolean AS is_public,
    e.privilege_type,
    e.is_grantable,
    e.owner
FROM exploded e
LEFT JOIN pg_roles r ON r.oid = e.grantee
ORDER BY e.object_type, e.object_name, e.grantee, e.privilege_type;

-- GetRevokedDefaultPrivilegesForSchema finds objects where default PUBLIC grants have been explicitly revoked
-- name: GetRevokedDefaultPrivilegesForSchema :many
WITH objects_with_acl AS (
    -- Functions and aggregates (ACL may be NULL for default permissions)
    SELECT
        CASE WHEN p.prokind = 'a' THEN quote_ident(p.proname) ELSE p.proname::text END || '(' || CASE
            WHEN set_config('search_path', quote_ident(n.nspname), true) IS NOT NULL THEN
                CASE WHEN p.prokind = 'a' THEN oidvectortypes(p.proargtypes)
                     ELSE pg_get_function_identity_arguments(p.oid) END
        END || ')' AS object_name,
        CASE WHEN p.prokind = 'a' THEN 'AGGREGATE' ELSE 'FUNCTION' END AS object_type,
        p.proowner AS owner_oid,
        p.proacl AS acl
    FROM pg_proc p
    JOIN pg_namespace n ON p.pronamespace = n.oid
    WHERE n.nspname = $1
        AND NOT EXISTS (
            SELECT 1 FROM pg_catalog.pg_depend dep
            WHERE dep.classid = 'pg_catalog.pg_proc'::regclass
                AND dep.objid = p.oid
                AND dep.objsubid = 0
                AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
                AND dep.refobjsubid = 0
                AND dep.deptype = 'e'
        )
        -- Skip functions PostgreSQL created for another object (pg_dump does the same):
        -- a range type's constructors, for example, depend internally on the type
        AND NOT EXISTS (
            SELECT 1 FROM pg_catalog.pg_depend dep
            WHERE dep.classid = 'pg_catalog.pg_proc'::regclass
                AND dep.objid = p.oid
                AND dep.deptype = 'i'
        )
        AND p.prokind IN ('f', 'a')

    UNION ALL

    -- Procedures
    SELECT
        p.proname || '(' || pg_get_function_identity_arguments(
            CASE WHEN set_config('search_path', quote_ident(n.nspname), true) IS NOT NULL THEN p.oid END
        ) || ')' AS object_name,
        'PROCEDURE' AS object_type,
        p.proowner AS owner_oid,
        p.proacl AS acl
    FROM pg_proc p
    JOIN pg_namespace n ON p.pronamespace = n.oid
    WHERE n.nspname = $1
        AND NOT EXISTS (
            SELECT 1 FROM pg_catalog.pg_depend dep
            WHERE dep.classid = 'pg_catalog.pg_proc'::regclass
                AND dep.objid = p.oid
                AND dep.objsubid = 0
                AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
                AND dep.refobjsubid = 0
                AND dep.deptype = 'e'
        )
        -- Skip functions PostgreSQL created for another object (pg_dump does the same):
        -- a range type's constructors, for example, depend internally on the type
        AND NOT EXISTS (
            SELECT 1 FROM pg_catalog.pg_depend dep
            WHERE dep.classid = 'pg_catalog.pg_proc'::regclass
                AND dep.objid = p.oid
                AND dep.deptype = 'i'
        )
        AND p.prokind = 'p'

    UNION ALL

    -- Types
    SELECT
        t.typname::text AS object_name,
        'TYPE' AS object_type,
        t.typowner AS owner_oid,
        t.typacl AS acl
    FROM pg_type t
    JOIN pg_namespace n ON t.typnamespace = n.oid
    WHERE n.nspname = $1
        AND NOT EXISTS (
            SELECT 1 FROM pg_catalog.pg_depend dep
            WHERE dep.classid = 'pg_catalog.pg_type'::regclass
                AND dep.objid = t.oid
                AND dep.objsubid = 0
                AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
                AND dep.refobjsubid = 0
                AND dep.deptype = 'e'
        )
        AND t.typtype IN ('e', 'c', 'd', 'r')
        AND NOT EXISTS (
            SELECT 1 FROM pg_catalog.pg_depend dep
            WHERE dep.classid = 'pg_catalog.pg_class'::regclass
                AND dep.objid = t.typrelid
                AND dep.objsubid = 0
                AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
                AND dep.refobjsubid = 0
                AND dep.deptype = 'e'
        )
),
public_grants AS (
    SELECT
        object_name,
        object_type,
        owner_oid,
        EXISTS (
            SELECT 1
            FROM unnest(acl) AS acl_entry
            WHERE acl_entry::text LIKE '=%'  -- PUBLIC grants start with =
        ) AS has_public_grant,
        acl IS NOT NULL AS has_explicit_acl
    FROM objects_with_acl
)
SELECT object_name, object_type, pg_catalog.pg_get_userbyid(owner_oid)::text AS owner,
       (pg_catalog.pg_get_userbyid(owner_oid) <> current_user)::boolean AS other_owner
FROM public_grants
WHERE has_explicit_acl = true AND has_public_grant = false
ORDER BY object_type, object_name;

-- GetColumnPrivilegesForSchema retrieves column-level privilege grants
-- Column privileges are stored in pg_attribute.attacl and allow fine-grained access
-- name: GetColumnPrivilegesForSchema :many
WITH column_acls AS (
    SELECT
        c.relname AS table_name,
        a.attname AS column_name,
        a.attacl AS acl
    FROM pg_attribute a
    JOIN pg_class c ON a.attrelid = c.oid
    JOIN pg_namespace n ON c.relnamespace = n.oid
    WHERE n.nspname = $1
        AND NOT EXISTS (
            SELECT 1 FROM pg_catalog.pg_depend dep
            WHERE dep.classid = 'pg_catalog.pg_class'::regclass
                AND dep.objid = c.oid
                AND dep.objsubid = 0
                AND dep.refclassid = 'pg_catalog.pg_extension'::regclass
                AND dep.refobjsubid = 0
                AND dep.deptype = 'e'
        )
        AND c.relkind IN ('r', 'p', 'v', 'm')  -- ordinary/partitioned tables, views, materialized views
        AND a.attnum > 0                   -- skip system columns
        AND NOT a.attisdropped
        AND a.attacl IS NOT NULL           -- only columns with explicit ACL
)
, exploded AS (
    SELECT
        table_name,
        column_name,
        (aclexplode(acl)).grantee AS grantee,
        (aclexplode(acl)).privilege_type AS privilege_type,
        (aclexplode(acl)).is_grantable AS is_grantable
    FROM column_acls
)
SELECT
    e.table_name,
    e.column_name,
    -- Grantee resolved here rather than with one pg_roles lookup per row
    -- (issue #644). Empty when the grantee role no longer exists.
    COALESCE(CASE WHEN e.grantee = 0 THEN 'PUBLIC' ELSE r.rolname END, '')::text AS grantee_name,
    (e.grantee = 0)::boolean AS is_public,
    e.privilege_type,
    e.is_grantable
FROM exploded e
LEFT JOIN pg_roles r ON r.oid = e.grantee
ORDER BY e.table_name, e.column_name, e.grantee, e.privilege_type;

-- GetFunctionTypeDependencies retrieves the types a function depends on as
-- PostgreSQL records them: parameter and return types, and the types a
-- SQL-standard body or a parameter default names. An array type is reported
-- as its element type. The argument list is types only, as in
-- GetFunctionDependencies, so the keys match the Functions map.
-- name: GetFunctionTypeDependencies :many
SELECT
    fn.nspname AS function_schema,
    p.proname AS function_name,
    oidvectortypes(CASE
        WHEN set_config('search_path', quote_ident(fn.nspname), true) IS NOT NULL THEN p.proargtypes
    END) AS function_args,
    tn.nspname AS type_schema,
    t.typname AS type_name
FROM pg_depend d
JOIN pg_proc p ON d.objid = p.oid
JOIN pg_namespace fn ON p.pronamespace = fn.oid
JOIN pg_type ref ON d.refobjid = ref.oid
JOIN pg_type t ON t.oid = CASE WHEN ref.typcategory = 'A' AND ref.typelem <> 0 THEN ref.typelem ELSE ref.oid END
JOIN pg_namespace tn ON t.typnamespace = tn.oid
WHERE d.classid = 'pg_proc'::regclass
  AND d.refclassid = 'pg_type'::regclass
  AND d.deptype = 'n'
  AND fn.nspname = $1;

-- GetFunctionDependencies retrieves function-to-function dependencies for topological sorting.
-- The argument lists are input types only (no names, modes or defaults), as
-- Function.GetArguments renders them, so the keys match the Functions map.
-- name: GetFunctionDependencies :many
SELECT
    dependent_ns.nspname AS dependent_schema,
    dependent_proc.proname AS dependent_name,
    oidvectortypes(CASE
        WHEN set_config('search_path', quote_ident(dependent_ns.nspname), true) IS NOT NULL THEN dependent_proc.proargtypes
    END) AS dependent_args,
    referenced_ns.nspname AS referenced_schema,
    referenced_proc.proname AS referenced_name,
    oidvectortypes(CASE
        WHEN set_config('search_path', quote_ident(referenced_ns.nspname), true) IS NOT NULL THEN referenced_proc.proargtypes
    END) AS referenced_args
FROM pg_depend d
JOIN pg_proc dependent_proc ON d.objid = dependent_proc.oid
JOIN pg_namespace dependent_ns ON dependent_proc.pronamespace = dependent_ns.oid
JOIN pg_proc referenced_proc ON d.refobjid = referenced_proc.oid
JOIN pg_namespace referenced_ns ON referenced_proc.pronamespace = referenced_ns.oid
WHERE d.classid = 'pg_proc'::regclass
  AND d.refclassid = 'pg_proc'::regclass
  AND d.deptype = 'n'
  AND dependent_ns.nspname = $1;

-- GetIncomingForeignKeyActions retrieves the foreign keys that reference one of
-- the given tables of a schema with an action that changes rows of the
-- referencing table: CASCADE, SET NULL or SET DEFAULT, on delete or on update.
-- The referencing table can be in any schema. Keep only the declared constraint
-- to avoid counting copies on referencing partitions. On the referenced side,
-- a partition is affected by keys targeting it or any of its ancestors.
-- pg_partition_ancestors includes the partition itself. For an ordinary
-- table the left join falls back to the table's own OID.
-- It runs in the transaction that reads the rows of [data] tables, on the
-- search_path of the user, so every name is qualified: a type called text can
-- come before pg_catalog there. The casts are to varchar, which sqlc knows by
-- its qualified name.
-- name: GetIncomingForeignKeyActions :many
SELECT
    c.conname AS constraint_name,
    n.nspname AS from_schema,
    r.relname AS from_table,
    t.relname AS to_table,
    c.confdeltype::pg_catalog.varchar AS delete_action,
    c.confupdtype::pg_catalog.varchar AS update_action,
    ARRAY(
        SELECT a.attname
        FROM pg_catalog.unnest(c.confkey) WITH ORDINALITY k(attnum, ord)
        JOIN pg_catalog.pg_attribute a ON a.attrelid = c.confrelid AND a.attnum = k.attnum
        ORDER BY k.ord
    )::pg_catalog.varchar[] AS to_columns
FROM pg_catalog.pg_class t
JOIN pg_catalog.pg_namespace tn ON tn.oid = t.relnamespace
LEFT JOIN LATERAL pg_catalog.pg_partition_ancestors(t.oid) AS ancestor(relid) ON t.relispartition
JOIN pg_catalog.pg_constraint c ON c.confrelid = COALESCE(ancestor.relid, t.oid)
JOIN pg_catalog.pg_class r ON r.oid = c.conrelid
JOIN pg_catalog.pg_namespace n ON n.oid = r.relnamespace
WHERE c.contype = 'f'
  AND c.conparentid = 0
  AND tn.nspname = sqlc.arg(to_schema)::pg_catalog.varchar
  AND t.relname = ANY(sqlc.arg(to_tables)::pg_catalog.varchar[])
  AND (c.confdeltype IN ('c', 'n', 'd') OR c.confupdtype IN ('c', 'n', 'd'))
ORDER BY t.relname, n.nspname, r.relname, c.conname;

-- Recheck the tables under lock. A newly attached partition can be reached
-- through foreign keys on its parent, and an UPDATE can change a generated
-- column that did not exist when the plan was made.
-- name: GetDataTableState :many
SELECT
    t.relname AS table_name,
    t.relkind::pg_catalog.varchar AS kind, t.relispartition,
    EXISTS (SELECT 1 FROM pg_catalog.pg_inherits i WHERE i.inhparent = t.oid) AS has_children,
    ARRAY(
        SELECT a.attname FROM pg_catalog.pg_attribute a
        WHERE a.attrelid = t.oid AND NOT a.attisdropped AND a.attgenerated <> ''
        ORDER BY a.attnum
    )::pg_catalog.varchar[] AS generated_columns
FROM pg_catalog.pg_class t
JOIN pg_catalog.pg_namespace n ON n.oid = t.relnamespace
WHERE n.nspname = sqlc.arg(table_schema)::pg_catalog.varchar
  AND t.relname = ANY(sqlc.arg(table_names)::pg_catalog.varchar[])
ORDER BY t.relname;
