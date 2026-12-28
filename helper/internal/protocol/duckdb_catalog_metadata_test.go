package protocol

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestDuckDBCatalogMetadataSharedScope(t *testing.T) {
	body, err := os.ReadFile("../../../protocol/fixtures/duckdb-catalog-metadata-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version            int
		Capability         string
		RelationCapability string
		Relations          json.RawMessage
		Batch              json.RawMessage
		Next               json.RawMessage
		Close              json.RawMessage
	}
	if json.Unmarshal(body, &fixture) != nil || fixture.Version != Version || fixture.Capability != DuckDBCatalogMetadataCapability ||
		fixture.RelationCapability != DuckDBRelationMetadataCapability {
		t.Fatal("invalid scoped DuckDB catalog fixture")
	}
	for _, input := range []json.RawMessage{fixture.Batch, fixture.Next, fixture.Close, fixture.Relations} {
		command, err := ParseCommand(input)
		if err != nil || !command.ValidDuckDBCatalogMetadataCommand() {
			t.Fatal("shared DuckDB metadata command was refused")
		}
	}
	if _, err := ParseCommand(bytes.Replace(fixture.Next, []byte("café"), []byte(`\ud800`), 1)); err == nil {
		t.Fatal("metadata accepted a malformed Unicode selector alias")
	}
	command, _ := ParseCommand(fixture.Relations)
	for _, selector := range command.CatalogMetadata.Selectors {
		if !DuckDBRelationMetadataSelector(selector) {
			t.Fatal("missing extended selector")
		}
	}
	for _, invalid := range []CatalogRequest{
		{Kind: "objects", Schema: "main", ObjectKind: "type"},
		{Kind: "indexes", Schema: "main", ObjectKind: "view", Object: "visible_view"},
		{Kind: "columns", Schema: "main", ObjectKind: "type", Object: "value"},
		{Kind: "keys", Schema: "main", ObjectKind: "view", Object: "visible_view"},
		{Kind: "search", Search: "v", ObjectKind: "view"},
	} {
		command.CatalogMetadata.Selectors[0] = invalid
		if command.ValidDuckDBCatalogMetadataCommand() {
			t.Fatal("unsupported selector entered a DuckDB batch")
		}
	}
}
