package mariadb

import (
	"context"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/tableedit"
)

func TestMariaDBMigrationSelectedSupportingIndexLive(t *testing.T) {
	for _, drift := range []bool{false, true} {
		t.Run(strconv.FormatBool(drift), func(t *testing.T) {
			ctx := context.Background()
			owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
			namespace := dataIntegrationSettings(t).Database
			suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
			parent := tableedit.Target{Schema: namespace, Table: "migration_parent_" + suffix}
			child := tableedit.Target{Schema: namespace, Table: "migration_child_" + suffix}
			qualify := func(target tableedit.Target) string {
				return QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
			}
			qParent, qChild := qualify(parent), qualify(child)
			const key = "selected_parent_fk"
			const support = "reviewed_new_support"
			dataRun(t, peer, "CREATE TABLE "+qParent+" (id INT PRIMARY KEY, amount BIGINT DEFAULT NULL) ENGINE=InnoDB")
			defer dataRun(t, peer, "DROP TABLE IF EXISTS "+qParent)
			dataRun(t, peer, "CREATE TABLE "+qChild+" (id INT PRIMARY KEY, prior_parent INT, new_parent INT, KEY old_support(prior_parent), CONSTRAINT "+
				QuoteIdentifier(key)+" FOREIGN KEY (prior_parent) REFERENCES "+qParent+"(id)) ENGINE=InnoDB")
			defer dataRun(t, peer, "DROP TABLE IF EXISTS "+qChild)
			dataRun(t, peer, "INSERT INTO "+qParent+" VALUES (1,9007199254740993),(2,NULL)")
			dataRun(t, peer, "INSERT INTO "+qChild+" VALUES (3,1,2),(4,NULL,NULL)")
			originalRows := dataRun(t, peer, "SELECT id,prior_parent,new_parent FROM "+qChild+" ORDER BY id").Rows
			renamed := "renamed_id"
			draft := tableedit.MigrationDraft{Version: 1, Objects: []tableedit.MigrationObject{
				{ID: "rename", Target: parent, Draft: tableedit.Draft{AuthoringVersion: 2, Columns: []tableedit.Column{}, Changes: []tableedit.ColumnChange{{Name: "id", RenameTo: &renamed}}}},
				{ID: "support", Target: child, After: []string{"rename"}, Draft: tableedit.Draft{Columns: []tableedit.Column{}, Indexes: []tableedit.IndexEdit{{Action: "add", Name: support, Columns: []string{"new_parent"}}}}},
			}, Repairs: []tableedit.MigrationRepair{{ID: "repair", Target: child, Key: key, Action: "replace", Replacement: &tableedit.KeyEdit{
				Action: "add", Kind: "foreign", Name: key, Columns: []string{"new_parent"}, Reference: &parent,
				ReferenceColumns: []string{renamed}, OnUpdate: "RESTRICT", OnDelete: "RESTRICT",
			}}}}
			var store tableedit.MigrationStore
			withoutIndex := draft
			withoutIndex.Objects = draft.Objects[:1]
			if refused, err := store.Preview(ctx, owner, withoutIndex); err == nil || refused.Plan != nil {
				t.Fatal("migration silently added the missing supporting index")
			}
			preview, err := store.Preview(ctx, owner, draft)
			if err != nil || preview.Plan == nil || len(preview.Plan.Steps) != 4 || !preview.Plan.Destructive {
				t.Fatalf("supporting-index migration could not be reviewed: %v", err)
			}
			plan := preview.Plan
			for i, token := range []string{" DROP FOREIGN KEY ", " RENAME COLUMN ", "CREATE INDEX ", " ADD CONSTRAINT "} {
				step := plan.Steps[i]
				if step.Atomic || len(step.SQL) != 1 || !strings.Contains(step.SQL[0], token) || !strings.HasPrefix(step.SQL[0], mariaDBDDLPrefix) {
					t.Fatalf("unexpected native order or unit boundaries: step %d", i)
				}
			}
			apply := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
			exported, err := store.Export(apply)
			if err != nil || exported.Export == nil || !strings.Contains(exported.Export.SQL, support) {
				t.Fatalf("supporting-index step was omitted from the reviewed migration export: %v", err)
			}
			childBefore, err := owner.StructureLoad(ctx, child)
			if err != nil || len(childBefore.Keys) != 2 || len(childBefore.Indexes) != 2 {
				t.Fatal("preview or export changed native source metadata")
			}
			if drift {
				completed := 0
				owner.afterStructureStep = func(_ int) {
					completed++
					if completed == 3 {
						owner.afterStructureStep = nil
						dataRun(t, peer, "ALTER TABLE "+qChild+" ADD COLUMN late_change INT")
					}
				}
			}
			result, err := store.Apply(ctx, owner, apply)
			if err != nil || result.Outcome == nil || len(result.Outcome.Steps) != 4 {
				t.Fatalf("reviewed migration report was unavailable: %v", err)
			}
			expectedState, last := "applied", "applied"
			if drift {
				expectedState, last = "partiallyApplied", "notStarted"
			}
			if result.Outcome.State != expectedState || result.Outcome.Steps[2].State != "applied" || result.Outcome.Steps[3].State != last {
				t.Fatalf("unexpected migration checkpoint states: %s %+v", result.Outcome.State, result.Outcome.Steps)
			}
			observed, err := peer.StructureLoad(ctx, child)
			if err != nil {
				t.Fatal(err)
			}
			newIndex, newKey := false, false
			for _, index := range observed.Indexes {
				newIndex = newIndex || index.Name == support && tableedit.SupportingIndex(index, []string{"new_parent"})
			}
			for _, constraint := range observed.Keys {
				newKey = newKey || constraint.Name == key && reflect.DeepEqual(constraint.Columns, []string{"new_parent"}) &&
					reflect.DeepEqual(constraint.ReferenceColumns, []string{renamed})
			}
			if !newIndex || newKey == drift || !reflect.DeepEqual(originalRows, dataRun(t, peer, "SELECT id,prior_parent,new_parent FROM "+qChild+" ORDER BY id").Rows) {
				t.Fatal("expected native index, foreign-key effect, or unchanged rows unavailable")
			}
			if current := store.Status().Outcome; current == nil || current.ExecutionID != apply.ExecutionID || !reflect.DeepEqual(current.Steps, result.Outcome.Steps) {
				t.Fatal("original migration receipt did not survive Status")
			}
			if _, err := store.Apply(ctx, owner, apply); err == nil {
				t.Fatal("the consumed migration receipt was replayed")
			}
		})
	}
}
