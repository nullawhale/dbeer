package protocol

import (
	"encoding/json"
	"os"
	"testing"

	"dbeer/helper/internal/tableedit"
)

func TestDuckDBAtomicCreateMigrationWireScope(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-atomic-create-migration-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version                      int
		Capability                   string
		Connection, Load, Preview    json.RawMessage
		Plan                         tableedit.MigrationPlan
		Outcome, RolledBack, Unknown tableedit.MigrationOutcome
	}
	if err := json.Unmarshal(raw, &fixture); err != nil || fixture.Version != 1 || fixture.Capability != DuckDBAtomicCreateMigrationCapability {
		t.Fatal("invalid DuckDB atomic creation fixture", err)
	}
	conn, err := ParseCommand(fixture.Connection)
	if err != nil || conn.Connection == nil || conn.Connection.SessionPurpose != DuckDBAtomicCreateMigrationPurpose ||
		conn.Connection.DuckDB == nil || !conn.Connection.DuckDB.ReviewedWrites || conn.Connection.Policy == nil || conn.Connection.Policy.ReadOnly {
		t.Fatal("exact native grouped writer scope did not survive framing", err)
	}
	readOnly := *conn.Connection
	readOnly.Policy = &ExecutionPolicy{Environment: "development", ReadOnly: true}
	if readOnly.Valid() {
		t.Fatal("read-only profile was accepted as an atomic group writer")
	}
	load, err := ParseCommand(fixture.Load)
	if err != nil || load.Structure == nil || !load.Structure.ValidDuckDBAtomicCreateMigration(load.Type) {
		t.Fatal("the dedicated owner could not load exact absence", err)
	}
	preview, err := ParseCommand(fixture.Preview)
	if err != nil || preview.Structure == nil || !preview.Structure.ValidDuckDBAtomicCreateMigration(preview.Type) ||
		!fixture.Plan.DuckDBAtomicCreate || fixture.Plan.Engine != "duckdb" || len(fixture.Plan.Steps) != 2 ||
		!fixture.Outcome.DuckDBAtomicCreate || !fixture.RolledBack.DuckDBAtomicCreate || !fixture.Unknown.DuckDBAtomicCreate {
		t.Fatal("typed atomic plan or original receipt did not survive framing", err)
	}
	apply := tableedit.Apply{PlanID: fixture.Plan.ID, Digest: fixture.Plan.Digest, ExecutionID: fixture.Outcome.ExecutionID}
	for _, kind := range []string{"structure.preview", "structure.apply", "structure.migration.export", "structure.migration.reconcile"} {
		request := tableedit.Request{Migration: &tableedit.MigrationRequest{Apply: &apply}}
		if request.ValidDuckDBAtomicCreateMigration(kind) {
			t.Fatalf("atomic owner unexpectedly admitted %s", kind)
		}
	}
	for _, kind := range []string{"structure.migration.apply.result", "structure.migration.status.result"} {
		reply := tableedit.MigrationReply{Outcome: &fixture.Unknown}
		encoded, err := json.Marshal(Response{Type: kind, RequestID: "result", SessionID: "migration-owner", QueryID: "query",
			TransactionStatus: "unknown", Structure: &tableedit.Reply{Migration: &reply}})
		var wire map[string]json.RawMessage
		if err != nil || json.Unmarshal(encoded, &wire) != nil || wire["transactionStatus"] != nil ||
			string(wire["connected"]) != "false" || wire["structure"] == nil {
			t.Fatal("retired native owner did not preserve a decodable unknown receipt", err)
		}
	}
}
