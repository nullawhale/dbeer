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
)

func TestMariaDBPhysicalRangeTailLive(t *testing.T) {
	settings := dataIntegrationSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("requires disposable complete native metadata fixture")
	}
	ctx := context.Background()
	owner, err := Open(ctx, settings)
	if err != nil {
		t.Fatal("cannot open MariaDB physical owner")
	}
	s := owner.(*Session)
	defer s.Close()
	observer := dataIntegrationSession(t)
	target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("dbeer_range_tail_%d", time.Now().UnixNano())}
	name := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	create := "CREATE TABLE " + name + " (id INT PRIMARY KEY, payload VARBINARY(8), amount DECIMAL(40,12), KEY keep_payload(payload)) ENGINE=InnoDB COMMENT='retained' PARTITION BY RANGE(id) (PARTITION p_low VALUES LESS THAN(-10), PARTITION p_high VALUES LESS THAN(20))"
	dataRun(t, observer, create)
	defer dataRun(t, observer, "DROP TABLE "+name)
	insert := "INSERT INTO " + name + " VALUES (-12,X'00FF',12345678901234567890.123456789012),(-10,X'',0),(19,NULL,NULL)"
	dataRun(t, observer, insert)
	if old, err := s.PhysicalInspect(ctx, target); err == nil || len(old.Operations) != 0 {
		t.Fatal("legacy inspection leaked the new capability")
	}
	inspection, err := s.PhysicalInspectMariaDBRangeTail(ctx, target)
	if err != nil || !reflect.DeepEqual(inspection.Operations, []string{tableedit.MariaDBRangeTailOperation}) {
		t.Fatalf("bounded native RANGE was not admitted: %v", err)
	}
	var store tableedit.PhysicalStore
	draftFor := func(partition, upper string) tableedit.PhysicalDraft {
		return tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{Kind: tableedit.MariaDBRangeTailOperation,
			Definitions: []tableedit.PhysicalPartitionDefinition{{Name: partition, Bound: tableedit.PhysicalBound{Kind: "range", To: []tableedit.PhysicalValue{{Kind: "integer", Value: &upper}}}}}}}
	}
	preview := func(d tableedit.PhysicalDraft) *tableedit.PhysicalPlan {
		t.Helper()
		r, err := store.Preview(ctx, s, d)
		if err != nil || r.Plan == nil || len(r.Plan.SQL) != 1 {
			t.Fatalf("no exact reviewed native RANGE tail plan: %v", err)
		}
		return r.Plan
	}
	apply := func(p *tableedit.PhysicalPlan) (tableedit.PhysicalReply, error) {
		return store.Apply(ctx, s, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()})
	}
	for _, d := range []tableedit.PhysicalDraft{draftFor("p_tail", "19"), draftFor("p_tail", "20"), draftFor("P_HIGH", "30"), draftFor("p_tail", "9223372036854775807"), draftFor("p_tail", "9223372036854775808")} {
		if p, err := s.PhysicalPrepare(ctx, d); err == nil || len(p.SQL) != 0 {
			t.Fatal("invalid bound or duplicate partition produced ALTER")
		}
	}
	p := preview(draftFor("p_tail", "30"))
	if p.SQL[0] != mariaDBDDLPrefix+"ALTER TABLE "+name+" ADD PARTITION (PARTITION `p_tail` VALUES LESS THAN (30));" ||
		!strings.Contains(p.Locking, "native defaults") || !strings.Contains(p.Locking, "exclusive WRITE") {
		t.Fatal("preview omitted exact native SQL and its concurrency model")
	}
	cancelOwner, err := Open(ctx, settings)
	if err != nil {
		t.Fatal("cannot open the separate cancellation fixture owner")
	}
	cancelSession := cancelOwner.(*Session)
	defer cancelSession.Close()
	cancelPlan, err := cancelSession.PhysicalPrepare(ctx, draftFor("p_canceled", "30"))
	if err != nil {
		t.Fatal("cannot prepare the cancellation fixture")
	}
	cancelContext, cancel := context.WithCancel(ctx)
	reachedDispatch := false
	canceled := cancelSession.PhysicalExecute(cancelContext, cancelPlan, func(_ int, phase string) {
		if phase == "running" {
			reachedDispatch = true
			cancel()
		}
	})
	cancel()
	if !reachedDispatch || len(canceled) != 1 || canceled[0].State != "notStarted" {
		t.Fatal("cancellation before native dispatch did not keep the operation unstarted")
	}
	// A byte-identical DROP and CREATE preserve the catalog shape but lose the physical IDs.
	dataRun(t, observer, "DROP TABLE "+name)
	dataRun(t, observer, create)
	dataRun(t, observer, insert)
	stale, err := apply(p)
	if err != nil || stale.Outcome == nil || stale.Outcome.Steps[0].State != "notStarted" {
		t.Fatalf("replaced partition identity dispatched an ALTER: %v, %+v", err, stale.Outcome)
	}
	oldRows := dataRun(t, observer, "SELECT id,HEX(payload),CAST(amount AS CHAR) FROM "+name+" ORDER BY id").Rows
	p = preview(draftFor("p_tail", "30"))
	r, err := apply(p)
	if err != nil || r.Outcome == nil || r.Outcome.State != "applied" || r.Outcome.Steps[0].Message != "" || !r.Outcome.Reconciled {
		t.Fatalf("native tail was not acknowledged and verified: %v, %+v", err, r.Outcome)
	}
	parts := r.Outcome.Observed[0].Partitions
	if len(parts) != 3 || !reflect.DeepEqual(parts[:2], inspection.Objects[0].Partitions) || parts[2] != (tableedit.PhysicalPartition{Name: "p_tail", Method: "range", Description: "30"}) ||
		!reflect.DeepEqual(r.Outcome.Observed[0].Indexes, inspection.Objects[0].Indexes) {
		t.Fatal("the native upper bounds, partition order or index changed unexpectedly")
	}
	if rows := dataRun(t, observer, "SELECT id,HEX(payload),CAST(amount AS CHAR) FROM "+name+" ORDER BY id").Rows; !reflect.DeepEqual(oldRows, rows) {
		t.Fatal("exact row data changed after adding the empty RANGE tail")
	}
	if len(dataRun(t, observer, "SELECT id FROM "+name+" PARTITION (p_tail)").Rows) != 0 {
		t.Fatal("new RANGE tail already contains rows")
	}
	if _, err := apply(p); err == nil {
		t.Fatal("an acknowledged ALTER was replayed")
	}
	p = preview(draftFor("p_future", "40"))
	s.structureExecuteOverride = func(execute func() error) error {
		if err := execute(); err != nil {
			return err
		}
		return errors.New("simulated loss after native acknowledgement")
	}
	r, err = apply(p)
	if err != nil || r.Outcome == nil || r.Outcome.State != "outcomeUnknown" || r.Outcome.Steps[0].State != "unknown" {
		t.Fatalf("lost acknowledgement claimed a definite outcome: %v, %+v", err, r.Outcome)
	}
	if len(dataRun(t, observer, "SELECT id FROM "+name+" PARTITION (p_future)").Rows) != 0 {
		t.Fatal("lost acknowledgement did not leave the actual new native empty tail available")
	}
	if _, err := apply(p); err == nil {
		t.Fatal("an uncertain ALTER was replayed")
	}
}
