//go:build cgo && darwin && arm64

package duckdb

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func artDropFixture(t *testing.T, install bool) (duckDBARTIndexOwner, *Session, tableedit.Target) {
	t.Helper()
	create, peer, target := artIndexFixture(t)
	if install {
		var store tableedit.Store
		owner := duckDBARTIndexOwner{create}
		_, _, apply := reviewedARTIndexFixture(t, &store, owner, target)
		if reply, err := store.Apply(t.Context(), owner, apply); err != nil || reply.Outcome == nil || reply.Outcome.Observed == nil {
			t.Fatal("existing reviewed Create could not seed a selected ART index", err)
		}
	}
	create.Close()
	settings := connection(peer.selected)
	settings.DuckDB.ReviewedWrites = true
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
	settings.SessionPurpose = protocol.DuckDBARTIndexDropPurpose
	opened, err := Open(t.Context(), settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(opened.Close)
	owner, ok := opened.(duckDBARTIndexOwner)
	if !ok || !owner.SupportsReviewedARTIndexDrop() || owner.SupportsReviewedARTIndexCreate() ||
		owner.SupportsReviewedStructureCreate() {
		t.Fatal("the dedicated ART removal owner has overlapping authority")
	}
	return owner, peer, target
}

func prepareARTDropFixture(t *testing.T, store *tableedit.Store, owner tableedit.Adapter, target tableedit.Target) (tableedit.Baseline, tableedit.Apply) {
	t.Helper()
	loaded, err := store.Load(t.Context(), owner, target)
	if err != nil || loaded.Baseline == nil || !loaded.Baseline.DuckDBARTIndexDrop ||
		loaded.Baseline.DuckDBARTIndexCreate || len(loaded.Baseline.Indexes) != 1 {
		t.Fatal("the exact existing index was not retained", err)
	}
	base := *loaded.Baseline
	draft := tableedit.Draft{Columns: []tableedit.Column{}, AllowDestructive: true,
		Indexes: []tableedit.IndexEdit{{Action: "drop", Name: base.Indexes[0].Name}}}
	for _, denied := range []tableedit.Draft{
		{Indexes: draft.Indexes},
		{AllowDestructive: true, Indexes: []tableedit.IndexEdit{{Action: "drop", Name: "another"}}},
		{AllowDestructive: true, AuthoringVersion: 4, DropTable: true},
		{Indexes: []tableedit.IndexEdit{{Action: "add", Name: "another", Columns: []string{"payload"}}}},
	} {
		if _, err := store.Preview(owner, base.ID, denied); err == nil {
			t.Fatal("the removal owner accepted broader or unapproved DDL")
		}
	}
	preview, err := store.Preview(owner, base.ID, draft)
	want := []string{"DROP INDEX \"reviewed structure\".\"main\".\"selected_index\";"}
	risk := duckDBARTIndexDropLimitation
	if base.Indexes[0].Unique {
		risk = duckDBARTIndexUniqueDropLimitation
	}
	if err != nil || preview.Plan == nil || !preview.Plan.Destructive || !slices.Equal(preview.Plan.SQL, want) ||
		!slices.Equal(preview.Plan.Risks, []string{risk}) || len(preview.Plan.Conditions) != 1 ||
		preview.Plan.Conditions[0].Operation.Kind != "dropIndex" || preview.Plan.Conditions[0].NativeTargetID != base.NativeTargetID {
		t.Fatal("exact selected DROP INDEX did not enter reviewed preview", err)
	}
	return base, tableedit.Apply{PlanID: preview.Plan.ID, Digest: preview.Plan.Digest, ExecutionID: "remove-selected-index"}
}

func TestDuckDBReviewedARTIndexDropRetainsOriginalTableAndDurableRows(t *testing.T) {
	owner, peer, target := artDropFixture(t, true)
	var store tableedit.Store
	base, apply := prepareARTDropFixture(t, &store, owner, target)
	before, err := owner.readDuckDBARTIndexObservation(t.Context(), target)
	if err != nil || before.index == nil || before.index.oid <= 0 {
		t.Fatal("the retained source lacks real native index identity", err)
	}
	reply, err := store.Apply(t.Context(), owner, apply)
	outcome := reply.Outcome
	if err != nil || outcome == nil || outcome.State != "applied" || outcome.Observed == nil || outcome.RefreshError != "" ||
		outcome.Observed.NativeTargetID != base.NativeTargetID || outcome.Observed.Target != base.Target ||
		outcome.Observed.Fingerprint == base.Fingerprint || len(outcome.Observed.Indexes) != 0 {
		t.Fatal("removal acknowledgement did not retain unchanged table proof", err)
	}
	after, err := owner.readDuckDBARTIndexObservation(t.Context(), target)
	if err != nil || after.index != nil || after.table != before.table || !slices.Equal(after.rows, before.rows) {
		t.Fatal("removal changed the original native table or integer values", err)
	}
	if _, err := store.Apply(t.Context(), owner, apply); !errors.Is(err, tableedit.ErrStale) || !reflect.DeepEqual(store.Status().Outcome, outcome) {
		t.Fatal("the original removal receipt changed or its plan could replay", err)
	}
	path := peer.selected
	owner.Close()
	peer.Close()
	reopened := open(t, path)
	_, indexes, err := reopened.catalogQuery(t.Context(), "SELECT index_name FROM system.main.duckdb_indexes() WHERE table_name='witness'")
	_, rows, rerr := reopened.catalogQuery(t.Context(), "SELECT id,payload FROM main.witness ORDER BY id")
	want := [][]any{{int64(-9223372036854775808), int64(7)}, {int64(2), int64(7)}, {int64(9223372036854775807), int64(-9)}}
	if err != nil || rerr != nil || len(indexes) != 0 || !reflect.DeepEqual(rows, want) {
		t.Fatal("reopened native file lost exact rows or index removal", err, rerr)
	}
}

func TestDuckDBReviewedARTIndexDropAdmitsOnlyOneSimpleExplicitIndex(t *testing.T) {
	for _, statements := range [][]string{
		nil,
		{"CREATE UNIQUE INDEX wrong ON witness(id)"},
		{"CREATE UNIQUE INDEX wrong ON witness(payload,id)"},
		{"UPDATE witness SET payload=8 WHERE id=2", "CREATE UNIQUE INDEX wrong ON witness(payload + 1)"},
		{"CREATE INDEX wrong ON witness(payload)", "COMMENT ON INDEX wrong IS 'retain this'"},
		{"CREATE INDEX wrong ON witness(id)"},
		{"CREATE INDEX wrong ON witness(payload + 1)"},
		{"CREATE INDEX first_idx ON witness(payload)", "CREATE INDEX second_idx ON witness(payload)"},
		{"INSERT INTO witness SELECT i+1000, i FROM system.main.range(998) t(i)", "CREATE INDEX oversized ON witness(payload)"},
	} {
		owner, peer, target := artDropFixture(t, false)
		for _, sql := range statements {
			artFixtureSQL(t, peer, sql)
		}
		if _, err := owner.StructureLoad(t.Context(), target); err == nil {
			t.Fatal("removal Load accepted an unsupported ART index set", statements)
		}
		owner.Close()
		peer.Close()
	}
}

func TestDuckDBReviewedARTIndexDropUniqueBindsTheOriginalConstraint(t *testing.T) {
	for _, scenario := range []string{"applied", "replaced with nonunique", "lost commit"} {
		t.Run(scenario, func(t *testing.T) {
			actor, peer, target := artDropFixture(t, false)
			artFixtureSQL(t, peer, "UPDATE witness SET payload=8 WHERE id=2")
			artFixtureSQL(t, peer, "CREATE UNIQUE INDEX selected_index ON witness(payload)")
			owner := artIndexReceiptProbe{actor, func(command reviewedTxCommand) bool {
				return scenario == "lost commit" && command == reviewedCommitCommand
			}}
			var store tableedit.Store
			base, apply := prepareARTDropFixture(t, &store, owner, target)
			if !base.Indexes[0].Unique || !slices.Equal(base.Limitations, []string{duckDBARTIndexUniqueDropLimitation}) {
				t.Fatal("removal lost the uniqueness warning")
			}
			if scenario == "replaced with nonunique" {
				artFixtureSQL(t, peer, "DROP INDEX selected_index")
				artFixtureSQL(t, peer, "CREATE INDEX selected_index ON witness(payload)")
			}
			reply, err := store.Apply(t.Context(), owner, apply)
			outcome := reply.Outcome
			if err != nil || outcome == nil || len(outcome.Steps) != 1 {
				t.Fatal("missing removal receipt", err)
			}
			switch scenario {
			case "applied":
				if outcome.State != "applied" || outcome.Observed == nil || len(outcome.Observed.Indexes) != 0 ||
					!slices.Equal(outcome.Observed.Limitations, base.Limitations) || outcome.Observed.NativeTargetID != base.NativeTargetID {
					t.Fatal("removal did not retain the original table and selected UNIQUE warning")
				}
				artFixtureSQL(t, peer, "INSERT INTO witness VALUES(88,7)")
			case "replaced with nonunique":
				_, rows, err := peer.catalogQuery(t.Context(), "SELECT is_unique FROM system.main.duckdb_indexes() WHERE index_name='selected_index'")
				if err != nil || !reflect.DeepEqual(rows, [][]any{{false}}) || outcome.State != "failed" ||
					outcome.Steps[0].State != "notStarted" || outcome.Observed != nil {
					t.Fatal("a replacement index inherited removal authority", err)
				}
			case "lost commit":
				if outcome.State != "outcomeUnknown" || outcome.Steps[0].State != "unknown" || outcome.Observed != nil ||
					outcome.RefreshError == "" || actor.TransactionStatus() != "unknown" {
					t.Fatal("a lost UNIQUE removal acknowledgement became a known outcome")
				}
			}
			if _, err := store.Apply(t.Context(), owner, apply); !errors.Is(err, tableedit.ErrStale) || !reflect.DeepEqual(store.Status().Outcome, outcome) {
				t.Fatal("UNIQUE removal receipt changed or replayed", err)
			}
		})
	}
}

func TestDuckDBReviewedARTIndexDropRetainsStaleCompetingAndUncertainOutcomes(t *testing.T) {
	for _, scenario := range []struct{ label, outcome, step string }{
		{"replaced before preview", "", ""},
		{"replaced before begin", "failed", "notStarted"},
		{"changed rows", "failed", "notStarted"},
		{"replacement in transaction", "failed", "rolledBack"},
		{"competing open transaction", "failed", "rolledBack"},
		{"lost commit", "outcomeUnknown", "unknown"},
		{"replacement after commit", "applied", "applied"},
	} {
		t.Run(scenario.label, func(t *testing.T) {
			actor, peer, target := artDropFixture(t, true)
			ctx := t.Context()
			replace := func() {
				artFixtureSQL(t, peer, "DROP INDEX main.selected_index")
				artFixtureSQL(t, peer, "CREATE INDEX selected_index ON witness(payload)")
			}
			owner := artIndexReceiptProbe{actor, func(command reviewedTxCommand) bool {
				if command == reviewedBeginCommand {
					switch scenario.label {
					case "replacement in transaction", "competing open transaction":
						before, err := actor.observeDuckDBARTIndex(ctx, target)
						if err != nil || before.index == nil {
							t.Fatal("the original index was not seen under the actor's transaction", err)
						}
						if scenario.label == "replacement in transaction" {
							replace()
						} else {
							artFixtureSQL(t, peer, "BEGIN TRANSACTION READ WRITE")
							artFixtureSQL(t, peer, "DROP INDEX main.selected_index")
						}
						again, err := actor.observeDuckDBARTIndex(ctx, target)
						if err != nil || again.index == nil || again.index.oid != before.index.oid {
							t.Fatal("the race fixture did not retain the original snapshot", err)
						}
					}
				}
				if command == reviewedCommitCommand && scenario.label == "replacement after commit" {
					artFixtureSQL(t, peer, "CREATE INDEX selected_index ON witness(payload)")
				}
				return scenario.label == "lost commit" && command == reviewedCommitCommand
			}}
			var store tableedit.Store
			if scenario.label == "replaced before preview" {
				base, err := store.Load(ctx, owner, target)
				if err != nil || base.Baseline == nil {
					t.Fatal("the original index could not be loaded", err)
				}
				replace()
				_, err = store.PreviewContext(ctx, owner, base.Baseline.ID,
					tableedit.Draft{AllowDestructive: true, Indexes: []tableedit.IndexEdit{{Action: "drop", Name: "selected_index"}}})
				if !errors.Is(err, tableedit.ErrStale) {
					t.Fatal("a replacement with the same definition reused the old index preview", err)
				}
				return
			}
			_, apply := prepareARTDropFixture(t, &store, owner, target)
			switch scenario.label {
			case "replaced before begin":
				replace()
			case "changed rows":
				artFixtureSQL(t, peer, "UPDATE witness SET payload=8 WHERE id=2")
			}
			reply, err := store.Apply(ctx, owner, apply)
			if scenario.label == "competing open transaction" {
				artFixtureSQL(t, peer, "ROLLBACK")
			}
			outcome := reply.Outcome
			if err != nil || outcome == nil || outcome.State != scenario.outcome || len(outcome.Steps) != 1 ||
				outcome.Steps[0].State != scenario.step || outcome.Observed != nil || outcome.RefreshError == "" {
				t.Fatalf("unexpected original acknowledgement: %#v, %v", outcome, err)
			}
			_, rows, err := peer.catalogQuery(ctx, "SELECT index_oid FROM system.main.duckdb_indexes() WHERE index_name='selected_index'")
			if err != nil || (len(rows) == 0) != (scenario.label == "lost commit") ||
				(actor.TransactionStatus() == "unknown") != (scenario.label == "lost commit") {
				t.Fatal("receipt drifted from exact retained owner or native index state", err)
			}
			if _, err := store.Apply(ctx, owner, apply); !errors.Is(err, tableedit.ErrStale) ||
				!reflect.DeepEqual(store.Status().Outcome, outcome) {
				t.Fatal("the original receipt changed on replay", err)
			}
		})
	}
}
