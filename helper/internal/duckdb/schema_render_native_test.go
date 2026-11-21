//go:build cgo && darwin && arm64

package duckdb

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dbeer/helper/internal/schemabundle"
	"dbeer/helper/internal/schemaimport"
)

func TestDuckDBSchemaBundleRestoresExactSupportedNativeDefinitions(t *testing.T) {
	const schema = `CREATE SCHEMA selected`
	const structure = `CREATE TABLE selected."meas""urements"(First BIGINT, Second BIGINT, amount DECIMAL(18,2), live BOOLEAN NOT NULL, PRIMARY KEY(second,first), UNIQUE(amount))`
	const note = `COMMENT ON COLUMN selected."meas""urements".amount IS 'measured ''amount'''`
	left := readNativeSchema(t, schemaFixture(t, schema, structure, note), "selected")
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
	for _, object := range bundle.Manifest.Objects {
		data, err := os.ReadFile(filepath.Join(directory, object.File.Path))
		if err != nil || object.State != "included" || len(data) == 0 {
			t.Fatal("the bundle is missing a recorded definition")
		}
		byKind[object.Ref.Kind] = string(data)
	}
	if !strings.Contains(byKind["table"], `PRIMARY KEY ("Second", "First")`) || !strings.Contains(byKind["table"], `IS 'measured ''amount'''`) {
		t.Fatal("native key order or the quoted column comment was lost")
	}
	right := readNativeSchema(t, schemaFixture(t, byKind["schema"], byKind["table"]), "selected")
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
	if _, err := schemaimport.Read(t.Context(), schemabundle.Source{Path: directory, AllowSQLChanges: true}, t.TempDir(), RenderSchemaDefinition); !errors.Is(err, schemaimport.ErrUnsupported) {
		t.Fatal("the DuckDB bundle admitted the edited SQL grammar lane")
	}
}

func TestDuckDBSchemaBundleFlagsUnmodeledTablesWithoutExecutableDDL(t *testing.T) {
	path := schemaFixture(t, `CREATE TABLE mixed(id BIGINT, note VARCHAR COLLATE NOCASE)`)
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
	for _, object := range bundle.Manifest.Objects {
		if object.Ref.Kind != "table" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(directory, object.File.Path))
		if err != nil || object.State == "included" || !strings.HasPrefix(string(data), "-- ") || strings.Contains(string(data), "CREATE TABLE") {
			t.Fatal("partial metadata produced executable table DDL")
		}
		return
	}
	t.Fatal("the manifest lost the partial table entry")
}
