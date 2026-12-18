package binding

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/AndersonMonteiro/cursus/internal/config"
)

const applicationRole = "cursus_app"

// Every table of the two schemas is insert-only for the application role
// (ADR-0005, ADR-0006). The test reads the catalog, so a table that a later
// migration adds is held to the same rule without being named here.
func TestTheApplicationRoleHoldsSelectAndInsertAndNothingElse(t *testing.T) {
	migrate := pool(t, config.EnvMigrateDatabaseURL)
	ctx := context.Background()

	rows, err := migrate.Query(ctx, `
		SELECT n.nspname || '.' || c.relname,
		       ARRAY(SELECT p FROM unnest(ARRAY['SELECT','INSERT','UPDATE','DELETE','TRUNCATE','REFERENCES','TRIGGER','MAINTAIN']) p
		              WHERE has_table_privilege($1, c.oid, p)),
		       ARRAY(SELECT p FROM unnest(ARRAY['UPDATE','REFERENCES']) p
		              WHERE has_any_column_privilege($1, c.oid, p)),
		       pg_get_userbyid(c.relowner)
		  FROM pg_class c
		  JOIN pg_namespace n ON n.oid = c.relnamespace
		 WHERE n.nspname IN ('control', 'audit') AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
		 ORDER BY 1`, applicationRole)
	if err != nil {
		t.Fatal(err)
	}
	type table struct {
		name    string
		held    []string
		columns []string
		owner   string
	}
	tables, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (table, error) {
		var tb table
		err := row.Scan(&tb.name, &tb.held, &tb.columns, &tb.owner)
		return tb, err
	})
	if err != nil {
		t.Fatal(err)
	}

	names := make([]string, len(tables))
	for i, tb := range tables {
		names[i] = tb.name
		if !slices.Equal(tb.held, []string{"SELECT", "INSERT"}) {
			t.Errorf("%s: %s holds %s, want SELECT and INSERT alone", tb.name, applicationRole, strings.Join(tb.held, ", "))
		}
		if len(tb.columns) > 0 {
			t.Errorf("%s: %s holds %s on a column", tb.name, applicationRole, strings.Join(tb.columns, ", "))
		}
		if tb.owner == applicationRole {
			t.Errorf("%s is owned by %s", tb.name, applicationRole)
		}
	}
	for _, want := range []string{"audit.entries", "control.agents", "control.bindings", "control.versions"} {
		if !slices.Contains(names, want) {
			t.Errorf("the catalog lists %v, which lacks %s: the test read the wrong database", names, want)
		}
	}

	for _, schema := range []string{"control", "audit"} {
		var create bool
		if err := migrate.QueryRow(ctx, `SELECT has_schema_privilege($1, $2, 'CREATE')`, applicationRole, schema).Scan(&create); err != nil {
			t.Fatal(err)
		}
		if create {
			t.Errorf("%s may create in the schema %s", applicationRole, schema)
		}
	}
}
