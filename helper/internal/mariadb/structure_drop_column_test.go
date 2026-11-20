package mariadb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

func TestMariaDBDropIndependentColumnLive(t *testing.T) {
	settings := dataIntegrationSettings(t)
	if os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER") == "" {
		t.Skip("native metadata admin fixture not enabled")
	}
	settings.User = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER")
	settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	ctx := context.Background()
	owner, err := Open(ctx, settings)
	if err != nil {
		t.Fatal("cannot open native column-removal owner")
	}
	s := owner.(*Session)
	defer s.Close()
	observerOwner, err := Open(ctx, settings)
	if err != nil {
		t.Fatal("cannot open the independent DDL fixture owner")
	}
	observer := observerOwner.(*Session)
	defer observer.Close()
	target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("g1_drop_column_%d", time.Now().UnixNano())}
	name := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	dataRun(t, s, "CREATE TABLE "+name+" (id INT PRIMARY KEY AUTO_INCREMENT, victim VARCHAR(20), amount DECIMAL(65,38), note VARBINARY(20), INDEX victim_key(victim)) ENGINE=InnoDB AUTO_INCREMENT=40")
	defer dataRun(t, s, "DROP TABLE "+name)
	dataRun(t, s, "INSERT INTO "+name+" (victim,amount,note) VALUES ('one',0.12345678901234567890123456789012345678,X'00FF'),('two',NULL,''),('three',-0.00000000000000000000000000000000000001,NULL)")
	rows := func() [][]*string {
		return dataRun(t, s, "SELECT id, CAST(amount AS CHAR), HEX(note) FROM "+name+" ORDER BY id").Rows
	}
	retained := rows()
	var store tableedit.Store
	drop := tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{{Name: "victim", Drop: true}}}
	preview := func(draft tableedit.Draft) (tableedit.Reply, error) {
		t.Helper()
		loaded, err := store.Load(ctx, s, target)
		if err != nil || loaded.Baseline == nil || !loaded.Baseline.DependencyProof {
			t.Fatalf("drop column fixture requires complete metadata: %v", err)
		}
		return store.PreviewContext(ctx, s, loaded.Baseline.ID, draft)
	}
	assertRefused := func(draft tableedit.Draft, reason string) {
		t.Helper()
		if reply, err := preview(draft); err == nil || !strings.Contains(err.Error(), reason) || reply.Plan != nil {
			t.Fatalf("unsupported column removal produced the wrong result: %v", err)
		}
	}
	assertRefused(drop, "dependent index")
	dataRun(t, s, "ALTER TABLE "+name+" DROP INDEX victim_key, ADD CONSTRAINT victim_check CHECK (victim <> '')")
	assertRefused(drop, "CHECK expression")
	dataRun(t, s, "ALTER TABLE "+name+" DROP CONSTRAINT victim_check")
	dataRun(t, s, "SET SESSION foreign_key_checks=0")
	assertRefused(drop, "enforcement already active")
	dataRun(t, s, "SET SESSION foreign_key_checks=1")
	assertRefused(tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, DropTable: true}, "Table removal")
	assertRefused(tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{{Name: "victim", Type: &tableedit.DataType{Kind: "varchar", Length: 10}}}}, "type or encoding conversion")
	mixed := drop
	mixed.Changes = append(mixed.Changes, tableedit.ColumnChange{Name: "note", Drop: true})
	assertRefused(mixed, "mixed destructive drafts")
	apply := func(p *tableedit.Plan) (tableedit.Reply, error) {
		return store.Apply(ctx, s, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()})
	}
	planForDrop := func() *tableedit.Plan {
		t.Helper()
		preview, err := preview(drop)
		if err != nil || preview.Plan == nil {
			t.Fatalf("independent column cannot be reviewed: %v", err)
		}
		p := preview.Plan
		want := mariaDBDDLPrefix + "ALTER TABLE " + name + " DROP COLUMN `victim`, ALGORITHM=INSTANT, LOCK=NONE;"
		if !reflect.DeepEqual(p.SQL, []string{want}) || !p.Destructive || p.DroppedTarget || len(p.Consequences) != 1 || p.Consequences[0].Kind != "dataLoss" || len(p.ValidationChecks) != 0 {
			t.Fatal("review did not retain the exact destructive column plan")
		}
		return p
	}
	p := planForDrop()
	dataRun(t, s, "ALTER TABLE "+name+" ADD COLUMN late INT NULL")
	stale, err := apply(p)
	if err != nil || stale.Outcome == nil || len(stale.Outcome.Steps) != 1 || stale.Outcome.Steps[0].State != "notStarted" {
		t.Fatalf("stale review dispatched a native drop: %v", err)
	}
	p = planForDrop()
	view := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table+"_late_view")
	defer dataRun(t, observer, "DROP VIEW IF EXISTS "+view)
	s.structureExecuteOverride = func(run func() error) error {
		dataRun(t, observer, "CREATE VIEW "+view+" AS SELECT victim FROM "+name)
		return run()
	}
	stale, err = apply(p)
	s.structureExecuteOverride = nil
	if err != nil || stale.Outcome == nil || len(stale.Outcome.Steps) != 1 || stale.Outcome.Steps[0].State != "notStarted" {
		t.Fatalf("late concurrent view creation dispatched the reviewed column drop: %v, %+v", err, stale.Outcome)
	}
	dataRun(t, observer, "SELECT victim FROM "+view)
	dataRun(t, observer, "DROP VIEW "+view)
	p = planForDrop()
	var lockExcludedView bool
	s.structureExecuteOverride = func(run func() error) error {
		if err := run(); err != nil {
			return err
		}
		result, err := observer.work.client.Execute("SET STATEMENT lock_wait_timeout=1 FOR CREATE VIEW " + view + " AS SELECT id FROM " + name)
		if result != nil {
			result.Close()
		}
		var native *wire.MyError
		lockExcludedView = errors.As(err, &native) && native.Code == 1205
		return nil
	}
	result, err := apply(p)
	s.structureExecuteOverride = nil
	if err != nil || result.Outcome == nil || result.Outcome.State != "applied" || result.Outcome.Observed == nil || len(result.Outcome.Steps) != 1 || result.Outcome.Steps[0].Message != "" {
		t.Fatalf("native drop did not verify preservation: %v", err)
	}
	if !lockExcludedView {
		t.Fatal("the original owner did not retain native DDL exclusion after acknowledgement")
	}
	dataRun(t, observer, "CREATE VIEW "+view+" AS SELECT id FROM "+name)
	if _, ok := tableedit.FindColumn(*result.Outcome.Observed, "victim"); ok || !reflect.DeepEqual(retained, rows()) {
		t.Fatal("acknowledged drop did not remove just the selected column or changed retained values")
	}
	if _, err := apply(p); err == nil {
		t.Fatal("consumed drop-column review replayed")
	}
}
