//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	db "github.com/duckdb/duckdb-go-bindings"
)

var reviewedFixtureTarget = reviewedWriteTarget{Catalog: "reviewed", Schema: "main", Table: `n"rows`, Key: "id", Value: "n"}

func openReviewedFixture(t *testing.T) (*db.Connection, *db.Connection) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "reviewed.duckdb")
	var config db.Config
	if db.CreateConfig(&config) != db.StateSuccess {
		t.Fatal("native config unavailable")
	}
	defer db.DestroyConfig(&config)
	for _, entry := range [][2]string{{"access_mode", "READ_WRITE"}, {"max_temp_directory_size", "0B"},
		{"allow_unsigned_extensions", "false"}, {"allow_community_extensions", "false"},
		{"autoinstall_known_extensions", "false"}, {"autoload_known_extensions", "false"},
		{"enable_external_access", "false"}, {"lock_configuration", "true"}} {
		if db.SetConfig(config, entry[0], entry[1]) != db.StateSuccess {
			t.Fatalf("native option unavailable: %s", entry[0])
		}
	}
	var database db.Database
	var message string
	if db.OpenExt(path, &database, config, &message) != db.StateSuccess {
		t.Fatal("native fixture unavailable")
	}
	t.Cleanup(func() { db.Close(&database) })
	a, b := new(db.Connection), new(db.Connection)
	for _, owner := range []*db.Connection{a, b} {
		if db.Connect(database, owner) != db.StateSuccess {
			t.Fatal("native fixture owner unavailable")
		}
		t.Cleanup(func() { db.Disconnect(owner) })
	}
	if a.Ptr == b.Ptr {
		t.Fatal("fixture requires two physical owners")
	}
	var result db.Result
	defer db.DestroyResult(&result)
	if db.Query(*a, `CREATE TABLE "n""rows" (id BIGINT PRIMARY KEY, n BIGINT CHECK(n >= 0));
		INSERT INTO "n""rows" VALUES (1,10), (2,NULL), (3,30);
		CREATE OR REPLACE MACRO main.current_setting(setting_key) AS 77;
		CREATE OR REPLACE MACRO main.current_database() AS 'different'`, &result) != db.StateSuccess {
		t.Fatal("native fixture seed failed")
	}
	return a, b
}

func TestReviewedDuckDBWriteRequiresSelectedNativeOwner(t *testing.T) {
	a, b := openReviewedFixture(t)
	wrong := reviewedFixtureTarget
	wrong.Catalog = "REVIEWED" // DuckDB accepts this in SQL, but it is not the reviewed physical name.
	tx, err := newReviewedTransaction(*a, wrong, []reviewedWrite{reviewUpdate(1, 10, 19)})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Begin(t.Context()); !errors.Is(err, errReviewedWriteOwner) || tx.Status().State != reviewedTxRefused || tx.Status().Begin.Dispatched {
		t.Fatal("different catalog identity reached BEGIN")
	}
	after := startReviewedFixture(t, a, reviewUpdate(1, 10, 19))
	mustReviewed(t, func() error { return after.ApplyNext(t.Context()) })
	mustReviewed(t, func() error { return after.Rollback(t.Context()) })
	assertReviewedRow(t, b, 1, reviewedInt(10), true)

	file := fixedFixture(t, `CREATE TABLE sample(id BIGINT PRIMARY KEY, n BIGINT)`)
	readonly := openFixedFixture(t, file)
	wrong = reviewedWriteTarget{"fixed", "main", "sample", "id", "n"}
	tx, err = newReviewedTransaction(readonly, wrong, []reviewedWrite{{Kind: reviewedInsert, Key: 1, After: reviewedInt(2)}})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Begin(t.Context()); !errors.Is(err, errReviewedWriteOwner) || tx.Status().State != reviewedTxRefused || tx.Status().Begin.Dispatched ||
		!errors.Is(tx.ApplyNext(t.Context()), errReviewedWritePhase) || !proveRawReadOnly(readonly) {
		t.Fatal("native READ_ONLY owner acquired a write transaction")
	}
}

func reviewedInt(i int64) reviewedNullableInt { return reviewedNullableInt{Value: i} }
func reviewedNull() reviewedNullableInt       { return reviewedNullableInt{Null: true} }

func reviewUpdate(id, before, after int64) reviewedWrite {
	return reviewedWrite{Kind: reviewedUpdate, Key: id, Before: reviewedInt(before), After: reviewedInt(after)}
}

func startReviewedFixture(t *testing.T, owner *db.Connection, steps ...reviewedWrite) *reviewedTransaction {
	t.Helper()
	tx, err := newReviewedTransaction(*owner, reviewedFixtureTarget, steps)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Begin(t.Context()); err != nil {
		t.Fatalf("begin failed: %v, %+v", err, tx.Status())
	}
	return tx
}

func mustReviewed(t *testing.T, action func() error) {
	t.Helper()
	if err := action(); err != nil {
		t.Fatal(err)
	}
}

func assertReviewedRow(t *testing.T, owner *db.Connection, id int64, expect reviewedNullableInt, present bool) {
	t.Helper()
	var plan db.PreparedStatement
	defer db.DestroyPrepare(&plan)
	if db.Prepare(*owner, `SELECT CASE WHEN n IS NULL THEN 1 ELSE 0 END AS is_null, COALESCE(n, 0) FROM "n""rows" WHERE id=?`, &plan) != db.StateSuccess ||
		db.BindInt64(plan, 1, id) != db.StateSuccess {
		t.Fatal("fixture observation could not prepare")
	}
	var result db.Result
	defer db.DestroyResult(&result)
	if db.ExecutePrepared(plan, &result) != db.StateSuccess {
		t.Fatalf("fixture observation returned native error %d", db.ResultErrorType(&result))
	}
	chunk := db.FetchChunk(result)
	defer db.DestroyDataChunk(&chunk)
	if !present {
		if chunk.Ptr != nil && db.DataChunkGetSize(chunk) != 0 {
			t.Fatal("fixture row unexpectedly exists")
		}
		return
	}
	if chunk.Ptr == nil || db.DataChunkGetSize(chunk) != 1 {
		t.Fatal("fixture row absent or duplicated")
	}
	marker, err := rawAt[int32](db.DataChunkGetVector(chunk, 0), 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	value, err := rawAt[int64](db.DataChunkGetVector(chunk, 1), 0, 1)
	if err != nil || *value != expect.Value || (*marker == 1) != expect.Null {
		t.Fatal("committed or pending fixture row differs")
	}
}

func TestReviewedDuckDBWriteExactCountsIsolationAndCommit(t *testing.T) {
	a, b := openReviewedFixture(t)
	ctx := t.Context()
	writes := []reviewedWrite{reviewUpdate(1, 10, 10), {Kind: reviewedUpdate, Key: 2, Before: reviewedNull(), After: reviewedInt(7)},
		{Kind: reviewedInsert, Key: 4, After: reviewedNull()}, {Kind: reviewedDelete, Key: 3, Before: reviewedInt(30)}}
	tx, err := newReviewedTransaction(*a, reviewedFixtureTarget, writes)
	if err != nil {
		t.Fatal(err)
	}
	writes[0].After = reviewedInt(91)
	mustReviewed(t, func() error { return tx.Begin(ctx) })
	if !errors.Is(tx.Begin(ctx), errReviewedWritePhase) || !errors.Is(tx.Commit(ctx), errReviewedWritePhase) {
		t.Fatal("unreviewed BEGIN or early COMMIT admitted")
	}
	for range writes {
		mustReviewed(t, func() error { return tx.ApplyNext(ctx) })
	}
	if !errors.Is(tx.ApplyNext(ctx), errReviewedWritePhase) {
		t.Fatal("approved rows were replayable")
	}
	before := tx.Status()
	if before.State != reviewedTxActive || len(before.Steps) != 4 || before.Commit.Dispatched {
		t.Fatal("uncommitted result was claimed as committed")
	}
	for _, step := range before.Steps {
		if step.Ack != reviewedAcknowledged || !step.Dispatched || !step.CountKnown || step.Affected != 1 {
			t.Fatalf("native non-returning DML did not prove exactly one affected row: %+v", step)
		}
	}
	before.Steps[0].Affected = 123
	if tx.Status().Steps[0].Affected != 1 {
		t.Fatal("status mutated retained execution evidence")
	}
	assertReviewedRow(t, a, 1, reviewedInt(10), true)
	assertReviewedRow(t, a, 2, reviewedInt(7), true)
	assertReviewedRow(t, b, 2, reviewedNull(), true)
	assertReviewedRow(t, b, 3, reviewedInt(30), true)
	assertReviewedRow(t, b, 4, reviewedNullableInt{}, false)
	mustReviewed(t, func() error { return tx.Commit(ctx) })
	after := tx.Status()
	if after.State != reviewedTxCommitted || after.Commit.Ack != reviewedAcknowledged || !after.Commit.Dispatched || after.RetireOwner ||
		!errors.Is(tx.Commit(ctx), errReviewedWritePhase) || !errors.Is(tx.Rollback(ctx), errReviewedWritePhase) || !reflect.DeepEqual(tx.Status(), after) {
		t.Fatal("known original commit was lost or replayable")
	}
	assertReviewedRow(t, b, 1, reviewedInt(10), true)
	assertReviewedRow(t, b, 2, reviewedInt(7), true)
	assertReviewedRow(t, b, 3, reviewedNullableInt{}, false)
	assertReviewedRow(t, b, 4, reviewedNull(), true)
}

func TestReviewedDuckDBWriteOldValuesAndNativeConflicts(t *testing.T) {
	for _, scenario := range []string{"zeroMatches", "pendingOverlap", "committedStaleSnapshot"} {
		t.Run(scenario, func(t *testing.T) {
			a, b := openReviewedFixture(t)
			ctx := t.Context()
			first := startReviewedFixture(t, a, reviewUpdate(1, 10, 20))
			var second *reviewedTransaction
			if scenario != "zeroMatches" {
				second = startReviewedFixture(t, b, reviewUpdate(1, 10, 30))
				assertReviewedRow(t, b, 1, reviewedInt(10), true)
			}
			mustReviewed(t, func() error { return first.ApplyNext(ctx) })
			if scenario != "pendingOverlap" {
				mustReviewed(t, func() error { return first.Commit(ctx) })
			}
			if scenario == "zeroMatches" {
				second = startReviewedFixture(t, b, reviewUpdate(1, 10, 30))
			}
			err := second.ApplyNext(ctx)
			r := second.Status()
			if r.State != reviewedTxRollbackOnly || r.RetireOwner || len(r.Steps) != 1 || !r.Steps[0].Dispatched {
				t.Fatalf("stale proof did not retain rollback-only state: %+v %v", r, err)
			}
			step := r.Steps[0]
			if scenario == "zeroMatches" {
				if !errors.Is(err, errReviewedWriteCount) || step.Ack != reviewedAcknowledged || !step.CountKnown || step.Affected != 0 {
					t.Fatalf("zero count was not retained: %+v %v", step, err)
				}
			} else if !errors.Is(err, errReviewedWriteNative) || step.Ack != reviewedRejected || step.ErrorType != db.ErrorTypeTransaction || step.CountKnown {
				t.Fatalf("native engine conflict lost its type: %+v %v", step, err)
			}
			if !errors.Is(second.Commit(ctx), errReviewedWritePhase) || second.Status().Commit.Dispatched {
				t.Fatal("failed operation could dispatch COMMIT")
			}
			mustReviewed(t, func() error { return second.Rollback(ctx) })
			if scenario == "pendingOverlap" {
				mustReviewed(t, func() error { return first.Commit(ctx) })
			}
			if got := second.Status(); got.State != reviewedTxRolledBack || got.Rollback.Ack != reviewedAcknowledged || !reflect.DeepEqual(got.Steps, r.Steps) {
				t.Fatal("explicit rollback lost the original write receipt")
			}
			assertReviewedRow(t, b, 1, reviewedInt(20), true)
		})
	}
}

func TestReviewedDuckDBWriteAbortAndCanceledPrecommit(t *testing.T) {
	for _, scenario := range []string{"nativeConstraint", "cancelBeforeCommit"} {
		t.Run(scenario, func(t *testing.T) {
			a, b := openReviewedFixture(t)
			ctx := t.Context()
			steps := []reviewedWrite{reviewUpdate(1, 10, 12)}
			if scenario == "nativeConstraint" {
				steps = append(steps, reviewedWrite{Kind: reviewedInsert, Key: 9, After: reviewedInt(-1)})
			}
			tx := startReviewedFixture(t, a, steps...)
			mustReviewed(t, func() error { return tx.ApplyNext(ctx) })
			if scenario == "nativeConstraint" {
				err := tx.ApplyNext(ctx)
				step := tx.Status().Steps[1]
				if !errors.Is(err, errReviewedWriteNative) || step.Ack != reviewedRejected || step.ErrorType != db.ErrorTypeConstraint {
					t.Fatalf("native constraint lost original status: %+v %v", step, err)
				}
				var status db.Result
				if db.Query(*a, `SELECT 1`, &status) != db.StateError || db.ResultErrorType(&status) != db.ErrorTypeTransaction {
					t.Error("native constraint did not leave a failed transaction")
				}
				db.DestroyResult(&status)
			} else {
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				if err := tx.Commit(canceled); !errors.Is(err, context.Canceled) || tx.Status().Commit.Ack != reviewedNotSent {
					t.Fatal("canceled precommit attempted to dispatch")
				}
			}
			if tx.Status().State != reviewedTxRollbackOnly || !errors.Is(tx.Commit(ctx), errReviewedWritePhase) || tx.Status().Commit.Dispatched {
				t.Fatal("failed or pre-canceled commit route was replayable")
			}
			mustReviewed(t, func() error { return tx.Rollback(ctx) })
			r := tx.Status()
			if r.State != reviewedTxRolledBack || r.Rollback.Ack != reviewedAcknowledged || !r.Rollback.Dispatched || r.RetireOwner {
				t.Fatal("native rollback acknowledgement lost")
			}
			assertReviewedRow(t, b, 1, reviewedInt(10), true)
			assertReviewedRow(t, a, 1, reviewedInt(10), true)
		})
	}
}

func TestReviewedDuckDBWriteLostAcknowledgementFencesOriginalOwner(t *testing.T) {
	for _, command := range []reviewedTxCommand{reviewedApplyCommand, reviewedCommitCommand} {
		name := "apply"
		if command == reviewedCommitCommand {
			name = "commit"
		}
		t.Run(name, func(t *testing.T) {
			a, b := openReviewedFixture(t)
			ctx := t.Context()
			tx := startReviewedFixture(t, a, reviewUpdate(1, 10, 17))
			var attempts int
			tx.loseAck = func(current reviewedTxCommand) bool {
				if current != command {
					return false
				}
				attempts++
				return true
			}
			err := tx.ApplyNext(ctx)
			if command == reviewedCommitCommand {
				if err != nil {
					t.Fatal(err)
				}
				err = tx.Commit(ctx)
			}
			r := tx.Status()
			step := r.Steps[0]
			if command == reviewedCommitCommand {
				step = r.Commit
			}
			if !errors.Is(err, errReviewedWriteUnknown) || r.State != reviewedTxUnknown || !r.RetireOwner || step.Ack != reviewedUncertain || !step.Dispatched || step.CountKnown {
				t.Fatalf("lost native acknowledgement was invented: %+v %v", r, err)
			}
			for _, action := range []func(context.Context) error{tx.Begin, tx.ApplyNext, tx.Commit, tx.Rollback} {
				if !errors.Is(action(ctx), errReviewedWritePhase) {
					t.Fatal("unknown operation was allowed to issue later SQL")
				}
			}
			if attempts != 1 || !reflect.DeepEqual(r, tx.Status()) {
				t.Fatal("unknown retained owner replayed or changed its receipt")
			}
			db.Disconnect(a)
			want := reviewedInt(10)
			if command == reviewedCommitCommand {
				want = reviewedInt(17)
			}
			assertReviewedRow(t, b, 1, want, true)
			if !reflect.DeepEqual(r, tx.Status()) {
				t.Fatal("peer observation rewrote the original acknowledgement")
			}
		})
	}
}
