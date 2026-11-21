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

func TestMariaDBReviewedRangeTruncateLive(t *testing.T) {
	for _, loseAck := range []bool{false, true} {
		t.Run(fmt.Sprintf("loseAck=%t", loseAck), func(t *testing.T) {
			ctx := context.Background()
			owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
			target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("reviewed_truncate_%d", time.Now().UnixNano())}
			q := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
			create := "CREATE TABLE " + q + " (id INT PRIMARY KEY, b VARBINARY(8), n DECIMAL(40,12), KEY keep_bytes(b)) ENGINE=InnoDB " +
				"PARTITION BY RANGE(id) (PARTITION p_low VALUES LESS THAN(-10), PARTITION p_mid VALUES LESS THAN(20), PARTITION p_high VALUES LESS THAN(30))"
			insert := "INSERT INTO " + q + " VALUES(-11,X'00FF',12345678901234567890.123456789012),(0,NULL,NULL),(1,'',0),(20,'',NULL)"
			dataRun(t, peer, create)
			defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
			dataRun(t, peer, insert)
			draft := tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{
				Kind: tableedit.MariaDBRangeTruncateOperation, Partitions: []string{"p_mid"},
			}}
			for _, invalid := range []tableedit.PhysicalIntent{
				{Kind: "truncatePartition", Algorithm: "COPY", Lock: "EXCLUSIVE", Partitions: []string{"p_mid"}},
				{Kind: tableedit.MariaDBRangeTruncateOperation, Partitions: []string{"p_mid", "p_high"}},
				{Kind: tableedit.MariaDBRangeTruncateOperation, Partitions: []string{"P_MID"}},
				{Kind: tableedit.MariaDBRangeTruncateOperation, Algorithm: "COPY", Lock: "EXCLUSIVE", Partitions: []string{"p_mid"}},
			} {
				probe := draft
				probe.Intent = invalid
				if plan, err := owner.PhysicalPrepare(ctx, probe); err == nil || len(plan.SQL) != 0 {
					t.Fatal("generic or unreviewed partition truncation produced SQL")
				}
			}
			var store tableedit.PhysicalStore
			preview := func() *tableedit.PhysicalPlan {
				t.Helper()
				result, err := store.Preview(ctx, owner, draft)
				want := mariaDBDDLPrefix + "ALTER TABLE " + q + " TRUNCATE PARTITION " + QuoteIdentifier("p_mid") + ";"
				if err != nil || result.Plan == nil || !result.Plan.Destructive || len(result.Plan.SQL) != 1 || result.Plan.SQL[0] != want ||
					len(result.Plan.Consequences) != 1 || result.Plan.Consequences[0].Kind != "dataLoss" || result.Plan.Consequences[0].Object != "p_mid" {
					t.Fatalf("exact typed truncate review unavailable: %v", err)
				}
				return result.Plan
			}
			apply := func(plan *tableedit.PhysicalPlan) *tableedit.PhysicalOutcome {
				t.Helper()
				request := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
				result, err := store.Apply(ctx, owner, request)
				if err != nil || result.Outcome == nil || result.Outcome.ExecutionID != request.ExecutionID ||
					len(result.Outcome.Steps) != 1 || store.Status().Outcome.PlanID != plan.ID {
					t.Fatalf("retained truncate receipt unavailable: %v", err)
				}
				if _, err := store.Apply(ctx, owner, request); err == nil {
					t.Fatal("retained truncate could be replayed")
				}
				return result.Outcome
			}
			plan := preview()
			dataRun(t, peer, "DROP TABLE "+q)
			dataRun(t, peer, create)
			dataRun(t, peer, insert)
			if result := apply(plan); result.Steps[0].State != "notStarted" || len(result.Observed) != 0 {
				t.Fatal("the replacement table inherited the original partition review")
			}

			witness := "SELECT id, HEX(b), CAST(n AS CHAR) FROM " + q + " PARTITION(p_low,p_high) ORDER BY id"
			kept := dataRun(t, peer, witness).Rows
			owner.structureExecuteOverride = func(run func() error) error {
				if e := run(); e != nil {
					return e
				}
				blocked := peer.Execute(ctx, protocol.Command{Type: "execute", SQL: "SET STATEMENT lock_wait_timeout=1 FOR INSERT INTO " + q + " VALUES(2,NULL,NULL)"})
				if blocked.Type != "error" || blocked.SQLState != "HY000" {
					return fmt.Errorf("a peer writer escaped the original lock: %s %s", blocked.Type, blocked.SQLState)
				}
				if loseAck {
					return errors.New("synthetic lost native acknowledgement")
				}
				return nil
			}
			result := apply(preview())
			owner.structureExecuteOverride = nil
			if loseAck {
				if result.State != "outcomeUnknown" || result.Steps[0].State != "unknown" || len(result.Observed) != 0 {
					t.Fatal("an uncertain truncate fabricated a known result")
				}
				reconciled, err := store.Reconcile(ctx, peer)
				if err != nil || reconciled.Outcome == nil || !reconciled.Outcome.Reconciled ||
					reconciled.Outcome.State != "outcomeUnknown" || reconciled.Outcome.ExecutionID != result.ExecutionID ||
					len(reconciled.Outcome.Observed) != 1 ||
					!strings.Contains(reconciled.Outcome.Observed[0].Limitations[0], "Current catalog observation only") {
					t.Fatal("explicit catalog observation changed the original uncertain receipt")
				}
			} else if result.State != "applied" || result.Steps[0].Message != "" ||
				!result.Reconciled || len(result.Observed) != 1 || len(result.Observed[0].Partitions) != 3 ||
				!strings.Contains(result.Observed[0].Limitations[0], "Truncate one") {
				t.Fatalf("the original lock-held truncation was not proven: %+v", result.Steps)
			}
			if rows := dataRun(t, peer, witness).Rows; !reflect.DeepEqual(rows, kept) {
				t.Fatal("native truncate changed another partition's original rows")
			}
			if rows := dataRun(t, peer, "SELECT id FROM "+q+" PARTITION(p_mid)").Rows; len(rows) != 0 {
				t.Fatal("native truncate did not remove exactly the selected rows")
			}
		})
	}
}
