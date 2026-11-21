package mariadb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"testing"
	"time"

	"dbeer/helper/internal/tableedit"
)

func TestMariaDBReviewedInitialHashCreateLive(t *testing.T) {
	ctx := context.Background()
	for _, scenario := range []string{"known", "lostAcknowledgement", "replaced", "bounded"} {
		t.Run(scenario, func(t *testing.T) {
			owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
			target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("initial_hash_%d", time.Now().UnixNano())}
			q := qualifiedRangeExchange(target)
			oldTarget := target
			oldTarget.Table += "_old"
			original := qualifiedRangeExchange(oldTarget)
			create := "CREATE TABLE " + q + " (id BIGINT PRIMARY KEY,b VARBINARY(8), n DECIMAL(40,12), x DOUBLE, KEY keep_bytes(b)) ENGINE=InnoDB COMMENT='retain'"
			defer dataRun(t, peer, "DROP TABLE IF EXISTS "+original)
			defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
			dataRun(t, peer, create)
			insert := "INSERT INTO " + q + " VALUES(-9223372036854775808,X'00FF',12345678901234567890.123456789012,1.25),(-7,X'',NULL,9.5),(0,NULL,0,NULL),(7,X'AB',-2,-1.25),(9223372036854775807,NULL,1,0)"
			dataRun(t, peer, insert)
			if scenario == "bounded" {
				dataRun(t, peer, "INSERT INTO "+q+"(id) SELECT seq+10 FROM seq_1_to_8193")
			}
			dataRun(t, owner, "SELECT LAST_INSERT_ID(17)")
			before, err := owner.StructureLoad(ctx, target)
			if err != nil || before.NativeTargetID == "" || before.Advanced != nil {
				t.Fatal("the original ordinary dictionary identity is unavailable")
			}
			rowsSQL := "SELECT CAST(id AS CHAR),HEX(b),CAST(n AS CHAR),x FROM " + q + " ORDER BY id"
			var rows [][]*string
			if scenario != "bounded" {
				rows = dataRun(t, peer, rowsSQL).Rows
			}

			var store tableedit.PhysicalStore
			invocation := tableedit.Apply{PlanID: tableedit.Token(), Digest: tableedit.Fingerprint(target), ExecutionID: tableedit.Token()}
			if _, err := store.Apply(ctx, owner, invocation); !errors.Is(err, tableedit.ErrStale) {
				t.Fatal("an unloaded target was eligible for Apply")
			}
			draft := tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{Kind: tableedit.MariaDBHashCreateOperation, Count: 3}}
			for _, scope := range []tableedit.PhysicalIntent{
				{Kind: tableedit.MariaDBHashResizeOperation, Count: 3},
				{Kind: tableedit.MariaDBHashCreateOperation, Count: 1},
				{Kind: tableedit.MariaDBHashCreateOperation, Count: 9},
				{Kind: tableedit.MariaDBHashCreateOperation, Count: 3, Algorithm: "INPLACE", Lock: "NONE"},
				{Kind: "partitionTable", Method: "hash", Columns: []string{"id"}, Count: 3, Algorithm: "COPY", Lock: "EXCLUSIVE"},
			} {
				unreviewable := draft
				unreviewable.Intent = scope
				if _, err := store.Preview(ctx, owner, unreviewable); err == nil {
					t.Fatal("an out-of-scope, mixed or generic operation produced a plan")
				}
			}
			review, err := store.Preview(ctx, owner, draft)
			if err != nil || review.Plan == nil {
				t.Fatalf("initial HASH review unavailable: %v", err)
			}
			plan := review.Plan
			ddl := "ALTER TABLE " + q + " ALGORITHM=COPY, LOCK=EXCLUSIVE PARTITION BY HASH (`id`) PARTITIONS 3;"
			if !slices.Equal(plan.SQL, []string{mariaDBDDLPrefix + ddl}) || len(plan.Objects) != 1 ||
				!reflect.DeepEqual(plan.Objects[0], mariaDBHashCreateSourceObject(before, "id")) || len(plan.Consequences) != 1 ||
				plan.Consequences[0].Kind != "partitionLayout" || plan.Consequences[0].Object != target.Table {
				t.Fatal("review lost the ordinary source, exact COPY operation, or count effect")
			}
			if scenario == "known" {
				current, err := owner.PhysicalObserve(ctx, *plan)
				if err != nil || len(current) != 1 || current[0].Identity != plan.Objects[0].Identity ||
					current[0].Fingerprint != before.Fingerprint || len(current[0].Partitions) != 0 {
					t.Fatal("catalog-only read lost the original ordinary identity")
				}
			}
			runs := 0
			owner.structureExecuteOverride = func(run func() error) error {
				runs++
				err := run()
				if err == nil && scenario == "lostAcknowledgement" {
					return io.ErrUnexpectedEOF
				}
				return err
			}
			defer func() { owner.structureExecuteOverride = nil }()
			if scenario == "replaced" {
				dataRun(t, peer, "RENAME TABLE "+q+" TO "+original)
				dataRun(t, peer, create)
				dataRun(t, peer, insert)
			}
			invocation.PlanID, invocation.Digest = plan.ID, plan.Digest
			reply, err := store.Apply(ctx, owner, invocation)
			if err != nil || reply.Outcome == nil || len(reply.Outcome.Steps) != 1 {
				t.Fatal("original execution acknowledgement unavailable")
			}
			receipt := reply.Outcome
			if receipt.ExecutionID != invocation.ExecutionID || receipt.PlanID != plan.ID ||
				!reflect.DeepEqual(receipt, store.Status().Outcome) || !reflect.DeepEqual(receipt.Consequences, plan.Consequences) {
				t.Fatal("status changed the original reviewed execution")
			}
			if _, err := store.Apply(ctx, owner, invocation); !errors.Is(err, tableedit.ErrStale) {
				t.Fatal("the reviewed ALTER was replayed")
			}
			if scenario == "replaced" || scenario == "bounded" {
				if runs != 0 || receipt.State != "failed" || receipt.Steps[0].State != "notStarted" || len(receipt.Observed) != 0 {
					t.Fatal("unproven source or oversized rows reached ALTER dispatch")
				}
				if scenario == "replaced" {
					// Even a fully conforming new layout at the old name cannot inherit the live original dictionary identity.
					dataRun(t, peer, ddl)
					read, err := store.Reconcile(ctx, owner)
					if err != nil || read.Outcome == nil || read.Outcome.State != receipt.State ||
						read.Outcome.Reconciled || len(read.Outcome.Observed) != 0 || read.Outcome.RefreshError == "" {
						t.Fatal("independently converted replacement inherited the original observation")
					}
				}
				return
			}
			if runs != 1 {
				t.Fatal("review did not dispatch exactly one native ALTER")
			}
			if scenario == "lostAcknowledgement" {
				if receipt.State != "outcomeUnknown" || receipt.Steps[0].State != "unknown" ||
					receipt.Reconciled || len(receipt.Observed) != 0 || !owner.closed.Load() {
					t.Fatal("an unacknowledged ALTER was automatically observed or kept a broken owner")
				}
				if _, err := store.Preview(ctx, owner, draft); err == nil {
					t.Fatal("an unknown outcome permitted new Preview before reconciliation")
				}
				unavailable, err := store.Reconcile(ctx, owner)
				if err != nil || unavailable.Outcome == nil || unavailable.Outcome.State != "outcomeUnknown" ||
					unavailable.Outcome.Reconciled || len(unavailable.Outcome.Observed) != 0 {
					t.Fatal("the retired owner fabricated catalog evidence")
				}
				read, err := store.Reconcile(ctx, peer)
				if err != nil || read.Outcome == nil || read.Outcome.State != "outcomeUnknown" ||
					!reflect.DeepEqual(read.Outcome.Steps, receipt.Steps) || read.Outcome.ExecutionID != receipt.ExecutionID ||
					!read.Outcome.Reconciled || len(read.Outcome.Observed) != 1 {
					t.Fatal("explicit catalog observation changed the unknown acknowledgement")
				}
				receipt = read.Outcome
			} else if receipt.State != "applied" || receipt.Steps[0].State != "applied" || receipt.Steps[0].Message != "" ||
				!receipt.Reconciled || len(receipt.Observed) != 1 {
				t.Fatalf("native COPY lacked a locked exact observation: %s", receipt.Steps[0].Message)
			}
			observed := receipt.Observed[0]
			retainedColumns := slices.EqualFunc(observed.Columns, plan.Objects[0].Columns, func(after, before tableedit.ObservedColumn) bool {
				return after.Name == before.Name && after.NativeType == before.NativeType && after.Nullable == before.Nullable &&
					reflect.DeepEqual(after.DefaultExpression, before.DefaultExpression)
			})
			if observed.Target != target || observed.Identity == plan.Objects[0].Identity || observed.Fingerprint == before.Fingerprint ||
				observed.PartitionMethod != "hash" || len(observed.Partitions) != draft.Intent.Count ||
				!retainedColumns || !reflect.DeepEqual(observed.Indexes, plan.Objects[0].Indexes) ||
				!reflect.DeepEqual(rows, dataRun(t, peer, rowsSQL).Rows) {
				t.Fatal("installed HASH observation or exact retained rows differ")
			}
			read, err := store.Reconcile(ctx, owner)
			if err != nil || !reflect.DeepEqual(read.Outcome, receipt) || runs != 1 {
				t.Fatal("a repeated observation rewrote evidence or re-executed the ALTER")
			}
			if _, err := peer.PhysicalPrepare(ctx, draft); err == nil {
				t.Fatal("initial HASH conversion was admitted on an already partitioned table")
			}
		})
	}
}
