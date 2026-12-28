//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

type columnRenameReceiptProbe struct{ duckDBColumnRenameOwner }

func (p columnRenameReceiptProbe) StructureApplySteps(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan) []tableedit.Execution {
	return []tableedit.Execution{p.applyColumnRename(ctx, base, plan, func(command reviewedTxCommand) bool {
		return command == reviewedCommitCommand
	})}
}

func TestDuckDBReviewedColumnRenameRetainsNativeLineageAndExactValues(t *testing.T) {
	for _, scenario := range []string{"known", "lost-COMMIT", "stale-rows"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			_, peer := reviewedCreateOwners(t)
			managedFixtureSQL(t, peer.conn, `CREATE TABLE witness(amount BIGINT, id BIGINT PRIMARY KEY);
				INSERT INTO witness VALUES (-9223372036854775808,1),(9223372036854775807,2),(NULL,3)`)
			settings := connection(peer.selected)
			settings.DuckDB.ReviewedWrites = true
			settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
			settings.SessionPurpose = protocol.DuckDBColumnRenamePurpose
			native, err := Open(ctx, settings)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(native.Close)
			owner, ok := native.(duckDBColumnRenameOwner)
			if !ok || !owner.SupportsReviewedColumnRename() || owner.SupportsReviewedColumnAppend() || peer.SupportsReviewedColumnRename() {
				t.Fatal("rename did not open an independent scoped owner")
			}
			var store tableedit.Store
			var adapter tableedit.Adapter = owner
			if scenario == "lost-COMMIT" {
				adapter = columnRenameReceiptProbe{owner}
			}
			target := tableedit.Target{Schema: "main", Table: "witness"}
			before, err := peer.readReviewedPayload(ctx, target, "BIGINT")
			if err != nil {
				t.Fatal(err)
			}
			loaded, err := store.Load(ctx, adapter, target)
			if err != nil || loaded.Baseline == nil {
				t.Fatal("could not load exact reviewed baseline", err)
			}
			draft := func(oldName, newName string) tableedit.Draft {
				return tableedit.Draft{Columns: []tableedit.Column{}, Changes: []tableedit.ColumnChange{{Name: oldName, RenameTo: &newName}}, AuthoringVersion: 2}
			}
			if _, err := store.Preview(adapter, loaded.Baseline.ID, draft("amount", "ID")); !errors.Is(err, tableedit.ErrUnsupported) {
				t.Fatal("rename admitted a case alias of the key", err)
			}
			if _, err := store.Preview(adapter, loaded.Baseline.ID, draft("id", "other")); !errors.Is(err, tableedit.ErrUnsupported) {
				t.Fatal("rename admitted the primary key", err)
			}
			const renamed = `new "amount`
			preview, err := store.Preview(adapter, loaded.Baseline.ID, draft("amount", renamed))
			want := `ALTER TABLE "reviewed structure"."main"."witness" RENAME COLUMN "amount" TO "new ""amount";`
			if err != nil || preview.Plan == nil || !reflect.DeepEqual(preview.Plan.SQL, []string{want}) {
				t.Fatal("rename did not render the exact quoted single statement", err)
			}
			if scenario == "stale-rows" {
				managedFixtureSQL(t, peer.conn, `UPDATE witness SET amount=7 WHERE id=1`)
			}
			invocation := tableedit.Apply{PlanID: preview.Plan.ID, Digest: preview.Plan.Digest, ExecutionID: "rename"}
			reply, err := store.Apply(ctx, adapter, invocation)
			if err != nil || reply.Outcome == nil {
				t.Fatal("missing immutable rename receipt", err)
			}
			after, err := peer.readReviewedPayload(ctx, target, "BIGINT")
			if err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "known":
				observed := reply.Outcome.Observed
				if reply.Outcome.State != "applied" || observed == nil ||
					observed.NativeTargetID != loaded.Baseline.NativeTargetID || observed.Columns[0].Name != renamed ||
					!sameRenamedDuckDBPayload(before, after, renamed) {
					t.Fatal("rename did not attest exact persisted names, key and row values")
				}
			case "lost-COMMIT":
				if reply.Outcome.State != "outcomeUnknown" || reply.Outcome.Observed != nil || owner.SupportsReviewedColumnRename() ||
					!sameRenamedDuckDBPayload(before, after, renamed) {
					t.Fatal("lost COMMIT did not retain uncertainty while the peer saw the native change")
				}
			case "stale-rows":
				if reply.Outcome.State != "failed" || reply.Outcome.Steps[0].State != "notStarted" ||
					after.table.target.Value != "amount" || after.rows[0].Value != "7" {
					t.Fatal("rename changed stale original rows or schema")
				}
			}
			if _, err := store.Apply(ctx, adapter, invocation); !errors.Is(err, tableedit.ErrStale) || !reflect.DeepEqual(store.Status().Outcome, reply.Outcome) {
				t.Fatal("rename replayed or lost its original status", err)
			}
		})
	}
}
