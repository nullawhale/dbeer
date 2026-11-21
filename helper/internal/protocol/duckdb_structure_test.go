package protocol

import (
	"encoding/json"
	"os"
	"testing"

	"dbeer/helper/internal/tableedit"
)

func TestDuckDBReviewedStructureCreateWireScope(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-reviewed-structure-create-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version                   int
		Connection, Load, Preview json.RawMessage
		Baseline                  tableedit.Baseline
		Plan                      tableedit.Plan
		Outcome, Unknown          tableedit.Outcome
	}
	if err := json.Unmarshal(data, &fixture); err != nil || fixture.Version != 1 {
		t.Fatal("invalid dedicated structure fixture", err)
	}
	c, err := ParseCommand(fixture.Connection)
	if err != nil || c.Connection == nil || c.Connection.SessionPurpose != "structure" ||
		c.Connection.DuckDB == nil || !c.Connection.DuckDB.ReviewedWrites || c.Connection.Policy == nil || c.Connection.Policy.ReadOnly {
		t.Fatal("dedicated writable profile did not survive framing", err)
	}
	load, err := ParseCommand(fixture.Load)
	if err != nil || load.Structure == nil || !load.Structure.ValidDuckDBCreate(load.Type) || *load.Structure.Target != fixture.Baseline.Target {
		t.Fatal("load did not preserve typed create scope", err)
	}
	preview, err := ParseCommand(fixture.Preview)
	if err != nil || preview.Structure == nil || !preview.Structure.ValidDuckDBCreate(preview.Type) || preview.Structure.BaselineID != fixture.Baseline.ID {
		t.Fatal("preview did not preserve exact baseline", err)
	}
	observed := fixture.Outcome.Observed
	if observed == nil || fixture.Baseline.DuckDBCatalog != "chosen \"catalog" || fixture.Baseline.DuckDBCatalog != observed.DuckDBCatalog ||
		fixture.Plan.Target != fixture.Baseline.Target || observed.Target.Create || observed.Target.Table != fixture.Plan.Target.Table ||
		fixture.Outcome.State != "applied" || fixture.Unknown.State != "outcomeUnknown" ||
		fixture.Unknown.ExecutionID != fixture.Outcome.ExecutionID || fixture.Unknown.PlanID != fixture.Outcome.PlanID ||
		fixture.Unknown.Observed != nil || fixture.Unknown.RefreshError == "" {
		t.Fatal("native catalog or retained outcome differs across frames")
	}
}
