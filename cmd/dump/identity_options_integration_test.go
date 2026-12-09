package dump

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

func TestDumpCommand_Issue732IdentitySequenceOptions(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}

	pg := testutil.SetupPostgres(t)
	defer pg.Stop()

	conn, host, port, dbname, user, password := testutil.ConnectToPostgres(t, pg)
	defer conn.Close()

	ctx := context.Background()
	byDefaultIdentity := fmt.Sprintf("GENERATED %s AS IDENTITY", "BY DEFAULT")
	setup := fmt.Sprintf(`
CREATE TABLE t_start (
	id bigint GENERATED ALWAYS AS IDENTITY (START WITH 7) PRIMARY KEY,
	a integer
);

CREATE TABLE t_all_opts (
	id integer %s (
		START WITH 10
		INCREMENT BY 2
		MINVALUE 5
		MAXVALUE 1000
		CACHE 20
		CYCLE
	) PRIMARY KEY
);

CREATE TABLE t_desc (
	id integer GENERATED ALWAYS AS IDENTITY (
		INCREMENT BY -5
		MINVALUE -100
		MAXVALUE 50
		START WITH 25
	) PRIMARY KEY
);

CREATE TABLE t_neg_min (
	id bigint GENERATED ALWAYS AS IDENTITY (
		MINVALUE -10
		START WITH 1
	) PRIMARY KEY
);

CREATE TABLE t_defaults (
	id_small smallint GENERATED ALWAYS AS IDENTITY,
	id_int integer %s,
	id_big bigint GENERATED ALWAYS AS IDENTITY
);
`, byDefaultIdentity, byDefaultIdentity)
	_, err := conn.ExecContext(ctx, setup)
	require.NoError(t, err)

	const seqQuery = `
SELECT
	tbl.relname || '.' || col.attname || ':' ||
	s.seqstart || ':' || s.seqincrement || ':' ||
	s.seqmin || ':' || s.seqmax || ':' ||
	s.seqcache || ':' || s.seqcycle
FROM pg_sequence s
JOIN pg_class seq_cls ON seq_cls.oid = s.seqrelid
JOIN pg_namespace n ON n.oid = seq_cls.relnamespace
JOIN pg_depend d ON d.objid = seq_cls.oid
	AND d.classid = 'pg_class'::regclass
	AND d.deptype = 'i'
JOIN pg_class tbl ON tbl.oid = d.refobjid
JOIN pg_attribute col ON col.attrelid = tbl.oid AND col.attnum = d.refobjsubid
WHERE n.nspname = 'public'
ORDER BY tbl.relname, col.attnum`

	readSeqs := func() []string {
		rows, err := conn.QueryContext(ctx, seqQuery)
		require.NoError(t, err)
		defer rows.Close()
		var out []string
		for rows.Next() {
			var line string
			require.NoError(t, rows.Scan(&line))
			out = append(out, line)
		}
		require.NoError(t, rows.Err())
		return out
	}

	originalSeqs := readSeqs()
	require.Len(t, originalSeqs, 7)

	output, err := ExecuteDump(&DumpConfig{
		Host:       host,
		Port:       port,
		DB:         dbname,
		User:       user,
		Password:   password,
		Schema:     "public",
		SSLMode:    "disable",
		NoComments: true,
	})
	require.NoError(t, err)

	// Default identity columns must stay concise without empty or redundant options.
	require.Contains(t, output, "id_small smallint GENERATED ALWAYS AS IDENTITY,")
	require.Contains(t, output, "id_int integer "+byDefaultIdentity+",")
	require.Contains(t, output, "id_big bigint GENERATED ALWAYS AS IDENTITY")
	require.NotContains(t, output, "id_small smallint GENERATED ALWAYS AS IDENTITY (")
	require.NotContains(t, output, "id_int integer "+byDefaultIdentity+" (")
	require.NotContains(t, output, "id_big bigint GENERATED ALWAYS AS IDENTITY (")

	// Non-default identity sequence options must be preserved in the dump.
	require.Contains(t, output, "GENERATED ALWAYS AS IDENTITY (START WITH 7)")
	require.True(t, strings.Contains(output, "CACHE 20"), "expected CACHE 20 in dump:\n%s", output)

	// Restore dumped SQL into a fresh schema and verify pg_sequence matches exactly.
	_, err = conn.ExecContext(ctx, "DROP SCHEMA public CASCADE; CREATE SCHEMA public;")
	require.NoError(t, err)
	_, err = conn.ExecContext(ctx, output)
	require.NoError(t, err)

	restoredSeqs := readSeqs()
	require.Equal(t, originalSeqs, restoredSeqs)
}
