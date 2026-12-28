package cmd

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestNonPublicSchemaOperations verifies that plan and apply change the schema
// they are given and no other.
func TestNonPublicSchemaOperations(t *testing.T) {
	db := newTargetDB(t)
	for _, tt := range []struct {
		name, setup, schema, desired, table string
		added                               string
		want                                []string // the table's columns after apply
		otherSchema                         string
		otherWant                           []string // the same table's columns there
	}{
		{
			name: "tenant_schema",
			setup: `
				CREATE SCHEMA tenant;
				CREATE TABLE tenant.users (id SERIAL PRIMARY KEY, name VARCHAR(255) NOT NULL);`,
			schema: "tenant",
			desired: `
				CREATE TABLE IF NOT EXISTS users (
					id SERIAL PRIMARY KEY,
					name VARCHAR(255) NOT NULL,
					email VARCHAR(255) UNIQUE
				);`,
			table: "users", added: "email", want: []string{"id", "name", "email"},
			otherSchema: "public", otherWant: []string{},
		},
		{
			name: "two_schemas_with_the_same_table",
			setup: `
				CREATE SCHEMA app_a;
				CREATE SCHEMA app_b;
				CREATE TABLE app_a.products (id SERIAL PRIMARY KEY, name VARCHAR(255) NOT NULL);
				CREATE TABLE app_b.products (id SERIAL PRIMARY KEY, name VARCHAR(255) NOT NULL);`,
			schema: "app_a",
			desired: `
				CREATE TABLE IF NOT EXISTS products (
					id SERIAL PRIMARY KEY,
					name VARCHAR(255) NOT NULL,
					price DECIMAL(10, 2)
				);`,
			table: "products", added: "price", want: []string{"id", "name", "price"},
			otherSchema: "app_b", otherWant: []string{"id", "name"},
		},
		{
			name: "mixed_case_schema",
			setup: `
				CREATE SCHEMA "MyApp";
				CREATE TABLE "MyApp".orders (id SERIAL PRIMARY KEY, customer_name VARCHAR(255) NOT NULL);`,
			schema: "MyApp",
			desired: `
				CREATE TABLE IF NOT EXISTS orders (
					id SERIAL PRIMARY KEY,
					customer_name VARCHAR(255) NOT NULL,
					status VARCHAR(50) DEFAULT 'pending'
				);`,
			table: "orders", added: "status", want: []string{"id", "customer_name", "status"},
			otherSchema: "myapp", otherWant: []string{},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db.Exec(t, tt.setup)
			writeFile(t, "schema.sql", tt.desired)
			p := db.plan(t, tt.schema)
			require.Contains(t, sqlOf(p), "ADD COLUMN "+tt.added+" ")
			db.apply(t, tt.schema, p)
			require.Equal(t, tt.want, db.Columns(t, tt.schema, tt.table))
			require.Equal(t, tt.otherWant, db.Columns(t, tt.otherSchema, tt.table))
		})
	}
}
