package mariadb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"dbeer/helper/internal/tableedit"
	wire "github.com/go-mysql-org/go-mysql/mysql"
)

func TestMariaDBReviewedDefaultKeyPartitionsLive(t *testing.T) {
	ctx := context.Background()
	for _, scenario := range []string{"knownChanges", "lostResize", "replacedSource", "boundedRows"} {
		t.Run(scenario, func(t *testing.T) {
			owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
			target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: fmt.Sprintf("reviewed_key_%d", time.Now().UnixNano())}
			q := qualifiedRangeExchange(target)
			retired := target
			retired.Table += "_old"
			other := qualifiedRangeExchange(retired)
			create := "CREATE TABLE " + q + "(id BIGINT PRIMARY KEY, b VARBINARY(12), d DECIMAL(40,12), f DOUBLE, KEY keep_bytes(b)) ENGINE=InnoDB COMMENT='retained'"
			insert := "INSERT INTO " + q + " VALUES(-9223372036854775808,X'00FF',12345678901234567890.123456789012,0.5),(-16,X'FF00',-1,NULL),(-1,X'',NULL,1.5),(0,NULL,0,0),(1,X'1120',1,NULL),(16,X'00',2,-3),(9223372036854775807,NULL,NULL,4)"
			defer dataRun(t, peer, "DROP TABLE IF EXISTS "+other)
			defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
			dataRun(t, peer, create)
			dataRun(t, peer, insert)
			if scenario == "boundedRows" {
				dataRun(t, peer, "INSERT INTO "+q+"(id) SELECT seq+100 FROM seq_1_to_8193")
			}
			dataRun(t, owner, "SELECT LAST_INSERT_ID(9007199254740993)")
			baseline, err := owner.StructureLoad(ctx, target)
			if err != nil || baseline.NativeTargetID == "" {
				t.Fatal("ordinary native identity unavailable")
			}
			query := "SELECT CAST(id AS CHAR),HEX(b),CAST(d AS CHAR),f FROM " + q
			before := dataRun(t, peer, query+" WHERE id<100 OR id=9223372036854775807 ORDER BY id").Rows

			var store tableedit.PhysicalStore
			draftFor := func(kind string, count int) tableedit.PhysicalDraft {
				return tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{Kind: kind, Count: count}}
			}
			inspect := func(draft tableedit.PhysicalDraft, clause string) *tableedit.PhysicalPlan {
				t.Helper()
				review, err := store.Preview(ctx, owner, draft)
				if err != nil || review.Plan == nil {
					t.Fatalf("exact KEY plan unavailable: %v", err)
				}
				p := review.Plan
				if !slices.Equal(p.SQL, []string{mariaDBDDLPrefix + "ALTER TABLE " + q + clause + ";"}) ||
					len(p.Objects) != 1 || !slices.Contains(p.Risks, mariaDBKeyPlacementScope) ||
					len(p.Consequences) != 1 || p.Consequences[0].Kind != "partitionLayout" {
					t.Fatal("KEY review lost its exact scope or native placement disclosure")
				}
				return p
			}
			invocation := tableedit.Apply{PlanID: tableedit.Token(), Digest: tableedit.Fingerprint(target), ExecutionID: tableedit.Token()}
			if _, err := store.Apply(ctx, owner, invocation); !errors.Is(err, tableedit.ErrStale) {
				t.Fatal("an unreviewed target could Apply")
			}
			startClause := " ALGORITHM=COPY, LOCK=EXCLUSIVE PARTITION BY KEY (`id`) PARTITIONS 3"
			initial := draftFor(tableedit.MariaDBKeyCreateOperation, 3)
			for _, draft := range []tableedit.PhysicalDraft{
				draftFor(tableedit.MariaDBKeyResizeOperation, 3), draftFor(tableedit.MariaDBKeyCreateOperation, 1), draftFor(tableedit.MariaDBKeyCreateOperation, 9),
			} {
				if _, err := store.Preview(ctx, owner, draft); err == nil {
					t.Fatal("invalid or wrong KEY scope produced a plan")
				}
			}
			p := inspect(initial, startClause)
			source := p.Objects[0]
			if source.Identity != tableedit.Fingerprint(baseline.NativeTargetID) || len(source.Partitions) != 0 {
				t.Fatal("KEY CREATE did not bind the original ordinary lineage")
			}
			assertExcluded := func() error {
				res, err := peer.work.client.Execute("SET STATEMENT lock_wait_timeout=1 FOR UPDATE " + q + " SET b=X'AB' WHERE id=0")
				if res != nil {
					res.Close()
				}
				var native *wire.MyError
				if !errors.As(err, &native) || native.Code != 1205 {
					return errors.New("a competing writer escaped the original WRITE lock")
				}
				return nil
			}
			apply := func(p *tableedit.PhysicalPlan, lose bool, exclude bool) *tableedit.PhysicalOutcome {
				t.Helper()
				sends := 0
				owner.structureExecuteOverride = func(run func() error) error {
					if exclude {
						if err := assertExcluded(); err != nil {
							t.Error(err)
							return err
						}
					}
					sends++
					if err := run(); err != nil {
						return err
					}
					if exclude {
						if err := assertExcluded(); err != nil {
							t.Error(err)
							return err
						}
					}
					if lose {
						return io.ErrUnexpectedEOF
					}
					return nil
				}
				invocation := tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()}
				r, err := store.Apply(ctx, owner, invocation)
				owner.structureExecuteOverride = nil
				if err != nil || r.Outcome == nil || r.Outcome.ExecutionID != invocation.ExecutionID ||
					r.Outcome.PlanID != p.ID || len(r.Outcome.Steps) != 1 || !reflect.DeepEqual(store.Status().Outcome, r.Outcome) {
					t.Fatal("original KEY receipt unavailable")
				}
				if _, err := store.Apply(ctx, owner, invocation); !errors.Is(err, tableedit.ErrStale) {
					t.Fatal("the consumed KEY plan was replayable")
				}
				if scenario == "replacedSource" || scenario == "boundedRows" {
					if sends != 0 || r.Outcome.State != "failed" || r.Outcome.Steps[0].State != "notStarted" || len(r.Outcome.Observed) != 0 {
						t.Fatal("unsafe source reached the native ALTER")
					}
				} else if sends != 1 {
					t.Fatal("KEY did not dispatch its exact statement once")
				}
				return r.Outcome
			}
			if scenario == "replacedSource" {
				dataRun(t, peer, "RENAME TABLE "+q+" TO "+other)
				dataRun(t, peer, create)
				dataRun(t, peer, insert)
			}
			applied := apply(p, false, scenario == "knownChanges")
			if scenario == "boundedRows" {
				return
			}
			if scenario == "replacedSource" {
				dataRun(t, peer, "ALTER TABLE "+q+startClause)
				r, err := store.Reconcile(ctx, owner)
				if err != nil || r.Outcome == nil || r.Outcome.Reconciled || len(r.Outcome.Observed) != 0 || r.Outcome.RefreshError == "" {
					t.Fatal("separate KEY conversion inherited the original live dictionary")
				}
				return
			}
			checkNativePlacement := func(count int) {
				t.Helper()
				if !reflect.DeepEqual(before, dataRun(t, peer, query+" ORDER BY id").Rows) {
					t.Fatal("exact aggregate KEY values changed")
				}
				for _, old := range before {
					explained := dataRun(t, peer, "EXPLAIN PARTITIONS SELECT id FROM "+q+" WHERE id="+*old[0])
					column := -1
					for i, c := range explained.Columns {
						if c.Name == "partitions" {
							column = i
							break
						}
					}
					if column < 0 || len(explained.Rows) != 1 || explained.Rows[0][column] == nil {
						t.Fatal("server-defined KEY pruning unavailable")
					}
					var names []string
					for i := range count {
						names = append(names, "p"+strconv.Itoa(i))
					}
					partition := *explained.Rows[0][column]
					if !slices.Contains(names, partition) ||
						!reflect.DeepEqual(dataRun(t, peer, query+" PARTITION ("+QuoteIdentifier(partition)+") WHERE id="+*old[0]).Rows, [][]*string{old}) {
						t.Fatal("the exact retained row did not match native KEY pruning")
					}
				}
			}
			verify := func(o *tableedit.PhysicalOutcome, source tableedit.PhysicalObject, count int) {
				t.Helper()
				if o.State != "applied" || o.Steps[0].Message != "" || !o.Reconciled || len(o.Observed) != 1 ||
					o.Observed[0].Identity == source.Identity || o.Observed[0].PartitionMethod != "key" ||
					len(o.Observed[0].Partitions) != count {
					t.Fatalf("verified native KEY receipt unavailable: %+v", o.Steps)
				}
				checkNativePlacement(count)
				r, err := store.Reconcile(ctx, peer)
				if err != nil || !reflect.DeepEqual(o, r.Outcome) {
					t.Fatal("a second observation changed the locked receipt")
				}
			}
			verify(applied, source, 3)
			for _, draft := range []tableedit.PhysicalDraft{initial, draftFor(tableedit.MariaDBKeyResizeOperation, 3), draftFor(tableedit.MariaDBHashResizeOperation, 4)} {
				if _, err := store.Preview(ctx, owner, draft); err == nil {
					t.Fatal("existing KEY admitted create, unchanged count or HASH resize")
				}
			}
			p = inspect(draftFor(tableedit.MariaDBKeyResizeOperation, 4), " ADD PARTITION PARTITIONS 1")
			applied = apply(p, scenario == "lostResize", scenario == "knownChanges")
			if scenario == "lostResize" {
				if applied.State != "outcomeUnknown" || applied.Steps[0].State != "unknown" ||
					applied.Reconciled || len(applied.Observed) != 0 || !owner.closed.Load() {
					t.Fatal("lost KEY acknowledgement was promoted or the broken owner stayed open")
				}
				r, err := store.Reconcile(ctx, peer)
				if err != nil || r.Outcome == nil || !r.Outcome.Reconciled || r.Outcome.State != "outcomeUnknown" ||
					r.Outcome.ExecutionID != applied.ExecutionID || !reflect.DeepEqual(r.Outcome.Steps, applied.Steps) ||
					len(r.Outcome.Observed) != 1 || len(r.Outcome.Observed[0].Partitions) != 4 {
					t.Fatal("explicit KEY catalog read changed the retained acknowledgement")
				}
				checkNativePlacement(4)
				return
			}
			verify(applied, p.Objects[0], 4)
			p = inspect(draftFor(tableedit.MariaDBKeyResizeOperation, 2), " COALESCE PARTITION 2")
			verify(apply(p, false, true), p.Objects[0], 2)
			dataRun(t, peer, "CREATE TABLE "+other+"(id BIGINT PRIMARY KEY) ENGINE=InnoDB PARTITION BY LINEAR KEY (id) PARTITIONS 2")
			alternate := draftFor(tableedit.MariaDBKeyResizeOperation, 3)
			alternate.Target = retired
			if _, err := owner.PhysicalPrepare(ctx, alternate); err == nil {
				t.Fatal("LINEAR KEY was mistaken for the reviewed default KEY layout")
			}
		})
	}
}
