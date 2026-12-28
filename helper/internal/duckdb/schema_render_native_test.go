//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"dbeer/helper/internal/schemabundle"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/schemaimport"
)

func TestDuckDBSchemaBundleRestoresOrderedForeignKeys(t *testing.T) {
	const schema = `CREATE SCHEMA selected`
	const parent = `CREATE TABLE selected."Parent""Target" (First BIGINT, Second BIGINT, PRIMARY KEY(Second, First))`
	const child = `CREATE TABLE selected."Child" ("From,First" BIGINT, FromSecond BIGINT, FOREIGN KEY(FromSecond, "From,First") REFERENCES selected."parent""target"(second,first))`
	const self = `CREATE TABLE selected.SelfRef (ID BIGINT PRIMARY KEY, ParentID BIGINT REFERENCES selected.SelfRef(ID))`
	leftFile := schemaFixture(t, schema, `CREATE SCHEMA other`,
		`CREATE TABLE other."Parent""Target" (Different VARCHAR)`, parent, child, self)
	before := snapshotBytes(t, leftFile)
	left := readNativeSchema(t, leftFile, "selected")
	directory := t.TempDir()
	bundle, err := schemabundle.Build(t.Context(), directory, left, []string{"selected"}, RenderSchemaDefinition)
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Close()
	if !bundle.Manifest.Complete || bundle.Summary.Included != 4 {
		t.Fatalf("foreign-key tables were not exported: %+v; issues=%+v", bundle.Manifest.Objects, bundle.Manifest.Issues)
	}
	definitions := map[string]string{}
	parentRef := sc.Ref{Kind: "table", Schema: "selected", Name: `Parent"Target`}
	for _, object := range bundle.Manifest.Objects {
		data, err := os.ReadFile(filepath.Join(directory, object.File.Path))
		if err != nil {
			t.Fatal(err)
		}
		definitions[object.Ref.Name] = string(data)
		if object.Ref.Name == "Child" && !slices.Contains(object.Dependencies, schemabundle.Dependency{Ref: parentRef, State: "included"}) {
			t.Fatal("the child definition lost its manifest dependency on the exact selected parent")
		}
	}
	if !strings.Contains(definitions["Child"], `FOREIGN KEY ("FromSecond", "From,First") REFERENCES "selected"."Parent""Target" ("Second", "First")`) ||
		!strings.Contains(definitions["SelfRef"], `FOREIGN KEY ("ParentID") REFERENCES "selected"."SelfRef" ("ID")`) {
		t.Fatal("the bundle lost exact composite order, quoting or the self-reference")
	}
	rightFile := schemaFixture(t, definitions["selected"], definitions[parentRef.Name], definitions["Child"], definitions["SelfRef"])
	right := readNativeSchema(t, rightFile, "selected")
	imported, err := schemaimport.Read(t.Context(), schemabundle.Source{Path: directory}, t.TempDir(), RenderSchemaDefinition)
	if err != nil || !imported.Summary.Complete {
		t.Fatal("verified import did not retain the foreign-key evidence", err)
	}
	if summary := compareNativeSchema(t, imported.Capture, right); !summary.Complete || !summary.FullEquality || summary.DifferenceCount != 0 {
		t.Fatalf("the reconstructed native FK schema did not match imported facts: %#v", summary)
	}
	changed := readNativeSchema(t, schemaFixture(t, schema, parent, self,
		strings.Replace(child, `KEY(FromSecond, "From,First")`, `KEY("From,First", FromSecond)`, 1)), "selected")
	if summary := compareNativeSchema(t, imported.Capture, changed); !summary.Complete || summary.FullEquality || summary.DifferenceCount == 0 {
		t.Fatalf("a changed foreign-key mapping compared as equal: %#v", summary)
	}
	if !bytes.Equal(snapshotBytes(t, leftFile), before) {
		t.Fatal("bundle capture or comparison wrote to the source DuckDB file")
	}
}

func TestDuckDBSchemaBundleKeepsAmbiguousForeignKeysAndOmittedParentsPartial(t *testing.T) {
	const schema = `CREATE SCHEMA selected`
	const parent = `CREATE TABLE selected.parent (id BIGINT PRIMARY KEY)`
	const child = `CREATE TABLE selected.child (parent_id BIGINT REFERENCES parent(id))`
	const duplicate = `CREATE TABLE selected.duplicate_fk (parent_id BIGINT, FOREIGN KEY(parent_id) REFERENCES parent(id), FOREIGN KEY(parent_id) REFERENCES parent(id))`
	left := readNativeSchema(t, schemaFixture(t, schema, parent, child, duplicate,
		`CREATE INDEX excluded_parent_index ON selected.parent ((id+1))`), "selected")
	directory := t.TempDir()
	bundle, err := schemabundle.Build(t.Context(), directory, left, []string{"selected"}, RenderSchemaDefinition)
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Close()
	if bundle.Manifest.Complete || bundle.Summary.Included != 0 || bundle.Summary.Incomplete != 4 {
		t.Fatalf("unproved parent or duplicate native names unexpectedly became executable: %+v", bundle.Manifest.Objects)
	}
	for _, object := range bundle.Manifest.Objects {
		if object.Ref.Kind != "table" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(directory, object.File.Path))
		if err != nil || !strings.HasPrefix(string(data), "-- ") || strings.Contains(string(data), "CREATE TABLE") {
			t.Fatal("an incomplete table definition contained executable SQL", err)
		}
		if object.Ref.Name == "child" && !slices.Contains(object.ReasonCodes, "dependencyNotIncluded") {
			t.Fatal("the child did not retain the omitted FK parent reason")
		}
	}
}

func TestDuckDBSchemaBundleRestoresExactSupportedNativeDefinitions(t *testing.T) {
	const schema = `CREATE SCHEMA selected`
	const structure = `CREATE TABLE selected."meas""urements"(First BIGINT, Second BIGINT, amount DECIMAL(18,2), live BOOLEAN NOT NULL,
		"COLLATE" VARCHAR NOT NULL, "payload,x" BLOB, PRIMARY KEY(second,first), UNIQUE(amount), UNIQUE("COLLATE"))`
	const note = `COMMENT ON COLUMN selected."meas""urements"."payload,x" IS 'binary ''payload'''`
	leftFile := schemaFixture(t, schema, structure, note,
		`INSERT INTO selected."meas""urements" VALUES (5,7,12.34,true,'a',system.main.from_hex('00ff'))`)
	leftBefore := snapshotBytes(t, leftFile)
	left := readNativeSchema(t, leftFile, "selected")
	directory := t.TempDir()
	bundle, err := schemabundle.Build(t.Context(), directory, left, []string{"selected"}, RenderSchemaDefinition)
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Close()
	if !bundle.Manifest.Complete || bundle.Summary.Included != 2 {
		t.Fatalf("the supported schema and table were not exported as included definitions: %+v; issues=%+v", bundle.Manifest.Objects, bundle.Manifest.Issues)
	}
	byKind := map[string]string{}
	files := map[string]string{}
	for _, object := range bundle.Manifest.Objects {
		data, err := os.ReadFile(filepath.Join(directory, object.File.Path))
		if err != nil || object.State != "included" || len(data) == 0 {
			t.Fatal("the bundle is missing a recorded definition")
		}
		byKind[object.Ref.Kind] = string(data)
		files[object.Ref.Kind] = filepath.Join(directory, object.File.Path)
	}
	if !strings.Contains(byKind["table"], `PRIMARY KEY ("Second", "First")`) ||
		!strings.Contains(byKind["table"], `"COLLATE" VARCHAR NOT NULL`) ||
		!strings.Contains(byKind["table"], `"payload,x" BLOB`) ||
		!strings.Contains(byKind["table"], `IS 'binary ''payload'''`) {
		t.Fatal("native key order, plain scalar definitions, or the quoted comment was lost")
	}
	rightFile := schemaFixture(t, byKind["schema"], byKind["table"])
	rightBefore := snapshotBytes(t, rightFile)
	right := readNativeSchema(t, rightFile, "selected")
	if summary := compareNativeSchema(t, left, right); !summary.Complete || !summary.FullEquality || summary.DifferenceCount != 0 {
		t.Fatalf("the generated DDL did not reproduce the native schema: %#v", summary)
	}
	second, err := schemabundle.Build(t.Context(), t.TempDir(), right, []string{"selected"}, RenderSchemaDefinition)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if bundle.Summary.Manifest.SHA256 != second.Summary.Manifest.SHA256 {
		t.Fatal("identical native schema roots produced different Git manifests")
	}
	imported, err := schemaimport.Read(t.Context(), schemabundle.Source{Path: directory}, t.TempDir(), RenderSchemaDefinition)
	if err != nil || imported.Summary.Source.Engine != "duckdb" || imported.Summary.ModifiedSQL != 0 || !imported.Summary.Complete {
		t.Fatalf("the exported typed DuckDB bundle could not be verified: %v", err)
	}
	if summary := compareNativeSchema(t, imported.Capture, right); !summary.Complete || !summary.FullEquality || summary.DifferenceCount != 0 {
		t.Fatalf("the trusted imported bundle did not compare equal to an independent live file: %#v", summary)
	}
	changed := readNativeSchema(t, schemaFixture(t, byKind["schema"],
		strings.Replace(byKind["table"], `"payload,x" BLOB`, `"payload,x" VARCHAR`, 1)), "selected")
	if summary := compareNativeSchema(t, imported.Capture, changed); !summary.Complete || summary.FullEquality || summary.DifferenceCount == 0 {
		t.Fatalf("a live scalar type change did not differ from the bundled evidence: %#v", summary)
	}
	if !bytes.Equal(snapshotBytes(t, leftFile), leftBefore) || !bytes.Equal(snapshotBytes(t, rightFile), rightBefore) {
		t.Fatal("read-only bundle capture or comparison changed a selected live file")
	}
	if _, err := schemaimport.Read(t.Context(), schemabundle.Source{Path: directory, AllowSQLChanges: true}, t.TempDir(), RenderSchemaDefinition); !errors.Is(err, schemaimport.ErrUnsupported) {
		t.Fatal("the DuckDB bundle admitted the edited SQL grammar lane")
	}
	unresolved := left.Tables[0].Columns.Items[4]
	unresolved.Collation = sc.Unknown[sc.Ref]("duckdbCollationScope")
	if validCapturedColumn(unresolved) {
		t.Fatal("an imported VARCHAR with unresolved collation became executable DDL")
	}
	if err := os.WriteFile(files["table"], []byte(byKind["table"]+"-- modified\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := schemaimport.Read(t.Context(), schemabundle.Source{Path: directory}, t.TempDir(), RenderSchemaDefinition); err == nil {
		t.Fatal("a modified scalar definition bypassed trusted import")
	}
}

func TestDuckDBSchemaBundleFlagsUnmodeledTablesWithoutExecutableDDL(t *testing.T) {
	path := schemaFixture(t,
		`CREATE TABLE mixed(id BIGINT, note VARCHAR COLLATE NOCASE)`,
		`CREATE TABLE native_ctas AS SELECT 'a' COLLATE NOCASE AS note, NULL::BLOB AS payload`,
		`CREATE TABLE plain("COLLATE" VARCHAR, payload BLOB)`)
	left := readNativeSchema(t, path, "main")
	directory := t.TempDir()
	bundle, err := schemabundle.Build(t.Context(), directory, left, []string{"main"}, RenderSchemaDefinition)
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Close()
	if bundle.Manifest.Complete {
		t.Fatal("the manifest represented unmodeled text collation as complete")
	}
	tables := 0
	for _, object := range bundle.Manifest.Objects {
		if object.Ref.Kind != "table" {
			continue
		}
		tables++
		data, err := os.ReadFile(filepath.Join(directory, object.File.Path))
		if object.Ref.Name == "plain" {
			if err != nil || object.State != "included" || !strings.Contains(string(data), `"COLLATE" VARCHAR`) {
				t.Fatal("quoted identifier was mistaken for a column collation")
			}
		} else if err != nil || object.State == "included" || !strings.HasPrefix(string(data), "-- ") || strings.Contains(string(data), "CREATE TABLE") {
			t.Fatal("declared or CTAS-inherited native collation produced executable table DDL")
		}
	}
	if tables != 3 {
		t.Fatal("the manifest lost table coverage")
	}
}

func TestDuckDBSchemaBundleDoesNotFlattenNamedScalarTypes(t *testing.T) {
	path := schemaFixture(t,
		`CREATE SCHEMA aliases`,
		`CREATE TYPE aliases.text_value AS VARCHAR`,
		`CREATE TYPE aliases.bytes_value AS BLOB`,
		`CREATE TYPE aliases.clock_value AS TIMESTAMP_NS`,
		`CREATE TYPE aliases.identifier_value AS UUID`,
		`CREATE TABLE main.aliased(label aliases.text_value, payload aliases.bytes_value, at_ns aliases.clock_value, id aliases.identifier_value)`)
	left := readNativeSchema(t, path, "main")
	if len(left.Tables) != 1 || len(left.Issues) < 2 || left.Issues[0].Code != "duckdbNamedTypeScope" || len(left.Tables[0].Columns.Items) != 4 {
		t.Fatal("the capture lost the native type scope")
	}
	for _, column := range left.Tables[0].Columns.Items {
		if column.Type.State != "unsupported" {
			t.Fatal("a flattened alias became a proved builtin scalar type")
		}
	}
	directory := t.TempDir()
	bundle, err := schemabundle.Build(t.Context(), directory, left, []string{"main"}, RenderSchemaDefinition)
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Close()
	if bundle.Manifest.Complete || bundle.Summary.Included != 0 {
		t.Fatal("unproved native aliases entered the executable bundle")
	}
	foundTable := false
	for _, object := range bundle.Manifest.Objects {
		if object.Ref.Kind == "table" && object.Ref.Name == "aliased" {
			foundTable = true
			data, err := os.ReadFile(filepath.Join(directory, object.File.Path))
			if err != nil || object.State != "incomplete" || strings.Contains(string(data), "CREATE TABLE") {
				t.Fatal("the unproved named scalar table became executable")
			}
		}
	}
	if !foundTable {
		t.Fatal("the incomplete metadata lost the named scalar table")
	}
	imported, err := schemaimport.Read(t.Context(), schemabundle.Source{Path: directory}, t.TempDir(), RenderSchemaDefinition)
	if err != nil || imported.Summary.Complete {
		t.Fatal("trusted import lost the existing unresolved/manual evidence", err)
	}
}

func TestDuckDBSchemaBundlePreservesNativeScalarTypesAndTemporalPrecision(t *testing.T) {
	const schema = `CREATE SCHEMA selected`
	const table = `CREATE TABLE selected.events (
		id UUID PRIMARY KEY, mask BIT, ratio FLOAT, measured DOUBLE, day_col DATE, delta INTERVAL,
		at_time TIME, at_ns TIME_NS, at_zone TIME WITH TIME ZONE,
		at_us TIMESTAMP, at_s TIMESTAMP_S, at_ms TIMESTAMP_MS, at_nanos TIMESTAMP_NS,
		at_utc TIMESTAMP WITH TIME ZONE, at_utc_ns TIMESTAMPTZ_NS NOT NULL)`
	path := schemaFixture(t, schema, table, `CREATE INDEX by_time ON selected.events(at_utc_ns, id)`)
	source := readNativeSchema(t, path, "selected")
	directory := t.TempDir()
	bundle, err := schemabundle.Build(t.Context(), directory, source, []string{"selected"}, RenderSchemaDefinition)
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Close()
	if !bundle.Manifest.Complete || bundle.Summary.Included != 2 {
		t.Fatal("the native scalar schema did not produce a complete bundle")
	}
	imported, err := schemaimport.Read(t.Context(), schemabundle.Source{Path: directory}, t.TempDir(), RenderSchemaDefinition)
	if err != nil || !imported.Summary.Complete {
		t.Fatal("verified import lost native scalar definitions", err)
	}
	var sql string
	for _, object := range bundle.Manifest.Objects {
		if object.Ref.Kind == "table" {
			data, err := os.ReadFile(filepath.Join(directory, object.File.Path))
			if err != nil {
				t.Fatal(err)
			}
			sql = string(data)
		}
	}
	for _, declaration := range []string{
		`"id" UUID`, `"mask" BIT`, `"ratio" FLOAT`, `"measured" DOUBLE`, `"day_col" DATE`, `"delta" INTERVAL`,
		`"at_time" TIME,`, `"at_ns" TIME_NS`, `"at_zone" TIME WITH TIME ZONE`,
		`"at_us" TIMESTAMP,`, `"at_s" TIMESTAMP_S`, `"at_ms" TIMESTAMP_MS`, `"at_nanos" TIMESTAMP_NS`,
		`"at_utc" TIMESTAMP WITH TIME ZONE`, `"at_utc_ns" TIMESTAMPTZ_NS NOT NULL`,
	} {
		if !strings.Contains(sql, declaration) {
			t.Fatal("the exported schema changed a native scalar declaration")
		}
	}
	recreated := readNativeSchema(t, schemaFixture(t, schema, sql), "selected")
	if summary := compareNativeSchema(t, imported.Capture, recreated); !summary.FullEquality || !summary.Complete || summary.DifferenceCount != 0 {
		t.Fatal("replaying the native scalar bundle changed its typed schema")
	}
	for _, change := range []struct{ from, to string }{
		{"TIMESTAMPTZ_NS", "TIMESTAMP_NS"},
		{"TIMESTAMP_MS", "TIMESTAMP_S"},
		{"TIME WITH TIME ZONE", "TIME"},
		{"FLOAT", "DOUBLE"},
	} {
		changed := readNativeSchema(t, schemaFixture(t, schema, strings.Replace(sql, change.from, change.to, 1)), "selected")
		if summary := compareNativeSchema(t, imported.Capture, changed); !summary.Complete || summary.FullEquality || summary.DifferenceCount == 0 {
			t.Fatal("a changed scalar type, time zone or temporal precision compared as equal")
		}
	}
}
