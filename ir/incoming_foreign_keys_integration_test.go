package ir_test

import (
	"testing"

	"github.com/pgplex/pgschema/ir"
	"github.com/pgplex/pgschema/testutil"
	"github.com/stretchr/testify/require"
)

// Read across schemas, preserve the order of a composite key and return a
// partitioned table's constraint once, regardless of how many partitions it has.
func TestIncomingForeignKeys(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	var pg testutil.SharedPostgres
	t.Cleanup(pg.Stop)
	conn, _, _, _, _, _ := pg.CreateDatabase(t)
	_, err := conn.ExecContext(t.Context(), `
CREATE SCHEMA "My Schema";
CREATE SCHEMA other;
SET search_path = "My Schema";
CREATE TABLE country (id integer PRIMARY KEY, code text UNIQUE, UNIQUE (code, id));
CREATE TABLE color (id integer PRIMARY KEY);
CREATE TABLE unlisted (id integer PRIMARY KEY);
CREATE TABLE visit (id integer, country_id integer CONSTRAINT visit_country REFERENCES country ON DELETE CASCADE) PARTITION BY RANGE (id);
CREATE TABLE visit_1 PARTITION OF visit FOR VALUES FROM (0) TO (10);
CREATE TABLE visit_2 PARTITION OF visit FOR VALUES FROM (10) TO (20);
CREATE TABLE city (
    id integer PRIMARY KEY,
    country_code text,
    country_id integer,
    CONSTRAINT city_country FOREIGN KEY (country_code, country_id) REFERENCES country (code, id) ON UPDATE SET DEFAULT ON DELETE RESTRICT,
    CONSTRAINT city_no_action FOREIGN KEY (country_id) REFERENCES country (id),
    CONSTRAINT city_restrict FOREIGN KEY (country_id) REFERENCES country (id) ON UPDATE RESTRICT ON DELETE RESTRICT,
    CONSTRAINT city_unlisted FOREIGN KEY (id) REFERENCES unlisted ON DELETE CASCADE
);
CREATE TABLE ignored (country_code text CONSTRAINT ignored_country REFERENCES country (code) ON DELETE SET NULL ON UPDATE CASCADE);
CREATE TABLE other.users (color_id integer CONSTRAINT users_color REFERENCES color ON DELETE SET DEFAULT);
CREATE TABLE other.country (id integer PRIMARY KEY);
CREATE TABLE other.visit (country_id integer REFERENCES other.country ON DELETE CASCADE);
`)
	require.NoError(t, err)

	keys, err := ir.IncomingForeignKeys(t.Context(), conn, "My Schema", []string{"country", "color"})
	require.NoError(t, err)
	require.Equal(t, []*ir.IncomingForeignKey{
		{Name: "users_color", Schema: "other", Table: "users", ReferencedTable: "color", ReferencedColumns: []string{"id"}, DeleteRule: "SET DEFAULT", UpdateRule: "NO ACTION"},
		{Name: "city_country", Schema: "My Schema", Table: "city", ReferencedTable: "country", ReferencedColumns: []string{"code", "id"}, DeleteRule: "RESTRICT", UpdateRule: "SET DEFAULT"},
		{Name: "ignored_country", Schema: "My Schema", Table: "ignored", ReferencedTable: "country", ReferencedColumns: []string{"code"}, DeleteRule: "SET NULL", UpdateRule: "CASCADE"},
		{Name: "visit_country", Schema: "My Schema", Table: "visit", ReferencedTable: "country", ReferencedColumns: []string{"id"}, DeleteRule: "CASCADE", UpdateRule: "NO ACTION"},
	}, keys)
}

// A delete on a partition fires the action declared against its parent.
// Return the declared key once, even when the referencing side is partitioned.
func TestIncomingForeignKeys_ReferencedPartition(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	var pg testutil.SharedPostgres
	t.Cleanup(pg.Stop)
	conn, _, _, _, _, _ := pg.CreateDatabase(t)
	_, err := conn.ExecContext(t.Context(), `
CREATE TABLE customers (id integer PRIMARY KEY) PARTITION BY RANGE (id);
CREATE TABLE customers_eu PARTITION OF customers FOR VALUES FROM (1) TO (10) PARTITION BY LIST (id);
CREATE TABLE customers_fr PARTITION OF customers_eu FOR VALUES IN (1);
CREATE TABLE orders (
    customer_id integer CONSTRAINT orders_customer REFERENCES customers ON DELETE CASCADE
) PARTITION BY RANGE (customer_id);
CREATE TABLE orders_eu PARTITION OF orders FOR VALUES FROM (1) TO (10);
INSERT INTO customers VALUES (1);
INSERT INTO orders VALUES (1);
`)
	require.NoError(t, err)

	_, err = conn.ExecContext(t.Context(), "DELETE FROM customers_fr WHERE id = 1")
	require.NoError(t, err)
	var remaining int
	require.NoError(t, conn.QueryRowContext(t.Context(), "SELECT count(*) FROM orders").Scan(&remaining))
	require.Zero(t, remaining)

	for _, table := range []string{"customers", "customers_eu", "customers_fr"} {
		keys, err := ir.IncomingForeignKeys(t.Context(), conn, "public", []string{table})
		require.NoError(t, err)
		require.Equal(t, []*ir.IncomingForeignKey{
			{Name: "orders_customer", Schema: "public", Table: "orders", ReferencedTable: table, ReferencedColumns: []string{"id"}, DeleteRule: "CASCADE", UpdateRule: "NO ACTION"},
		}, keys, table)
	}
}
