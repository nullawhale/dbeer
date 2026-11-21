package protocol

import (
	"encoding/json"
	"os"
	"testing"
)

func TestDuckDBTransferTargetSharedScope(t *testing.T) {
	file, err := os.ReadFile("../../../protocol/fixtures/duckdb-transfer-target-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version    int
		Capability string
		Preview    json.RawMessage
	}
	if err := json.Unmarshal(file, &fixture); err != nil || fixture.Version != Version || fixture.Capability != DuckDBTransferTargetCapability {
		t.Fatal("invalid DuckDB destination fixture", err)
	}
	command, err := ParseCommand(fixture.Preview)
	if err != nil || command.Transfer == nil || !command.Transfer.Target.Valid() || command.Transfer.Target.ValidSource() {
		t.Fatal("the managed destination fixture was not scoped to its target", err)
	}
	request := command.Transfer
	destination := request.Target
	destination.Schema = "elsewhere"
	if request.Valid("transfer.preview") {
		t.Fatal("a target outside main was admitted")
	}
	destination.Schema = "main"
	destination.Connection.Policy.ReadOnly = true
	if request.Valid("transfer.preview") {
		t.Fatal("a read-only target was admitted")
	}
	destination.Connection.Policy.ReadOnly = false
	request.Columns[0].Precision = 39
	if request.Valid("transfer.preview") {
		t.Fatal("an inexact destination decimal was admitted")
	}
}
