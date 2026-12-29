package postgres

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMoves(t *testing.T) {
	got, err := Moves(`
--pgschema :moved table Old -> "New Name"
-- pgschema:moved column public."a.b"."old""column"->"My col"
-- pgschema:moved materialized view a -> b
/* /* nested */
-- pgschema:moved table hidden -> other
*/
SELECT '
-- pgschema:moved table literal -> other
';
CREATE FUNCTION f() RETURNS void LANGUAGE plpgsql AS $body$
BEGIN
-- pgschema:moved table function_body -> other
END $body$;
SELECT "some
-- pgschema:moved table identifier -> other
name";
`)
	require.NoError(t, err)
	require.Equal(t, []Move{
		{"table", []string{"old"}, []string{"New Name"}},
		{"column", []string{"public", "a.b", "old\"column"}, []string{"My col"}},
		{"materialized_view", []string{"a"}, []string{"b"}},
	}, got)
}
func TestInvalidMoves(t *testing.T) {
	for _, s := range []string{"", " table a", " table a ->", " column x.a => b", " table a -> b; DROP TABLE users", "table a -> b", " table a -> \"\"", " table a -> " + strings.Repeat("x", 64)} {
		_, err := Moves("-- pgschema:moved" + s)
		require.ErrorContains(t, err, "invalid pgschema:moved")
	}
}
