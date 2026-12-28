//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
	db "github.com/duckdb/duckdb-go-bindings"
)

type reviewedConversionStoreProbe struct {
	duckDBPayloadWidenOwner
	loseAck func(reviewedTxCommand) bool
}

func (p reviewedConversionStoreProbe) StructureApplySteps(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan) []tableedit.Execution {
	return []tableedit.Execution{p.applyDuckDBPayloadWiden(ctx, base, plan, p.loseAck)}
}

func reviewedPayloadWidenFixture(t *testing.T) (duckDBPayloadWidenOwner, *Session, tableedit.Target) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "native widen.duckdb")
	if err := Create(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	settings := connection(path)
	settings.DuckDB.ReviewedWrites = true
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
	opened, err := Open(t.Context(), settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(opened.Close)
	peer := opened.(*Session)
	settings.SessionPurpose = protocol.DuckDBPayloadWidenPurpose
	opened, err = Open(t.Context(), settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(opened.Close)
	actor := opened.(duckDBPayloadWidenOwner)
	managedFixtureSQL(t, peer.conn, `CREATE TABLE main.witness(id BIGINT PRIMARY KEY, amount BIGINT);
		INSERT INTO main.witness VALUES (1,-9223372036854775808),(2,9223372036854775807),(3,NULL)`)
	return actor, peer, tableedit.Target{Schema: "main", Table: "witness"}
}

func TestDuckDBPayloadConversionAggregatesAnUnknownStepWithoutReadback(t *testing.T) {
	actor, peer, target := reviewedPayloadWidenFixture(t)
	ctx := t.Context()
	original, err := peer.readReviewedPayload(ctx, target, "BIGINT")
	if err != nil {
		t.Fatal(err)
	}
	var store tableedit.Store
	owner := reviewedConversionStoreProbe{actor, func(command reviewedTxCommand) bool {
		return command == reviewedCommitCommand
	}}
	loaded, err := store.Load(ctx, owner, target)
	if err != nil {
		t.Fatal(err)
	}
	change := tableedit.Draft{Columns: []tableedit.Column{}, Changes: []tableedit.ColumnChange{{
		Name: "amount", Type: &tableedit.DataType{Kind: "numeric", Precision: 38},
	}}}
	preview, err := store.PreviewContext(ctx, owner, loaded.Baseline.ID, change)
	if err != nil || preview.Plan == nil || len(preview.Plan.SQL) != 1 || preview.Plan.Destructive {
		t.Fatal("the existing reviewed store refused the fixed widening intent", err)
	}
	apply := tableedit.Apply{PlanID: preview.Plan.ID, Digest: preview.Plan.Digest, ExecutionID: "conversion-review"}
	reply, err := store.Apply(ctx, owner, apply)
	if err != nil || reply.Outcome == nil || reply.Outcome.State != "outcomeUnknown" ||
		len(reply.Outcome.Steps) != 1 || reply.Outcome.Steps[0].State != "unknown" ||
		reply.Outcome.Observed != nil || actor.conn.Ptr != nil || actor.TransactionStatus() != "unknown" {
		t.Fatal("the original reviewed store confused step and aggregate acknowledgement", err)
	}
	if _, err := store.Apply(ctx, owner, apply); !errors.Is(err, tableedit.ErrStale) ||
		!reflect.DeepEqual(store.Status().Outcome, reply.Outcome) {
		t.Fatal("lost original COMMIT receipt was rewritten or replayable")
	}
	after, err := peer.readReviewedPayload(ctx, target, "DECIMAL(38,0)")
	if err != nil || !sameReviewedPayload(original, after) {
		t.Fatal("independent peer did not prove the actual exact durable conversion", err)
	}
}

func TestDuckDBPayloadConversionNativeAlterAndOldGridWriterCannotBothCommit(t *testing.T) {
	actor, peer := reviewedCreateOwners(t)
	ctx := t.Context()
	managedFixtureSQL(t, peer.conn, `CREATE TABLE main.witness(id BIGINT PRIMARY KEY, amount BIGINT);
		INSERT INTO main.witness VALUES (1,-9223372036854775808),(2,9223372036854775807),(3,NULL)`)
	target := tableedit.Target{Schema: "main", Table: "witness"}
	original, err := actor.readReviewedPayload(ctx, target, "BIGINT")
	if err != nil {
		t.Fatal(err)
	}
	plan := reviewedPayloadPlan(target, original)
	browse := managedFixtureBrowse(t, peer, "witness")
	if browse.Source == nil {
		t.Fatal("source does not have ordinary reviewed grid provenance")
	}
	request := &protocol.ChangesRequest{Schema: "main", Table: "witness", SourceServerIdentity: browse.Source.SourceServerIdentity,
		Columns: []protocol.SnapshotColumn{{Name: "id", Engine: "duckdb", NativeType: "BIGINT"}, {Name: "amount", Engine: "duckdb", NativeType: "BIGINT"}},
		Changes: []protocol.RowChange{{Kind: "update", Original: []protocol.CellValue{duckDBText("3"), {Kind: "null"}},
			Values: []protocol.ColumnAssignment{{Column: "amount", Value: duckDBText("5")}}}}}
	if reply := callReviewedChanges(t, peer, "preview", request); reply.Type != "query.result" {
		t.Fatal("could not arm exact old grid update", reply.Category)
	}
	tx := &reviewedTransaction{owner: actor.conn, catalog: original.table.target.Catalog,
		plan: []reviewedStatement{{sql: plan.sql, kind: db.StatementTypeAlter}}, receipt: reviewedTxReceipt{State: reviewedTxArmed}}
	if err := tx.Begin(ctx); err != nil {
		t.Fatal(err)
	}
	fresh, err := actor.observeReviewedPayload(ctx, target, "BIGINT")
	if err != nil || fresh.digest() != plan.digest || tx.ApplyNext(ctx) != nil {
		t.Fatal("could not establish exact staged native ALTER", err)
	}
	staged, err := actor.observeReviewedPayload(ctx, target, "DECIMAL(38,0)")
	if err != nil || !sameReviewedPayload(original, staged) {
		t.Fatal("staged conversion changed retained rows", err)
	}
	if r := callReviewedChanges(t, peer, "apply", request); r.Type != "error" || r.OutcomeUnknown || !r.Connected {
		t.Fatal("old grid write was not positively fenced by in-flight ALTER", r.Type, r.Category)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal("ordinary rejected write interfered with the conversion", err)
	}
	after, err := peer.readReviewedPayload(ctx, target, "DECIMAL(38,0)")
	if err != nil || !sameReviewedPayload(original, after) {
		t.Fatal("durable result differed after competing old-row write", err)
	}
	expectGridAfterReviewedStructureChange(t, peer, request, "BIGINT", "DECIMAL(38,0)")
}

func expectGridAfterReviewedStructureChange(t *testing.T, peer *Session, old *protocol.ChangesRequest, nativeTypes ...string) {
	t.Helper()
	if stale := callReviewedChanges(t, peer, "apply", old); stale.Category != "conflict" || !stale.SQLNotExecuted || stale.OutcomeUnknown {
		t.Fatal("an old Grid source could apply after the native table shape changed", stale.Category)
	}
	source := managedFixtureBrowse(t, peer, old.Table).Source
	if (source != nil) != TypedReviewedRowsAvailable() {
		t.Fatal("new Grid proof did not match the native typed row capability")
	}
	if source == nil {
		return
	}
	if source.SourceServerIdentity == old.SourceServerIdentity || len(source.Columns) != len(nativeTypes) {
		t.Fatal("the new native shape inherited the old Grid source proof")
	}
	for i, nativeType := range nativeTypes {
		if source.Columns[i].NativeType != nativeType {
			t.Fatalf("new Grid proof changed native column %d", i)
		}
	}
	oldShape := *old
	oldShape.SourceServerIdentity = source.SourceServerIdentity
	if stale := callReviewedChanges(t, peer, "preview", &oldShape); stale.Category != "validation" || !stale.SQLNotExecuted {
		t.Fatal("a current source identity accepted old column snapshots", stale.Category)
	}
}

func TestDuckDBPayloadConversionPlainShapeAndAcknowledgedPathDrift(t *testing.T) {
	actor, peer := reviewedCreateOwners(t)
	ctx := t.Context()
	managedFixtureSQL(t, peer.conn, `CREATE TABLE witness (id BIGINT PRIMARY KEY, amount BIGINT);
		INSERT INTO witness VALUES (-1,-9223372036854775808),(0,NULL),(1,9223372036854775807)`)
	target := tableedit.Target{Schema: "main", Table: "witness"}
	for _, test := range []struct{ name, add, remove string }{
		{"table comment", "COMMENT ON TABLE witness IS 'keep'", "COMMENT ON TABLE witness IS NULL"},
		{"column comment", "COMMENT ON COLUMN witness.amount IS 'keep'", "COMMENT ON COLUMN witness.amount IS NULL"},
		{"named type", "CREATE TYPE external_bigint AS BIGINT", "DROP TYPE external_bigint"},
	} {
		t.Run(test.name, func(t *testing.T) {
			managedFixtureSQL(t, peer.conn, test.add)
			if _, err := actor.readReviewedPayload(ctx, target, "BIGINT"); err == nil {
				t.Fatal("unsupported metadata unexpectedly reached conversion Preview")
			}
			managedFixtureSQL(t, peer.conn, test.remove)
		})
	}
	original, err := actor.readReviewedPayload(ctx, target, "BIGINT")
	if err != nil {
		t.Fatal(err)
	}
	forward := reviewedPayloadPlan(target, original)
	moved := filepath.Join(filepath.Dir(actor.selected), "moved.duckdb")
	outcome := actor.applyReviewedPayloadConversion(ctx, forward, func(command reviewedTxCommand) bool {
		if command == reviewedCommitCommand {
			if err := os.Rename(actor.selected, moved); err != nil {
				t.Fatal(err)
			}
		}
		return false
	})
	if outcome.State != "applied" || outcome.Observation != nil || outcome.Message == "" || actor.conn.Ptr != nil {
		t.Fatal("acknowledged conversion on the original path lost its disposition")
	}
	if err := os.Rename(moved, actor.selected); err != nil {
		t.Fatal(err)
	}
	current, err := peer.readReviewedPayload(ctx, target, "DECIMAL(38,0)")
	if err != nil || !sameReviewedPayload(original, current) {
		t.Fatal("independent owner could not reconcile the known conversion after path drift", err)
	}
}

func TestDuckDBPayloadConversionRefusesPeerCommitAfterOriginalWitness(t *testing.T) {
	actor, peer := reviewedCreateOwners(t)
	ctx := t.Context()
	managedFixtureSQL(t, peer.conn, `CREATE TABLE main.witness(id BIGINT PRIMARY KEY, amount BIGINT);
		INSERT INTO main.witness VALUES (1,7),(2,NULL)`)
	target := tableedit.Target{Schema: "main", Table: "witness"}
	before, err := actor.readReviewedPayload(ctx, target, "BIGINT")
	if err != nil {
		t.Fatal(err)
	}
	plan := reviewedPayloadPlan(target, before)
	tx := &reviewedTransaction{owner: actor.conn, catalog: before.table.target.Catalog,
		plan: []reviewedStatement{{sql: plan.sql, kind: db.StatementTypeAlter}}, receipt: reviewedTxReceipt{State: reviewedTxArmed}}
	if err := tx.Begin(ctx); err != nil {
		t.Fatal(err)
	}
	fresh, err := actor.observeReviewedPayload(ctx, target, "BIGINT")
	if err != nil || fresh.digest() != plan.digest {
		t.Fatal("could not establish in-transaction original witness", err)
	}
	managedFixtureSQL(t, peer.conn, `UPDATE main.witness SET amount=8 WHERE id=1`)
	if err := tx.ApplyNext(ctx); err == nil {
		staged, observeErr := actor.observeReviewedPayload(ctx, target, "DECIMAL(38,0)")
		if observeErr == nil && sameReviewedPayload(fresh, staged) {
			t.Fatal("ALTER can stage an older value after a peer commits to the same table")
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	current, err := peer.readReviewedPayload(ctx, target, "BIGINT")
	if err != nil || current.rows[0].Value != "8" {
		t.Fatal("rollback did not preserve the independently acknowledged update", err)
	}
}

func TestDuckDBPayloadWidenStaleReviewAndKnownObservation(t *testing.T) {
	actor, peer, target := reviewedPayloadWidenFixture(t)
	ctx := t.Context()
	var store tableedit.Store
	prepare := func() (*tableedit.Baseline, tableedit.Apply) {
		t.Helper()
		base, err := store.Load(ctx, actor, target)
		if err != nil || base.Baseline == nil || !base.Baseline.DuckDBPayloadWiden {
			t.Fatal("could not load exact widening scope", err)
		}
		draft := tableedit.Draft{Changes: []tableedit.ColumnChange{{Name: "amount", Type: &tableedit.DataType{Kind: "numeric", Precision: 38}}}}
		preview, err := store.PreviewContext(ctx, actor, base.Baseline.ID, draft)
		if err != nil || preview.Plan == nil {
			t.Fatal("could not preserve a typed widening review", err)
		}
		p := preview.Plan
		return base.Baseline, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: p.ID}
	}
	_, stale := prepare()
	managedFixtureSQL(t, peer.conn, `UPDATE main.witness SET amount = 0 WHERE id = 3`)
	reply, err := store.Apply(ctx, actor, stale)
	if err != nil || reply.Outcome == nil || reply.Outcome.State != "failed" ||
		len(reply.Outcome.Steps) != 1 || reply.Outcome.Steps[0].State != "notStarted" || reply.Outcome.Observed != nil {
		t.Fatal("stale original row allowed dispatch or observation", err)
	}
	managedFixtureSQL(t, peer.conn, `UPDATE main.witness SET amount = NULL WHERE id = 3`)
	before, err := peer.readReviewedPayload(ctx, target, "BIGINT")
	if err != nil {
		t.Fatal(err)
	}
	original, ready := prepare()
	reply, err = store.Apply(ctx, actor, ready)
	if err != nil || reply.Outcome == nil || reply.Outcome.State != "applied" || reply.Outcome.Observed == nil {
		t.Fatal("known native acknowledgement lacked durable observation", err)
	}
	after := reply.Outcome.Observed
	if after.NativeTargetID != original.NativeTargetID || after.Fingerprint == original.Fingerprint ||
		after.Columns[0] != original.Columns[0] || after.Columns[1].NativeType != widenedDuckDBPayloadType || !after.Columns[1].Nullable {
		t.Fatal("changed native type lost original table lineage")
	}
	independent, err := peer.readReviewedPayload(ctx, target, widenedDuckDBPayloadType)
	if err != nil || !sameReviewedPayload(before, independent) {
		t.Fatal("independent owner did not verify exact original endpoints and NULL", err)
	}
	if _, err := actor.StructureLoad(ctx, target); err == nil {
		t.Fatal("already widened storage admitted a new review")
	}
	if !reflect.DeepEqual(reply.Outcome, store.Status().Outcome) {
		t.Fatal("read-only current inspection replaced the original receipt")
	}
}

func TestDuckDBPayloadWidenRefusesUnsupportedCatalogAndRowBound(t *testing.T) {
	actor, peer, target := reviewedPayloadWidenFixture(t)
	ctx := t.Context()
	for _, test := range []struct{ name, table, sql string }{
		{"not-null payload", "required_value", "CREATE TABLE required_value(id BIGINT PRIMARY KEY, amount BIGINT NOT NULL)"},
		{"default", "with_default", "CREATE TABLE with_default(id BIGINT PRIMARY KEY, amount BIGINT DEFAULT 0)"},
		{"foreign key", "with_fk", "CREATE TABLE with_fk(id BIGINT PRIMARY KEY, amount BIGINT REFERENCES witness(id))"},
		{"generated", "with_expression", "CREATE TABLE with_expression(id BIGINT PRIMARY KEY, amount BIGINT GENERATED ALWAYS AS (id + 1))"},
		{"extra column", "extra", "CREATE TABLE extra(id BIGINT PRIMARY KEY, amount BIGINT, other BIGINT)"},
		{"explicit index", "indexed", "CREATE TABLE indexed(id BIGINT PRIMARY KEY, amount BIGINT); CREATE INDEX amount_index ON indexed(amount)"},
		{"row bound", "oversize", "CREATE TABLE oversize(id BIGINT PRIMARY KEY, amount BIGINT); INSERT INTO oversize SELECT i, i FROM range(1001) t(i)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			managedFixtureSQL(t, peer.conn, test.sql)
			selected := tableedit.Target{Schema: "main", Table: test.table}
			if _, err := actor.StructureLoad(ctx, selected); err == nil {
				t.Fatal("unsupported native table supplied a widening review")
			}
		})
	}
	if _, err := actor.StructureLoad(ctx, target); err == nil {
		t.Fatal("new incoming foreign key did not invalidate the selected parent")
	}
}
