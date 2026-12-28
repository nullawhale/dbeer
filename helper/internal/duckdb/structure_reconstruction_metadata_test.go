//go:build cgo && darwin && arm64 && dbeer_duckdb_ofd

package duckdb

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

const annotatedDDL = `CREATE TABLE annotations (
 id INTEGER PRIMARY KEY, label VARCHAR DEFAULT 'item',
 title VARCHAR GENERATED ALWAYS AS (upper(label)) VIRTUAL,
 qty INTEGER NOT NULL DEFAULT 3,
 total INTEGER GENERATED ALWAYS AS ((qty * 2)) VIRTUAL,
 amount DECIMAL(20,3) DEFAULT 1.250);
COMMENT ON TABLE annotations IS 'Owner''s table; SELECT text';
COMMENT ON COLUMN annotations.label IS 'A''s title';
COMMENT ON COLUMN annotations.total IS 'Derived';
CREATE INDEX note_qty ON annotations USING ART (qty,label);
CREATE UNIQUE INDEX normalized ON annotations USING ART ((system.main.lower("label")));
INSERT INTO annotations(id,label,qty) VALUES (1,'A',4),(2,'b',8);`

func TestDuckDBReconstructionPreservesAnnotationsAndExpressions(t *testing.T) {
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-reconstruction-metadata-v1.json")
	var fixture struct {
		Version           int
		Capability, Table string
		DuckDBComments    *tableedit.DuckDBComments
		Draft             tableedit.Draft
	}
	if err != nil || json.Unmarshal(raw, &fixture) != nil || fixture.Version != 1 || fixture.Capability != protocol.DuckDBReconstructionMetadataCapability {
		t.Fatal("missing metadata fixture")
	}
	for _, scenario := range []string{"apply", "reorder", "stale comments", "stale index", "unknown", "guard"} {
		t.Run(scenario, func(t *testing.T) {
			owner, peer := openReconstructionOwners(t)
			managedFixtureSQL(t, peer.conn, annotatedDDL)
			ctx := t.Context()
			target := tableedit.Target{Schema: "main", Table: fixture.Table}
			var store tableedit.Store
			loaded, err := store.Load(ctx, owner, target)
			if err != nil || loaded.Baseline == nil {
				t.Fatal("could not load annotated table", err)
			}
			base := loaded.Baseline
			if !reflect.DeepEqual(base.DuckDBComments, fixture.DuckDBComments) || len(base.Indexes) != 2 || base.Indexes[0].Definition == nil || !base.Indexes[0].Unique || base.Columns[2].DuckDBGeneratedExpression == nil {
				t.Fatal("incomplete annotations or ART facts", reflect.DeepEqual(base.DuckDBComments, fixture.DuckDBComments), len(base.Indexes), base.Columns[2].DuckDBGeneratedExpression != nil)
			}
			draft := fixture.Draft
			if scenario == "guard" {
				for _, change := range []tableedit.ColumnChange{
					{Name: "label", Drop: true},
					{Name: "title", Default: &tableedit.Default{Kind: "null"}},
					{Name: "qty", Default: &tableedit.Default{Kind: "text", Value: new("9")}},
					{Name: "qty", Default: &tableedit.Default{Kind: "expression", Value: new("now(); SELECT 1")}},
				} {
					if _, err := store.PreviewContext(ctx, owner, base.ID, tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{change}}); err == nil {
						t.Fatal("unsafe or lossy definition was admitted", change.Name)
					}
				}
				return
			}
			if scenario == "reorder" {
				draft = tableedit.Draft{AuthoringVersion: 5, AllowDestructive: true, Reconstruct: true, ColumnOrder: []string{"qty", "label", "amount", "id", "title", "total"}}
			}
			preview, err := store.PreviewContext(ctx, owner, base.ID, draft)
			if err != nil || preview.Plan == nil {
				t.Fatal("could not prepare metadata rebuild", err)
			}
			plan := preview.Plan
			if len(plan.SQL) != 1 || !plan.Destructive || !strings.Contains(plan.SQL[0], "COMMENT ON TABLE ") || !strings.Contains(plan.SQL[0], " IS 'Owner''s table; SELECT text';") || !strings.Contains(plan.SQL[0], "CREATE UNIQUE INDEX ") || !strings.Contains(plan.SQL[0], "GENERATED ALWAYS AS ") {
				t.Fatal("preview was incomplete")
			}
			if scenario != "reorder" && (!strings.Contains(plan.SQL[0], `upper("new ""label")`) || !strings.Contains(plan.SQL[0], `system.main.lower("new ""label")`)) {
				t.Fatal("column rename did not update both operands")
			}
			if scenario == "stale comments" {
				managedFixtureSQL(t, peer.conn, "COMMENT ON COLUMN annotations.label IS 'changed'")
			}
			if scenario == "stale index" {
				managedFixtureSQL(t, peer.conn, "DROP INDEX note_qty; CREATE INDEX note_qty ON annotations USING ART(qty,label)")
			}
			call := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
			probe := reconstructionReceiptProbe{duckDBReconstructionOwner: owner, loseAck: func(c reviewedTxCommand) bool { return scenario == "unknown" && c == reviewedCommitCommand }}
			result, err := store.Apply(ctx, probe, call)
			if strings.HasPrefix(scenario, "stale") {
				if err == nil && (result.Outcome == nil || result.Outcome.State != "failed") {
					t.Fatal("stale metadata was applied")
				}
				if rows := managedFixtureBrowse(t, peer, "annotations"); len(rows.Columns) != 6 || len(rows.Rows) != 2 {
					t.Fatal("stale apply altered the table")
				}
				return
			}
			if err != nil || result.Outcome == nil {
				t.Fatal("missing metadata outcome", err)
			}
			if scenario == "unknown" {
				if result.Outcome.State != "outcomeUnknown" {
					t.Fatal("lost commit was misreported", result.Outcome.State)
				}
				if _, err := store.Apply(ctx, probe, call); err == nil {
					t.Fatal("lost commit was replayed")
				}
				return
			}
			if result.Outcome.State != "applied" || result.Outcome.Observed == nil {
				t.Fatal("metadata rebuild was not observed", result.Outcome.State, result.Outcome.Steps[0].Message)
			}
			after := result.Outcome.Observed
			if after.DuckDBComments == nil || len(after.Indexes) != 2 || after.Indexes[0].Definition == nil || after.NativeTargetID == base.NativeTargetID {
				t.Fatal("unobserved annotations or indexes")
			}
			if scenario == "reorder" {
				if after.DuckDBComments.Columns[5] == nil || *after.DuckDBComments.Columns[5] != "Derived" || after.DuckDBComments.Columns[4] != nil {
					t.Fatal("comment did not follow its column")
				}
			} else {
				managedFixtureSQL(t, peer.conn, "INSERT INTO annotations(id) VALUES (3)")
				rows := managedFixtureBrowse(t, peer, "annotations")
				if len(rows.Rows) != 3 || *rows.Rows[0][2] != "A" || *rows.Rows[0][6] != "17" || *rows.Rows[1][4] != "16" || *rows.Rows[2][2] != "NEW VALUE" || *rows.Rows[2][4] != "18" || rows.Rows[2][5] != nil || *rows.Rows[2][6] != "17" {
					t.Fatal("stored defaults or existing rows changed unexpectedly")
				}
				requireDuckDBConstraintViolation(t, peer, `INSERT INTO annotations(id,"new ""label") VALUES (4,'a')`)
			}
		})
	}
}
