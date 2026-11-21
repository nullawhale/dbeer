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
	db "github.com/duckdb/duckdb-go-bindings"
)

func reviewedCreateOwners(t *testing.T) (actor, peer *Session) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "reviewed structure.duckdb")
	if err := Create(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	settings := connection(path)
	settings.DuckDB.ReviewedWrites = true
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
	open := func(purpose string) *Session {
		t.Helper()
		settings.SessionPurpose = purpose
		session, err := Open(t.Context(), settings)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(session.Close)
		return session.(*Session)
	}
	return open("structure"), open("")
}

func reviewedCreateFixture(t *testing.T, store *tableedit.Store, actor tableedit.Adapter, name, execution string) (tableedit.Plan, tableedit.Apply) {
	t.Helper()
	base, err := store.Load(t.Context(), actor, tableedit.Target{Schema: "main", Table: name, Create: true})
	if err != nil || base.Baseline == nil || base.Baseline.DuckDBCatalog != "reviewed structure" || len(base.Baseline.Columns) != 0 {
		t.Fatal("did not retain identified absence of target", err)
	}
	draft := tableedit.Draft{Columns: []tableedit.Column{
		{Name: "id", Type: tableedit.DataType{Kind: "bigint"}, Default: tableedit.Default{Kind: "none"}},
		{Name: "value", Type: tableedit.DataType{Kind: "bigint"}, Default: tableedit.Default{Kind: "none"}, Nullable: true},
	}, Keys: []tableedit.KeyEdit{{Kind: "primary", Action: "add", Name: "PRIMARY", Columns: []string{"id"}}}}
	invalid := draft
	invalid.Columns = append([]tableedit.Column(nil), draft.Columns...)
	invalid.Columns[1].Default.Kind = "null"
	if _, err := store.Preview(actor, base.Baseline.ID, invalid); !errors.Is(err, tableedit.ErrUnsupported) {
		t.Fatal("unreviewed DEFAULT was admitted", err)
	}
	preview, err := store.Preview(actor, base.Baseline.ID, draft)
	if err != nil || preview.Plan == nil || len(preview.Plan.SQL) != 1 || preview.Plan.Destructive {
		t.Fatal("explicit create did not render exactly one reviewed statement", err)
	}
	want := `CREATE TABLE "reviewed structure"."main".` + quoteCatalogIdentifier(name) + ` ("id" BIGINT NOT NULL, "value" BIGINT, PRIMARY KEY ("id"));`
	if preview.Plan.SQL[0] != want {
		t.Fatalf("unexpected reviewed CREATE syntax: %q", preview.Plan.SQL[0])
	}
	return *preview.Plan, tableedit.Apply{PlanID: preview.Plan.ID, Digest: preview.Plan.Digest, ExecutionID: execution}
}

func TestDuckDBReviewedStructureCreateRetainsObservedOriginalAndBoundsDrift(t *testing.T) {
	actor, peer := reviewedCreateOwners(t)
	ctx := t.Context()
	write := func(sql string) {
		t.Helper()
		var result db.Result
		defer db.DestroyResult(&result)
		if db.Query(peer.conn, sql, &result) != db.StateSuccess {
			t.Fatal("could not seed disposable peer writes")
		}
	}
	write("CREATE TABLE witness(id BIGINT PRIMARY KEY,n BIGINT)")
	write("INSERT INTO witness VALUES (-9223372036854775808,NULL),(9223372036854775807,7)")
	write("CREATE VIEW already_named AS SELECT 1 AS v")
	var store tableedit.Store
	target := tableedit.Target{Schema: "main", Table: "ALREADY_NAMED", Create: true}
	if _, err := store.Load(ctx, actor, target); !errors.Is(err, tableedit.ErrStale) {
		t.Fatal("case-insensitive same-name view was not detected", err)
	}
	target.Table = "ordinary"
	if _, err := store.Load(ctx, peer, target); !errors.Is(err, tableedit.ErrUnsupported) {
		t.Fatal("ordinary managed owner admitted structure", err)
	}
	target.Create = false
	if _, err := store.Load(ctx, actor, target); !errors.Is(err, tableedit.ErrUnsupported) {
		t.Fatal("the CREATE route admitted an existing table editor", err)
	}
	_, apply := reviewedCreateFixture(t, &store, actor, "new\"table", "known")
	if _, err := peer.reviewedChangeTable(ctx, "main", "new\"table"); err == nil {
		t.Fatal("Preview mutated native catalog")
	}
	known, err := store.Apply(ctx, actor, apply)
	if err != nil || known.Outcome == nil || known.Outcome.State != "applied" || len(known.Outcome.Steps) != 1 ||
		known.Outcome.Steps[0].State != "applied" || known.Outcome.ExecutionID != apply.ExecutionID ||
		known.Outcome.RefreshError != "" || known.Outcome.Observed == nil || known.Outcome.Observed.Target.Create {
		t.Fatal("COMMIT did not retain the exact created observation", err)
	}
	proof, err := peer.reviewedChangeTable(ctx, "main", "new\"table")
	if err != nil || proof.columns != [2]string{"id", "value"} || proof.key != 0 || proof.identity != known.Outcome.Observed.NativeTargetID {
		t.Fatal("independent native owner observed a different committed object", err)
	}
	if _, err := store.Apply(ctx, actor, apply); !errors.Is(err, tableedit.ErrStale) || !reflect.DeepEqual(store.Status().Outcome, known.Outcome) {
		t.Fatal("consumed create was replayable or replaced its receipt", err)
	}

	_, stale := reviewedCreateFixture(t, &store, actor, "late", "stale")
	write("CREATE TABLE late(winner BIGINT)")
	write("INSERT INTO late VALUES (9223372036854775807)")
	refusal, err := store.Apply(ctx, actor, stale)
	if err != nil || refusal.Outcome == nil || refusal.Outcome.State != "failed" || refusal.Outcome.Steps[0].State != "notStarted" ||
		refusal.Outcome.Observed != nil || refusal.Outcome.RefreshError == "" {
		t.Fatal("same-name drift was not refused before mutation", err)
	}
	_, winner, err := peer.catalogQuery(ctx, "SELECT winner FROM main.late")
	if err != nil || !reflect.DeepEqual(winner, [][]any{{int64(9223372036854775807)}}) {
		t.Fatal("same-name peer table was changed", err)
	}
	_, witness, err := peer.catalogQuery(ctx, "SELECT id,n FROM main.witness ORDER BY id")
	if err != nil || !reflect.DeepEqual(witness, [][]any{{int64(-9223372036854775808), nil}, {int64(9223372036854775807), int64(7)}}) {
		t.Fatal("CREATE changed existing exact BIGINT values or NULL", err)
	}
}

type unacknowledgedDuckDBCreate struct{ *Session }

func (s unacknowledgedDuckDBCreate) StructureApplySteps(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan) []tableedit.Execution {
	return []tableedit.Execution{s.applyDuckDBCreate(ctx, base, plan, func(command reviewedTxCommand) bool {
		return command == reviewedCommitCommand
	})}
}

func TestDuckDBReviewedStructureCreateRetainsUnknownWithoutReadbackOrReplay(t *testing.T) {
	actor, peer := reviewedCreateOwners(t)
	owner := unacknowledgedDuckDBCreate{actor}
	var store tableedit.Store
	_, apply := reviewedCreateFixture(t, &store, owner, "lost_commit", "unknown")
	reply, err := store.Apply(t.Context(), owner, apply)
	var outcome *tableedit.Outcome = reply.Outcome
	if err != nil || outcome == nil || outcome.State != "outcomeUnknown" || outcome.Steps[0].State != "unknown" ||
		outcome.Observed != nil || outcome.RefreshError == "" || outcome.ExecutionID != apply.ExecutionID ||
		actor.TransactionStatus() != "unknown" || !actor.SupportsRetainedStructureStatus() || actor.SupportsReviewedStructureCreate() {
		t.Fatal("lost original COMMIT acknowledgement published a known result or writable owner", err)
	}
	if _, err := peer.reviewedChangeTable(t.Context(), "main", "lost_commit"); err != nil {
		t.Fatal("loss injection did not actually occur after the native commit", err)
	}
	if _, err := store.Apply(t.Context(), owner, apply); !errors.Is(err, tableedit.ErrStale) || !reflect.DeepEqual(store.Status().Outcome, outcome) {
		t.Fatal("unknown CREATE could replay or lost its retained original result", err)
	}
}
