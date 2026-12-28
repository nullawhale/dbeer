package tableedit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestDuckDBBackfillRefusesNoncanonicalOrMixedIntent(t *testing.T) {
	for _, tc := range []struct {
		name, expression string
		typ              DataType
	}{
		{"escaping literal", "CAST('1' AS BIGINT) + current_setting('threads')", DataType{Kind: "bigint"}},
		{"extra expression", `COALESCE("a", current_setting('threads'), CAST('1' AS BIGINT))`, DataType{Kind: "bigint"}},
		{"malformed source", `COALESCE("a"b", CAST('1' AS BIGINT))`, DataType{Kind: "bigint"}},
		{"untyped SQL", "42", DataType{Kind: "bigint"}},
		{"overflow", "CAST('9223372036854775808' AS BIGINT)", DataType{Kind: "bigint"}},
		{"leading padding", "CAST('01' AS BIGINT)", DataType{Kind: "bigint"}},
		{"wrong integer width", "CAST('1' AS INTEGER)", DataType{Kind: "bigint"}},
		{"noncanonical boolean", "CAST('TRUE' AS BOOLEAN)", DataType{Kind: "boolean"}},
		{"decimal would round", "CAST('0.001' AS DECIMAL(8,2))", DataType{Kind: "numeric", Precision: 8, Scale: 2}},
		{"negative zero", "CAST('-0.00' AS DECIMAL(8,2))", DataType{Kind: "numeric", Precision: 8, Scale: 2}},
		{"unqualified decoder", "decode(from_hex(''))", DataType{Kind: "text"}},
		{"noncanonical hexadecimal", "system.main.decode(system.main.from_hex('C3A9'))", DataType{Kind: "text"}},
		{"invalid UTF-8", "system.main.decode(system.main.from_hex('c0af'))", DataType{Kind: "text"}},
		{"noncanonical base64", "system.main.from_base64('AP9=')", DataType{Kind: "blob"}},
		{"untrusted BLOB expression", "system.main.from_base64('YWJj' || '')", DataType{Kind: "blob"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			column := Column{Name: "fill", Type: tc.typ, Default: Default{Kind: "none"}}
			draft := Draft{Columns: []Column{column}, Backfills: []Backfill{{Column: column.Name, Expression: tc.expression}},
				AuthoringVersion: 5, Reconstruct: true, AllowDestructive: true}
			if !draft.Valid() || DuckDBReconstructionBackfill(draft) != nil || ValidDuckDBReconstructionDraft(draft) {
				t.Fatal("an otherwise valid expression escaped the dedicated DuckDB constant grammar")
			}
		})
	}
	value := DuckDBBackfill{Column: Column{Name: "fill", Type: DataType{Kind: "text"}, Default: Default{Kind: "none"}}}
	const stringBytes = (4096 - len(duckDBBackfillTextPrefix) - len("'))")) / 2
	value.Value = strings.Repeat("z", stringBytes)
	if expr := value.Expression(); len(expr) > 4096 || DuckDBReconstructionBackfill(value.Draft()) == nil {
		t.Fatal("constant at the existing reviewed expression cap was rejected")
	}
	mixed := value.Draft()
	mixed.ColumnOrder = []string{"fill", "id"}
	if ValidDuckDBReconstructionDraft(mixed) {
		t.Fatal("constant backfill could be mixed with reorder")
	}
	value.Value += "z"
	if value.Expression() != "" || ValidDuckDBReconstructionDraft(value.Draft()) {
		t.Fatal("constant above the reviewed expression cap was accepted")
	}
}

func TestDuckDBBackfillStoreGuardsExactSuffixAndTypedValue(t *testing.T) {
	ctx := context.Background()
	target := Target{Schema: "main", Table: "sample"}
	base := Baseline{Target: target, Engine: "duckdb", DuckDBCatalog: "fixture", DuckDBReconstruction: true,
		Scope: Fingerprint("scope"), Fingerprint: Fingerprint("before"), NativeTargetID: Fingerprint("original native table"),
		Columns: []ObservedColumn{{Name: "ID", NativeType: "BIGINT"}, {Name: "payload", NativeType: "VARCHAR", Nullable: true}},
		Keys:    []Key{{Name: "PRIMARY", Kind: "primary", Columns: []string{"ID"}}}, Limitations: []string{DuckDBReconstructionLimitation}}
	backfill := DuckDBBackfill{Column: Column{Name: "new", Type: DataType{Kind: "blob"}, Default: Default{Kind: "none"}}, Value: "AP8="}
	for _, source := range []string{"payload", "unknown", "ID"} {
		fill := backfill
		fill.Source = source
		if _, err := DuckDBReconstructionColumns(base, fill.Draft()); !errors.Is(err, ErrUnsupported) {
			t.Fatal("wrong-type or missing source column was accepted", err)
		}
	}
	bad := backfill
	bad.Column.Name = "id"
	if _, err := DuckDBReconstructionColumns(base, bad.Draft()); !errors.Is(err, ErrUnsupported) {
		t.Fatal("case-folded column collision was admitted", err)
	}
	full := base
	full.Columns = append([]ObservedColumn{}, base.Columns...)
	for len(full.Columns) < DuckDBCreateMaxColumns {
		full.Columns = append(full.Columns, ObservedColumn{Name: fmt.Sprintf("c%d", len(full.Columns)), NativeType: "BIGINT"})
	}
	if _, err := DuckDBReconstructionColumns(full, backfill.Draft()); !errors.Is(err, ErrUnsupported) {
		t.Fatal("backfill bypassed the 16-column limit", err)
	}
	columns, err := DuckDBReconstructionColumns(base, backfill.Draft())
	if err != nil || len(columns) != 3 || columns[2] != (ObservedColumn{Name: "new", NativeType: "BLOB"}) {
		t.Fatal("backfill did not retain the original order and exact required suffix", err)
	}
	for _, wrongNullability := range []bool{false, true} {
		after := base
		after.NativeTargetID, after.Fingerprint = Fingerprint("replacement native table"), Fingerprint("after")
		after.Columns = append([]ObservedColumn{}, columns...)
		after.Columns[2].Nullable = wrongNullability
		adapter := &duckDBReconstructionStoreFixture{base: base, execution: Execution{State: "applied", Observation: &after}}
		var store Store
		loaded, err := store.Load(ctx, adapter, target)
		if err != nil {
			t.Fatal(err)
		}
		order := []string{"ID", "payload", "new"}
		inaccurate := backfill
		inaccurate.Value = ""
		adapter.prepared = Prepared{SQL: []string{"reviewed aggregate"}, Risks: []string{DuckDBReconstructionRisk}, Reconstruction: &Reconstruction{
			Method: "duckdbReconstruction", TemporaryTable: DuckDBReconstructionStage(loaded.Baseline.ID), ColumnOrder: order,
			AdvancedDataProof: Fingerprint("source rows"), DuckDBBackfill: &inaccurate}}
		if _, err := store.Preview(adapter, loaded.Baseline.ID, backfill.Draft()); !errors.Is(err, ErrUnsupported) {
			t.Fatal("Store accepted a different typed constant than the reviewed draft", err)
		}
		adapter.prepared.Reconstruction.DuckDBBackfill = &backfill
		preview, err := store.Preview(adapter, loaded.Baseline.ID, backfill.Draft())
		if err != nil || !preview.Plan.Destructive || len(preview.Plan.SQL) != 1 {
			t.Fatal("valid backfill did not retain one destructive reviewed plan", err)
		}
		reply, err := store.Apply(ctx, adapter, Apply{PlanID: preview.Plan.ID, Digest: preview.Plan.Digest, ExecutionID: "attempt"})
		if err != nil || reply.Outcome.State != "applied" || (reply.Outcome.Observed != nil) == wrongNullability {
			t.Fatal("Store did not independently reconcile the required suffix after acknowledged completion", err)
		}
	}
}
