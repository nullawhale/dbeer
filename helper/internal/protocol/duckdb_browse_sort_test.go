package protocol

import (
	"encoding/json"
	"os"
	"testing"
)

func TestDuckDBBrowseSortSharedCommand(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-browse-sort-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version    int
		Capability string
		Command    json.RawMessage
	}
	if json.Unmarshal(data, &fixture) != nil || fixture.Version != 1 || fixture.Capability != DuckDBBrowseSortCapability {
		t.Fatal("invalid DuckDB sort fixture")
	}
	command, err := ParseCommand(fixture.Command)
	if err != nil || command.Catalog == nil || command.Catalog.Kind != "browse" || command.Catalog.Page != 1 ||
		len(command.Catalog.Sort) != 2 || command.Catalog.Sort[0] != (CatalogSort{Column: `sort"amount`, Direction: "desc"}) ||
		command.Catalog.Sort[1] != (CatalogSort{Column: "label", Direction: "asc"}) {
		t.Fatalf("paired sorted browse command was refused: %v", err)
	}
	filter, valid := command.Catalog.EffectiveFilterExpression()
	if !valid || filter == nil || filter.Condition == nil || filter.Condition.Value == nil ||
		*filter.Condition.Value != "-9223372036854775808" {
		t.Fatal("exact bound filter changed")
	}
}
