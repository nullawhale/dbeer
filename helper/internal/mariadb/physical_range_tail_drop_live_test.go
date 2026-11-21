package mariadb

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

type mariaDBRangeTailRecreatedOwner struct {
	*Session
	t       *testing.T
	replace func()
}

func (owner mariaDBRangeTailRecreatedOwner) PhysicalExecute(ctx context.Context, plan tableedit.PhysicalPlan, progress func(int, string)) []tableedit.Execution {
	executions := owner.Session.PhysicalExecute(ctx, plan, progress)
	owner.replace()
	return executions
}

func (owner mariaDBRangeTailRecreatedOwner) PhysicalObserve(context.Context, tableedit.PhysicalPlan) ([]tableedit.PhysicalObject, error) {
	owner.t.Error("acknowledged removal attempted a name-only refresh after releasing the owner lock")
	return nil, tableedit.ErrStale
}

func TestMariaDBPhysicalRangeTailDropRetainsLockedObservationAfterReplacement(t *testing.T) {
	owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
	ctx := context.Background()
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("g1_recreate_tail_%d", time.Now().UnixNano())}
	q := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	dataRun(t, peer, "CREATE TABLE "+q+" (id INT PRIMARY KEY) ENGINE=InnoDB COMMENT='original native target' PARTITION BY RANGE(id) (PARTITION kept VALUES LESS THAN(10), PARTITION removed VALUES LESS THAN(20))")
	defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
	dataRun(t, peer, "INSERT INTO "+q+" VALUES (1)")
	var store tableedit.PhysicalStore
	reviewed, err := store.Preview(ctx, owner, tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{
		Kind: tableedit.MariaDBRangeTailDropOperation, Partitions: []string{"removed"},
	}})
	if err != nil || reviewed.Plan == nil {
		t.Fatalf("could not review original range tail: %v", err)
	}
	id := tableedit.Token()
	result, err := store.Apply(ctx, mariaDBRangeTailRecreatedOwner{owner, t, func() {
		dataRun(t, peer, "DROP TABLE "+q)
		dataRun(t, peer, "CREATE TABLE "+q+" (id INT PRIMARY KEY) ENGINE=InnoDB COMMENT='same name replacement' PARTITION BY RANGE(id) (PARTITION kept VALUES LESS THAN(10))")
		dataRun(t, peer, "INSERT INTO "+q+" VALUES (2)")
	}}, tableedit.Apply{PlanID: reviewed.Plan.ID, Digest: reviewed.Plan.Digest, ExecutionID: id})
	if err != nil || result.Outcome == nil || result.Outcome.ExecutionID != id || result.Outcome.State != "applied" ||
		result.Outcome.Steps[0].Message != "" || !result.Outcome.Reconciled || len(result.Outcome.Observed) != 1 {
		t.Fatalf("original removal observation was lost: %v, %+v", err, result.Outcome)
	}
	object := result.Outcome.Observed[0]
	if !strings.Contains(object.Definition, "original native target") || len(object.Partitions) != 1 || object.Partitions[0].Name != "kept" {
		t.Fatal("the same-name replacement was associated with the original receipt")
	}
	retained := store.Status().Outcome
	if retained == nil || retained.ExecutionID != id || !reflect.DeepEqual(retained.Observed, result.Outcome.Observed) {
		t.Fatal("status lost the original lock-held observation")
	}
}

func TestMariaDBPhysicalRangeTailDropLive(t *testing.T) {
	owner := schemaNativeAdmin(t)
	dictionaryReader := schemaNativeAdmin(t)
	observer := dataIntegrationSession(t)
	ctx := context.Background()
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("dbeer_drop_tail_%d", time.Now().UnixNano())}
	name := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	create := "CREATE TABLE " + name + " (id INT PRIMARY KEY, payload VARBINARY(8), amount DECIMAL(40,12), KEY keep_payload(payload)) ENGINE=InnoDB COMMENT='retained' PARTITION BY RANGE(id) (PARTITION p_low VALUES LESS THAN(-10),PARTITION p_mid VALUES LESS THAN(20),PARTITION p_tail VALUES LESS THAN(30))"
	insert := "INSERT INTO " + name + " VALUES (-12,X'00FF',12345678901234567890.123456789012),(-10,X'',0),(19,NULL,NULL)"
	dataRun(t, observer, create)
	defer dataRun(t, observer, "DROP TABLE IF EXISTS "+name)
	dataRun(t, observer, insert)
	legacy, err := owner.PhysicalInspectMariaDBRangeTail(ctx, target)
	if err != nil || !reflect.DeepEqual(legacy.Operations, []string{tableedit.MariaDBRangeTailOperation}) {
		t.Fatalf("legacy append inspection received a new operation or failed: %v", err)
	}
	full, err := owner.PhysicalInspectMariaDBRangeTailDrop(ctx, target, true)
	if err != nil || !reflect.DeepEqual(full.Operations, []string{tableedit.MariaDBRangeTailOperation, tableedit.MariaDBRangeTailDropOperation}) {
		t.Fatalf("negotiated inspection did not report both independent operations: %v", err)
	}
	removal, err := owner.PhysicalInspectMariaDBRangeTailDrop(ctx, target, false)
	if err != nil || !reflect.DeepEqual(removal.Operations, []string{tableedit.MariaDBRangeTailDropOperation}) {
		t.Fatalf("removal-only inspection leaked an unrequested operation: %v", err)
	}

	draft := func(partitions ...string) tableedit.PhysicalDraft {
		return tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{
			Kind: tableedit.MariaDBRangeTailDropOperation, Partitions: partitions,
		}}
	}
	var store tableedit.PhysicalStore
	preview := func(partition string) *tableedit.PhysicalPlan {
		t.Helper()
		p, err := store.Preview(ctx, owner, draft(partition))
		if err != nil || p.Plan == nil || len(p.Plan.SQL) != 1 || !p.Plan.Destructive ||
			p.Plan.SQL[0] != mariaDBDDLPrefix+"ALTER TABLE "+name+" DROP PARTITION "+QuoteIdentifier(partition)+";" ||
			p.Plan.TransactionMode != "implicitCommit" || len(p.Plan.Consequences) != 1 || p.Plan.Consequences[0].Object != partition ||
			!strings.Contains(p.Plan.Consequences[0].Message, "Future values outside the remaining ranges will be rejected.") {
			t.Fatalf("could not retain the exact single-target native-default removal: %v", err)
		}
		return p.Plan
	}
	apply := func(p *tableedit.PhysicalPlan, execution string) *tableedit.PhysicalOutcome {
		t.Helper()
		r, err := store.Apply(ctx, owner, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: execution})
		if err != nil || r.Outcome == nil || len(r.Outcome.Steps) != 1 {
			t.Fatalf("missing native removal receipt: %v", err)
		}
		return r.Outcome
	}
	dictionary := func() map[string]mariaDBPartitionIdentity {
		t.Helper()
		b, err := dictionaryReader.StructureLoad(ctx, target)
		layout, ok := mariaDBPhysicalRangeLayout(b)
		if err != nil || !ok {
			t.Fatalf("could not load retained native layout: %v", err)
		}
		ids, err := dictionaryReader.readRangeTailIdentity(b, layout)
		if err != nil {
			t.Fatalf("could not observe native partition identities: %v", err)
		}
		return ids
	}
	for _, invalid := range []tableedit.PhysicalDraft{draft("p_low"), draft("P_TAIL"), draft("missing"), draft("p_mid", "p_tail")} {
		if p, err := owner.PhysicalPrepare(ctx, invalid); err == nil || len(p.SQL) != 0 {
			t.Fatal("a middle, foreign, case-mismatched or multiple selection produced native DROP")
		}
	}
	dataRun(t, owner, "SET SESSION alter_algorithm='INPLACE'")
	if _, err := owner.PhysicalPrepare(ctx, draft("p_tail")); err == nil {
		t.Fatal("non-default native algorithm admitted Preview")
	}
	dataRun(t, owner, "SET SESSION alter_algorithm='DEFAULT'")

	p := preview("p_tail")
	dataRun(t, observer, "INSERT INTO "+name+" VALUES(25,X'10',NULL)")
	receipt := apply(p, tableedit.Token())
	if receipt.Steps[0].State != "notStarted" || !strings.Contains(receipt.Steps[0].Message, "not proven empty") ||
		len(dataRun(t, observer, "SELECT id FROM "+name+" PARTITION(p_tail)").Rows) != 1 {
		t.Fatalf("a late nonempty tail was not refused under lock: %+v", receipt)
	}
	dataRun(t, observer, "DELETE FROM "+name+" WHERE id=25")

	p = preview("p_tail")
	before := dictionary()
	dataRun(t, observer, "DROP TABLE "+name)
	dataRun(t, observer, create)
	dataRun(t, observer, insert)
	if after := dictionary(); reflect.DeepEqual(before, after) {
		t.Fatal("fixture replacement failed to change the original native dictionary identities")
	}
	if receipt := apply(p, tableedit.Token()); receipt.Steps[0].State != "notStarted" {
		t.Fatalf("a same-definition dictionary replacement received the original DROP: %+v", receipt)
	}

	before = dictionary()
	rowSQL := "SELECT id,HEX(payload),CAST(amount AS CHAR) FROM " + name + " ORDER BY id"
	rows := dataRun(t, observer, rowSQL).Rows
	assertWriterBlocked := func() error {
		out, err := observer.work.client.Execute("SET STATEMENT lock_wait_timeout=1 FOR UPDATE " + name + " SET payload=X'AA' WHERE id=19")
		if out != nil {
			out.Close()
		}
		var native *wire.MyError
		if !errors.As(err, &native) || native.Code != 1205 {
			return fmt.Errorf("concurrent writer was not excluded by the owning native lock: %w", err)
		}
		return nil
	}
	p = preview("p_tail")
	sawBothLocks := false
	owner.structureExecuteOverride = func(execute func() error) error {
		if err := assertWriterBlocked(); err != nil {
			return err
		}
		if err := execute(); err != nil {
			return err
		}
		err := assertWriterBlocked()
		sawBothLocks = err == nil
		return err
	}
	receipt = apply(p, tableedit.Token())
	owner.structureExecuteOverride = nil
	if receipt.State != "applied" || receipt.Steps[0].Message != "" || !receipt.Reconciled || len(receipt.Observed) != 1 || !sawBothLocks {
		t.Fatalf("remaining layout proof or native write lock did not survive acknowledgement: %+v", receipt)
	}
	observed := receipt.Observed[0]
	if !reflect.DeepEqual(observed.Partitions, full.Objects[0].Partitions[:2]) ||
		!reflect.DeepEqual(observed.Indexes, full.Objects[0].Indexes) ||
		!reflect.DeepEqual(rows, dataRun(t, observer, rowSQL).Rows) {
		t.Fatal("remaining bounds, index definitions or exact rows changed")
	}
	delete(before, "p_tail")
	if !reflect.DeepEqual(before, dictionary()) {
		t.Fatal("remaining partition TABLE_ID or SPACE changed")
	}
	out, err := observer.work.client.Execute("INSERT INTO " + name + " VALUES(25,NULL,NULL)")
	if out != nil {
		out.Close()
	}
	var native *wire.MyError
	if !errors.As(err, &native) || native.Code != 1526 {
		t.Fatalf("native cutoff did not reject the removed integer range: %v", err)
	}

	// Two partitions may become exactly one. Loss of native acknowledgement
	// must retain the original execution authority and never replay the DROP.
	dataRun(t, observer, "DELETE FROM "+name+" WHERE id>=-10")
	p = preview("p_mid")
	remaining := dictionary()["p_low"]
	owner.structureExecuteOverride = func(execute func() error) error {
		if err := execute(); err != nil {
			return err
		}
		return errors.New("simulated native acknowledgement loss")
	}
	execution := tableedit.Token()
	receipt = apply(p, execution)
	owner.structureExecuteOverride = nil
	if receipt.State != "outcomeUnknown" || receipt.Steps[0].State != "unknown" ||
		store.Status().Outcome.ExecutionID != execution || store.Status().Outcome.PlanID != p.ID {
		t.Fatalf("lost acknowledgement did not retain the original uncertain review: %+v", receipt)
	}
	if !reflect.DeepEqual(dictionary(), map[string]mariaDBPartitionIdentity{"p_low": remaining}) ||
		!reflect.DeepEqual(rows[:1], dataRun(t, observer, rowSQL).Rows) {
		t.Fatal("unknown acknowledgement fixture did not retain the actual last bounded partition unchanged")
	}
	if _, err := store.Apply(ctx, owner, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()}); err == nil {
		t.Fatal("an uncertain DROP retained replay authority")
	}
	if _, err := dictionaryReader.PhysicalPrepare(ctx, draft("p_low")); err == nil {
		t.Fatal("the sole remaining partition was offered for removal")
	}
}
