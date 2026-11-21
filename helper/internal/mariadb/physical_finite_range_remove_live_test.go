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

func finiteRangeRemoveLiveDraft(target tableedit.Target) tableedit.PhysicalDraft {
	return tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{Kind: tableedit.MariaDBFiniteRangeRemoveOperation}}
}

func finiteRangeRemoveLivePlan(t *testing.T, ctx context.Context, store *tableedit.PhysicalStore, owner *Session, target tableedit.Target) *tableedit.PhysicalPlan {
	t.Helper()
	reviewed, err := store.Preview(ctx, owner, finiteRangeRemoveLiveDraft(target))
	if err != nil || reviewed.Plan == nil || len(reviewed.Plan.SQL) != 1 || len(reviewed.Plan.Objects) != 1 ||
		!reviewed.Plan.Destructive || reviewed.Plan.TransactionMode != "implicitCommit" ||
		reviewed.Plan.SQL[0] != mariaDBDDLPrefix+"ALTER TABLE "+QuoteIdentifier(target.Schema)+"."+QuoteIdentifier(target.Table)+" ALGORITHM=COPY, LOCK=EXCLUSIVE REMOVE PARTITIONING;" {
		t.Fatalf("scoped removal review unavailable: %v", err)
	}
	return reviewed.Plan
}

func TestMariaDBFiniteRangeRemoveReviewedLive(t *testing.T) {
	ctx := context.Background()
	owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("g1_finite_unpartition_%d", time.Now().UnixNano())}
	q := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	create := "CREATE TABLE " + q + " (id BIGINT PRIMARY KEY, payload VARBINARY(8), amount DECIMAL(40,12), KEY keep_payload(payload)) ENGINE=InnoDB COMMENT='confirmed inverse target' PARTITION BY RANGE(id) "
	valid := "(PARTITION p_low VALUES LESS THAN(-10),PARTITION p_mid VALUES LESS THAN(20),PARTITION p_tail VALUES LESS THAN(30))"
	insert := "INSERT INTO " + q + " VALUES (-12,X'00FF',12345678901234567890.123456789012),(-10,X'',0),(20,NULL,NULL)"
	for _, invalid := range []string{
		"(PARTITION p_low VALUES LESS THAN(10))",
		"(PARTITION p_low VALUES LESS THAN(10),PARTITION p_tail VALUES LESS THAN(MAXVALUE))",
		"(PARTITION p0 VALUES LESS THAN(10),PARTITION p1 VALUES LESS THAN(20),PARTITION p2 VALUES LESS THAN(30),PARTITION p3 VALUES LESS THAN(40),PARTITION p4 VALUES LESS THAN(50))",
		"(PARTITION p_low VALUES LESS THAN(10) COMMENT 'independent native partition option',PARTITION p_tail VALUES LESS THAN(20))",
	} {
		dataRun(t, peer, create+invalid)
		plan, err := owner.PhysicalPrepare(ctx, finiteRangeRemoveLiveDraft(target))
		dataRun(t, peer, "DROP TABLE "+q)
		if err == nil || len(plan.SQL) != 0 {
			t.Fatal("unsupported native layout produced a removal")
		}
	}
	dataRun(t, peer, create+valid)
	defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
	dataRun(t, peer, insert)
	for _, mutate := range []func(*tableedit.PhysicalIntent){
		func(i *tableedit.PhysicalIntent) { i.Algorithm = "COPY" },
		func(i *tableedit.PhysicalIntent) { i.Lock = "EXCLUSIVE" },
		func(i *tableedit.PhysicalIntent) { i.Partitions = []string{"p_tail"} },
		func(i *tableedit.PhysicalIntent) {
			i.Kind, i.Algorithm, i.Lock = "removePartitioning", "COPY", "EXCLUSIVE"
		},
	} {
		draft := finiteRangeRemoveLiveDraft(target)
		mutate(&draft.Intent)
		if p, err := owner.PhysicalPrepare(ctx, draft); err == nil || len(p.SQL) != 0 {
			t.Fatal("unreviewed intent produced a removal")
		}
	}
	query := "SELECT id,HEX(payload),CAST(amount AS CHAR) FROM " + q + " ORDER BY id"
	exact := dataRun(t, peer, query).Rows
	var store tableedit.PhysicalStore
	apply := func(plan *tableedit.PhysicalPlan, a tableedit.PhysicalAdapter) (*tableedit.PhysicalOutcome, tableedit.Apply) {
		t.Helper()
		invocation := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
		reply, err := store.Apply(ctx, a, invocation)
		if err != nil || reply.Outcome == nil || reply.Outcome.ExecutionID != invocation.ExecutionID || len(reply.Outcome.Steps) != 1 {
			t.Fatalf("missing native removal receipt: %v", err)
		}
		return reply.Outcome, invocation
	}
	p := finiteRangeRemoveLivePlan(t, ctx, &store, owner, target)
	dataRun(t, peer, "DROP TABLE "+q)
	dataRun(t, peer, create+valid)
	dataRun(t, peer, insert)
	sends := 0
	owner.structureExecuteOverride = func(run func() error) error {
		sends++
		return run()
	}
	outcome, _ := apply(p, owner)
	if sends != 0 || outcome.Steps[0].State != "notStarted" || store.NeedsReconciliation() {
		t.Fatal("a same-definition replacement received the original reviewed ALTER")
	}
	p = finiteRangeRemoveLivePlan(t, ctx, &store, owner, target)
	old := p.Evidence.(mariaDBFiniteRangeEvidence)
	if len(old.OriginalPartitions) != 3 || len(p.Objects[0].Partitions) != 3 ||
		p.Objects[0].Identity != tableedit.Fingerprint(old.OriginalPartitions) {
		t.Fatal("the reviewed plan lost its original layout or dictionary identities")
	}
	assertBlocked := func() error {
		result, err := peer.work.client.Execute("SET STATEMENT lock_wait_timeout=1 FOR UPDATE " + q + " SET payload=X'AA' WHERE id=20")
		if result != nil {
			result.Close()
		}
		var native *wire.MyError
		if !errors.As(err, &native) || native.Code != 1205 {
			return errors.New("a peer write bypassed the original owner lock")
		}
		return nil
	}
	bothLocks := false
	owner.structureExecuteOverride = func(run func() error) error {
		if err := assertBlocked(); err != nil {
			return err
		}
		sends++
		if err := run(); err != nil {
			return err
		}
		err := assertBlocked()
		bothLocks = err == nil
		return err
	}
	var survivingID string
	replacement := mariaDBRangeTailRecreatedOwner{owner, t, func() {
		current, err := peer.StructureLoad(ctx, target)
		if err != nil || !mariaDBFiniteRangeDefinitionsPreserved(current, old.Baseline, old.Layout) {
			t.Fatal("normalized native definition changed across the removal")
		}
		survivingID, err = peer.mariaDBFiniteRangeRemovedIdentity(current, old)
		if err != nil || !reflect.DeepEqual(exact, dataRun(t, peer, query).Rows) {
			t.Fatal("removed partition identities, new dictionary identity, or exact rows were not preserved as reviewed")
		}
		dataRun(t, peer, "INSERT INTO "+q+" VALUES(30,NULL,NULL)")
		dataRun(t, peer, "DROP TABLE "+q)
		dataRun(t, peer, "CREATE TABLE "+q+" (id INT PRIMARY KEY) ENGINE=InnoDB COMMENT='later relation'")
	}}
	outcome, invocation := apply(p, replacement)
	if !bothLocks || sends != 1 || outcome.State != "applied" || !outcome.Reconciled || outcome.Steps[0].Message != "" ||
		len(outcome.Observed) != 1 || len(outcome.Observed[0].Partitions) != 0 || outcome.Observed[0].Identity != tableedit.Fingerprint(survivingID) ||
		!strings.Contains(outcome.Observed[0].Definition, "confirmed inverse target") ||
		!reflect.DeepEqual(outcome.Observed[0].Indexes, p.Objects[0].Indexes) {
		t.Fatalf("the original lock-held outcome was lost: %+v", outcome)
	}
	if _, err := store.Apply(ctx, owner, invocation); err == nil {
		t.Fatal("confirmation was replayable")
	}
	reconciled, err := store.Reconcile(ctx, replacement)
	if err != nil || !reflect.DeepEqual(reconciled.Outcome, outcome) || !reflect.DeepEqual(store.Status().Outcome, outcome) {
		t.Fatal("a later same-name object replaced the immutable original receipt")
	}
}

func TestMariaDBFiniteRangeRemoveLostAcknowledgementLive(t *testing.T) {
	ctx := context.Background()
	owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("g1_finite_unpartition_lost_%d", time.Now().UnixNano())}
	q := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	dataRun(t, peer, "CREATE TABLE "+q+" (id BIGINT PRIMARY KEY) ENGINE=InnoDB PARTITION BY RANGE(id) (PARTITION p_low VALUES LESS THAN(0),PARTITION p_tail VALUES LESS THAN(10))")
	defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
	dataRun(t, peer, "INSERT INTO "+q+" VALUES(-9223372036854775808),(0)")
	var store tableedit.PhysicalStore
	p := finiteRangeRemoveLivePlan(t, ctx, &store, owner, target)
	invocation := tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()}
	sends := 0
	owner.structureExecuteOverride = func(run func() error) error {
		sends++
		if err := run(); err != nil {
			return err
		}
		return wire.ErrBadConn
	}
	applied, err := store.Apply(ctx, owner, invocation)
	if err != nil || applied.Outcome == nil || applied.Outcome.State != "outcomeUnknown" ||
		applied.Outcome.Steps[0].State != "unknown" || applied.Outcome.Reconciled || len(applied.Outcome.Observed) != 0 ||
		!store.NeedsReconciliation() || sends != 1 {
		t.Fatalf("lost acknowledgement was retried, refreshed or reported as success: %v, %+v", err, applied.Outcome)
	}
	if _, err := store.Apply(ctx, owner, invocation); err == nil {
		t.Fatal("an unacknowledged removal was replayable")
	}
	if _, err := store.Preview(ctx, owner, finiteRangeRemoveLiveDraft(target)); err == nil {
		t.Fatal("new preview bypassed explicit reconciliation")
	}
	current, err := store.Reconcile(ctx, peer)
	if err != nil || current.Outcome == nil || !current.Outcome.Reconciled || len(current.Outcome.Observed) != 1 ||
		len(current.Outcome.Observed[0].Partitions) != 0 || !strings.Contains(current.Outcome.Observed[0].Limitations[0], "Current catalog observation only") ||
		current.Outcome.State != "outcomeUnknown" || current.Outcome.ExecutionID != invocation.ExecutionID ||
		current.Outcome.Steps[0].State != "unknown" {
		t.Fatal("read-only observation erased the original uncertainty")
	}
}

func TestMariaDBFiniteRangeRemoveAggregateBudgetLive(t *testing.T) {
	ctx := context.Background()
	owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("g1_finite_unpartition_budget_%d", time.Now().UnixNano())}
	q := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	dataRun(t, peer, "CREATE TABLE "+q+" (id BIGINT PRIMARY KEY, payload LONGBLOB) ENGINE=InnoDB PARTITION BY RANGE(id) (PARTITION p_low VALUES LESS THAN(0),PARTITION p_tail VALUES LESS THAN(10))")
	defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
	dataRun(t, peer, "INSERT INTO "+q+" VALUES(-1,REPEAT('a',600000)),(0,REPEAT('b',600000))")
	var store tableedit.PhysicalStore
	p := finiteRangeRemoveLivePlan(t, ctx, &store, owner, target)
	dispatched := false
	owner.structureExecuteOverride = func(run func() error) error {
		dispatched = true
		return run()
	}
	reply, err := store.Apply(ctx, owner, tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()})
	if err != nil || reply.Outcome == nil || reply.Outcome.Steps[0].State != "notStarted" || dispatched || store.NeedsReconciliation() {
		t.Fatal("per-partition witnesses exceeded the aggregate budget and still reached native dispatch")
	}
	baseline, err := peer.StructureLoad(ctx, target)
	layout, supported := mariaDBFiniteRangeRemoveSource(baseline)
	ids, read := peer.readRangeTailIdentity(baseline, layout)
	if err != nil || !supported || read != nil || !reflect.DeepEqual(ids, p.Evidence.(mariaDBFiniteRangeEvidence).OriginalPartitions) {
		t.Fatal("budget refusal did not retain the original native layout and identities")
	}
}
