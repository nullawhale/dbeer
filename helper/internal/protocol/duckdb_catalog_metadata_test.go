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
		Version    int
		Capability string
		Batch      json.RawMessage
		Next       json.RawMessage
		Close      json.RawMessage
	}
	if json.Unmarshal(body, &fixture) != nil || fixture.Version != Version || fixture.Capability != DuckDBCatalogMetadataCapability {
		t.Fatal("invalid scoped DuckDB catalog fixture")
	}
	for _, input := range []json.RawMessage{fixture.Batch, fixture.Next, fixture.Close} {
		command, err := ParseCommand(input)
		if err != nil || !command.ValidDuckDBCatalogMetadataCommand() {
			t.Fatal("shared DuckDB metadata command was refused")
		}
	}
	if _, err := ParseCommand(bytes.Replace(fixture.Next, []byte("café"), []byte(`\ud800`), 1)); err == nil {
		t.Fatal("metadata accepted a malformed Unicode selector alias")
	}
	command, _ := ParseCommand(fixture.Batch)
	command.CatalogMetadata.Selectors[0].ObjectKind = "view"
	if command.ValidDuckDBCatalogMetadataCommand() {
		t.Fatal("unsupported view inventory entered a DuckDB batch")
	}
}
