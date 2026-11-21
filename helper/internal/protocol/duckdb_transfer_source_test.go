package protocol

import (
	"encoding/json"
	"os"
	"testing"
)

func TestDuckDBTransferSourceSharedScope(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-transfer-source-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version    int
		Capability string
		Describe   json.RawMessage
	}
	if json.Unmarshal(data, &fixture) != nil || fixture.Version != Version || fixture.Capability != DuckDBTransferSourceCapability {
		t.Fatal("invalid DuckDB transfer fixture")
	}
	command, err := ParseCommand(fixture.Describe)
	if err != nil || command.Type != "transfer.describe" || command.Transfer == nil || !command.Transfer.Valid(command.Type) {
		t.Fatal("ordinary DuckDB source was refused")
	}
	for _, mutate := range []func(*TransferRequest){
		func(r *TransferRequest) { r.Source.Connection.Policy = nil },
		func(r *TransferRequest) {
			r.Source.Connection.Policy.ReadOnly = false
			r.Source.Connection.DuckDB.ReviewedWrites = true
		},
		func(r *TransferRequest) {
			r.Source.Connection.DuckDBFileIdentity = &DuckDBAgentFileIdentity{Device: "1", Inode: "2"}
		},
		func(r *TransferRequest) { r.Target = r.Source },
	} {
		request, err := ParseCommand(fixture.Describe)
		if err != nil {
			t.Fatal(err)
		}
		mutate(request.Transfer)
		wire, err := json.Marshal(request)
		if err != nil || request.Transfer.Valid(request.Type) {
			t.Fatal("out-of-scope transfer was admitted")
		}
		if _, err := ParseCommand(wire); err == nil {
			t.Fatal("out-of-scope transfer was accepted on the wire")
		}
	}
}
