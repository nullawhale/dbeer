package session

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"dbeer/helper/internal/mariadb"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestMariaDBManagerReviewedTimestampHistoryAppendLive(t *testing.T) {
	settings := mariaDBManagerSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("native metadata admin fixture not enabled")
	}
	ctx := context.Background()
	setup, err := mariadb.Open(ctx, settings)
	if err != nil {
		t.Fatal("native setup owner unavailable")
	}
	defer setup.Close()
	native := func(sql string) {
		t.Helper()
		if got := setup.Execute(ctx, protocol.Command{SQL: sql}); got.Type != "query.result" {
			t.Fatalf("native fixture command failed: %s", got.Category)
		}
	}
	native("SET GLOBAL system_versioning_alter_history=KEEP")
	defer native("SET GLOBAL system_versioning_alter_history=ERROR")
	other := settings
	other.SessionPurpose = "structure"
	other.Policy = &protocol.ExecutionPolicy{Environment: "production"}
	target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("history_append_wire_%d", time.Now().UnixNano())}
	q := mariadb.QuoteIdentifier(target.Schema) + "." + mariadb.QuoteIdentifier(target.Table)
	native("CREATE TABLE " + q + " (id INT PRIMARY KEY, raw VARBINARY(8)) ENGINE=InnoDB WITH SYSTEM VERSIONING")
	defer native("DROP TABLE " + q)
	native("INSERT INTO " + q + " VALUES (1,X'00FF')")
	native("UPDATE " + q + " SET raw=NULL WHERE id=1")
	manager := New(mariadb.Open)
	defer manager.Close()

	submit(t, manager, protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &settings})
	generic := receive(t, manager)
	if generic.Type != "connect.result" || slices.Contains(generic.Capabilities, protocol.StructureMariaDBTimestampHistoryAppendCapability) {
		t.Fatal("the SQL owner advertised history authoring")
	}
	submit(t, manager, protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &other})
	owner := receive(t, manager)
	if owner.Type != "connect.result" || !slices.Contains(owner.Capabilities, protocol.StructureMariaDBTimestampHistoryAppendCapability) ||
		!slices.Contains(owner.Capabilities, protocol.StructureMariaDBTimestampHistoryCapability) {
		t.Fatal("the dedicated owner did not retain distinct existing and new capabilities")
	}
	run := func(c protocol.Command) protocol.Response {
		t.Helper()
		c.SessionID, c.RequestID, c.QueryID = owner.SessionID, tableedit.Token(), tableedit.Token()
		submit(t, manager, c)
		return mariaDBManagerTerminal(t, manager)
	}
	load := func(opted bool) protocol.Response {
		return run(protocol.Command{Type: "structure.load", Structure: &tableedit.Request{
			Target: &target, ObserveMariaDBTimestampHistoryAppend: opted,
		}})
	}
	if unscoped := load(false); unscoped.Type != "error" || unscoped.Category != "unsupported" {
		t.Fatal("a legacy inspection acquired existing history append authority")
	}
	loaded := load(true)
	if loaded.Structure == nil || loaded.Structure.Baseline == nil || !loaded.Structure.Baseline.MariaDBTimestampHistoryAppendAvailable {
		t.Fatal("verified effective KEEP and available history did not reach the normal owner")
	}
	baseline := loaded.Structure.Baseline
	draft := tableedit.Draft{AuthoringVersion: 2, MariaDBTimestampHistoryAppend: true, Columns: []tableedit.Column{{
		Name: "extra", Type: tableedit.DataType{Kind: "integer"}, Nullable: true, Default: tableedit.Default{Kind: "null"},
	}}}
	preview := func() protocol.Response {
		return run(protocol.Command{Type: "structure.preview", Structure: &tableedit.Request{Draft: &draft, BaselineID: baseline.ID}})
	}
	draft.MariaDBTimestampHistoryAppend = false
	if preview().Type != "error" {
		t.Fatal("a generic draft acquired the scoped history authoring path")
	}
	draft.MariaDBTimestampHistoryAppend = true
	review := preview()
	if review.Structure == nil || review.Structure.Plan == nil || !review.Structure.Plan.Destructive ||
		!reflect.DeepEqual(review.Structure.Plan.SQL, []string{"SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE " + q + " ADD COLUMN `extra` INT DEFAULT NULL, ALGORITHM=INSTANT, LOCK=NONE;"}) {
		t.Fatal("the framed owner did not prepare the exact reviewed history append")
	}
	plan := review.Structure.Plan
	apply := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
	assessed := run(protocol.Command{Type: "operation.assess", Operations: []protocol.OperationRequest{{Type: "structure.apply", Structure: &apply}}})
	if assessed.Assessment == nil || assessed.Assessment.Decision != "confirm" || assessed.Assessment.Authorization == "" {
		t.Fatal("dedicated effect review did not require an execution grant")
	}
	write := protocol.Command{Type: "structure.apply", Authorization: assessed.Assessment.Authorization, Structure: &tableedit.Request{Apply: &apply}}
	applied := run(write)
	status := run(protocol.Command{Type: "structure.status", Structure: &tableedit.Request{}})
	if applied.Structure == nil || applied.Structure.Outcome == nil || status.Structure == nil ||
		!reflect.DeepEqual(applied.Structure.Outcome, status.Structure.Outcome) {
		t.Fatal("the original history append acknowledgement did not survive Status")
	}
	outcome := applied.Structure.Outcome
	if outcome.ExecutionID != apply.ExecutionID || outcome.PlanID != apply.PlanID || outcome.State != "applied" ||
		outcome.Observed == nil || !outcome.Observed.MariaDBTimestampHistoryAppendAvailable || outcome.Observed.Fingerprint == baseline.Fingerprint ||
		len(outcome.Observed.Columns) != len(baseline.Columns)+1 || outcome.Observed.Columns[len(baseline.Columns)].Name != "extra" {
		t.Fatal("the applied receipt did not contain the exact scoped observation")
	}
	if replay := run(write); replay.Type != "error" {
		t.Fatal("the original reviewed history append could be replayed")
	}
	if replay := preview(); replay.Type != "error" {
		t.Fatal("an applied receipt renewed its expired load authority")
	}
}
