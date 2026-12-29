-- pgschema:can_run_in_transaction=false
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_docs_title_pgschema_new ON docs USING gist (title tsvector_ops (siglen='200'));

-- pgschema:wait
SELECT 
    COALESCE(i.indisvalid, false) as done,
    CASE 
        WHEN p.blocks_total > 0 THEN p.blocks_done * 100 / p.blocks_total
        ELSE 0
    END as progress
FROM pg_class c
JOIN pg_namespace n ON c.relnamespace = n.oid
LEFT JOIN pg_index i ON c.oid = i.indexrelid
LEFT JOIN pg_stat_progress_create_index p ON c.oid = p.index_relid
WHERE c.relname = 'idx_docs_title_pgschema_new'
  AND n.nspname = 'public';

DROP INDEX IF EXISTS idx_docs_title;

ALTER INDEX idx_docs_title_pgschema_new RENAME TO idx_docs_title;

-- pgschema:can_run_in_transaction=false
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_docs_body ON docs USING gist (body tsvector_ops (siglen='100'), title);

-- pgschema:wait
SELECT 
    COALESCE(i.indisvalid, false) as done,
    CASE 
        WHEN p.blocks_total > 0 THEN p.blocks_done * 100 / p.blocks_total
        ELSE 0
    END as progress
FROM pg_class c
JOIN pg_namespace n ON c.relnamespace = n.oid
LEFT JOIN pg_index i ON c.oid = i.indexrelid
LEFT JOIN pg_stat_progress_create_index p ON c.oid = p.index_relid
WHERE c.relname = 'idx_docs_body'
  AND n.nspname = 'public';
