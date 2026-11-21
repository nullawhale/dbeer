//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	sc "dbeer/helper/internal/schemacompare"
)

func schemaFixture(t *testing.T, statements ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "selected database.duckdb")
	db, err := sql.Open("duckdb", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range statements {
		if _, err := db.ExecContext(t.Context(), statement); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func readNativeSchema(t *testing.T, path string, schemas ...string) sc.Capture {
	t.Helper()
	owner := open(t, path)
	limits := sc.DefaultLimits()
	sink := sc.NewCollector(t.Context(), limits)
	if err := owner.ReadSchema(t.Context(), sc.CaptureSpec{Schemas: schemas, Limits: limits}, sink); err != nil {
		t.Fatal(err)
	}
	return sink.Capture
}

func compareNativeSchema(t *testing.T, source, target sc.Capture) sc.Summary {
	t.Helper()
	mappings := sc.Mappings{Schemas: []sc.NamePair{{Source: "selected", Target: "selected"}}, Tables: []sc.TablePair{}, Types: []sc.ObjectPair{}}
	result, err := sc.Build(t.Context(), t.TempDir(), source, target, mappings)
	if err != nil {
		t.Fatal(err)
	}
	defer result.Close()
	return result.Report.Summary
}

func TestDuckDBNativeSchemaOrdinalsAndOrdinaryComparison(t *testing.T) {
	const common = `CREATE SCHEMA selected`
	const table = `CREATE TABLE selected.measurements(First BIGINT, Second BIGINT, amount DECIMAL(18,2), live BOOLEAN NOT NULL, PRIMARY KEY(second,first), UNIQUE(amount))`
	const comment = `COMMENT ON COLUMN selected.measurements.amount IS ''`
	left := readNativeSchema(t, schemaFixture(t, common, table, comment,
		`CREATE VIEW selected.shadow AS SELECT * FROM selected.measurements`), "selected", "missing")
	right := readNativeSchema(t, schemaFixture(t, common, table, comment), "selected", "missing")
	if left.Context.Engine != "duckdb" || left.Context.Consistency != "repeatableRead" || len(left.Tables) != 1 ||
		len(left.Inventories) != 2 || left.Inventories[1].Existence != "missing" || len(left.Issues) != 0 {
		t.Fatalf("ordinary capture = %#v", left)
	}
	facts := left.Tables[0]
	if len(facts.Columns.Items) != 4 || facts.Columns.Items[2].Comment.Value == nil || *facts.Columns.Items[2].Comment.Value != "" ||
		len(facts.Constraints.Items) != 2 || len(facts.Indexes.Items) != 0 {
		t.Fatalf("ordinary table metadata = %#v", facts)
	}
	pk := facts.Constraints.Items[0]
	if want := []sc.Ref{facts.Columns.Items[1].Ref, facts.Columns.Items[0].Ref}; !reflect.DeepEqual(pk.Columns.Items, want) {
		t.Fatalf("exact PK ordinals = %#v", pk.Columns.Items)
	}
	if summary := compareNativeSchema(t, left, right); !summary.Complete || !summary.FullEquality || summary.DifferenceCount != 0 {
		t.Fatalf("equal native fixtures = %#v", summary)
	}
	changed := readNativeSchema(t, schemaFixture(t, common,
		`CREATE TABLE selected.measurements(First BIGINT, Second BIGINT, amount DECIMAL(20,3), live BOOLEAN, PRIMARY KEY(first,second), UNIQUE(amount))`), "selected")
	if summary := compareNativeSchema(t, left, changed); !summary.Complete || summary.FullEquality || summary.ChangedObjects == 0 {
		t.Fatalf("different native fixtures = %#v", summary)
	}
}

func TestDuckDBNativeSchemaPartialForFlattenedAliasesAndNativeDefinitions(t *testing.T) {
	const schema = `CREATE SCHEMA selected`
	left := readNativeSchema(t, schemaFixture(t, schema,
		`CREATE TYPE main.aliased AS DECIMAL(18,2)`,
		`CREATE TABLE selected.measurements(amount main.aliased)`,
		`CREATE TABLE selected.rich(id BIGINT PRIMARY KEY, label VARCHAR COLLATE NOCASE, derived AS(id+1))`,
		`CREATE INDEX rich_idx ON selected.rich((id+1))`), "selected", "main")
	if len(left.Tables) != 2 || len(left.Issues) != 2 || left.Issues[0].Code != "duckdbNamedTypeScope" ||
		left.Inventories[1].Types.Complete || left.Tables[1].Indexes.Complete || left.Tables[1].Dependencies.Complete ||
		left.Tables[1].Columns.Items[1].Collation.State != "unsupported" {
		t.Fatalf("unsupported native metadata became complete: %#v", left)
	}
	if summary := compareNativeSchema(t, left, left); summary.Complete || summary.FullEquality {
		t.Fatalf("comparison claimed equality for flattened alias and hidden collation: %#v", summary)
	}
}

func TestDuckDBNativeSchemaRejectsReplacedFileAndCancellation(t *testing.T) {
	path := schemaFixture(t, `CREATE TABLE t(id BIGINT)`)
	replacement := schemaFixture(t, `CREATE TABLE new_table(id BIGINT)`)
	owner := open(t, path)
	limits := sc.DefaultLimits()
	spec := sc.CaptureSpec{Schemas: []string{"main"}, Limits: limits}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := owner.ReadSchema(ctx, spec, sc.NewCollector(ctx, limits)); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled capture returned %v", err)
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	if err := owner.ReadSchema(t.Context(), spec, sc.NewCollector(t.Context(), limits)); !errors.Is(err, sc.ErrInvalid) {
		t.Fatalf("replaced file capture returned %v", err)
	}
}
