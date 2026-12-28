//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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

func TestDuckDBReviewedStructureCreateTypedExactShape(t *testing.T) {
	actor, peer := reviewedCreateOwners(t)
	ctx := t.Context()
	var store tableedit.Store
	target := tableedit.Target{Schema: "main", Table: `typed "table`, Create: true}
	loaded, err := store.Load(ctx, actor, target)
	if err != nil || loaded.Baseline == nil {
		t.Fatal("the dedicated owner could not review the absent table", err)
	}
	nullable := func(name, kind string) tableedit.Column {
		return tableedit.Column{Name: name, Type: tableedit.DataType{Kind: kind}, Nullable: true, Default: tableedit.Default{Kind: "none"}}
	}
	decimal := nullable("exact", "numeric")
	decimal.Type.Precision, decimal.Type.Scale = 38, 38
	primary := nullable("key", "bigint")
	primary.Nullable = false
	draft := tableedit.Draft{Columns: []tableedit.Column{nullable("flag", "boolean"), primary, nullable(`quo"te`, "text"), decimal,
		nullable("bits", "blob"), nullable("small", "integer"), nullable("wide", "bigint")},
		Keys: []tableedit.KeyEdit{{Action: "add", Kind: "primary", Name: "PRIMARY", Columns: []string{"key"}}}}
	invalid := draft
	invalid.Columns = append([]tableedit.Column(nil), draft.Columns...)
	invalid.Columns[6].Name = "KEY"
	if _, err := store.Preview(actor, loaded.Baseline.ID, invalid); !errors.Is(err, tableedit.ErrUnsupported) {
		t.Fatal("ASCII duplicate of an exact primary identifier was admitted", err)
	}
	invalid.Columns[6].Name = draft.Columns[6].Name
	invalid.Columns[3].Type.Precision = 39
	if _, err := store.Preview(actor, loaded.Baseline.ID, invalid); !errors.Is(err, tableedit.ErrUnsupported) {
		t.Fatal("unsupported native DECIMAL precision was admitted", err)
	}
	if _, err := peer.StructurePrepare(ctx, *loaded.Baseline, draft); !errors.Is(err, tableedit.ErrUnsupported) {
		t.Fatal("ordinary owner could render a typed CREATE plan", err)
	}
	preview, err := store.Preview(actor, loaded.Baseline.ID, draft)
	wantSQL := `CREATE TABLE "reviewed structure"."main"."typed ""table" ("flag" BOOLEAN, "key" BIGINT NOT NULL, "quo""te" VARCHAR, "exact" DECIMAL(38,38), "bits" BLOB, "small" INTEGER, "wide" BIGINT, PRIMARY KEY ("key"));`
	if err != nil || preview.Plan == nil || !reflect.DeepEqual(preview.Plan.SQL, []string{wantSQL}) ||
		!reflect.DeepEqual(preview.Plan.Risks, []string{duckDBTypedCreateRisk}) {
		t.Fatal("typed CREATE did not produce the exact quoted immutable plan", err)
	}
	apply := tableedit.Apply{PlanID: preview.Plan.ID, Digest: preview.Plan.Digest, ExecutionID: "typed"}
	reply, err := store.Apply(ctx, actor, apply)
	if err != nil || reply.Outcome == nil || reply.Outcome.State != "applied" || reply.Outcome.Observed == nil {
		t.Fatalf("typed CREATE did not retain its committed observation: %+v / %v", reply.Outcome, err)
	}
	wantTypes := []string{"BOOLEAN", "BIGINT", "VARCHAR", "DECIMAL(38,38)", "BLOB", "INTEGER", "BIGINT"}
	observation := reply.Outcome.Observed
	for i, column := range draft.Columns {
		want := tableedit.ObservedColumn{Name: column.Name, NativeType: wantTypes[i], Nullable: column.Nullable}
		if !reflect.DeepEqual(observation.Columns[i], want) {
			t.Fatalf("unmatched typed observation at column %d: %+v", i, observation.Columns[i])
		}
	}
	identity, err := peer.observeDuckDBCreateIdentity(ctx, *loaded.Baseline, draft)
	if err != nil || identity != observation.NativeTargetID || !reflect.DeepEqual(observation.Keys[0].Columns, []string{"key"}) {
		t.Fatal("independent native owner did not observe the exact empty table and key", err)
	}
}

func TestDuckDBReviewedStructureCreateScalarAndCompositeKeys(t *testing.T) {
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-reviewed-structure-create-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		CompositePreview, KeyOnlyPreview json.RawMessage
		CompositePlan, KeyOnlyPlan       tableedit.Plan
		CompositeOutcome, KeyOnlyOutcome tableedit.Outcome
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		request json.RawMessage
		plan    tableedit.Plan
		outcome tableedit.Outcome
	}{{"composite", fixture.CompositePreview, fixture.CompositePlan, fixture.CompositeOutcome},
		{"scalar key only", fixture.KeyOnlyPreview, fixture.KeyOnlyPlan, fixture.KeyOnlyOutcome}} {
		t.Run(tc.name, func(t *testing.T) {
			actor, peer := reviewedCreateOwners(t)
			ctx := t.Context()
			command, err := protocol.ParseCommand(tc.request)
			if err != nil || command.Structure == nil || !command.Structure.ValidDuckDBCreate(command.Type) {
				t.Fatal("exact shared CREATE draft was not admitted", err)
			}
			draft := *command.Structure.Draft
			var store tableedit.Store
			load, err := store.Load(ctx, actor, tc.plan.Target)
			if err != nil || load.Baseline == nil {
				t.Fatal("could not hold the absent native target", err)
			}
			preview, err := store.PreviewContext(ctx, actor, load.Baseline.ID, draft)
			expected := strings.Replace(tc.plan.SQL[0], `"chosen ""catalog"`, `"reviewed structure"`, 1)
			if err != nil || preview.Plan == nil || !reflect.DeepEqual(preview.Plan.SQL, []string{expected}) ||
				!reflect.DeepEqual(preview.Plan.Risks, tc.plan.Risks) || tableedit.ValidDuckDBLegacyCreateDraft(draft) {
				t.Fatal("the native plan changed the shared SQL, key order or scope", err)
			}
			plan := preview.Plan
			apply, err := store.Apply(ctx, actor, tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: "typed-keys"})
			if err != nil || apply.Outcome == nil || apply.Outcome.State != "applied" || apply.Outcome.Observed == nil {
				t.Fatal("the reviewed key shape did not commit with a native observation", err)
			}
			observed := apply.Outcome.Observed
			if tc.outcome.Observed == nil || !reflect.DeepEqual(observed.Columns, tc.outcome.Observed.Columns) ||
				!reflect.DeepEqual(observed.Keys, tc.outcome.Observed.Keys) {
				t.Fatal("durable observation changed exact types, nullability or declared key order")
			}
			identity, err := peer.observeDuckDBCreateIdentity(ctx, *load.Baseline, draft)
			if err != nil || identity != observed.NativeTargetID {
				t.Fatal("the independent native owner did not confirm the exact empty table", err)
			}
		})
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
