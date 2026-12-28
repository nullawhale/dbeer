package protocol

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"dbeer/helper/internal/tableedit"
)

func TestDuckDBReviewedReconstructionWireScope(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-reviewed-reconstruction-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version                   int
		Capability                string
		Connection, Load, Preview json.RawMessage
		Baseline                  tableedit.Baseline
		Plan                      tableedit.Plan
		Outcome, Unknown          tableedit.Outcome
	}
	if err := json.Unmarshal(data, &fixture); err != nil || fixture.Version != 1 || fixture.Capability != DuckDBReconstructionCapability {
		t.Fatal("invalid shared DuckDB reconstruction fixture", err)
	}
	connect, err := ParseCommand(fixture.Connection)
	if err != nil || connect.Connection == nil || connect.Connection.SessionPurpose != DuckDBReconstructionPurpose ||
		connect.Connection.DuckDB == nil || !connect.Connection.DuckDB.ReviewedWrites {
		t.Fatal("reconstruction did not retain its dedicated write scope", err)
	}
	readonly := *connect.Connection
	readonly.Policy = &ExecutionPolicy{Environment: "development", ReadOnly: true}
	if readonly.Valid() {
		t.Fatal("read-only connection acquired reconstruction authority")
	}
	load, err := ParseCommand(fixture.Load)
	if err != nil || load.Structure == nil || !load.Structure.ValidDuckDBReconstruction(load.Type) || *load.Structure.Target != fixture.Baseline.Target {
		t.Fatal("reconstruction did not retain its selected target", err)
	}
	preview, err := ParseCommand(fixture.Preview)
	if err != nil || preview.Structure == nil || !preview.Structure.ValidDuckDBReconstruction(preview.Type) ||
		preview.Structure.ValidDuckDBColumnAppend(preview.Type) || preview.Structure.ValidDuckDBColumnRename(preview.Type) ||
		preview.Structure.ValidDuckDBPayloadWiden(preview.Type) || preview.Structure.ValidDuckDBCreate(preview.Type) {
		t.Fatal("reconstruction mixed with another dedicated draft scope", err)
	}
	draft := *preview.Structure.Draft
	unconfirmed := draft
	unconfirmed.AllowDestructive = false
	if tableedit.ValidDuckDBReconstructionDraft(unconfirmed) {
		t.Fatal("reconstruction without destructive consent was admitted")
	}
	before, after := fixture.Baseline, fixture.Outcome.Observed
	if after == nil || !fixture.Plan.Destructive || len(fixture.Plan.SQL) != 1 || len(fixture.Outcome.Steps) != 1 ||
		len(fixture.Unknown.Steps) != 1 || fixture.Unknown.Observed != nil ||
		before.DuckDBReconstructionTableIdentity == after.DuckDBReconstructionTableIdentity {
		t.Fatal("reconstruction did not retain one aggregate step and a new native identity")
	}
	before.DuckDBReconstruction, after.DuckDBReconstruction = true, true
	before.Scope, after.Scope = strings.Repeat("a", 64), strings.Repeat("a", 64)
	before.NativeTargetID, after.NativeTargetID = before.DuckDBReconstructionTableIdentity, after.DuckDBReconstructionTableIdentity
	columns, err := tableedit.DuckDBReconstructionColumns(before, draft)
	if err != nil || !tableedit.ValidBaseline(*after) || !reflect.DeepEqual(columns, after.Columns) || !reflect.DeepEqual(before.Keys, after.Keys) {
		t.Fatal("reconstruction claim changed the exact ordered attributes or primary key", err)
	}
	stage := tableedit.DuckDBReconstructionStage(before.ID)
	if stage == "" || strings.Count(fixture.Plan.SQL[0], "\n") != 3 || strings.Count(fixture.Plan.SQL[0], stage) != 3 {
		t.Fatal("the shared aggregate plan did not retain its four statements and original staging identity")
	}
}

func TestDuckDBReviewedReconstructionBackfillWireScope(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-reviewed-reconstruction-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Baseline                         tableedit.Baseline
		BackfillPreview                  json.RawMessage
		BackfillPlan                     tableedit.Plan
		BackfillOutcome, BackfillUnknown tableedit.Outcome
		BackfillLiterals                 []struct {
			Kind, Value, Expression, Source string
			Precision, Scale                int
		}
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	preview, err := ParseCommand(fixture.BackfillPreview)
	if err != nil || preview.Structure == nil || !preview.Structure.ValidDuckDBReconstruction(preview.Type) ||
		preview.Structure.ValidDuckDBColumnAppend(preview.Type) || preview.Structure.ValidDuckDBCreate(preview.Type) {
		t.Fatal("the typed backfill left its dedicated reconstruction scope", err)
	}
	draft := *preview.Structure.Draft
	fill := tableedit.DuckDBReconstructionBackfill(draft)
	if fill == nil || fill.Value != "a\x00é'b" || !reflect.DeepEqual(fill.Draft(), draft) {
		t.Fatal("backfill did not preserve the exact typed text and draft")
	}
	base, after := fixture.Baseline, fixture.BackfillOutcome.Observed
	plan, unknown := fixture.BackfillPlan, fixture.BackfillUnknown
	if after == nil || plan.Reconstruction != nil || !plan.Destructive || len(plan.SQL) != 1 ||
		strings.Count(plan.SQL[0], "\n") != 3 || strings.Count(plan.SQL[0], fill.Expression()) != 1 ||
		len(fixture.BackfillOutcome.Steps) != 1 || fixture.BackfillOutcome.Steps[0].State != "applied" ||
		unknown.State != "outcomeUnknown" || len(unknown.Steps) != 1 || unknown.Steps[0].State != "unknown" || unknown.Observed != nil ||
		base.DuckDBReconstructionTableIdentity == after.DuckDBReconstructionTableIdentity {
		t.Fatal("backfill fixture did not preserve its private evidence, aggregate receipt and new identity")
	}
	base.DuckDBReconstruction, after.DuckDBReconstruction = true, true
	base.Scope, after.Scope = strings.Repeat("a", 64), strings.Repeat("a", 64)
	base.NativeTargetID, after.NativeTargetID = base.DuckDBReconstructionTableIdentity, after.DuckDBReconstructionTableIdentity
	columns, err := tableedit.DuckDBReconstructionColumns(base, draft)
	if err != nil || !tableedit.ValidBaseline(*after) || !reflect.DeepEqual(columns, after.Columns) || !reflect.DeepEqual(base.Keys, after.Keys) {
		t.Fatal("typed backfill observation lost the required new column or changed retained facts", err)
	}
	types := map[string]bool{}
	for _, literal := range fixture.BackfillLiterals {
		column := tableedit.Column{Name: "fill", Type: tableedit.DataType{Kind: literal.Kind, Precision: literal.Precision, Scale: literal.Scale},
			Default: tableedit.Default{Kind: "none"}}
		original := tableedit.DuckDBBackfill{Column: column, Value: literal.Value, Source: literal.Source}
		if original.Expression() != literal.Expression || !reflect.DeepEqual(tableedit.DuckDBReconstructionBackfill(original.Draft()), &original) {
			t.Fatalf("shared %s literal did not round-trip byte for byte", literal.Kind)
		}
		types[literal.Kind] = true
	}
	if len(types) != 6 {
		t.Fatalf("literal fixture did not cover all six scalar families: %v", types)
	}
}

func TestDuckDBReconstructionForeignKeyActions(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-reviewed-reconstruction-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Baseline         tableedit.Baseline
		ForeignKeyDrafts []tableedit.Draft
	}
	if err := json.Unmarshal(data, &f); err != nil || len(f.ForeignKeyDrafts) != 3 {
		t.Fatal("invalid foreign key cases", err)
	}
	base := f.Baseline
	base.DuckDBReconstruction, base.Scope, base.NativeTargetID = true, strings.Repeat("a", 64), base.DuckDBReconstructionTableIdentity
	for i, action := range []string{"add", "replace", "drop"} {
		draft := f.ForeignKeyDrafts[i]
		key := tableedit.DuckDBReconstructionForeignKey(draft)
		if key == nil || key.Action != action {
			t.Fatal("incorrect dedicated key intent", action)
		}
		if _, err := tableedit.DuckDBReconstructionColumns(base, draft); err != nil {
			t.Fatal(action, err)
		}
		base.Keys = tableedit.DuckDBReconstructionKeys(base, key)
		if _, err := tableedit.DuckDBReconstructionColumns(base, draft); err == nil {
			t.Fatal("accepted duplicate or stale key change", action)
		}
	}
	if !reflect.DeepEqual(base.Keys, f.Baseline.Keys) {
		t.Fatal("foreign key removal lost the original primary key")
	}
}

func TestDuckDBReconstructionConversionDraft(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-reviewed-reconstruction-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Baseline        tableedit.Baseline
		ConversionDraft tableedit.Draft
	}
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	base := f.Baseline
	base.DuckDBReconstruction, base.Scope, base.NativeTargetID = true, strings.Repeat("a", 64), base.DuckDBReconstructionTableIdentity
	base.Columns = append(base.Columns, tableedit.ObservedColumn{Name: "qty", NativeType: "INTEGER", Nullable: true})
	draft := f.ConversionDraft
	columns, err := tableedit.DuckDBReconstructionColumns(base, draft)
	if err != nil || len(columns) != 4 || columns[3].NativeType != "DECIMAL(12,3)" || !columns[3].Nullable {
		t.Fatal("numeric conversion lost the target or nullability", err)
	}
	for _, name := range []string{"bucket", "id", "missing", "label\"quoted"} {
		draft.Changes[0].Name = name
		if _, err := tableedit.DuckDBReconstructionColumns(base, draft); err == nil {
			t.Fatal("converted primary key, missing column or non-numeric data")
		}
	}
	draft.Changes[0].Name = "qty"
	expression := "0"
	draft.Changes[0].UsingExpression = &expression
	if tableedit.ValidDuckDBReconstructionDraft(draft) {
		t.Fatal("accepted unreviewed conversion expression")
	}
}

func TestDuckDBReconstructionOrderedKeyAndColumnEdits(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-reviewed-reconstruction-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Baseline           tableedit.Baseline
		GroupedColumnDraft tableedit.Draft
		KeyChanges         []tableedit.Draft
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	base := fixture.Baseline
	base.DuckDBReconstruction, base.Scope, base.NativeTargetID = true, strings.Repeat("a", 64), base.DuckDBReconstructionTableIdentity
	draft := fixture.GroupedColumnDraft
	columns, err := tableedit.DuckDBReconstructionColumns(base, draft)
	if err != nil || len(columns) != 4 || columns[1].Name != "other\"bucket" || columns[2].NativeType != "BOOLEAN" || columns[3].NativeType != "DECIMAL(12,3)" || !columns[2].Nullable {
		t.Fatal("wrong grouped column projection", err)
	}
	edits := tableedit.DuckDBReconstructionEdits(draft)
	projected, err := edits.Project(base)
	if err != nil || !reflect.DeepEqual(projected.Keys[0].Columns, []string{"other\"bucket", "id"}) || base.Keys[0].Columns[0] != "bucket" {
		t.Fatal("renaming a key operand changed the original baseline")
	}
	for _, name := range []string{"ID", "other\"BUCKET", "AMOUNT"} {
		bad := draft
		bad.Columns = append([]tableedit.Column(nil), draft.Columns...)
		bad.Columns[0].Name = name
		if _, err := tableedit.DuckDBReconstructionColumns(base, bad); err == nil {
			t.Fatal("case-insensitive collision allowed")
		}
	}
	yes, duplicate, missing := true, "BUCKET", "known"
	for _, change := range []tableedit.ColumnChange{
		{Name: "bucket", Drop: true}, {Name: "id", Nullable: &yes}, {Name: "unknown", RenameTo: &missing}, {Name: "id", RenameTo: &duplicate},
		{Name: "id", Default: &tableedit.Default{Kind: "none"}}, {Name: "label\"quoted", Nullable: &yes},
	} {
		d := tableedit.Draft{Changes: []tableedit.ColumnChange{change}, AuthoringVersion: 4, AllowDestructive: true}
		if _, err := tableedit.DuckDBReconstructionColumns(base, d); err == nil {
			t.Fatal("unreviewable column change accepted")
		}
	}
	for _, edit := range fixture.KeyChanges {
		if _, err := tableedit.DuckDBReconstructionColumns(base, edit); err != nil {
			t.Fatal("ordered key change failed", err)
		}
		base.Keys = tableedit.DuckDBReconstructionKeys(base, tableedit.DuckDBReconstructionKey(edit))
	}
	if len(base.Keys) != 3 || base.Keys[1].Name != "FOREIGN" || base.Keys[2].Name != "UNIQUE" || !reflect.DeepEqual(base.Keys[2].Columns, []string{"label\"quoted", "bucket"}) {
		t.Fatal("removing one constraint damaged another key")
	}
	if _, err := tableedit.DuckDBReconstructionColumns(base, draft); err == nil {
		t.Fatal("permitted dropping a protected column")
	}
}
