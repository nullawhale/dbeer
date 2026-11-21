//go:build cgo && darwin && arm64

package duckdb

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dbeer/helper/internal/schemabundle"
	sc "dbeer/helper/internal/schemacompare"
	"dbeer/helper/internal/schemaimport"
)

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
		`CREATE TABLE main.aliased(label aliases.text_value, payload aliases.bytes_value)`)
	left := readNativeSchema(t, path, "main")
	if len(left.Tables) != 1 || len(left.Issues) < 2 || left.Issues[0].Code != "duckdbNamedTypeScope" ||
		left.Tables[0].Columns.Items[0].Type.State != "unsupported" || left.Tables[0].Columns.Items[1].Type.State != "unsupported" {
		t.Fatal("native flattened aliases became proved builtin scalar types")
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
