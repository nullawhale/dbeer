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

type mariaDBListReceiptOwner struct {
	*Session
	t *testing.T
}

func (o mariaDBListReceiptOwner) PhysicalObserve(context.Context, tableedit.PhysicalPlan) ([]tableedit.PhysicalObject, error) {
	o.t.Helper()
	o.t.Fatal("apply attempted to replace its original lock-bound receipt with a name-only observation")
	return nil, tableedit.ErrStale
}

func TestMariaDBReviewedListCreateAndAppendLive(t *testing.T) {
	ctx := context.Background()
	owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("list_review_%d", time.Now().UnixNano())}
	q := qualifiedRangeExchange(target)
	const fields = " (id BIGINT PRIMARY KEY, b VARBINARY(8), n DECIMAL(40,12), KEY retained(b)) ENGINE=InnoDB COMMENT='retained LIST fixture'"
	create := "CREATE TABLE " + q + fields
	insert := "INSERT INTO " + q + " VALUES (-9223372036854775808,X'00FF',12345678901234567890.123456789012),(-7,'',NULL),(0,NULL,0),(7,X'00',0),(9223372036854775807,NULL,1)"
	dataRun(t, peer, create)
	defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
	dataRun(t, peer, insert)
	dataRun(t, owner, "SELECT LAST_INSERT_ID(9007199254740993)")
	definition := func(name string, values ...string) tableedit.PhysicalPartitionDefinition {
		group := tableedit.PhysicalPartitionDefinition{Name: name, Bound: tableedit.PhysicalBound{Kind: "list"}}
		for _, value := range values {
			group.Bound.Values = append(group.Bound.Values, []tableedit.PhysicalValue{{Kind: "integer", Value: &value}})
		}
		return group
	}
	initial := tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{
		Kind: tableedit.MariaDBListCreateOperation, Columns: []string{"id"},
		Definitions: []tableedit.PhysicalPartitionDefinition{definition("p_neg", "-9223372036854775808", "-7"), definition("p_main", "0", "7", "9223372036854775807")},
	}}
	appendGroup := tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{Kind: tableedit.MariaDBListAppendOperation,
		Definitions: []tableedit.PhysicalPartitionDefinition{definition("p_future", "42", "43")},
	}}
	reject := func(d tableedit.PhysicalDraft) {
		t.Helper()
		if p, err := owner.PhysicalPrepare(ctx, d); err == nil || len(p.SQL) != 0 {
			t.Fatal("unreviewed LIST shape was admitted")
		}
	}
	combined := initial
	combined.Intent.Definitions = []tableedit.PhysicalPartitionDefinition{definition("p_neg", "-7", "0"), definition("p_main", "0", "7")}
	reject(combined)
	combined.Intent.Definitions = []tableedit.PhysicalPartitionDefinition{definition("p_neg", "-7"), definition("P_NEG", "0")}
	reject(combined)
	combined.Intent.Definitions = []tableedit.PhysicalPartitionDefinition{definition("p_neg", "0", "-7"), definition("p_main", "7")}
	reject(combined)
	reject(appendGroup)
	var store tableedit.PhysicalStore
	review := func(d tableedit.PhysicalDraft, statement string) *tableedit.PhysicalPlan {
		t.Helper()
		r, err := store.Preview(ctx, owner, d)
		if err != nil || r.Plan == nil || !reflect.DeepEqual(r.Plan.SQL, []string{mariaDBDDLPrefix + "ALTER TABLE " + q + " " + statement}) ||
			r.Plan.TransactionMode != "implicitCommit" {
			t.Fatalf("missing exact LIST review: %v", err)
		}
		return r.Plan
	}
	apply := func(p *tableedit.PhysicalPlan, wanted string) *tableedit.PhysicalOutcome {
		t.Helper()
		invocation := tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()}
		r, err := store.Apply(ctx, mariaDBListReceiptOwner{owner, t}, invocation)
		if err != nil || r.Outcome == nil || r.Outcome.ExecutionID != invocation.ExecutionID ||
			len(r.Outcome.Steps) != 1 || r.Outcome.Steps[0].State != wanted {
			count := 0
			if r.Outcome != nil {
				count = len(r.Outcome.Observed)
			}
			t.Fatalf("original LIST terminal unavailable, observations %d, error %v", count, err)
		}
		if _, err := store.Apply(ctx, owner, invocation); err == nil || !reflect.DeepEqual(store.Status().Outcome, r.Outcome) {
			t.Fatal("LIST authority could be replayed or retained receipt changed")
		}
		return r.Outcome
	}
	createSQL := "ALGORITHM=COPY, LOCK=EXCLUSIVE PARTITION BY LIST (`id`) (PARTITION `p_neg` VALUES IN (-9223372036854775808,-7), PARTITION `p_main` VALUES IN (0,7,9223372036854775807));"
	p := review(initial, createSQL)
	dataRun(t, peer, "INSERT INTO "+q+" VALUES (42,NULL,NULL)")
	if stopped := apply(p, "notStarted"); len(stopped.Observed) != 0 || !strings.Contains(stopped.Steps[0].Message, "belongs to no reviewed LIST group") {
		t.Fatal("late unassigned key did not prevent native partitioning")
	}
	dataRun(t, peer, "DELETE FROM "+q+" WHERE id=42")
	p = review(initial, createSQL)
	dataRun(t, peer, "DROP TABLE "+q)
	dataRun(t, peer, create)
	dataRun(t, peer, insert)
	if stopped := apply(p, "notStarted"); len(stopped.Observed) != 0 {
		t.Fatal("same-definition replacement inherited the original listing review")
	}

	query := "SELECT CAST(id AS CHAR),HEX(b),CAST(n AS CHAR) FROM " + q
	exact := dataRun(t, peer, query+" ORDER BY id").Rows
	checkOtherOwner := func(run func() error) error {
		if err := run(); err != nil {
			return err
		}
		result, err := peer.work.client.Execute("SET STATEMENT lock_wait_timeout=1 FOR DELETE FROM " + q + " WHERE id=0")
		if result != nil {
			result.Close()
		}
		var native *wire.MyError
		if !errors.As(err, &native) || native.Code != 1205 {
			return errors.New("peer write escaped the original LIST owner lock")
		}
		return nil
	}
	p = review(initial, createSQL)
	owner.structureExecuteOverride = checkOtherOwner
	first := apply(p, "applied")
	owner.structureExecuteOverride = nil
	if len(first.Observed) != 1 || !first.Reconciled || first.RefreshError != "" ||
		first.Observed[0].PartitionMethod != "list" || first.Observed[0].Identity == p.Objects[0].Identity ||
		len(first.Observed[0].Partitions) != 2 || !reflect.DeepEqual(exact, dataRun(t, peer, query+" ORDER BY id").Rows) {
		t.Fatal("locked LIST creation did not preserve exact rows and publish new physical identities")
	}
	combined = appendGroup
	combined.Intent.Definitions = []tableedit.PhysicalPartitionDefinition{definition("p_future", "7", "42")}
	reject(combined)
	combined.Intent.Definitions = []tableedit.PhysicalPartitionDefinition{definition("P_NEG", "42")}
	reject(combined)

	p = review(appendGroup, "ADD PARTITION (PARTITION `p_future` VALUES IN (42,43));")
	original := p.Evidence.(mariaDBListEvidence)
	owner.structureExecuteOverride = checkOtherOwner
	second := apply(p, "applied")
	owner.structureExecuteOverride = nil
	if len(second.Observed) != 1 || !second.Reconciled || second.RefreshError != "" ||
		len(second.Observed[0].Partitions) != 3 || second.Observed[0].Partitions[2].Description != "42,43" ||
		second.Observed[0].Identity == first.Observed[0].Identity || !reflect.DeepEqual(exact, dataRun(t, peer, query+" ORDER BY id").Rows) ||
		len(dataRun(t, peer, query+" PARTITION (p_future)").Rows) != 0 {
		t.Fatal("LIST addition did not preserve the original groups or initialize the new one empty")
	}

	current, err := peer.StructureLoad(ctx, target)
	if err != nil {
		t.Fatal("post-ADD LIST groups unavailable")
	}
	identities, err := peer.readRangeTailIdentity(current, original.After.partitionNames())
	if err != nil || len(identities) != len(original.IDs)+1 || second.Observed[0].Identity != tableedit.Fingerprint(identities) {
		t.Fatal("returned LIST metadata did not bind the native new group")
	}
	for name, identity := range original.IDs {
		if identities[name] != identity {
			t.Fatal("LIST ADD replaced an existing physical partition")
		}
	}

	appendGroup.Intent.Definitions = []tableedit.PhysicalPartitionDefinition{definition("p_last", "91")}
	p = review(appendGroup, "ADD PARTITION (PARTITION `p_last` VALUES IN (91));")
	owner.structureExecuteOverride = func(run func() error) error {
		if err := run(); err != nil {
			return err
		}
		return errors.New("synthetic LIST acknowledgement loss")
	}
	lost := apply(p, "unknown")
	owner.structureExecuteOverride = nil
	if lost.State != "outcomeUnknown" || len(lost.Observed) != 0 || lost.Reconciled || lost.RefreshError == "" {
		t.Fatal("lost LIST acknowledgement acquired a replacement observation or replay authority")
	}
}
