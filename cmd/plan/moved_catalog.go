package plan

import (
	"context"
	"database/sql"
	"fmt"
)

// The IR deliberately hides extension members, internal triggers, identity
// sequences, etc. Their names are occupied, not evidence of a fresh database.
// Read both catalogs, including objects that cannot be rename endpoints.
const movedObjectsSQL = `
WITH rel AS (
    SELECT c.oid, c.relname, c.relkind,
           EXISTS (SELECT FROM pg_catalog.pg_inherits i
                   WHERE i.inhrelid = c.oid OR i.inhparent = c.oid) AS inherited
    FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
    WHERE n.nspname = $1
), objects(kind, parent, name, classid, objid, unsafe, backing, detail) AS (
    SELECT CASE r.relkind WHEN 'r' THEN 'table' WHEN 'p' THEN 'table'
               WHEN 'v' THEN 'view' WHEN 'm' THEN 'materialized_view'
               WHEN 'S' THEN 'sequence' WHEN 'i' THEN 'index' WHEN 'I' THEN 'index'
               ELSE 'unsupported relation' END,
           coalesce(p.relname::text, ''), r.relname, 'pg_catalog.pg_class'::regclass, r.oid,
           r.inherited OR r.relkind IN ('p','I')
             OR (r.relkind = 'S' AND EXISTS (
                 SELECT FROM pg_catalog.pg_depend d WHERE d.classid='pg_catalog.pg_class'::regclass
                   AND d.objid=r.oid AND d.deptype='i'))
             OR (idx.indexrelid IS NOT NULL AND (NOT idx.indisvalid OR NOT idx.indisready
                 OR EXISTS (SELECT FROM pg_catalog.pg_constraint k
                            WHERE k.conindid=r.oid AND k.contype IN ('p','u','x')))),
           false, r.relkind::text
    FROM rel r LEFT JOIN pg_catalog.pg_index idx ON idx.indexrelid=r.oid
    LEFT JOIN rel p ON p.oid=idx.indrelid WHERE r.relkind <> 'c'
    UNION ALL
    SELECT CASE WHEN t.typtype='d' THEN 'domain' ELSE 'type' END,
           '', t.typname, 'pg_catalog.pg_type'::regclass,t.oid,
           t.typtype NOT IN ('e','c','d'), false, t.typtype::text
    FROM pg_catalog.pg_type t JOIN pg_catalog.pg_namespace n ON n.oid=t.typnamespace
    WHERE n.nspname=$1 AND (t.typrelid=0 OR EXISTS (
        SELECT FROM rel r WHERE r.oid=t.typrelid AND r.relkind='c'))
    UNION ALL
    SELECT 'column',r.relname,a.attname,'pg_catalog.pg_class'::regclass,r.oid,
           a.attnum<=0 OR a.attinhcount>0,false,r.relkind::text
    FROM rel r JOIN pg_catalog.pg_attribute a ON a.attrelid=r.oid
    WHERE NOT a.attisdropped AND r.relkind IN ('r','p','v','m')
    UNION ALL
    SELECT 'constraint',r.relname,k.conname,'pg_catalog.pg_constraint'::regclass,k.oid,
           k.coninhcount>0 OR k.conparentid<>0 OR k.contype NOT IN ('p','u','f','x','c'),
           k.contype IN ('p','u','x'),k.contype::text
    FROM rel r JOIN pg_catalog.pg_constraint k ON k.conrelid=r.oid
    UNION ALL
    SELECT 'trigger',r.relname,t.tgname,'pg_catalog.pg_trigger'::regclass,t.oid,
           t.tgisinternal OR t.tgconstraint<>0,false,''
    FROM rel r JOIN pg_catalog.pg_trigger t ON t.tgrelid=r.oid
    UNION ALL
    SELECT 'policy',r.relname,p.polname,'pg_catalog.pg_policy'::regclass,p.oid,false,false,''
    FROM rel r JOIN pg_catalog.pg_policy p ON p.polrelid=r.oid
)
SELECT kind,parent,name,unsafe,backing,detail,EXISTS (
    SELECT FROM pg_catalog.pg_depend d WHERE d.classid=o.classid AND d.objid=o.objid
        AND d.refclassid='pg_catalog.pg_extension'::regclass AND d.deptype='e'
) FROM objects o WHERE parent='' OR name=ANY($2::text[])`

type moveKey struct{ kind, parent, name string }
type moveObject struct {
	kind, parent, detail       string
	unsafe, backing, extension bool
}
type moveCatalog map[moveKey]moveObject

// Tables, views, sequences and indexes share a namespace. Treat a collision
// with a type conservatively as well, since renaming a relation moves its row type.
func keyFor(kind, parent, name string) moveKey {
	if isMember(kind) {
		return moveKey{kind, parent, name}
	}
	return moveKey{name: name}
}

func isMember(kind string) bool {
	switch kind {
	case "column", "constraint", "trigger", "policy":
		return true
	}
	return false
}

func readMoveCatalog(ctx context.Context, db *sql.DB, schema string, names []string) (moveCatalog, error) {
	rows, err := db.QueryContext(ctx, movedObjectsSQL, schema, names)
	if err != nil {
		return nil, fmt.Errorf("inspect rename endpoints: %w", err)
	}
	defer rows.Close()
	catalog := moveCatalog{}
	for rows.Next() {
		var obj moveObject
		var name string
		if err := rows.Scan(&obj.kind, &obj.parent, &name, &obj.unsafe, &obj.backing, &obj.detail, &obj.extension); err != nil {
			return nil, err
		}
		key := keyFor(obj.kind, obj.parent, name)
		if _, ok := catalog[key]; ok {
			obj.unsafe = true
		}
		catalog[key] = obj
	}
	return catalog, rows.Err()
}

func (o moveObject) reason() string {
	switch o.kind {
	case "sequence":
		return "identity sequences are managed through their column"
	case "type":
		return "only enums and standalone composites can be moved, not ranges or generated types"
	case "index":
		return "invalid, partitioned or constraint-owned index; rename a backing index through its constraint"
	case "trigger":
		return "internal or constraint trigger"
	case "column":
		return "system or inherited column"
	case "constraint":
		return "internal, inherited or unsupported constraint"
	}
	return "partitioned, inherited or ambiguous object"
}
