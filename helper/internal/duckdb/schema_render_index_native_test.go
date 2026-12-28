//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dbeer/helper/internal/schemabundle"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/schemaimport"
)

func TestDuckDBSchemaBundleRestoresOrderedARTIndexes(t *testing.T) {
	const schema = `CREATE SCHEMA selected`
	const table = `CREATE TABLE selected."Table""Name" (First BIGINT PRIMARY KEY, "Second,order" BIGINT, "Pay""load" BLOB, "x'y" VARCHAR)`
	const byValue = `CREATE UNIQUE INDEX "By""Value" ON selected."Table""Name" USING ART ("Second,order", first)`
	const byBinary = `CREATE INDEX by_binary ON selected."Table""Name" ("Pay""load")`
	const byQuote = `CREATE INDEX by_quote ON selected."Table""Name" ("x'y")`
	const comment = `COMMENT ON INDEX selected."By""Value" IS 'ordered ''entries'''`
	path := schemaFixture(t, schema, table, byQuote, byValue, comment, byBinary,
		`CREATE TABLE main."Table""Name" (First BIGINT)`,
		`CREATE INDEX "By""Value" ON main."Table""Name" ((First+1))`)
	before := snapshotBytes(t, path)
	source := readNativeSchema(t, path, "selected")
	if len(source.Tables) != 1 || !source.Tables[0].Indexes.Complete || len(source.Tables[0].Indexes.Items) != 3 {
		t.Fatal("the selected native ART index inventory was incomplete")
	}
	directory := t.TempDir()
	bundle, err := schemabundle.Build(t.Context(), directory, source, []string{"selected"}, RenderSchemaDefinition)
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Close()
	if !bundle.Manifest.Complete || bundle.Summary.Included != 2 {
		t.Fatal("the bundle did not include both the schema and the indexed table")
	}
	var definition string
	for _, object := range bundle.Manifest.Objects {
		if object.Ref.Kind == "table" {
			data, err := os.ReadFile(filepath.Join(directory, object.File.Path))
			if err != nil {
				t.Fatal(err)
			}
			definition = string(data)
		}
	}
	for _, expected := range []string{
		`CREATE UNIQUE INDEX "By""Value" ON "selected"."Table""Name" ("Second,order", "First");`,
		`COMMENT ON INDEX "selected"."By""Value" IS 'ordered ''entries''';`,
		`CREATE INDEX "by_binary" ON "selected"."Table""Name" ("Pay""load");`,
		`CREATE INDEX "by_quote" ON "selected"."Table""Name" ("x'y");`,
	} {
		if !strings.Contains(definition, expected) {
			t.Fatal("the exported definition lost its ordered columns, uniqueness, quoting or exact comment")
		}
	}
	imported, err := schemaimport.Read(t.Context(), schemabundle.Source{Path: directory}, t.TempDir(), RenderSchemaDefinition)
	if err != nil || !imported.Summary.Complete {
		t.Fatal("trusted import did not preserve the native indexes", err)
	}
	restored := readNativeSchema(t, schemaFixture(t, schema, definition), "selected")
	if summary := compareNativeSchema(t, imported.Capture, restored); !summary.FullEquality || !summary.Complete || summary.DifferenceCount != 0 {
		t.Fatal("replaying the bundle changed the native schema")
	}
	repeated, err := schemabundle.Build(t.Context(), t.TempDir(), restored, []string{"selected"}, RenderSchemaDefinition)
	if err != nil {
		t.Fatal(err)
	}
	defer repeated.Close()
	if repeated.Summary.Manifest.SHA256 != bundle.Summary.Manifest.SHA256 {
		t.Fatal("the native index order or recreated names made Git export unstable")
	}
	for _, change := range []struct{ from, to string }{
		{`("Second,order", "First")`, `("First", "Second,order")`},
		{`CREATE UNIQUE INDEX`, `CREATE INDEX`},
		{`ordered ''entries''`, `changed`},
		{`"by_binary"`, `"renamed"`},
	} {
		changed := readNativeSchema(t, schemaFixture(t, schema, strings.Replace(definition, change.from, change.to, 1)), "selected")
		if summary := compareNativeSchema(t, imported.Capture, changed); !summary.Complete || summary.FullEquality || summary.DifferenceCount == 0 {
			t.Fatal("a changed native index compared as equal to its retained bundle")
		}
	}
	if !bytes.Equal(before, snapshotBytes(t, path)) {
		t.Fatal("read-only capture or comparison changed the source file")
	}
}

func TestDuckDBSchemaBundleKeepsUnmodeledARTDefinitionsPartial(t *testing.T) {
	source := readNativeSchema(t, schemaFixture(t,
		`CREATE TABLE main.a(id BIGINT, amount DECIMAL(18,2))`,
		`CREATE INDEX supported ON main.a(id)`,
		`CREATE INDEX derived ON main.a((id+1))`,
		`CREATE TABLE main.b(id BIGINT)`,
		`CREATE INDEX custom ON main.b(id) WITH (deferrable)`), "main")
	if len(source.Tables) != 2 || len(source.Tables[0].Indexes.Items) != 1 ||
		source.Tables[0].Indexes.Complete || source.Tables[1].Indexes.Complete {
		t.Fatal("an expression or a native index option became an ordinary column index")
	}
	directory := t.TempDir()
	bundle, err := schemabundle.Build(t.Context(), directory, source, []string{"main"}, RenderSchemaDefinition)
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Close()
	if bundle.Manifest.Complete {
		t.Fatal("an unmodeled native index became complete")
	}
	for _, object := range bundle.Manifest.Objects {
		if object.Ref.Kind != "table" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(directory, object.File.Path))
		if err != nil || object.State == "included" || !bytes.HasPrefix(data, []byte("-- ")) || bytes.Contains(data, []byte("CREATE")) {
			t.Fatal("an unmodeled native index produced executable table DDL", err)
		}
	}
}

func TestDuckDBSchemaARTRejectsContradictoryOrPartialMetadata(t *testing.T) {
	source := readNativeSchema(t, schemaFixture(t, `CREATE TABLE main.t(id BIGINT)`, `CREATE INDEX idx ON main.t(id)`), "main")
	table := source.Tables[0]
	if !table.Indexes.Complete || len(table.Indexes.Items) != 1 {
		t.Fatal("eligible main-schema index was omitted")
	}
	original := table.Indexes.Items[0]
	for _, corrupt := range []func(*sc.Index){
		func(x *sc.Index) { x.Method = sc.Known("unexpected") },
		func(x *sc.Index) { x.Ref.Table = "unrelated" },
		func(x *sc.Index) { x.Unique = sc.Unknown[bool]("missing") },
		func(x *sc.Index) { x.Keys.Complete = false },
		func(x *sc.Index) { x.Keys.Items[0].Descending = sc.Known(true) },
		func(x *sc.Index) { x.Keys.Items[0].Column = sc.Absent[sc.Ref]() },
		func(x *sc.Index) { x.Keys.Items[0].Expression = sc.Known(sc.Expression{}) },
		func(x *sc.Index) { x.Options = sc.Complete([]sc.Option{{Name: "unknown", Value: "value"}}) },
	} {
		modified := original
		modified.Keys = sc.Complete([]sc.IndexKey{original.Keys.Items[0]})
		corrupt(&modified)
		source.Tables[0].Indexes = sc.Complete([]sc.Index{modified})
		if ddl, err := RenderSchemaDefinition(t.Context(), source, table.Ref); err != nil || !ddl.Limited || strings.Contains(ddl.SQL, "CREATE") {
			t.Fatal("a forged or incomplete index definition became executable", err)
		}
	}
	source.Tables[0].Indexes = sc.Complete([]sc.Index{original})
	source.Tables[0].Columns.Items[0].Type.Value.Ref.Name = "INTERVAL"
	if ddl, err := RenderSchemaDefinition(t.Context(), source, table.Ref); err != nil || !ddl.Limited || strings.Contains(ddl.SQL, "CREATE") {
		t.Fatal("an unsupported INTERVAL index became executable", err)
	}
}

func TestDuckDBSchemaARTRequiresAnExactNativeColumnList(t *testing.T) {
	table := sc.Ref{Kind: "table", Schema: "chosen", Name: "t"}
	columns := map[string]sc.Ref{}
	for _, name := range []string{"First", "id", "123", `x,y"z`} {
		columns[foldCatalogIdentifier(name)] = sc.Ref{Kind: "column", Schema: table.Schema, Table: table.Name, Name: name}
	}
	parse := func(sql string) []sc.Ref {
		return schemaARTColumns(table, "idx", false, sql, columns)
	}
	keys := parse(`CREATE INDEX idx ON chosen.t("x,y""z", first, "123");`)
	if len(keys) != 3 || keys[0] != columns[`x,y"z`] || keys[1] != columns["first"] || keys[2] != columns["123"] {
		t.Fatal("quoted names or ASCII-only catalog resolution lost a key or changed its ordinal")
	}
	for i, sql := range []string{
		`CREATE INDEX idx ON t(id);`,
		`CREATE INDEX idx ON other.t(id);`,
		`CREATE INDEX idx ON chosen.unrelated(id);`,
		`CREATE INDEX other ON chosen.t(id);`,
		`CREATE UNIQUE INDEX idx ON chosen.t(id);`,
		`CREATE INDEX idx ON chosen.t(unknown);`,
		`CREATE INDEX idx ON chosen.t(ID, id);`,
		`CREATE INDEX idx ON chosen.t(("id"));`,
		`CREATE INDEX idx ON chosen.t(123);`,
		`CREATE INDEX idx ON chosen.t("id);`,
		`CREATE INDEX idx ON chosen.t(id) WHERE true;`,
		`CREATE INDEX idx ON chosen.t(id); SELECT 1;`,
	} {
		if parse(sql) != nil {
			t.Fatalf("unsupported native statement %d became a reproducible index", i)
		}
	}
}
