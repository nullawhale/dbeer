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

func TestMariaDBReviewedRangeExchangeLive(t *testing.T) {
	for _, loseAck := range []bool{false, true} {
		t.Run(fmt.Sprintf("lost acknowledgement %t", loseAck), func(t *testing.T) {
			ctx := context.Background()
			owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
			schema := dataIntegrationSettings(t).Database
			name := fmt.Sprintf("reviewed_exchange_%d", time.Now().UnixNano())
			source := tableedit.Target{Schema: schema, Table: name}
			stage := tableedit.Target{Schema: schema, Table: name + "_stage"}
			q, x := qualifiedRangeExchange(source), qualifiedRangeExchange(stage)
			definition := " (id INT PRIMARY KEY, b VARBINARY(8), n DECIMAL(40,12), KEY retained(b)) ENGINE=InnoDB"
			createStage := "CREATE TABLE " + x + definition
			stageInsert := "INSERT INTO " + x + " VALUES(7,X'',NULL),(9,X'00FF',-1)"
			dataRun(t, peer, "CREATE TABLE "+q+definition+" PARTITION BY RANGE(id) (PARTITION lower VALUES LESS THAN(0), PARTITION upper VALUES LESS THAN(10))")
			defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
			dataRun(t, peer, createStage)
			defer dataRun(t, peer, "DROP TABLE IF EXISTS "+x)
			dataRun(t, peer, "INSERT INTO "+q+" VALUES(-1,X'00FF',12345678901234567890.123456789012),(0,NULL,0)")
			dataRun(t, peer, stageInsert)
			draft := tableedit.PhysicalDraft{Version: 1, Target: source, Intent: tableedit.PhysicalIntent{
				Kind: tableedit.MariaDBRangeExchangeOperation, Child: &stage, Partitions: []string{"upper"},
			}}
			invalid := draft
			invalid.Intent.Kind, invalid.Intent.Algorithm, invalid.Intent.Lock = "exchangePartition", "COPY", "EXCLUSIVE"
			if review, err := owner.PhysicalPrepare(ctx, invalid); err == nil || len(review.SQL) != 0 {
				t.Fatal("the generic exchange path was enabled for MariaDB")
			}
			var store tableedit.PhysicalStore
			preview := func() *tableedit.PhysicalPlan {
				t.Helper()
				reply, err := store.Preview(ctx, owner, draft)
				if err != nil || reply.Plan == nil || !reply.Plan.Destructive || len(reply.Plan.SQL) != 1 ||
					!strings.Contains(reply.Plan.SQL[0], " EXCHANGE PARTITION `upper` WITH TABLE "+x+";") ||
					len(reply.Plan.Objects) != 2 || reply.Plan.Objects[0].Target != source || reply.Plan.Objects[1].Target != stage {
					t.Fatalf("exact exchange review unavailable: %v", err)
				}
				return reply.Plan
			}
			apply := func(plan *tableedit.PhysicalPlan) *tableedit.PhysicalOutcome {
				t.Helper()
				binding := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
				reply, err := store.Apply(ctx, owner, binding)
				if err != nil || reply.Outcome == nil || reply.Outcome.ExecutionID != binding.ExecutionID ||
					reply.Outcome.PlanID != plan.ID || len(reply.Outcome.Steps) != 1 {
					t.Fatalf("original exchange receipt unavailable: %v", err)
				}
				if _, retry := store.Apply(ctx, owner, binding); retry == nil {
					t.Fatal("exchange could repeat")
				}
				return reply.Outcome
			}
			plan := preview()
			dataRun(t, peer, "DROP TABLE "+x)
			dataRun(t, peer, createStage)
			dataRun(t, peer, stageInsert)
			stale := apply(plan)
			if stale.Steps[0].State != "notStarted" || len(stale.Observed) != 0 {
				t.Fatal("the same-definition staging replacement inherited review")
			}
			plan = preview()
			dataRun(t, peer, "INSERT INTO "+x+" VALUES(10,NULL,0)")
			outside := apply(plan)
			if outside.Steps[0].State != "notStarted" || !strings.Contains(outside.Steps[0].Message, "outside") || len(outside.Observed) != 0 {
				t.Fatal("an out-of-range staging row reached native dispatch")
			}
			dataRun(t, peer, "DELETE FROM "+x+" WHERE id=10")
			rows := func(target string) [][]*string {
				return dataRun(t, peer, "SELECT id,HEX(b),CAST(n AS CHAR) FROM "+target+" ORDER BY id").Rows
			}
			low, selected, input := rows(q+" PARTITION(lower)"), rows(q+" PARTITION(upper)"), rows(x)
			owner.structureExecuteOverride = func(run func() error) error {
				if err := run(); err != nil {
					return err
				}
				for _, tab := range []string{q, x} {
					r := peer.Execute(ctx, protocol.Command{Type: "execute", SQL: "SET STATEMENT lock_wait_timeout=1 FOR INSERT INTO " + tab + " VALUES(8,NULL,NULL)"})
					if r.Type != "error" || r.SQLState != "HY000" {
						return fmt.Errorf("the peer writer escaped one of the reviewed locks: %s %s", r.Type, r.SQLState)
					}
				}
				if loseAck {
					return errors.New("synthetic lost exchange acknowledgement")
				}
				return nil
			}
			plan = preview()
			outcome := apply(plan)
			owner.structureExecuteOverride = nil
			if loseAck {
				if outcome.State != "outcomeUnknown" || len(outcome.Observed) != 0 {
					t.Fatal("the uncertain exchange fabricated an acknowledgement")
				}
				reconciled, err := store.Reconcile(ctx, peer)
				if err != nil || reconciled.Outcome == nil || reconciled.Outcome.State != "outcomeUnknown" ||
					reconciled.Outcome.ExecutionID != outcome.ExecutionID || len(reconciled.Outcome.Observed) != 2 ||
					!strings.Contains(reconciled.Outcome.Observed[0].Limitations[0], "Current catalog observation only") {
					t.Fatalf("separate read-only reconciliation did not preserve the unknown receipt: %v", err)
				}
			} else if outcome.State != "applied" || outcome.Steps[0].Message != "" || len(outcome.Observed) != 2 ||
				outcome.Observed[0].Identity == plan.Objects[0].Identity || outcome.Observed[1].Identity == plan.Objects[1].Identity ||
				!reflect.DeepEqual(outcome.Observed[0].Partitions, plan.Objects[0].Partitions) {
				t.Fatalf("both lock-held objects were not retained: %+v", outcome.Steps)
			}
			if !reflect.DeepEqual(rows(q+" PARTITION(lower)"), low) || !reflect.DeepEqual(rows(q+" PARTITION(upper)"), input) ||
				!reflect.DeepEqual(rows(x), selected) {
				t.Fatal("exchange changed a retained row or failed to exactly swap the two reviewed sets")
			}
		})
	}
}
