package mariadb

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

type mariaDBNativeStorageAppendApplyOwner struct {
	*Session
	t *testing.T
}

func (owner mariaDBNativeStorageAppendApplyOwner) StructureLoad(context.Context, tableedit.Target) (tableedit.Baseline, error) {
	owner.t.Error("COPY attempted a name-only observation after releasing the write lock")
	return tableedit.Baseline{}, tableedit.ErrStale
}

func TestMariaDBReviewedNativeStorageAppendLive(t *testing.T) {
	owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
	for _, engine := range []string{"Aria", "MyISAM"} {
		t.Run(engine, func(t *testing.T) {
			ctx := context.Background()
			target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("g1_storage_append_%d", time.Now().UnixNano())}
			q := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
			dataRun(t, peer, "CREATE TABLE "+q+" (`z` INT NOT NULL, `a``b` BIGINT) "+mariaDBExplicitCreateSuffix(engine))
			defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
			dataRun(t, peer, "INSERT INTO "+q+" VALUES(7,NULL),(7,NULL),(7,9007199254740993),(7,-9223372036854775808)")
			dataRun(t, owner, "SELECT LAST_INSERT_ID(713)")
			rows := dataRun(t, owner, "SELECT z,`a``b`,LAST_INSERT_ID() FROM "+q+" ORDER BY z,`a``b`").Rows
			column := tableedit.Column{Name: "e`x", Type: tableedit.DataType{Kind: "integer"}, Nullable: true, Default: tableedit.Default{Kind: "null"}}
			draft := tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, Columns: []tableedit.Column{column}}
			var store tableedit.Store
			load := func() *tableedit.Baseline {
				t.Helper()
				loaded, err := store.Load(ctx, owner, target)
				if err != nil || loaded.Baseline == nil || !loaded.Baseline.ObservedExplicitMariaDBCreate(engine) {
					t.Fatalf("load plain storage target: %v", err)
				}
				return loaded.Baseline
			}
			b := load()
			for _, mutate := range []func(*tableedit.Draft){
				func(d *tableedit.Draft) { d.AllowDestructive = false },
				func(d *tableedit.Draft) { d.AuthoringVersion = 2 },
				func(d *tableedit.Draft) { d.Columns[0].Type.Kind = "bigint" },
				func(d *tableedit.Draft) { d.Columns[0].Default.Kind = "none" },
				func(d *tableedit.Draft) { d.Columns[0].Name = "Z" },
				func(d *tableedit.Draft) {
					d.Changes = []tableedit.ColumnChange{{Name: "z", Nullable: &column.Nullable}}
				},
			} {
				refused := draft
				refused.Columns = []tableedit.Column{column}
				mutate(&refused)
				if p, err := owner.StructurePrepare(ctx, *b, refused); err == nil || len(p.SQL) != 0 {
					t.Fatal("an extra or unsupported storage edit reached reviewed SQL")
				}
			}
			preview := func(b *tableedit.Baseline) *tableedit.Plan {
				t.Helper()
				p, err := store.PreviewContext(ctx, owner, b.ID, draft)
				if err != nil || p.Plan == nil || !p.Plan.Destructive || len(p.Plan.SQL) != 1 || len(p.Plan.Conditions) != 1 ||
					len(p.Plan.Consequences) != 1 || p.Plan.Consequences[0].Kind != "storageRebuild" {
					t.Fatalf("reviewed COPY plan unavailable: %v", err)
				}
				if p.Plan.SQL[0] != mariaDBDDLPrefix+"ALTER TABLE "+q+" ADD COLUMN `e``x` INT NULL DEFAULT NULL, ALGORITHM=COPY, LOCK=EXCLUSIVE;" {
					t.Fatal("preview changed the exact native COPY and lock clause")
				}
				return p.Plan
			}
			apply := func(plan *tableedit.Plan) *tableedit.Outcome {
				t.Helper()
				result, err := store.Apply(ctx, mariaDBNativeStorageAppendApplyOwner{owner, t}, tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()})
				if err != nil || result.Outcome == nil || len(result.Outcome.Steps) != 1 {
					t.Fatalf("native COPY receipt unavailable: %v", err)
				}
				return result.Outcome
			}
			p := preview(b)
			owner.structureExecuteOverride = func(execute func() error) error {
				dataRun(t, peer, "ALTER TABLE "+q+" COMMENT='late native option'")
				return execute()
			}
			out := apply(p)
			owner.structureExecuteOverride = nil
			if out.Steps[0].State != "notStarted" || out.Observed != nil || out.RefreshError == "" {
				t.Fatalf("late native option change reached COPY: %+v", out.Steps)
			}
			if _, err := store.PreviewContext(ctx, owner, load().ID, draft); err == nil {
				t.Fatal("an unreviewed storage option was admitted")
			}
			dataRun(t, peer, "ALTER TABLE "+q+" COMMENT=''")
			p = preview(load())
			owner.structureExecuteOverride = func(execute func() error) error {
				if err := execute(); err != nil {
					return err
				}
				for _, sql := range []string{"ALTER TABLE " + q + " NOWAIT ADD COLUMN late INT", "SET STATEMENT lock_wait_timeout=1 FOR INSERT INTO " + q + " VALUES(8,9,NULL)"} {
					response := peer.Execute(ctx, protocol.Command{Type: "execute", SQL: sql})
					if response.Type != "error" || !response.Connected || response.SQLState != "HY000" {
						t.Errorf("independent operation escaped the owner lock: %s %s", response.Type, response.SQLState)
					}
				}
				return nil
			}
			out = apply(p)
			owner.structureExecuteOverride = nil
			if out.State != "applied" || out.Steps[0].Message != "" || out.Observed == nil || !out.Observed.ObservedExplicitMariaDBCreate(engine) {
				t.Fatalf("locked storage append did not verify its native transition: %+v", out.Steps)
			}
			if !strings.Contains(out.Observed.NativeDefinition, "`e``x` int(11) DEFAULT NULL") || len(out.Observed.Columns) != 3 || out.Observed.Columns[0].Name != "z" || out.Observed.Columns[1].Name != "a`b" || out.Observed.Columns[2].Name != column.Name {
				t.Fatal("appended column or original ordered column definitions changed")
			}
			observed := dataRun(t, owner, "SELECT z,`a``b`,LAST_INSERT_ID(),`e``x` FROM "+q+" ORDER BY z,`a``b`").Rows
			for i := range rows {
				rows[i] = append(rows[i], nil)
			}
			if !reflect.DeepEqual(rows, observed) {
				t.Fatal("COPY changed retained duplicates, NULL, exact integers or LAST_INSERT_ID")
			}
			if retained := store.Status().Outcome; retained == nil || retained.ExecutionID != out.ExecutionID || retained.State != "applied" {
				t.Fatal("original owner lost the acknowledged COPY receipt")
			}
			if _, err := store.Apply(ctx, owner, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()}); err == nil {
				t.Fatal("acknowledged COPY replayed")
			}
			dataRun(t, peer, "ALTER TABLE "+q+" NOWAIT ADD COLUMN late INT")
		})
	}
}
