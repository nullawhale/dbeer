//go:build cgo && darwin && arm64 && dbeer_duckdb_ofd

package duckdb

import (
	"reflect"
	"strings"
	"testing"

	"dbeer/helper/internal/tableedit"
)

const projectedViewDDL = `CREATE TABLE witness(id BIGINT PRIMARY KEY, label VARCHAR, payload INTEGER);
    INSERT INTO witness VALUES (1,'alpha',NULL),(2,'beta',8);
    CREATE VIEW label_view AS SELECT label AS caption, id FROM main.witness;
    COMMENT ON VIEW label_view IS 'bound projection';
    CREATE TABLE independent(id INTEGER);
    CREATE VIEW other_view AS SELECT id FROM independent;`

func TestDuckDBReconstructionViewsPreserveColumnBindings(t *testing.T) {
	for _, scenario := range []string{"apply", "guard", "stale view", "stale comment", "unknown"} {
		t.Run(scenario, func(t *testing.T) {
			owner, peer := openReconstructionOwners(t)
			ctx := t.Context()
			managedFixtureSQL(t, peer.conn, projectedViewDDL)
			target := tableedit.Target{Schema: "main", Table: "witness"}
			var store tableedit.Store
			inventory, err := owner.reconstructionViews(ctx)
			if err != nil || len(inventory) != 2 || inventory[0].Name != "label_view" || !reflect.DeepEqual(inventory[0].Columns, []string{"label", "id"}) {
				t.Fatal("incomplete projection metadata", len(inventory), err)
			}
			if scenario == "guard" {
				load, err := store.Load(ctx, owner, target)
				if err != nil || load.Baseline == nil {
					t.Fatal("no baseline", err)
				}
				for _, change := range []tableedit.ColumnChange{{Name: "label", Drop: true}, {Name: "label", Nullable: new(false)}} {
					draft := tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{change}}
					if _, err := store.PreviewContext(ctx, owner, load.Baseline.ID, draft); err == nil {
						t.Fatal("a projected column was changed")
					}
				}
				for _, stmt := range []string{`CREATE VIEW unsafe_view AS SELECT * FROM witness`, `CREATE VIEW unsafe_view AS SELECT upper(label) AS caption FROM witness`, `CREATE VIEW unsafe_view AS SELECT id FROM label_view`, `CREATE VIEW unsafe_view AS SELECT id FROM witness WHERE id>0`} {
					managedFixtureSQL(t, peer.conn, stmt)
					if _, err := store.Load(ctx, owner, target); err == nil {
						t.Fatal("unreviewed view dependency admitted")
					}
					managedFixtureSQL(t, peer.conn, "DROP VIEW unsafe_view")
				}
				return
			}
			base, plan, call := reviewedReconstructionPlan(t, &store, owner, target, []string{"payload", "label", "id"})
			if !reflect.DeepEqual(inventory, base.DuckDBViews) || strings.Contains(plan.SQL[0], "label_view") {
				t.Fatal("view definitions must not run as DDL")
			}
			switch scenario {
			case "stale view":
				managedFixtureSQL(t, peer.conn, "DROP VIEW label_view; CREATE VIEW label_view AS SELECT label AS caption,id FROM witness; COMMENT ON VIEW label_view IS 'bound projection'")
			case "stale comment":
				managedFixtureSQL(t, peer.conn, "COMMENT ON VIEW label_view IS 'revised'")
			}
			probe := reconstructionReceiptProbe{duckDBReconstructionOwner: owner, loseAck: func(c reviewedTxCommand) bool { return c == reviewedCommitCommand && scenario == "unknown" }}
			result, err := store.Apply(ctx, probe, call)
			if strings.HasPrefix(scenario, "stale") {
				if err == nil && (result.Outcome == nil || result.Outcome.State != "failed") {
					t.Fatal("a replaced view was ignored")
				}
				if got := managedFixtureBrowse(t, peer, "witness"); len(got.Columns) != 3 || got.Columns[0].Name != "id" {
					t.Fatal("stale rebuild changed table")
				}
				return
			}
			if err != nil || result.Outcome == nil {
				t.Fatal("missing projection outcome", err)
			}
			if scenario == "unknown" {
				if result.Outcome.State != "outcomeUnknown" {
					t.Fatal("lost acknowledgement misreported")
				}
				if _, err := store.Apply(ctx, probe, call); err == nil {
					t.Fatal("uncertain operation replayed")
				}
			} else if result.Outcome.State != "applied" || result.Outcome.Observed == nil || !reflect.DeepEqual(result.Outcome.Observed.DuckDBViews, inventory) {
				t.Fatal("view was not preserved", result.Outcome.State)
			}
			_, rows, err := peer.catalogQuery(ctx, "SELECT caption,id FROM label_view ORDER BY id")
			if err != nil || !reflect.DeepEqual(rows, [][]any{{"alpha", int64(1)}, {"beta", int64(2)}}) {
				t.Fatal("view no longer resolves the original data")
			}
		})
	}
}
