-- pgschema:can_run_in_transaction=false
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_events_desc_pgschema_new ON events (occurred_at DESC NULLS LAST);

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
WHERE c.relname = 'idx_events_desc_pgschema_new'
  AND n.nspname = 'public';

DROP INDEX IF EXISTS idx_events_desc;

ALTER INDEX idx_events_desc_pgschema_new RENAME TO idx_events_desc;
