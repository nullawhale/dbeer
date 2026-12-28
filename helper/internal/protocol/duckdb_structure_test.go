package protocol

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"dbeer/helper/internal/tableedit"
)

func TestDuckDBReviewedStructureCreateWireScope(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-reviewed-structure-create-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version                                 int
		Connection, Load, Preview, TypedPreview json.RawMessage
		CompositePreview, KeyOnlyPreview        json.RawMessage
		Baseline                                tableedit.Baseline
		Plan, TypedPlan                         tableedit.Plan
		Outcome, Unknown, TypedOutcome          tableedit.Outcome
		CompositeOutcome, KeyOnlyOutcome        tableedit.Outcome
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
	legacy := preview.Structure.Draft
	if !tableedit.ValidDuckDBLegacyCreateDraft(*legacy) {
		t.Fatal("the original BIGINT form left the legacy capability")
	}
	legacy.Columns[1].Nullable = false
	legacy.Keys[0].Columns = append(legacy.Keys[0].Columns, legacy.Columns[1].Name)
	if !preview.Structure.ValidDuckDBCreate(preview.Type) || tableedit.ValidDuckDBLegacyCreateDraft(*legacy) {
		t.Fatal("a composite all-BIGINT form escaped the typed-create capability")
	}
	observed := fixture.Outcome.Observed
	if observed == nil || fixture.Baseline.DuckDBCatalog != "chosen \"catalog" || fixture.Baseline.DuckDBCatalog != observed.DuckDBCatalog ||
		fixture.Plan.Target != fixture.Baseline.Target || observed.Target.Create || observed.Target.Table != fixture.Plan.Target.Table ||
		fixture.Outcome.State != "applied" || fixture.Unknown.State != "outcomeUnknown" ||
		fixture.Unknown.ExecutionID != fixture.Outcome.ExecutionID || fixture.Unknown.PlanID != fixture.Outcome.PlanID ||
		fixture.Unknown.Observed != nil || fixture.Unknown.RefreshError == "" {
		t.Fatal("native catalog or retained outcome differs across frames")
	}
	typed, err := ParseCommand(fixture.TypedPreview)
	if err != nil || typed.Structure == nil || !typed.Structure.ValidDuckDBCreate(typed.Type) ||
		typed.Structure.BaselineID != fixture.Baseline.ID || !tableedit.ValidDuckDBCreateDraft(*typed.Structure.Draft) ||
		tableedit.ValidDuckDBLegacyCreateDraft(*typed.Structure.Draft) {
		t.Fatal("typed CREATE preview did not retain its distinct bounded draft", err)
	}
	draft := typed.Structure.Draft
	typedObserved := fixture.TypedOutcome.Observed
	if typedObserved == nil || fixture.TypedOutcome.State != "applied" || fixture.TypedOutcome.PlanID != fixture.TypedPlan.ID ||
		len(typedObserved.Columns) != len(draft.Columns) || typedObserved.Target.Create ||
		typedObserved.Target.Table != fixture.TypedPlan.Target.Table || len(typedObserved.Keys) != 1 ||
		len(typedObserved.Keys[0].Columns) != 1 || typedObserved.Keys[0].Columns[0] != draft.Keys[0].Columns[0] {
		t.Fatal("typed CREATE receipt did not retain exact authored columns and primary key")
	}
	typedObserved.Scope, typedObserved.NativeTargetID = strings.Repeat("6", 64), strings.Repeat("7", 64)
	if !tableedit.ValidBaseline(*typedObserved) {
		t.Fatal("typed CREATE receipt shape was rejected")
	}
	for i, column := range draft.Columns {
		if got := typedObserved.Columns[i]; got.Name != column.Name || got.NativeType != tableedit.DuckDBScalarNativeType(column.Type) || got.Nullable != column.Nullable {
			t.Fatal("typed CREATE receipt round trip changed its ordered column metadata")
		}
	}
	draft.Columns[3].Type.Precision = 39
	if typed.Structure.ValidDuckDBCreate(typed.Type) {
		t.Fatal("typed CREATE accepted a DECIMAL precision beyond the pinned native type")
	}
	for _, tc := range []struct {
		preview  json.RawMessage
		outcome  tableedit.Outcome
		keyOrder []string
	}{{fixture.CompositePreview, fixture.CompositeOutcome, []string{"opaque", "enabled", "amount"}},
		{fixture.KeyOnlyPreview, fixture.KeyOnlyOutcome, []string{"only key"}}} {
		command, err := ParseCommand(tc.preview)
		if err != nil || command.Structure == nil || !command.Structure.ValidDuckDBCreate(command.Type) ||
			tableedit.ValidDuckDBLegacyCreateDraft(*command.Structure.Draft) {
			t.Fatal("the broader typed key crossed its dedicated capability fence", err)
		}
		draft := command.Structure.Draft
		durable := tc.outcome.Observed
		if !slices.Equal(draft.Keys[0].Columns, tc.keyOrder) || durable == nil || !slices.Equal(durable.Keys[0].Columns, tc.keyOrder) {
			t.Fatal("draft or result changed exact declared key order")
		}
		durable.Scope, durable.NativeTargetID = strings.Repeat("6", 64), strings.Repeat("7", 64)
		if !tableedit.ValidBaseline(*durable) {
			t.Fatal("valid native key observation did not survive framing")
		}
		draft.Columns[0].Nullable = true
		if command.Structure.ValidDuckDBCreate(command.Type) {
			t.Fatal("a nullable primary key component was admitted")
		}
		draft.Columns[0].Nullable = false
		draft.Keys[0].Columns = append(draft.Keys[0].Columns, draft.Keys[0].Columns[0])
		if command.Structure.ValidDuckDBCreate(command.Type) {
			t.Fatal("duplicate key component was admitted")
		}
	}
}
