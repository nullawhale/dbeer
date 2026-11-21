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

func finiteRangeLiveDraft(target tableedit.Target) tableedit.PhysicalDraft {
	end := func(name, bound string) tableedit.PhysicalPartitionDefinition {
		return tableedit.PhysicalPartitionDefinition{Name: name, Bound: tableedit.PhysicalBound{
			Kind: "range", To: []tableedit.PhysicalValue{{Kind: "integer", Value: &bound}},
		}}
	}
	return tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{
		Kind: tableedit.MariaDBFiniteRangeCreateOperation, Columns: []string{"id"},
		Definitions: []tableedit.PhysicalPartitionDefinition{end("p_low", "-10"), end("p_mid", "20"), end("p_tail", "30")},
	}}
}

func TestMariaDBFiniteRangeCreateReviewedLive(t *testing.T) {
	ctx := context.Background()
	owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("g1_finite_range_%d", time.Now().UnixNano())}
	q := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	create := "CREATE TABLE " + q + " (id INT PRIMARY KEY, payload VARBINARY(8), amount DECIMAL(40,12), KEY keep_payload(payload)) ENGINE=InnoDB COMMENT='original range target'"
	insert := "INSERT INTO " + q + " VALUES (-12,X'00FF',12345678901234567890.123456789012),(-10,X'',0),(19,NULL,NULL)"
	dataRun(t, peer, create)
	defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
	dataRun(t, peer, insert)
	draft := finiteRangeLiveDraft(target)
	for _, mutate := range []func(*tableedit.PhysicalDraft){
		func(d *tableedit.PhysicalDraft) { d.Intent.Columns = []string{"payload"} },
		func(d *tableedit.PhysicalDraft) { d.Intent.Algorithm = "COPY" },
		func(d *tableedit.PhysicalDraft) { d.Intent.Definitions[1].Name = "P_LOW" },
		func(d *tableedit.PhysicalDraft) {
			d.Intent.Definitions[1].Bound.To[0].Value = d.Intent.Definitions[0].Bound.To[0].Value
		},
		func(d *tableedit.PhysicalDraft) {
			d.Intent.Definitions[2].Bound.To[0] = tableedit.PhysicalValue{Kind: "max"}
		},
	} {
		candidate := finiteRangeLiveDraft(target)
		mutate(&candidate)
		if result, err := owner.PhysicalPrepare(ctx, candidate); err == nil || len(result.SQL) != 0 {
			t.Fatal("unreviewed finite RANGE variant produced SQL")
		}
	}
	var store tableedit.PhysicalStore
	review := func() *tableedit.PhysicalPlan {
		t.Helper()
		reply, err := store.Preview(ctx, owner, draft)
		if err != nil || reply.Plan == nil || !reply.Plan.Destructive || len(reply.Plan.SQL) != 1 ||
			!strings.Contains(reply.Plan.SQL[0], " ALGORITHM=COPY, LOCK=EXCLUSIVE PARTITION BY RANGE ("+QuoteIdentifier("id")+")") ||
			len(reply.Plan.Objects) != 1 || len(reply.Plan.Objects[0].Partitions) != 0 {
			t.Fatalf("scoped finite RANGE plan unavailable: %v", err)
		}
		return reply.Plan
	}
	apply := func(plan *tableedit.PhysicalPlan, a tableedit.PhysicalAdapter) (*tableedit.PhysicalOutcome, tableedit.Apply) {
		t.Helper()
		invocation := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
		result, err := store.Apply(ctx, a, invocation)
		if err != nil || result.Outcome == nil || result.Outcome.ExecutionID != invocation.ExecutionID || len(result.Outcome.Steps) != 1 {
			t.Fatalf("original finite RANGE receipt unavailable: %v", err)
		}
		return result.Outcome, invocation
	}
	p := review()
	// A late row exactly on the exclusive cutoff must prevent native dispatch.
	dataRun(t, peer, "INSERT INTO "+q+" VALUES(30,NULL,NULL)")
	dispatched := false
	owner.structureExecuteOverride = func(run func() error) error {
		dispatched = true
		return run()
	}
	result, _ := apply(p, owner)
	if dispatched || result.Steps[0].State != "notStarted" || !strings.Contains(result.Steps[0].Message, "at or above") || store.NeedsReconciliation() {
		t.Fatal("late out-of-range row did not stop the reviewed ALTER before dispatch")
	}
	dataRun(t, peer, "DELETE FROM "+q+" WHERE id=30")

	p = review()
	dataRun(t, peer, "DROP TABLE "+q)
	dataRun(t, peer, create)
	dataRun(t, peer, insert)
	result, _ = apply(p, owner)
	if dispatched || result.Steps[0].State != "notStarted" {
		t.Fatal("the original confirmation was allowed to affect a same-definition replacement")
	}
	p = review()
	original := p.Evidence.(mariaDBFiniteRangeEvidence).Baseline
	assertBlocked := func() error {
		out, err := peer.work.client.Execute("SET STATEMENT lock_wait_timeout=1 FOR UPDATE " + q + " SET payload=X'AA' WHERE id=19")
		if out != nil {
			out.Close()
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
		if err := run(); err != nil {
			return err
		}
		err := assertBlocked()
		bothLocks = err == nil
		return err
	}
	result, invocation := apply(p, owner)
	owner.structureExecuteOverride = nil
	if !bothLocks || result.State != "applied" || result.Steps[0].Message != "" || !result.Reconciled ||
		len(result.Observed) != 1 || result.Observed[0].Identity == p.Objects[0].Identity || len(result.Observed[0].Partitions) != 3 ||
		!reflect.DeepEqual(result.Observed[0].Indexes, p.Objects[0].Indexes) {
		t.Fatalf("locked finite RANGE observation did not retain the new copy and original acknowledgement: %+v", result)
	}
	source, err := peer.StructureLoad(ctx, target)
	layout, ok := mariaDBPhysicalRangeLayout(source)
	if err != nil || !ok || len(layout.Partitions) != 3 {
		t.Fatal("new physical layout was not independently observable")
	}
	identities, err := peer.readRangeTailIdentity(source, layout)
	if err != nil || !peer.mariaDBFiniteRangeOriginalRetired(original, identities) ||
		result.Observed[0].Identity != tableedit.Fingerprint(identities) {
		t.Fatal("the native dictionary did not retire the original or publish the new exact identities")
	}
	query := "SELECT id,HEX(payload),CAST(amount AS CHAR) FROM " + q
	first, second, tail := dataRun(t, peer, query+" PARTITION(p_low)").Rows, dataRun(t, peer, query+" PARTITION(p_mid) ORDER BY id").Rows, dataRun(t, peer, query+" PARTITION(p_tail)").Rows
	value := func(s string) *string { return &s }
	if !reflect.DeepEqual(first, [][]*string{{value("-12"), value("00FF"), value("12345678901234567890.123456789012")}}) ||
		!reflect.DeepEqual(second, [][]*string{{value("-10"), value(""), value("0.000000000000")}, {value("19"), nil, nil}}) || len(tail) != 0 {
		t.Fatal("exact native values, NULL, empty bytes or per-partition row mapping changed")
	}
	made, err := peer.work.client.Execute("INSERT INTO " + q + " VALUES(30,NULL,NULL)")
	if made != nil {
		made.Close()
	}
	var native *wire.MyError
	if !errors.As(err, &native) || native.Code != 1526 {
		t.Fatal("native partition cutoff did not reject a future write at its upper bound")
	}
	if _, err := store.Apply(ctx, owner, invocation); err == nil || !reflect.DeepEqual(store.Status().Outcome, result) {
		t.Fatal("the original confirmation was replayable or its status changed")
	}
}

func TestMariaDBFiniteRangeCreateLostAcknowledgementLive(t *testing.T) {
	ctx := context.Background()
	owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("g1_finite_range_lost_%d", time.Now().UnixNano())}
	q := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	dataRun(t, peer, "CREATE TABLE "+q+" (id BIGINT PRIMARY KEY) ENGINE=InnoDB")
	defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
	dataRun(t, peer, "INSERT INTO "+q+" VALUES(-9223372036854775808),(0)")
	var store tableedit.PhysicalStore
	draft := finiteRangeLiveDraft(target)
	reviewed, err := store.Preview(ctx, owner, draft)
	if err != nil || reviewed.Plan == nil {
		t.Fatalf("finite RANGE review unavailable: %v", err)
	}
	invocation := tableedit.Apply{PlanID: reviewed.Plan.ID, Digest: reviewed.Plan.Digest, ExecutionID: tableedit.Token()}
	sends := 0
	owner.structureExecuteOverride = func(run func() error) error {
		sends++
		if err := run(); err != nil {
			return err
		}
		return wire.ErrBadConn
	}
	applied, err := store.Apply(ctx, owner, invocation)
	owner.structureExecuteOverride = nil
	if err != nil || applied.Outcome == nil || applied.Outcome.State != "outcomeUnknown" ||
		applied.Outcome.Steps[0].State != "unknown" || applied.Outcome.Reconciled || len(applied.Outcome.Observed) != 0 ||
		!store.NeedsReconciliation() || sends != 1 {
		t.Fatalf("an unacknowledged ALTER was retried or reported as success: %v, %+v", err, applied.Outcome)
	}
	if _, err := store.Apply(ctx, owner, invocation); err == nil {
		t.Fatal("uncertain finite RANGE CREATE was replayable")
	}
	if _, err := store.Preview(ctx, owner, draft); err == nil {
		t.Fatal("a new preview bypassed explicit reconciliation")
	}
	current, err := store.Reconcile(ctx, peer)
	if err != nil || current.Outcome == nil || !current.Outcome.Reconciled || len(current.Outcome.Observed) != 1 ||
		current.Outcome.State != "outcomeUnknown" || len(current.Outcome.Observed[0].Partitions) != 3 ||
		current.Outcome.ExecutionID != invocation.ExecutionID || current.Outcome.Steps[0].State != "unknown" {
		t.Fatal("read-only reconciliation erased the original uncertainty")
	}
}

func TestMariaDBFiniteRangeCreateRetainsLockedObservationLive(t *testing.T) {
	ctx := context.Background()
	owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("g1_finite_range_owner_%d", time.Now().UnixNano())}
	q := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	dataRun(t, peer, "CREATE TABLE "+q+" (id INT PRIMARY KEY) ENGINE=InnoDB COMMENT='confirmed original'")
	defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
	var store tableedit.PhysicalStore
	reviewed, err := store.Preview(ctx, owner, finiteRangeLiveDraft(target))
	if err != nil || reviewed.Plan == nil {
		t.Fatalf("finite RANGE review unavailable: %v", err)
	}
	replacement := mariaDBRangeTailRecreatedOwner{owner, t, func() {
		dataRun(t, peer, "DROP TABLE "+q)
		dataRun(t, peer, "CREATE TABLE "+q+" (id INT PRIMARY KEY) ENGINE=InnoDB COMMENT='later same-name relation'")
	}}
	invocation := tableedit.Apply{PlanID: reviewed.Plan.ID, Digest: reviewed.Plan.Digest, ExecutionID: tableedit.Token()}
	result, err := store.Apply(ctx, replacement, invocation)
	if err != nil || result.Outcome == nil || result.Outcome.ExecutionID != invocation.ExecutionID || !result.Outcome.Reconciled ||
		len(result.Outcome.Observed) != 1 || !strings.Contains(result.Outcome.Observed[0].Definition, "confirmed original") ||
		len(result.Outcome.Observed[0].Partitions) != 3 || !reflect.DeepEqual(store.Status().Outcome, result.Outcome) {
		t.Fatal("a post-lock name replacement changed the original finite RANGE receipt")
	}
	reconciled, err := store.Reconcile(ctx, replacement)
	if err != nil || !reflect.DeepEqual(reconciled.Outcome, result.Outcome) {
		t.Fatal("explicit reconciliation replaced the retained lock-held receipt")
	}
}
