package tableedit

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

type duckDBReconstructionStoreFixture struct {
	fake
	base      Baseline
	prepared  Prepared
	execution Execution
}

func (f *duckDBReconstructionStoreFixture) StructureLoad(context.Context, Target) (Baseline, error) {
	return f.base, nil
}

func (f *duckDBReconstructionStoreFixture) StructurePrepare(context.Context, Baseline, Draft) (Prepared, error) {
	return f.prepared, nil
}

func (f *duckDBReconstructionStoreFixture) StructureApplySteps(context.Context, Baseline, Plan) []Execution {
	f.calls++
	return []Execution{f.execution}
}

func TestDuckDBReconstructionStoreRetainsExactAggregateEvidence(t *testing.T) {
	ctx := context.Background()
	target := Target{Schema: "main", Table: "sample"}
	base := Baseline{Target: target, Engine: "duckdb", DuckDBCatalog: "fixture", DuckDBReconstruction: true,
		Scope: Fingerprint("scope"), Fingerprint: Fingerprint("before"), NativeTargetID: Fingerprint("original native table"),
		Columns: []ObservedColumn{{Name: "id", NativeType: "BIGINT"}, {Name: "café", NativeType: "BLOB", Nullable: true}},
		Keys:    []Key{{Name: "PRIMARY", Kind: "primary", Columns: []string{"id"}}}, Limitations: []string{DuckDBReconstructionLimitation}}
	order := []string{"café", "id"}
	draft := Draft{AuthoringVersion: 5, Reconstruct: true, AllowDestructive: true, ColumnOrder: order}
	columns, err := DuckDBReconstructionColumns(base, draft)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, state, terminal string
		newIdentity, observed bool
	}{
		{"exact acknowledgement", "applied", "applied", true, true},
		{"unchanged native identity", "applied", "applied", false, false},
		{"lost acknowledgement despite matching observation", "unknown", "outcomeUnknown", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observed := base
			observed.Columns, observed.Fingerprint = columns, Fingerprint("after")
			if tc.newIdentity {
				observed.NativeTargetID = Fingerprint("replacement native table")
			}
			adapter := &duckDBReconstructionStoreFixture{base: base, execution: Execution{State: tc.state, Observation: &observed}}
			var store Store
			loaded, err := store.Load(ctx, adapter, target)
			if err != nil {
				t.Fatal(err)
			}
			id := loaded.Baseline.ID
			proof := &Reconstruction{Method: "duckdbReconstruction", TemporaryTable: DuckDBReconstructionStage(id),
				ColumnOrder: order, AdvancedDataProof: Fingerprint("exact source values")}
			adapter.prepared = Prepared{SQL: []string{"synthetic step", "synthetic extra step"},
				Risks: []string{DuckDBReconstructionRisk}, Reconstruction: proof}
			if _, err := store.Preview(adapter, id, draft); !errors.Is(err, ErrUnsupported) {
				t.Fatal("reconstruction accepted multiple visible terminal steps", err)
			}
			adapter.prepared.SQL = []string{"synthetic aggregate native transaction"}
			preview, err := store.Preview(adapter, id, draft)
			if err != nil || !preview.Plan.Destructive || adapter.calls != 0 {
				t.Fatal("reconstruction preview changed the table or omitted its destructive effect", err)
			}
			invocation := Apply{PlanID: preview.Plan.ID, Digest: preview.Plan.Digest, ExecutionID: "attempt"}
			result, err := store.Apply(ctx, adapter, invocation)
			if err != nil || result.Outcome.State != tc.terminal || len(result.Outcome.Steps) != 1 ||
				result.Outcome.Steps[0].State != tc.state || (result.Outcome.Observed != nil) != tc.observed ||
				(result.Outcome.RefreshError == "") != tc.observed || !reflect.DeepEqual(store.Status(), result) {
				t.Fatal("reconstruction lost its exact aggregate terminal receipt", err)
			}
			if _, err := store.Apply(ctx, adapter, invocation); !errors.Is(err, ErrStale) || adapter.calls != 1 {
				t.Fatal("the retained reconstruction was reusable", err)
			}
		})
	}
}
