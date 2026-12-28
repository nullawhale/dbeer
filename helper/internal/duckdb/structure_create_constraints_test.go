//go:build cgo && darwin && arm64

package duckdb

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
	db "github.com/duckdb/duckdb-go-bindings"
)

// The catalog reader admits only SELECT. Exercise constraint rejection on
// the native write path and distinguish it from a parser or policy error.
func requireDuckDBConstraintViolation(t *testing.T, peer *Session, stmt string) {
	t.Helper()
	var result db.Result
	defer db.DestroyResult(&result)
	if db.Query(peer.conn, stmt, &result) == db.StateSuccess || db.ResultErrorType(&result) != db.ErrorTypeConstraint {
		t.Fatal("expected a native constraint failure", db.ResultErrorType(&result))
	}
}

func TestDuckDBReviewedStructureCreateConstraints(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-create-constraints-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Table  string
		Drafts []tableedit.Draft
	}
	if err := json.Unmarshal(raw, &fixture); err != nil || len(fixture.Drafts) != 3 {
		t.Fatal("invalid fixture", err)
	}
	for _, scenario := range []string{"keyless", "unique", "primary", "stale", "missing", "replay"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			actor, peer := reviewedCreateOwners(t)
			if scenario != "missing" {
				managedFixtureSQL(t, peer.conn, "CREATE TABLE parent(id BIGINT UNIQUE); INSERT INTO parent VALUES (9),(10)")
			}
			target := tableedit.Target{Schema: "main", Table: fixture.Table, Create: true}
			var store tableedit.Store
			loaded, err := store.Load(ctx, actor, target)
			if err != nil {
				t.Fatal(err)
			}
			draft := fixture.Drafts[2]
			if scenario == "keyless" {
				draft = fixture.Drafts[0]
			}
			if scenario == "unique" {
				draft = fixture.Drafts[1]
			}
			preview, err := store.PreviewContext(ctx, actor, loaded.Baseline.ID, draft)
			if scenario == "missing" {
				if err == nil {
					t.Fatal("missing parent allowed")
				}
				return
			}
			if err != nil || preview.Plan == nil {
				t.Fatal("constrained table refused", err)
			}
			p := preview.Plan
			if len(p.SQL) != 1 || !strings.Contains(p.SQL[0], `"local""code" VARCHAR NOT NULL`) ||
				!reflect.DeepEqual(p.Risks, []string{tableedit.DuckDBCreateConstraintsRisk}) {
				t.Fatal("incomplete preview")
			}
			if scenario == "stale" {
				managedFixtureSQL(t, peer.conn, "DROP TABLE parent; CREATE TABLE parent(id BIGINT UNIQUE)")
			}
			var owner tableedit.Adapter = actor
			if scenario == "replay" {
				owner = unacknowledgedDuckDBCreate{actor}
			}
			apply := tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: p.ID}
			result, err := store.Apply(ctx, owner, apply)
			if err != nil || result.Outcome == nil || len(result.Outcome.Steps) != 1 {
				t.Fatal("missing constrained CREATE outcome", err)
			}
			out := result.Outcome
			if scenario == "stale" {
				if out.Steps[0].State != "notStarted" || out.Observed != nil {
					t.Fatal("stale parent was used")
				}
				if _, err := actor.StructureLoad(ctx, target); err != nil {
					t.Fatal("stale CREATE ran")
				}
				return
			}
			if scenario == "replay" {
				if out.State != "outcomeUnknown" || out.Observed != nil {
					t.Fatal("unconfirmed CREATE reported as known")
				}
				if _, err := store.Apply(ctx, owner, apply); err == nil {
					t.Fatal("CREATE was replayable")
				}
				return
			}
			if out.State != "applied" || out.Observed == nil || !reflect.DeepEqual(out.Observed.Keys, tableedit.DuckDBCreateKeys(draft)) || !reflect.DeepEqual(out.Observed.Columns, tableedit.DuckDBCreateColumns(draft)) {
				t.Fatal("wrong constraint observation", out.State, out.Steps[0].State)
			}
			managedFixtureSQL(t, peer.conn, `INSERT INTO ordered_requirements VALUES (1,'one',9,NULL)`)
			requireDuckDBConstraintViolation(t, peer, `INSERT INTO ordered_requirements VALUES (2,NULL,9,NULL)`)
			if scenario == "keyless" {
				managedFixtureSQL(t, peer.conn, `INSERT INTO ordered_requirements VALUES (1,'one',9,NULL)`)
				return
			}
			for _, stmt := range []string{
				`INSERT INTO ordered_requirements VALUES (2,'one',9,NULL)`,
				`INSERT INTO ordered_requirements VALUES (3,'three',1,NULL)`,
			} {
				requireDuckDBConstraintViolation(t, peer, stmt)
			}
			const insertDuplicate = `INSERT INTO ordered_requirements VALUES (1,'two',10,NULL)`
			if scenario == "primary" {
				requireDuckDBConstraintViolation(t, peer, insertDuplicate)
			} else {
				managedFixtureSQL(t, peer.conn, insertDuplicate)
			}
		})
	}
}

func TestDuckDBAtomicCreateOrderedParent(t *testing.T) {
	ctx := t.Context()
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-create-constraints-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct{ Migration tableedit.MigrationDraft }
	if err = json.Unmarshal(raw, &fixture); err != nil || len(fixture.Migration.Objects) != 2 {
		t.Fatal("missing prerequisite fixture", err)
	}
	_, peer := reviewedCreateOwners(t)
	settings := connection(peer.selected)
	settings.DuckDB.ReviewedWrites = true
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
	settings.SessionPurpose = protocol.DuckDBAtomicCreateMigrationPurpose
	native, err := Open(ctx, settings)
	if err != nil {
		t.Fatal(err)
	}
	defer native.Close()
	actor := native.(*Session)
	var store tableedit.MigrationStore
	d := fixture.Migration
	d.Objects[0].After = []string{}
	if tableedit.ValidDuckDBAtomicCreateMigrationDraft(d) {
		t.Fatal("new parent accepted without explicit prerequisite")
	}
	d.Objects[0].After = []string{"make-parent"}
	d.Objects[1].Draft.Columns[0].Type.Kind = "integer"
	if tableedit.ValidDuckDBAtomicCreateMigrationDraft(d) {
		t.Fatal("parent key with a mismatched native type allowed")
	}
	d.Objects[1].Draft.Columns[0].Type.Kind = "bigint"
	d.Objects[0].Draft.Keys[2].ReferenceColumns[0] = "different"
	if tableedit.ValidDuckDBAtomicCreateMigrationDraft(d) {
		t.Fatal("reference to non-key allowed")
	}
	d.Objects[0].Draft.Keys[2].ReferenceColumns[0] = "id"
	preview, err := store.PreviewDuckDBAtomicCreate(ctx, actor, d)
	if err != nil || preview.Plan == nil || len(preview.Plan.Steps) != 2 || preview.Plan.Steps[0].ObjectID != "make-parent" {
		t.Fatal("ordered parent was not previewed first", err)
	}
	request := tableedit.Apply{PlanID: preview.Plan.ID, Digest: preview.Plan.Digest, ExecutionID: "parent-child"}
	result, err := store.ApplyDuckDBAtomicCreate(ctx, actor, request)
	if err != nil || result.Outcome == nil || result.Outcome.State != "applied" || len(result.Outcome.Steps) != 2 {
		if result.Outcome != nil {
			t.Log(result.Outcome.State, result.Outcome.Steps[0].State)
		}
		t.Fatal("parent and child did not commit as a single unit", err)
	}
	requireDuckDBConstraintViolation(t, peer, `INSERT INTO child VALUES(1,'one',5,NULL)`)
	managedFixtureSQL(t, peer.conn, `INSERT INTO parent VALUES (5); INSERT INTO child VALUES (1,'one',5,NULL)`)
	requireDuckDBConstraintViolation(t, peer, `DELETE FROM parent WHERE id=5`)
}
