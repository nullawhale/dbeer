package protocol

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"dbeer/helper/internal/duckdb/schemadraft"
	"dbeer/helper/internal/schemabundle"
	"dbeer/helper/internal/tableedit"
)

func TestDuckDBSchemaObjectsContract(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-schema-objects-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version, BundleVersion int
		Capability             string
		Commands               []json.RawMessage
		EditedBundleCapability string
		EditedComparison       json.RawMessage
		Index                  schemadraft.Object
		IndexSQL               string
		CommentedTable         schemadraft.Object
		CommentedSQL           string
	}
	if json.Unmarshal(data, &fixture) != nil || fixture.Version != Version || fixture.BundleVersion != schemabundle.DuckDBObjectsVersion || fixture.Capability != DuckDBSchemaObjectsCapability || len(fixture.Commands) != 2 {
		t.Fatal("invalid fixture")
	}
	columns := []tableedit.ObservedColumn{{Name: "label", NativeType: "VARCHAR"}, {Name: "qty", NativeType: "INTEGER"}}
	if fixture.EditedBundleCapability != DuckDBSchemaEditedBundleCapability || fixture.IndexSQL == "" || fixture.Index.IndexSQL(columns) != fixture.IndexSQL {
		t.Fatal("invalid ART or edited bundle contract")
	}
	if fixture.CommentedSQL == "" || fixture.CommentedTable.Statement() != fixture.CommentedSQL {
		t.Fatal("invalid table and column comment contract")
	}
	fixture.CommentedTable.Table.ColumnComments = []*string{nil, nil}
	if fixture.CommentedTable.Statement() != "" {
		t.Fatal("empty annotations accepted")
	}
	columns[0].NativeType = "BLOB"
	if fixture.Index.IndexSQL(columns) != "" {
		t.Fatal("ART function on invalid input")
	}
	edited, err := ParseCommand(fixture.EditedComparison)
	if err != nil || edited.SchemaComparison == nil || !edited.SchemaComparison.Source.Bundle.AllowSQLChanges {
		t.Fatal("editable v3 rejected", err)
	}
	if _, err := ParseCommand([]byte(strings.ReplaceAll(string(fixture.EditedComparison), `"duckDBObjects": true`, `"duckDBObjects": false`))); err == nil {
		t.Fatal("legacy SQL edits accepted")
	}
	reversed := *edited.SchemaComparison
	reversed.Source, reversed.Target = reversed.Target, reversed.Source
	if !reversed.DuckDBScopeValid("schema.start") {
		t.Fatal("historical v3 target rejected")
	}
	reversed.Source = edited.SchemaComparison.Source
	if !reversed.DuckDBScopeValid("schema.start") {
		t.Fatal("two historical v3 sources rejected")
	}
	legacy := *reversed.Target.Bundle
	legacy.DuckDBObjects, legacy.AllowSQLChanges = false, false
	reversed.Target = &SchemaSide{Bundle: &legacy}
	if reversed.DuckDBScopeValid("schema.start") {
		t.Fatal("mixed scopes compared")
	}
	for _, raw := range fixture.Commands {
		cmd, err := ParseCommand(raw)
		if err != nil || cmd.SchemaComparison == nil || !cmd.SchemaComparison.DuckDBObjects {
			t.Fatal("missing extended scope", err)
		}
		for _, invalid := range []string{
			strings.ReplaceAll(string(raw), `"main"`, `"other"`),
			strings.ReplaceAll(string(raw), `"duckDBObjects": true`, `"duckDBObjects": false`),
			strings.ReplaceAll(string(raw), `"duckDBObjects": true`, `"duckDBObjects": null`),
			strings.ReplaceAll(string(raw), `"readOnly": true`, `"readOnly": false`),
		} {
			if _, err := ParseCommand([]byte(invalid)); err == nil {
				t.Fatal("invalid scope accepted")
			}
		}
	}
}
