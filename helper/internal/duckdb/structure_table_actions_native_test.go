//go:build cgo && darwin && arm64 && dbeer_duckdb_ofd

package duckdb

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

const actionFixtureSQL = `CREATE TABLE action_items (
 id BIGINT PRIMARY KEY, label VARCHAR DEFAULT 'item',
 title VARCHAR GENERATED ALWAYS AS (upper(label)) VIRTUAL,
 amount DECIMAL(20,3) DEFAULT 1.250, UNIQUE(label));
COMMENT ON TABLE action_items IS 'Reviewed objects';
COMMENT ON COLUMN action_items.label IS 'Display name';
INSERT INTO action_items(id,label,amount) VALUES (1,'A',34.125),(2,NULL,NULL);`

type tableActionReceiptProbe struct {
	duckDBTableActionsOwner
	loseAck func(reviewedTxCommand) bool
}

func (p tableActionReceiptProbe) StructureApplySteps(ctx context.Context, base tableedit.Baseline, plan tableedit.Plan) []tableedit.Execution {
	return []tableedit.Execution{p.applyTableAction(ctx, base, plan, p.loseAck)}
}

func openTableActions(t *testing.T, ddl string) (duckDBTableActionsOwner, *Session, tableedit.Target) {
	t.Helper()
	create, peer := reviewedCreateOwners(t)
	create.Close()
	settings := connection(peer.selected)
	settings.DuckDB.ReviewedWrites = true
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
	settings.SessionPurpose = protocol.DuckDBTableActionsPurpose
	opened, err := Open(t.Context(), settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(opened.Close)
	owner := opened.(duckDBTableActionsOwner)
	if !owner.SupportsReviewedTableActions() || owner.SupportsReviewedReconstruction() || owner.SupportsReviewedStructureCreate() || !owner.SupportsRetainedStructureStatus() {
		t.Fatal("table actions shared the wrong owner")
	}
	managedFixtureSQL(t, peer.conn, ddl)
	return owner, peer, tableedit.Target{Schema: "main", Table: "action_items"}
}
func tableActionDraft(drop bool) tableedit.Draft {
	if drop {
		return tableedit.Draft{DropTable: true, AuthoringVersion: 4, AllowDestructive: true}
	}
	name := `new"items`
	return tableedit.Draft{RenameTable: &name, AuthoringVersion: 2, AllowDestructive: true}
}
func TestDuckDBTableActionsNativeRenameDropAndReceipts(t *testing.T) {
	for _, scenario := range []string{"rename", "drop", "keyless rename", "indexed drop", "stale row", "stale annotation", "stale target", "stale relation", "stale dependency", "rollback rename", "rollback drop", "unknown rename", "unknown drop", "late rename", "late drop"} {
		t.Run(scenario, func(t *testing.T) {
			ddl := actionFixtureSQL
			drop := strings.HasSuffix(scenario, "drop")
			switch scenario {
			case "keyless rename":
				ddl = `CREATE TABLE action_items(label VARCHAR, bytes BLOB);INSERT INTO action_items VALUES(NULL,NULL),(NULL,NULL),('NULL',from_hex('00ff'));`
			case "indexed drop":
				ddl += `CREATE UNIQUE INDEX lower_label ON action_items((system.main.lower(label)));CREATE INDEX by_amount ON action_items(amount,id);`
			}
			actor, peer, target := openTableActions(t, ddl)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			owner := tableActionReceiptProbe{actor, func(cmd reviewedTxCommand) bool {
				if cmd == reviewedApplyCommand && strings.HasPrefix(scenario, "rollback") {
					cancel()
				}
				if cmd == reviewedCommitCommand && strings.HasPrefix(scenario, "late") {
					managedFixtureSQL(t, peer.conn, `CREATE TABLE action_items(other VARCHAR)`)
				}
				return cmd == reviewedCommitCommand && strings.HasPrefix(scenario, "unknown")
			}}
			var store tableedit.Store
			loaded, err := store.Load(ctx, owner, target)
			if err != nil || loaded.Baseline == nil {
				t.Fatal("did not load complete table", err)
			}
			base := *loaded.Baseline
			if scenario != "keyless rename" && (base.DuckDBComments == nil || base.Columns[2].DuckDBGeneratedExpression == nil || base.Columns[1].DefaultExpression == nil || len(base.Keys) != 2) {
				t.Fatal("missing annotations or definitions")
			}
			if scenario == "indexed drop" {
				if _, err := store.PreviewContext(ctx, owner, base.ID, tableActionDraft(false)); err == nil {
					t.Fatal("unsupported indexed rename admitted")
				}
			}
			draft := tableActionDraft(drop)
			preview, err := store.PreviewContext(ctx, owner, base.ID, draft)
			if err != nil || preview.Plan == nil || !preview.Plan.Destructive || preview.Plan.DroppedTarget != drop || (preview.Plan.ResultTarget == nil) != drop {
				t.Fatal("missing exact preview", err)
			}
			plan := preview.Plan
			sql := `ALTER TABLE "reviewed structure"."main"."action_items" RENAME TO "new""items";`
			if drop {
				sql = `DROP TABLE "reviewed structure"."main"."action_items" RESTRICT;`
			}
			if !slices.Equal(plan.SQL, []string{sql}) || len(plan.Risks) < 2 || plan.Risks[0] != base.Limitations[1] || scenario == "indexed drop" && !slices.Contains(plan.Risks, tableedit.DuckDBTableDropIndexesRisk) {
				t.Fatal("incomplete SQL or warnings")
			}
			untouched, err := owner.StructureLoad(ctx, target)
			if err != nil || untouched.Fingerprint != base.Fingerprint {
				t.Fatal("preview changed the source")
			}
			switch scenario {
			case "stale row":
				managedFixtureSQL(t, peer.conn, `UPDATE action_items SET amount=5.250 WHERE id=2`)
			case "stale annotation":
				managedFixtureSQL(t, peer.conn, `COMMENT ON COLUMN action_items.label IS 'changed'`)
			case "stale target":
				managedFixtureSQL(t, peer.conn, `CREATE TABLE "New""Items"(id INTEGER)`)
			case "stale relation":
				managedFixtureSQL(t, peer.conn, `DROP TABLE action_items;`+actionFixtureSQL)
			case "stale dependency":
				managedFixtureSQL(t, peer.conn, `CREATE VIEW added_late AS SELECT id FROM action_items`)
			}
			apply := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: "table-action"}
			reply, err := store.Apply(ctx, owner, apply)
			out := reply.Outcome
			if err != nil || out == nil || len(out.Steps) != 1 {
				t.Fatal("missing table action outcome", err)
			}
			switch {
			case strings.HasPrefix(scenario, "stale"):
				if out.State != "failed" || out.Steps[0].State != "notStarted" || out.Observed != nil || out.DroppedTarget {
					t.Fatal("stale table action was dispatched", out.State, out.Steps[0].State)
				}
			case strings.HasPrefix(scenario, "rollback"):
				current, err := owner.StructureLoad(t.Context(), target)
				if err != nil || current.Fingerprint != base.Fingerprint || out.Steps[0].State != "rolledBack" || out.DroppedTarget {
					t.Fatal("cancellation did not restore original table", out.State, out.Steps[0].State, err)
				}
			case strings.HasPrefix(scenario, "unknown"):
				if out.State != "outcomeUnknown" || out.Steps[0].State != "unknown" || out.Observed != nil || out.DroppedTarget || owner.TransactionStatus() != "unknown" {
					t.Fatal("lost commit acquired a known result", out.State)
				}
			case strings.HasPrefix(scenario, "late"):
				if out.State != "applied" || out.Observed != nil || out.RefreshError == "" || out.DroppedTarget != drop {
					t.Fatal("late replacement inherited observed status", out.State)
				}
			case drop:
				if out.State != "applied" || !out.DroppedTarget || out.Observed != nil || out.RefreshError != "" || !owner.nameFree(ctx, target.Table) {
					t.Fatal("did not verify original table absence", out.State, out.Steps[0].State)
				}
			default:
				if out.State != "applied" || out.DroppedTarget || out.Observed == nil || !tableedit.DuckDBTableRenameObserved(base, *out.Observed, *plan.ResultTarget) || out.RefreshError != "" {
					t.Fatal("original metadata not retained by RENAME", out.State, out.Steps[0].State)
				}
			}
			if _, err := store.Apply(t.Context(), owner, apply); !errors.Is(err, tableedit.ErrStale) || !reflect.DeepEqual(store.Status().Outcome, out) {
				t.Fatal("table action replayed", err)
			}
		})
	}
}

func TestDuckDBTableActionsRejectUnsupportedDependencies(t *testing.T) {
	for _, ddl := range []string{
		actionFixtureSQL + `CREATE VIEW by_id AS SELECT id FROM action_items`,
		actionFixtureSQL + `CREATE MACRO by_id() AS TABLE SELECT id FROM action_items`,
		actionFixtureSQL + `CREATE TABLE child(value BIGINT REFERENCES action_items(id))`,
		`CREATE TABLE parents(id INTEGER PRIMARY KEY);CREATE TABLE action_items(id INTEGER REFERENCES parents(id))`,
		actionFixtureSQL + `CREATE TYPE priority AS ENUM ('high','low')`,
		actionFixtureSQL + `CREATE INDEX external_expr ON action_items((lower(label)))`,
		`CREATE TABLE action_items(id BIGINT CHECK(id>0))`,
		`CREATE TABLE action_items AS SELECT i FROM system.main.range(1001) t(i)`,
	} {
		owner, peer, target := openTableActions(t, ddl)
		if _, err := owner.StructureLoad(t.Context(), target); err == nil {
			t.Fatal("unknown dependency or oversized table permitted a whole-table change")
		}
		owner.Close()
		peer.Close()
	}
}
