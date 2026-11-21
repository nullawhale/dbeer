//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"errors"
	"os"
	"reflect"
	"testing"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
	db "github.com/duckdb/duckdb-go-bindings"
)

func artIndexFixture(t *testing.T) (actor, peer *Session, target tableedit.Target) {
	t.Helper()
	createOwner, peer := reviewedCreateOwners(t)
	createOwner.Close()
	settings := connection(peer.selected)
	settings.DuckDB.ReviewedWrites = true
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
	settings.SessionPurpose = protocol.DuckDBARTIndexPurpose
	opened, err := Open(t.Context(), settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(opened.Close)
	dedicated, ok := opened.(duckDBARTIndexOwner)
	if !ok || !dedicated.SupportsReviewedARTIndexCreate() || dedicated.SupportsReviewedStructureCreate() {
		t.Fatal("the ART fixture did not open only its negotiated native operation")
	}
	actor = dedicated.Session
	artFixtureSQL(t, peer, "CREATE TABLE witness(id BIGINT PRIMARY KEY,payload BIGINT NOT NULL)")
	artFixtureSQL(t, peer, "INSERT INTO witness VALUES(-9223372036854775808,7),(2,7),(9223372036854775807,-9)")
	return actor, peer, tableedit.Target{Schema: "main", Table: "witness"}
}

func artFixtureSQL(t *testing.T, s *Session, sql string) {
	t.Helper()
	var result db.Result
	defer db.DestroyResult(&result)
	if db.Query(s.conn, sql, &result) != db.StateSuccess {
		t.Fatal("could not set up disposable ART fixture", db.ResultError(&result))
	}
}

func reviewedARTIndexFixture(t *testing.T, store *tableedit.Store, owner tableedit.Adapter, target tableedit.Target) (tableedit.Baseline, tableedit.Plan, tableedit.Apply) {
	t.Helper()
	loaded, err := store.Load(t.Context(), owner, target)
	if err != nil || loaded.Baseline == nil || !loaded.Baseline.DuckDBARTIndexCreate || len(loaded.Baseline.Indexes) != 0 {
		t.Fatal("the original ART source was not retained", err)
	}
	edit := tableedit.IndexEdit{Action: "add", Name: "selected_index", Columns: []string{"payload"}}
	for _, unapproved := range []tableedit.Draft{
		{Indexes: []tableedit.IndexEdit{{Action: "add", Name: "unique_index", Columns: []string{"payload"}, Unique: true}}},
		{Indexes: []tableedit.IndexEdit{{Action: "add", Name: "wrong_term", Columns: []string{"id"}}}},
		{Indexes: []tableedit.IndexEdit{{Action: "add", Name: "wrong_term", Columns: []string{"payload", "id"}}}},
		{Indexes: []tableedit.IndexEdit{{Action: "add", Name: "unsafe;index", Columns: []string{"payload"}}}},
		{Indexes: []tableedit.IndexEdit{{Action: "drop", Name: "selected_index", Columns: []string{"payload"}}}},
		{Indexes: []tableedit.IndexEdit{edit}, Columns: []tableedit.Column{{Name: "another", Type: tableedit.DataType{Kind: "bigint"},
			Nullable: true, Default: tableedit.Default{Kind: "none"}}}},
	} {
		if _, err := store.Preview(owner, loaded.Baseline.ID, unapproved); err == nil {
			t.Fatal("out-of-scope ART edit was admitted")
		}
	}
	preview, err := store.Preview(owner, loaded.Baseline.ID, tableedit.Draft{Indexes: []tableedit.IndexEdit{edit}})
	const wantSQL = "CREATE INDEX \"selected_index\" ON \"reviewed structure\".\"main\".\"witness\" USING ART (\"payload\");"
	if err != nil || preview.Plan == nil || len(preview.Plan.SQL) != 1 || preview.Plan.SQL[0] != wantSQL || preview.Plan.Destructive {
		t.Fatal("the typed index did not render one exact reviewed ART statement", err)
	}
	return *loaded.Baseline, *preview.Plan, tableedit.Apply{PlanID: preview.Plan.ID, Digest: preview.Plan.Digest, ExecutionID: "original-art"}
}

func TestDuckDBReviewedARTIndexKeepsExactNativeRowsAndIdentity(t *testing.T) {
	actor, peer, target := artIndexFixture(t)
	ctx := t.Context()
	artFixtureSQL(t, peer, "CREATE TABLE nullable_grid(id BIGINT PRIMARY KEY,payload BIGINT)")
	artFixtureSQL(t, peer, "INSERT INTO nullable_grid VALUES(9,NULL)")
	grid, err := peer.reviewedChangeTable(ctx, "main", "nullable_grid")
	if err != nil {
		t.Fatal("the existing nullable reviewed grid lost eligibility", err)
	}
	owner := duckDBARTIndexOwner{actor}
	if _, err := owner.StructureLoad(ctx, tableedit.Target{Schema: "main", Table: "nullable_grid"}); err == nil {
		t.Fatal("ART scope overlapped with the existing nullable grid")
	}
	if _, err := (duckDBARTIndexOwner{peer}).StructureLoad(ctx, target); err == nil {
		t.Fatal("ordinary managed peer acquired structure authoring")
	}
	if _, err := actor.StructureLoad(ctx, target); !errors.Is(err, tableedit.ErrUnsupported) || owner.SupportsReviewedStructureCreate() {
		t.Fatal("legacy CREATE and the distinct index owner were mixed")
	}
	if _, err := peer.reviewedChangeTable(ctx, "main", "witness"); err == nil {
		t.Fatal("ART table unexpectedly admitted the ordinary row mutation route")
	}
	var store tableedit.Store
	base, _, apply := reviewedARTIndexFixture(t, &store, owner, target)
	reply, err := store.Apply(ctx, owner, apply)
	outcome := reply.Outcome
	if err != nil || outcome == nil || outcome.State != "applied" || outcome.Observed == nil || outcome.RefreshError != "" ||
		outcome.ExecutionID != apply.ExecutionID || outcome.Observed.NativeTargetID != base.NativeTargetID ||
		outcome.Observed.Fingerprint == base.Fingerprint || len(outcome.Observed.Indexes) != 1 ||
		!reflect.DeepEqual(outcome.Observed.Indexes[0], tableedit.Index{Name: "selected_index", Columns: []string{"payload"}}) {
		t.Fatalf("ART create lacked an exact original-table observation: %#v, %v", outcome, err)
	}
	if _, err := owner.StructureLoad(ctx, target); err == nil {
		t.Fatal("an existing index admitted a second additive plan")
	}
	_, rows, err := peer.catalogQuery(ctx, "SELECT id,payload FROM main.witness ORDER BY id")
	if err != nil || !reflect.DeepEqual(rows, [][]any{{int64(-9223372036854775808), int64(7)}, {int64(2), int64(7)}, {int64(9223372036854775807), int64(-9)}}) {
		t.Fatal("the independent peer did not observe the same exact rows", err)
	}
	gridAfter, err := peer.reviewedChangeTable(ctx, "main", "nullable_grid")
	if err != nil || gridAfter.identity != grid.identity {
		t.Fatal("unrelated editable table proof changed", err)
	}
	if _, err := store.Apply(ctx, owner, apply); !errors.Is(err, tableedit.ErrStale) || !reflect.DeepEqual(store.Status().Outcome, outcome) {
		t.Fatal("the consumed ART plan was replayable", err)
	}
}

func TestDuckDBReviewedARTIndexRejectsUnselectedOrStaleStateBeforeDispatch(t *testing.T) {
	for _, scenario := range []string{"stale rows", "late index name", "same-name replacement", "oversize", "existing index"} {
		t.Run(scenario, func(t *testing.T) {
			actor, peer, target := artIndexFixture(t)
			owner := duckDBARTIndexOwner{actor}
			var store tableedit.Store
			ctx := t.Context()
			switch scenario {
			case "existing index":
				artFixtureSQL(t, peer, "CREATE INDEX current_index ON witness(payload)")
			case "oversize":
				artFixtureSQL(t, peer, "INSERT INTO witness SELECT i+1000,i FROM system.main.range(1000) AS t(i)")
			}
			if scenario == "existing index" || scenario == "oversize" {
				if _, err := store.Load(ctx, owner, target); err == nil {
					t.Fatal("outside ART baseline scope was admitted")
				}
				return
			}
			_, _, apply := reviewedARTIndexFixture(t, &store, owner, target)
			switch scenario {
			case "stale rows":
				artFixtureSQL(t, peer, "UPDATE witness SET payload=8 WHERE id=2")
			case "late index name":
				artFixtureSQL(t, peer, "CREATE TABLE winner(id BIGINT)")
				artFixtureSQL(t, peer, "CREATE INDEX SELECTED_INDEX ON winner(id)")
			case "same-name replacement":
				artFixtureSQL(t, peer, "ALTER TABLE witness RENAME TO displaced")
				artFixtureSQL(t, peer, "CREATE TABLE witness(id BIGINT PRIMARY KEY,payload BIGINT NOT NULL)")
			}
			reply, err := store.Apply(ctx, owner, apply)
			outcome := reply.Outcome
			if err != nil || outcome == nil || outcome.State != "failed" || outcome.Steps[0].State != "notStarted" ||
				outcome.Observed != nil || outcome.RefreshError == "" {
				t.Fatal("stale ART creation did not preserve the refusal before dispatch", err)
			}
			_, indexes, err := peer.catalogQuery(ctx, "SELECT table_name FROM system.main.duckdb_indexes() WHERE table_name='witness'")
			if err != nil || len(indexes) != 0 {
				t.Fatal("a stale plan changed the observed table", err)
			}
		})
	}
}

type artIndexReceiptProbe struct {
	duckDBARTIndexOwner
	afterNative func(reviewedTxCommand) bool
}

func (p artIndexReceiptProbe) StructureApplySteps(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan) []tableedit.Execution {
	return []tableedit.Execution{p.applyDuckDBARTIndex(ctx, base, plan, p.afterNative)}
}

func TestDuckDBReviewedARTIndexRetainsUnknownOrLateDriftWithoutObservation(t *testing.T) {
	for _, scenario := range []string{"lost commit", "late row change", "late separate index", "selected path moved"} {
		t.Run(scenario, func(t *testing.T) {
			actor, peer, target := artIndexFixture(t)
			owner := artIndexReceiptProbe{duckDBARTIndexOwner{actor}, func(command reviewedTxCommand) bool {
				if command == reviewedApplyCommand {
					switch scenario {
					case "late row change":
						artFixtureSQL(t, peer, "UPDATE witness SET payload=8 WHERE id=2")
					case "late separate index":
						artFixtureSQL(t, peer, "CREATE INDEX peer_index ON witness(payload)")
					}
				}
				if scenario == "selected path moved" && command == reviewedCommitCommand {
					if err := os.Rename(actor.resolved, actor.resolved+".moved"); err != nil {
						t.Fatal(err)
					}
				}
				return scenario == "lost commit" && command == reviewedCommitCommand
			}}
			var store tableedit.Store
			_, _, apply := reviewedARTIndexFixture(t, &store, owner, target)
			reply, err := store.Apply(t.Context(), owner, apply)
			outcome := reply.Outcome
			if err != nil || outcome == nil || outcome.Observed != nil || outcome.RefreshError == "" || outcome.ExecutionID != apply.ExecutionID {
				t.Fatal("uncertain or displaced observation gained authority", err)
			}
			if scenario == "lost commit" {
				if outcome.State != "outcomeUnknown" || outcome.Steps[0].State != "unknown" || actor.TransactionStatus() != "unknown" {
					t.Fatal("lost native COMMIT became a known write")
				}
			} else if outcome.State != "applied" || outcome.Steps[0].State != "applied" {
				t.Fatal("late peer drift incorrectly rewrote the acknowledged result")
			}
			if scenario == "selected path moved" && actor.TransactionStatus() != "unknown" ||
				(scenario == "late row change" || scenario == "late separate index") && actor.TransactionStatus() != "idle" {
				t.Fatal("late peer drift incorrectly rewrote the acknowledged result")
			}
			_, catalog, err := peer.catalogQuery(t.Context(), "SELECT index_name FROM system.main.duckdb_indexes() WHERE index_name='selected_index'")
			if err != nil || !reflect.DeepEqual(catalog, [][]any{{"selected_index"}}) {
				t.Fatal("native fixture did not actually commit the selected index", err)
			}
			if _, err := store.Apply(t.Context(), owner, apply); !errors.Is(err, tableedit.ErrStale) ||
				!reflect.DeepEqual(store.Status().Outcome, outcome) {
				t.Fatal("original retention or one-use behavior changed", err)
			}
		})
	}
}
