package protocol

import (
	"encoding/json"
	"os"
	"testing"
)

func TestDuckDBTransferParquetSharedScope(t *testing.T) {
	body, err := os.ReadFile("../../../protocol/fixtures/duckdb-transfer-parquet-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version           int
		Capability        string
		Describe, Preview json.RawMessage
	}
	if json.Unmarshal(body, &fixture) != nil || fixture.Version != Version || fixture.Capability != DuckDBTransferParquetCapability {
		t.Fatal("invalid fixture")
	}
	describe, err := ParseCommand(fixture.Describe)
	if err != nil || describe.Transfer == nil || describe.Transfer.DuckDBParquet == nil || describe.Transfer.Mode != "parquet" {
		t.Fatal("missing explicit Parquet describe", err)
	}
	preview, err := ParseCommand(fixture.Preview)
	if err != nil || preview.Transfer == nil || preview.Transfer.Columns[0].DuckDBNativeType() != "INTEGER" ||
		preview.Transfer.Columns[1].DuckDBNativeType() != "DECIMAL(38,9)" || *preview.Transfer.DuckDBParquet != *describe.Transfer.DuckDBParquet {
		t.Fatal("invalid typed preview", err)
	}
	for _, change := range []func(map[string]any){
		func(x map[string]any) { x["headers"] = nil },
		func(x map[string]any) { x["rows"] = []any{} },
		func(x map[string]any) { x["mode"] = "table" },
		func(x map[string]any) { delete(x, "sourceDigest") },
		func(x map[string]any) { delete(x, "duckDBParquet") },
		func(x map[string]any) { x["duckDBParquet"].(map[string]any)["sql"] = "read" },
		func(x map[string]any) { x["duckDBParquet"].(map[string]any)["path"] = "/fixtures/unsafe.txt" },
		func(x map[string]any) { x["duckDBParquet"].(map[string]any)["fileIdentity"] = nil },
		func(x map[string]any) { x["columns"].([]any)[0].(map[string]any)["duckDBInteger32"] = false },
		func(x map[string]any) { x["columns"].([]any)[1].(map[string]any)["duckDBInteger32"] = true },
	} {
		var fields map[string]any
		_ = json.Unmarshal(fixture.Preview, &fields)
		change(fields["transfer"].(map[string]any))
		raw, _ := json.Marshal(fields)
		if _, err := ParseCommand(raw); err == nil {
			t.Fatal("mixed or unbound Parquet source admitted")
		}
	}
}
