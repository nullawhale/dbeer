package mariadb

import (
	"context"
	"reflect"
	"testing"

	"dbeer/helper/internal/tableedit"
)

func TestMariaDBReviewedMixedReorderLive(t *testing.T) {
	owner := schemaNativeAdmin(t)
	peer := dataIntegrationSession(t)
	ctx := context.Background()
	target, qualified, create, insert := mariaDBMixedRebuildFixture(t)
	defer dataRun(t, peer, "DROP TABLE IF EXISTS "+qualified)
	reset := func() {
		t.Helper()
		dataRun(t, peer, "DROP TABLE IF EXISTS "+qualified)
		dataRun(t, peer, create)
		dataRun(t, peer, insert)
	}
	var store tableedit.Store
	load := func() tableedit.Baseline {
		t.Helper()
		reply, err := store.Load(ctx, owner, target)
		if err != nil || reply.Baseline == nil || !reply.Baseline.CandidateMariaDBMixedRebuild ||
			reply.Baseline.NativeTargetID == "" || reply.Baseline.CandidateMariaDBNumericRebuild {
			t.Fatalf("expected the dedicated mixed source: %v", err)
		}
		return *reply.Baseline
	}
	order := []string{"id", "bytes", "short_text", "long_text", "amount"}
	draft := tableedit.Draft{AuthoringVersion: 5, AllowDestructive: true, ColumnOrder: order, MariaDBMixedRebuild: true}
	review := func(source tableedit.Baseline) tableedit.Plan {
		t.Helper()
		reply, err := store.PreviewContext(ctx, owner, source.ID, draft)
		if err != nil || reply.Plan == nil || reply.Plan.Reconstruction == nil ||
			reply.Plan.Reconstruction.Method != mariaDBMixedReorderMethod || !reply.Plan.Destructive ||
			len(reply.Plan.Conditions) != 1 || !reply.Plan.Conditions[0].MariaDBMixedRebuild ||
			len(reply.Plan.SQL) != 1 {
			t.Fatalf("expected one scoped reorder plan: %v", err)
		}
		clause, ok := mariaDBReorderOriginalClause(source, "bytes")
		expected := mariaDBDDLPrefix + "ALTER TABLE " + qualified + " MODIFY COLUMN " + clause + " AFTER `id`" + mariaDBNumericReorderSuffix
		if !ok || reply.Plan.SQL[0] != expected {
			t.Fatal("preview failed to preserve the exact source clause and chosen position")
		}
		return *reply.Plan
	}
	apply := func(plan tableedit.Plan) *tableedit.Outcome {
		t.Helper()
		reply, err := store.Apply(ctx, mariaDBRebuildApplyOwner{owner, t}, tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()})
		if err != nil || reply.Outcome == nil || len(reply.Outcome.Steps) != 1 {
			t.Fatalf("original owner did not retain a physical reorder receipt: %v", err)
		}
		return reply.Outcome
	}
	reset()
	original := load()
	ordinary := draft
	ordinary.MariaDBMixedRebuild = false
	independent := draft
	independent.ColumnOrder = []string{"amount", "id", "short_text", "long_text", "bytes"}
	combined := draft
	combined.Reconstruct = true
	for _, refused := range []tableedit.Draft{ordinary, independent, combined} {
		if reply, err := store.PreviewContext(ctx, owner, original.ID, refused); err == nil || reply.Plan != nil {
			t.Fatal("a markerless, indexed-column or combined reconstruction created a plan")
		}
	}
	plan := review(original)
	owner.structureExecuteOverride = func(execute func() error) error {
		reset()
		return execute()
	}
	stale := apply(plan)
	owner.structureExecuteOverride = nil
	if stale.Steps[0].State != "notStarted" || stale.Observed != nil {
		t.Fatal("a replacement inherited authority to reorder the original table")
	}
	current := load()
	if current.Fingerprint != original.Fingerprint || current.NativeTargetID == original.NativeTargetID {
		t.Fatal("replacement did not reproduce the same definition with a different physical identity")
	}
	plan = review(current)
	retained := dataRun(t, peer, "SELECT id,HEX(short_text),HEX(long_text),HEX(bytes),CAST(amount AS CHAR) FROM "+qualified+" ORDER BY id").Rows
	applied := apply(plan)
	if applied.State != "applied" || applied.Observed == nil || applied.Observed.NativeTargetID == current.NativeTargetID ||
		applied.RefreshError != "" || !tableedit.VerifyColumnOrder(current, *applied.Observed, order, false) ||
		!reflect.DeepEqual(retained, dataRun(t, peer, "SELECT id,HEX(short_text),HEX(long_text),HEX(bytes),CAST(amount AS CHAR) FROM "+qualified+" ORDER BY id").Rows) {
		t.Fatal("locked native reorder did not retain the exact result, new identity and source data")
	}
	if status := store.Status().Outcome; !reflect.DeepEqual(status, applied) {
		t.Fatal("Status changed the original acknowledged receipt")
	}
}
