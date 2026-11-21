package protocol

import (
	"encoding/json"
	"os"
	"testing"
)

func TestDuckDBRunToFileSharedDestinationContract(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-run-to-file-v1.json")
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
	if err := json.Unmarshal(data, &fixture); err != nil || fixture.Capability != DuckDBRunToFileCapability || len(fixture.Requests) != 5 {
		t.Fatal("invalid Run to File fixture")
	}
	for i, entry := range fixture.Requests {
		if entry.Export.ValidForDuckDBRunToFile() != entry.Admitted {
			t.Fatalf("destination contract differs for case %d", i)
		}
	}
}
