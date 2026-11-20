package mariadb

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/tableedit"
)

func mariaDBPhysicalIndexDraft(target tableedit.Target) tableedit.PhysicalDraft {
	return tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{Kind: "onlineIndex", Algorithm: "INPLACE", Lock: "NONE",
		Index: &tableedit.IndexEdit{Action: "add", Name: "online_idx", Columns: []string{"value"}}}}
}

func TestMariaDBPhysicalIndexRejectsUnsupportedIntentBeforeOpeningSession(t *testing.T) {
	var cold Session
	for _, tc := range []struct {
		name   string
		change func(*tableedit.PhysicalIntent)
	}{
		{"copy", func(x *tableedit.PhysicalIntent) { x.Algorithm = "COPY" }},
		{"shared lock", func(x *tableedit.PhysicalIntent) { x.Lock = "SHARED" }},
		{"drop with replacement columns", func(x *tableedit.PhysicalIntent) { x.Index.Action = "drop" }},
		{"unique", func(x *tableedit.PhysicalIntent) { x.Index.Unique = true }},
		{"storage", func(x *tableedit.PhysicalIntent) {
			*x = tableedit.PhysicalIntent{Kind: "storageEngine", Engine: "MyISAM", Algorithm: "COPY", Lock: "SHARED"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			draft := mariaDBPhysicalIndexDraft(tableedit.Target{Schema: "fixture", Table: "native"})
			tc.change(&draft.Intent)
			plan, err := cold.PhysicalPrepare(context.Background(), draft)
			if err == nil || len(plan.SQL) != 0 {
				t.Fatal("unsupported MariaDB physical intent produced a plan")
			}
		})
	}
}

func TestMariaDBPhysicalIndexLive(t *testing.T) {
	settings := dataIntegrationSettings(t)
	if os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER") == "" {
		t.Skip("native metadata admin fixture not enabled")
	}
	settings.User = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER")
	settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	ctx := context.Background()
	owner, err := Open(ctx, settings)
	if err != nil {
		t.Fatal("cannot open the MariaDB physical owner")
	}
	s := owner.(*Session)
	defer s.Close()
	target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("g1_online_%d", time.Now().UnixNano())}
	name := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	dataRun(t, s, "CREATE TABLE "+name+" (id INT PRIMARY KEY, value DECIMAL(65,38), note VARCHAR(12)) ENGINE=InnoDB")
	defer dataRun(t, s, "DROP TABLE "+name)
	dataRun(t, s, "INSERT INTO "+name+" VALUES (1,0.12345678901234567890123456789012345678,''),(2,NULL,'NULL'),(3,0,NULL)")
	readRows := func() [][]*string {
		return dataRun(t, s, "SELECT id, CAST(value AS CHAR), note FROM "+name+" ORDER BY id").Rows
	}
	rows := readRows()
	inspection, err := s.PhysicalInspect(ctx, target)
	if err != nil || !reflect.DeepEqual(inspection.Operations, []string{"onlineIndex"}) {
		t.Fatalf("physical inspection did not expose exactly the supported operation: %v", err)
	}
	var store tableedit.PhysicalStore
	draft := mariaDBPhysicalIndexDraft(target)
	preview := func() *tableedit.PhysicalPlan {
		t.Helper()
		r, err := store.Preview(ctx, s, draft)
		if err != nil || r.Plan == nil {
			t.Fatalf("cannot review a native online index: %v", err)
		}
		want := mariaDBDDLPrefix + "CREATE INDEX `online_idx` USING BTREE ON " + name + " (`value`) ALGORITHM=INPLACE LOCK=NONE;"
		if !reflect.DeepEqual(r.Plan.SQL, []string{want}) || r.Plan.TransactionMode != "implicitCommit" {
			t.Fatal("review omitted the exact algorithm, lock or commit model")
		}
		return r.Plan
	}
	apply := func(p *tableedit.PhysicalPlan) (tableedit.PhysicalReply, error) {
		return store.Apply(ctx, s, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()})
	}
	p := preview()
	if again, err := s.PhysicalInspect(ctx, target); err != nil || !reflect.DeepEqual(inspection.Objects, again.Objects) {
		t.Fatal("preview changed the inspected native schema")
	}
	dataRun(t, s, "ALTER TABLE "+name+" ADD COLUMN late INT NULL")
	stale, err := apply(p)
	if err != nil || stale.Outcome == nil || len(stale.Outcome.Steps) != 1 || stale.Outcome.Steps[0].State != "notStarted" {
		t.Fatalf("stale preview dispatched physical SQL: %v", err)
	}
	p = preview()
	result, err := apply(p)
	if err != nil || result.Outcome == nil || result.Outcome.State != "applied" || len(result.Outcome.Steps) != 1 {
		t.Fatalf("strict native index addition failed: %v", err)
	}
	if result.Outcome.Steps[0].Message != "" || !result.Outcome.Reconciled {
		t.Fatalf("native index did not verify typed and native schema preservation: %s", result.Outcome.Steps[0].Message)
	}
	if len(result.Outcome.Observed) != 1 || len(result.Outcome.Observed[0].Indexes) != len(inspection.Objects[0].Indexes)+1 ||
		!slices.ContainsFunc(result.Outcome.Observed[0].Indexes, func(index tableedit.PhysicalIndexState) bool { return index.Name == "online_idx" }) {
		t.Fatal("catalog observation did not retain the exact native index")
	}
	if !reflect.DeepEqual(rows, readRows()) {
		t.Fatal("native online index changed existing exact row values")
	}
	if _, err := apply(p); err == nil {
		t.Fatal("consumed native physical review allowed replay")
	}
	draft.Intent.Index.Name = "replacement_idx"
	draft.Intent.Index.Columns = []string{"value", "late"}
	if _, err := store.Preview(ctx, s, draft); err == nil || !strings.Contains(err.Error(), "could replace an existing implicit index") {
		t.Fatal("native online index allowed an existing unproven index to be silently replaced")
	}

	draft.Intent.Index = &tableedit.IndexEdit{Action: "drop", Name: "PRIMARY"}
	if _, err := store.Preview(ctx, s, draft); err == nil || !strings.Contains(err.Error(), "independent of table constraints") {
		t.Fatal("physical index removal admitted the primary key")
	}
	dataRun(t, s, "SET SESSION foreign_key_checks=0")
	draft.Intent.Index.Name = "online_idx"
	if _, err := store.Preview(ctx, s, draft); err == nil || !strings.Contains(err.Error(), "active foreign key checks") {
		t.Fatal("physical index removal bypassed foreign-key protection")
	}
	dataRun(t, s, "SET SESSION foreign_key_checks=1")
	review, err := store.Preview(ctx, s, draft)
	want := mariaDBDDLPrefix + "ALTER TABLE " + name + " DROP INDEX `online_idx`, ALGORITHM=INPLACE, LOCK=NONE;"
	if err != nil || review.Plan == nil || !reflect.DeepEqual(review.Plan.SQL, []string{want}) || len(review.Plan.Consequences) != 1 {
		t.Fatalf("native removal did not retain the strict plan and consequence: %v", err)
	}
	removed, err := apply(review.Plan)
	if err != nil || removed.Outcome == nil || removed.Outcome.State != "applied" || !removed.Outcome.Reconciled {
		t.Fatalf("strict native index removal did not verify preservation: %v", err)
	}
	if len(removed.Outcome.Observed) != 1 || !reflect.DeepEqual(removed.Outcome.Observed[0].Indexes, inspection.Objects[0].Indexes) || !reflect.DeepEqual(rows, readRows()) {
		t.Fatal("physical online removal changed unselected indexes or retained exact rows")
	}
}
