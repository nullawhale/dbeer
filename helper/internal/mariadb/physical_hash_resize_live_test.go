package mariadb

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestMariaDBReviewedHashResizeLive(t *testing.T) {
	ctx := context.Background()
	owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("hash_review_%d", time.Now().UnixNano())}
	q := qualifiedRangeExchange(target)
	ddl := "CREATE TABLE " + q + " (id BIGINT PRIMARY KEY, b VARBINARY(8), n DECIMAL(40,12), f FLOAT, KEY retained(b)) ENGINE=InnoDB PARTITION BY HASH(id) PARTITIONS 3"
	insert := "INSERT INTO " + q + " VALUES(-9223372036854775808,X'00FF',12345678901234567890.123456789012,1.25),(-7,'',NULL,-2.5),(-3,NULL,0,NULL),(-1,X'FF',-1,0),(0,NULL,NULL,0),(1,X'00',0,NULL),(7,'',NULL,5),(9223372036854775807,NULL,1,9)"
	dataRun(t, peer, ddl)
	defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
	dataRun(t, peer, insert)
	draft := tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{Kind: tableedit.MariaDBHashResizeOperation}}
	for _, count := range []int{1, 3, 9} {
		probe := draft
		probe.Intent.Count = count
		if got, err := owner.PhysicalPrepare(ctx, probe); err == nil || len(got.SQL) != 0 {
			t.Fatal("unsupported or no-op HASH count admitted")
		}
	}
	var store tableedit.PhysicalStore
	preview := func(count int, clause string) *tableedit.PhysicalPlan {
		t.Helper()
		draft.Intent.Count = count
		r, err := store.Preview(ctx, owner, draft)
		if err != nil || r.Plan == nil || len(r.Plan.Objects) != 1 || r.Plan.Objects[0].PartitionMethod != "hash" ||
			len(r.Plan.SQL) != 1 || !strings.HasSuffix(r.Plan.SQL[0], clause+";") {
			t.Fatalf("exact native HASH review unavailable: %v", err)
		}
		return r.Plan
	}
	apply := func(plan *tableedit.PhysicalPlan) *tableedit.PhysicalOutcome {
		t.Helper()
		req := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
		r, err := store.Apply(ctx, owner, req)
		if err != nil || r.Outcome == nil || r.Outcome.ExecutionID != req.ExecutionID || len(r.Outcome.Steps) != 1 {
			t.Fatalf("original HASH receipt unavailable: %v", err)
		}
		if _, err := store.Apply(ctx, owner, req); err == nil {
			t.Fatal("HASH resize review could be replayed")
		}
		return r.Outcome
	}
	grow := preview(4, "ADD PARTITION PARTITIONS 1")
	dataRun(t, peer, "DROP TABLE "+q)
	dataRun(t, peer, ddl)
	dataRun(t, peer, insert)
	if r := apply(grow); r.Steps[0].State != "notStarted" || len(r.Observed) != 0 {
		t.Fatal("the same-definition replacement inherited original HASH review")
	}
	query := "SELECT CAST(id AS CHAR),HEX(b),CAST(n AS CHAR) FROM " + q + " ORDER BY id"
	original := dataRun(t, peer, query).Rows
	grow = preview(4, "ADD PARTITION PARTITIONS 1")
	owner.structureExecuteOverride = func(run func() error) error {
		if err := run(); err != nil {
			return err
		}
		r := peer.Execute(ctx, protocol.Command{Type: "execute", SQL: "SET STATEMENT lock_wait_timeout=1 FOR INSERT INTO " + q + " VALUES(5,NULL,NULL,NULL)"})
		if r.Type != "error" || r.SQLState != "HY000" {
			return errors.New("peer write escaped the original HASH write lock")
		}
		return nil
	}
	applied := apply(grow)
	owner.structureExecuteOverride = nil
	if applied.State != "applied" || applied.Steps[0].Message != "" || len(applied.Observed) != 1 ||
		len(applied.Observed[0].Partitions) != 4 || applied.Observed[0].Identity == grow.Objects[0].Identity {
		t.Fatalf("original lock-held HASH growth not proven: %+v", applied.Steps)
	}
	shrink := preview(2, "COALESCE PARTITION 2")
	owner.structureExecuteOverride = func(run func() error) error {
		if err := run(); err != nil {
			return err
		}
		return errors.New("synthetic lost HASH acknowledgement")
	}
	lost := apply(shrink)
	if lost.State != "outcomeUnknown" || len(lost.Observed) != 0 {
		t.Fatal("a lost acknowledgement acquired a known result")
	}
	seen, err := store.Reconcile(ctx, peer)
	if err != nil || seen.Outcome == nil || seen.Outcome.State != "outcomeUnknown" || seen.Outcome.ExecutionID != lost.ExecutionID ||
		len(seen.Outcome.Observed) != 1 || len(seen.Outcome.Observed[0].Partitions) != 2 ||
		!strings.Contains(seen.Outcome.Observed[0].Limitations[0], "Current catalog observation only") {
		t.Fatalf("explicit HASH catalog observation did not retain uncertainty: %v", err)
	}
	if !reflect.DeepEqual(dataRun(t, peer, query).Rows, original) {
		t.Fatal("native HASH resize altered original rows")
	}
}
