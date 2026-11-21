package protocol

import (
	"encoding/json"
	"os"
	"testing"
)

func TestDuckDBParquetRunToFileSharedDestinationContract(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-parquet-run-to-file-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Capability string
		Requests   []struct {
			Admitted bool
			Export   ExportRequest
		}
	}
	if json.Unmarshal(data, &fixture) != nil || fixture.Capability != DuckDBParquetRunToFileCapability || len(fixture.Requests) != 6 {
		t.Fatal("invalid Parquet Run to File fixture")
	}
	for i, entry := range fixture.Requests {
		request := entry.Export
		if request.ValidForDuckDBParquet() != entry.Admitted || request.ValidForDuckDBRunToFile() {
			t.Fatalf("native or legacy destination contract differs for case %d", i)
		}
		operation := OperationRequest{Type: "execute", SQL: "SELECT 1::BIGINT AS n", Export: &request}
		if operation.Valid() != entry.Admitted {
			t.Fatalf("matching assessment lost scope for case %d", i)
		}
		frame, err := json.Marshal(Command{Type: "execute", RequestID: "export", SessionID: "owner", QueryID: "read",
			SQL: operation.SQL, Export: &request, ResultValues: NativeResultValuesFormat})
		if err != nil {
			t.Fatal(err)
		}
		_, parse := ParseCommand(frame)
		if (parse == nil) != entry.Admitted {
			t.Fatalf("native wire scope differs for case %d: %v", i, parse)
		}
	}
}
