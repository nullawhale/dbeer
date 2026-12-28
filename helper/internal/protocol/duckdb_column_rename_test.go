package protocol

import (
	"encoding/json"
	"os"
	"testing"

	"dbeer/helper/internal/tableedit"
)

func TestDuckDBReviewedColumnRenameWireScope(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-reviewed-column-rename-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version                   int
		Capability                string
		Connection, Load, Preview json.RawMessage
		Baseline                  tableedit.Baseline
		Outcome, Unknown          tableedit.Outcome
	}
	if err := json.Unmarshal(data, &fixture); err != nil || fixture.Version != 1 || fixture.Capability != DuckDBColumnRenameCapability {
		t.Fatal("invalid shared rename fixture", err)
	}
	connect, err := ParseCommand(fixture.Connection)
	if err != nil || connect.Connection == nil || connect.Connection.SessionPurpose != DuckDBColumnRenamePurpose {
		t.Fatal("rename did not select its own scoped connection", err)
	}
	readonly := *connect.Connection
	readonly.Policy = &ExecutionPolicy{Environment: "development", ReadOnly: true}
	if readonly.Valid() {
		t.Fatal("read-only connection acquired rename authority")
	}
	load, err := ParseCommand(fixture.Load)
	if err != nil || load.Structure == nil || !load.Structure.ValidDuckDBColumnRename(load.Type) || *load.Structure.Target != fixture.Baseline.Target {
		t.Fatal("rename did not retain its existing-table target", err)
	}
	preview, err := ParseCommand(fixture.Preview)
	if err != nil || preview.Structure == nil || !preview.Structure.ValidDuckDBColumnRename(preview.Type) ||
		preview.Structure.ValidDuckDBColumnAppend(preview.Type) || preview.Structure.ValidDuckDBPayloadWiden(preview.Type) ||
		preview.Structure.ValidDuckDBCreate(preview.Type) {
		t.Fatal("rename draft was mixed with another dedicated scope", err)
	}
	observed := fixture.Outcome.Observed
	if observed == nil || observed.DuckDBColumnRenameTableIdentity != fixture.Baseline.DuckDBColumnRenameTableIdentity ||
		!tableedit.IsDigest(observed.DuckDBColumnRenameTableIdentity) || fixture.Unknown.Observed != nil ||
		observed.Columns[1].Name != *preview.Structure.Draft.Changes[0].RenameTo {
		t.Fatal("rename receipt lost its exact new name or stable table identity")
	}
}
