package mariadb

import (
	"context"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestMariaDBReviewedRangeInteriorDropLive(t *testing.T) {
	for _, scenario := range []string{"applied", "unknown", "unknownReplacement", "empty", "staleSource"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
			target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("interior_drop_%d", owner.connectionID)}
			q := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
			prefix := "CREATE TABLE " + q + " (id INT PRIMARY KEY,b VARBINARY(8),n DECIMAL(40,12), KEY keep_bytes(b)) ENGINE=InnoDB " +
				"PARTITION BY RANGE(id) (PARTITION p_low VALUES LESS THAN(-10), "
			suffix := "PARTITION p_next VALUES LESS THAN(30), PARTITION p_high VALUES LESS THAN(40))"
			definition := prefix + "PARTITION p_mid VALUES LESS THAN(20), " + suffix
			keep := "INSERT INTO " + q + " VALUES(-11,X'00FF',12345678901234567890.123456789012),(20,X'',NULL),(29,NULL,0),(30,X'FD',-1)"
			populate := "INSERT INTO " + q + " VALUES(-10,X'',0),(0,NULL,NULL),(19,X'FFFF',-2)"
			setup := func() {
				dataRun(t, peer, definition)
				dataRun(t, peer, keep)
				if scenario != "empty" {
					dataRun(t, peer, populate)
				}
			}
			setup()
			defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q)

			unscoped, _ := owner.PhysicalInspect(ctx, target)
			if slices.Contains(unscoped.Operations, tableedit.MariaDBRangeInteriorDropOperation) {
				t.Fatal("the unpaired operation was advertised generically")
			}
			scoped, err := owner.PhysicalInspectMariaDB(ctx, target, tableedit.MariaDBPhysicalInspectionOptions{DropInteriorRange: true})
			if err != nil || len(scoped.Objects) != 1 || !reflect.DeepEqual(scoped.Operations, []string{tableedit.MariaDBRangeInteriorDropOperation}) {
				t.Fatalf("typed inspection did not establish the finite RANGE scope: %v", err)
			}
			kind := tableedit.MariaDBRangeInteriorDropOperation
			pick := tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{Kind: kind, Partitions: []string{"p_mid"}}}
			for _, shape := range []tableedit.PhysicalIntent{
				{Kind: kind, Partitions: []string{"p_low"}}, {Kind: kind, Partitions: []string{"p_high"}},
				{Kind: kind, Partitions: []string{"P_MID"}}, {Kind: kind, Partitions: []string{"p_mid", "p_next"}},
				{Kind: kind, Partitions: []string{"p_mid"}, Algorithm: "COPY", Lock: "EXCLUSIVE"},
				{Kind: tableedit.MariaDBRangeTailDropOperation, Partitions: []string{"p_mid"}},
				{Kind: "dropPartition", Partitions: []string{"p_mid"}, Algorithm: "INPLACE", Lock: "EXCLUSIVE"},
			} {
				probe := pick
				probe.Intent = shape
				if plan, err := owner.PhysicalPrepare(ctx, probe); err == nil || len(plan.SQL) != 0 {
					t.Fatal("an unreviewed DROP shape acquired execution authority")
				}
			}

			var store tableedit.PhysicalStore
			review, err := store.Preview(ctx, owner, pick)
			if err != nil || review.Plan == nil || len(review.Plan.SQL) != 1 || !review.Plan.Destructive {
				t.Fatalf("standalone interior DROP review unavailable: %v", err)
			}
			p := review.Plan
			const expected = "Permanently discards every row in p_mid and removes its boundary. Future values from -10 inclusive to 20 exclusive route to p_next. The exclusive table cutoff remains 40."
			if p.SQL[0] != mariaDBDDLPrefix+"ALTER TABLE "+q+" DROP PARTITION "+QuoteIdentifier("p_mid")+";" ||
				!reflect.DeepEqual(p.Consequences, []tableedit.Consequence{{Kind: "dataLoss", Object: "p_mid", Message: expected}}) ||
				p.Objects[0].Identity != scoped.Objects[0].Identity {
				t.Fatal("review lost exact native SQL, original dictionary scope, or permanent loss and successor interval")
			}
			evidence, ok := p.Evidence.(mariaDBRangeTailEvidence)
			if !ok || len(evidence.Physical) != 4 {
				t.Fatal("original physical partition dictionary unavailable")
			}
			retainedIDs := maps.Clone(evidence.Physical)
			delete(retainedIDs, "p_mid")
			witness := "SELECT CAST(id AS CHAR),HEX(b),CAST(n AS CHAR) FROM " + q
			retainedRows := dataRun(t, peer, witness+" PARTITION(p_low,p_next,p_high) ORDER BY id").Rows
			dispatched := false
			if scenario == "staleSource" {
				dataRun(t, peer, "DROP TABLE "+q)
				setup()
				fresh, err := owner.StructureLoad(ctx, target)
				if err != nil || fresh.Fingerprint != evidence.Baseline.Fingerprint {
					t.Fatal("test requires a same-definition replacement with different physical identities")
				}
			}
			if scenario == "applied" {
				dataRun(t, owner, "SELECT LAST_INSERT_ID(18446744073709551610)")
			}
			owner.structureExecuteOverride = func(run func() error) error {
				dispatched = true
				checkPeer := func() error {
					r := peer.Execute(ctx, protocol.Command{Type: "execute", SQL: "SET STATEMENT lock_wait_timeout=1 FOR INSERT INTO " + q + " VALUES(2,NULL,NULL)"})
					if r.Type != "error" || r.SQLState != "HY000" || !strings.Contains(r.Message, "Lock wait timeout") {
						return fmt.Errorf("a peer writer was not excluded by the original table lock: %s %s", r.Type, r.SQLState)
					}
					return nil
				}
				if scenario == "applied" {
					if err := checkPeer(); err != nil {
						t.Error(err)
						return err
					}
				}
				if err := run(); err != nil {
					return err
				}
				if scenario == "applied" {
					if err := checkPeer(); err != nil {
						t.Error(err)
						return err
					}
				}
				if scenario == "unknown" || scenario == "unknownReplacement" {
					return io.ErrUnexpectedEOF
				}
				return nil
			}
			invocation := tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()}
			reply, err := store.Apply(ctx, owner, invocation)
			owner.structureExecuteOverride = nil
			if err != nil || reply.Outcome == nil || reply.Outcome.ExecutionID != invocation.ExecutionID || len(reply.Outcome.Steps) != 1 {
				t.Fatalf("retained interior DROP receipt unavailable: %v", err)
			}
			outcome := reply.Outcome
			if _, err := store.Apply(ctx, owner, invocation); err == nil {
				t.Fatal("the consumed DROP could be replayed")
			}
			if scenario == "empty" || scenario == "staleSource" {
				if dispatched || outcome.State != "failed" || outcome.Steps[0].State != "notStarted" ||
					len(outcome.Observed) != 0 || (scenario == "empty" && !strings.Contains(outcome.Steps[0].Message, "populated")) {
					t.Fatalf("a refused source was dispatched: %+v", outcome)
				}
				current, err := peer.StructureLoad(ctx, target)
				layout, ok := mariaDBPhysicalRangeLayout(current)
				if err != nil || !ok || len(layout.Partitions) != 4 {
					t.Fatal("a refused source lost the selected partition")
				}
				return
			}
			if !dispatched || !reflect.DeepEqual(retainedRows, dataRun(t, peer, witness+" ORDER BY id").Rows) {
				t.Fatal("native DROP did not permanently remove exactly the selected rows")
			}
			current, err := peer.StructureLoad(ctx, target)
			layout, ok := mariaDBPhysicalRangeLayout(current)
			if err != nil || !ok || len(layout.Partitions) != 3 {
				t.Fatal("current native layout is unavailable")
			}
			ids, err := peer.rangeTailInspection(ctx, current, layout)
			if err != nil || !reflect.DeepEqual(ids, retainedIDs) || !reflect.DeepEqual(current.Indexes, evidence.Baseline.Indexes) {
				t.Fatal("retained table/index dictionary identity or definition changed")
			}
			if scenario == "applied" {
				if outcome.State != "applied" || outcome.Steps[0].Message != "" || !outcome.Reconciled || len(outcome.Observed) != 1 ||
					outcome.Observed[0].Identity != tableedit.Fingerprint(retainedIDs) ||
					len(outcome.Observed[0].Partitions) != 3 || outcome.Observed[0].Partitions[1].Name != "p_next" ||
					outcome.Observed[0].Partitions[1].Description != "30" {
					t.Fatalf("locked native loss and preservation could not be verified: %+v", outcome)
				}
				marker := dataRun(t, owner, "SELECT CAST(LAST_INSERT_ID() AS CHAR)").Rows
				if *marker[0][0] != "18446744073709551610" {
					t.Fatal("owner allocation marker changed")
				}
				dataRun(t, peer, populate)
				routed := dataRun(t, peer, "SELECT CAST(id AS CHAR) FROM "+q+" PARTITION(p_next) ORDER BY id").Rows
				if len(routed) != 5 || *routed[0][0] != "-10" || *routed[1][0] != "0" || *routed[2][0] != "19" ||
					*routed[3][0] != "20" || *routed[4][0] != "29" {
					t.Fatal("the newly covered interval did not route to its immediate successor")
				}
				after, err := store.Reconcile(ctx, peer)
				if err != nil || !reflect.DeepEqual(after.Outcome, outcome) {
					t.Fatal("a later observer rewrote the original locked result")
				}
				return
			}
			if outcome.State != "outcomeUnknown" || outcome.Steps[0].State != "unknown" ||
				outcome.Reconciled || len(outcome.Observed) != 0 || !owner.closed.Load() {
				t.Fatal("lost acknowledgement fabricated a confirmed result")
			}
			if scenario == "unknownReplacement" {
				dataRun(t, peer, "DROP TABLE "+q)
				dataRun(t, peer, prefix+suffix)
				dataRun(t, peer, keep)
			}
			after, err := store.Reconcile(ctx, peer)
			if err != nil || after.Outcome == nil || after.Outcome.State != "outcomeUnknown" ||
				after.Outcome.ExecutionID != invocation.ExecutionID || !reflect.DeepEqual(after.Outcome.Steps, outcome.Steps) {
				t.Fatal("explicit reconciliation rewrote the original receipt")
			}
			if scenario == "unknownReplacement" {
				if after.Outcome.Reconciled || len(after.Outcome.Observed) != 0 || after.Outcome.RefreshError == "" {
					t.Fatal("an equivalent new dictionary layout was adopted during reconciliation")
				}
			} else if !after.Outcome.Reconciled || len(after.Outcome.Observed) != 1 ||
				after.Outcome.Observed[0].Identity != tableedit.Fingerprint(retainedIDs) ||
				!strings.Contains(after.Outcome.Observed[0].Limitations[0], "Current catalog observation only") {
				t.Fatal("explicit current observation failed to retain the proven lineage and unknown original outcome")
			}
		})
	}
}
