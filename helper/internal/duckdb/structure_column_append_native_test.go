//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

type columnAppendReceiptProbe struct {
	duckDBColumnAppendOwner
	loseAck func(reviewedTxCommand) bool
}

func (p columnAppendReceiptProbe) StructureApplySteps(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan) []tableedit.Execution {
	return []tableedit.Execution{p.applyColumnAppend(ctx, base, plan, p.loseAck)}
}

func TestDuckDBReviewedColumnAppendProvesRetainedRowsAndAcknowledgement(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(map[bool]string{false: "known", true: "lost COMMIT"}[lost], func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "append fixture.duckdb")
			if err := Create(ctx, path); err != nil {
				t.Fatal(err)
			}
			settings := connection(path)
			settings.DuckDB.ReviewedWrites = true
			settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
			ordinary, err := Open(ctx, settings)
			if err != nil {
				t.Fatal(err)
			}
			defer ordinary.Close()
			peer := ordinary.(*Session)
			managedFixtureSQL(t, peer.conn, `CREATE TABLE witness(id BIGINT PRIMARY KEY, amount BIGINT);
				INSERT INTO witness VALUES (-9223372036854775808,-9223372036854775808),(2,NULL),(9223372036854775807,9223372036854775807)`)
			settings.SessionPurpose = protocol.DuckDBColumnAppendPurpose
			opened, err := Open(ctx, settings)
			if err != nil {
				t.Fatal(err)
			}
			defer opened.Close()
			actor := columnAppendReceiptProbe{opened.(duckDBColumnAppendOwner), func(c reviewedTxCommand) bool {
				return lost && c == reviewedCommitCommand
			}}
			target := tableedit.Target{Schema: "main", Table: "witness"}
			const appended = `future"value`
			draft := tableedit.Draft{Columns: []tableedit.Column{{Name: appended, Type: tableedit.DataType{Kind: "bigint"},
				Nullable: true, Default: tableedit.Default{Kind: "none"}}}}
			var store tableedit.Store
			review := func() (*tableedit.Baseline, tableedit.Apply) {
				t.Helper()
				base, err := store.Load(ctx, actor, target)
				if err != nil || base.Baseline == nil || !base.Baseline.DuckDBColumnAppend {
					t.Fatal("native append could not load exact scope", err)
				}
				duplicate := draft
				duplicate.Columns = append([]tableedit.Column(nil), draft.Columns...)
				duplicate.Columns[0].Name = "ID"
				if _, err := store.PreviewContext(ctx, actor, base.Baseline.ID, duplicate); err == nil {
					t.Fatal("case-insensitive native duplicate could be reviewed")
				}
				preview, err := store.PreviewContext(ctx, actor, base.Baseline.ID, draft)
				if err != nil || preview.Plan == nil ||
					!reflect.DeepEqual(preview.Plan.SQL, []string{`ALTER TABLE "append fixture"."main"."witness" ADD COLUMN "future""value" BIGINT;`}) {
					t.Fatal("native append has no exact single-statement plan", err)
				}
				p := preview.Plan
				return base.Baseline, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: p.ID}
			}
			if !lost {
				_, stale := review()
				managedFixtureSQL(t, peer.conn, `UPDATE witness SET amount = 0 WHERE id = 2`)
				refused, err := store.Apply(ctx, actor, stale)
				if err != nil || refused.Outcome == nil || refused.Outcome.State != "failed" ||
					len(refused.Outcome.Steps) != 1 || refused.Outcome.Steps[0].State != "notStarted" || refused.Outcome.Observed != nil {
					t.Fatal("stale reviewed rows allowed dispatch", err)
				}
				managedFixtureSQL(t, peer.conn, `UPDATE witness SET amount = NULL WHERE id = 2`)
			}
			before, err := peer.readReviewedPayload(ctx, target, "BIGINT")
			if err != nil {
				t.Fatal(err)
			}
			gridSource := managedFixtureBrowse(t, peer, target.Table).Source
			if gridSource == nil {
				t.Fatal("the original two-column table had no Grid proof")
			}
			oldGrid := &protocol.ChangesRequest{Schema: target.Schema, Table: target.Table, SourceServerIdentity: gridSource.SourceServerIdentity,
				Columns: []protocol.SnapshotColumn{{Name: "id", Engine: "duckdb", NativeType: "BIGINT"}, {Name: "amount", Engine: "duckdb", NativeType: "BIGINT"}},
				Changes: []protocol.RowChange{{Kind: "update", Original: []protocol.CellValue{duckDBText("2"), {Kind: "null"}},
					Values: []protocol.ColumnAssignment{{Column: "amount", Value: duckDBText("5")}}}}}
			if reply := callReviewedChanges(t, peer, "preview", oldGrid); reply.Type != "query.result" {
				t.Fatal("could not arm the original Grid change before append", reply.Category)
			}
			original, apply := review()
			result, err := store.Apply(ctx, actor, apply)
			out := result.Outcome
			if err != nil || out == nil || out.ExecutionID != apply.ExecutionID || len(out.Steps) != 1 {
				t.Fatal("append lost original execution receipt", err)
			}
			if lost {
				if out.State != "outcomeUnknown" || out.Steps[0].State != "unknown" || out.Observed != nil ||
					out.RefreshError == "" || actor.TransactionStatus() != "unknown" {
					t.Fatal("lost COMMIT was converted into a known or observed result", out)
				}
			} else if out.State != "applied" || out.Steps[0].State != "applied" || out.Observed == nil ||
				out.Observed.NativeTargetID != original.NativeTargetID || out.Observed.Fingerprint == original.Fingerprint ||
				len(out.Observed.Columns) != 3 || out.Observed.Columns[2].Name != appended || !out.Observed.Columns[2].Nullable {
				t.Fatal("known COMMIT did not retain exact original identity and appended metadata", out)
			}
			after, err := peer.readReviewedPayloadWithAppend(ctx, target, "BIGINT", reviewedAppendedColumn{appended, "BIGINT"})
			if err != nil || !sameReviewedPayload(before, after) {
				t.Fatal("independent read did not preserve original integer bounds, NULLs, new NULLs and identity", err)
			}
			expectGridAfterReviewedStructureChange(t, peer, oldGrid, "BIGINT", "BIGINT", "BIGINT")
			if _, err := store.Apply(ctx, actor, apply); !errors.Is(err, tableedit.ErrStale) {
				t.Fatal("review remained replayable", err)
			}
			if !reflect.DeepEqual(store.Status().Outcome, out) {
				t.Fatal("retained receipt changed after independent observation")
			}
		})
	}
}

func TestDuckDBReviewedColumnAppendAcceptsTypedScalars(t *testing.T) {
	cases := []struct {
		typeHint tableedit.DataType
		native   string
	}{
		{tableedit.DataType{Kind: "integer"}, "INTEGER"},
		{tableedit.DataType{Kind: "boolean"}, "BOOLEAN"},
		{tableedit.DataType{Kind: "text"}, "VARCHAR"},
		{tableedit.DataType{Kind: "blob"}, "BLOB"},
		{tableedit.DataType{Kind: "numeric", Precision: 38, Scale: 38}, "DECIMAL(38,38)"},
	}
	for _, tc := range cases {
		t.Run(tc.native, func(t *testing.T) {
			ctx := t.Context()
			actor, peer := reviewedCreateOwners(t)
			actor.managedColumnAppend = true
			managedFixtureSQL(t, peer.conn, `CREATE TABLE witness(id BIGINT PRIMARY KEY, amount BIGINT);
				INSERT INTO witness VALUES (1, -9223372036854775808),(2,NULL)`)
			owner := duckDBColumnAppendOwner{actor}
			target := tableedit.Target{Schema: "main", Table: "witness"}
			var store tableedit.Store
			loaded, err := store.Load(ctx, owner, target)
			if err != nil || loaded.Baseline == nil {
				t.Fatal("load append source", err)
			}
			draft := tableedit.Draft{Columns: []tableedit.Column{{Name: "extra", Type: tc.typeHint,
				Nullable: true, Default: tableedit.Default{Kind: "none"}}}}
			preview, err := store.PreviewContext(ctx, owner, loaded.Baseline.ID, draft)
			if err != nil || preview.Plan == nil {
				t.Fatal("preview typed append", err)
			}
			before, err := peer.readReviewedPayload(ctx, target, "BIGINT")
			if err != nil {
				t.Fatal(err)
			}
			p := preview.Plan
			result, err := store.Apply(ctx, owner, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: p.ID})
			if err != nil || result.Outcome == nil || result.Outcome.State != "applied" || result.Outcome.Observed == nil ||
				len(result.Outcome.Observed.Columns) != 3 || result.Outcome.Observed.Columns[2].NativeType != tc.native {
				t.Fatalf("typed append did not return exact native observation: %+v (%v)", result.Outcome, err)
			}
			after, err := peer.readReviewedPayloadWithAppend(ctx, target, "BIGINT", reviewedAppendedColumn{"extra", tc.native})
			if err != nil || !sameReviewedPayload(before, after) {
				t.Fatal("typed append did not preserve rows with new native NULLs", err)
			}
		})
	}
}

func TestDuckDBReviewedColumnAppendRejectsOriginalDependencies(t *testing.T) {
	ctx := t.Context()
	actor, peer := reviewedCreateOwners(t)
	managedFixtureSQL(t, peer.conn, `CREATE TABLE witness(id BIGINT PRIMARY KEY, amount BIGINT);
		CREATE VIEW dependent AS SELECT * FROM witness`)
	owner := duckDBColumnAppendOwner{actor}
	actor.managedColumnAppend = true
	target := tableedit.Target{Schema: "main", Table: "witness"}
	if _, err := owner.StructureLoad(ctx, target); err == nil {
		t.Fatal("table with a dependent view admitted append")
	}
	managedFixtureSQL(t, peer.conn, `DROP VIEW dependent; CREATE INDEX existing ON witness(amount)`)
	if _, err := owner.StructureLoad(ctx, target); err == nil {
		t.Fatal("table with a secondary index admitted append")
	}
	managedFixtureSQL(t, peer.conn, `DROP INDEX existing; CREATE TABLE input(id BIGINT);
		CREATE TRIGGER populate AFTER INSERT ON input FOR EACH STATEMENT INSERT INTO witness VALUES (1, 42)`)
	if _, err := owner.StructureLoad(ctx, target); err == nil {
		t.Fatal("a trigger body that inserts into the table admitted append")
	}
}
