package mariadb

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestMariaDBPhysicalRangeTailSplitReviewedLive(t *testing.T) {
	ctx := context.Background()
	owner, peer := schemaNativeAdmin(t), schemaNativeAdmin(t)
	target := tableedit.Target{Schema: dataIntegrationSettings(t).Database, Table: "range_split_" + strconv.FormatInt(time.Now().UnixNano(), 10)}
	q := QuoteIdentifier(target.Schema) + "." + QuoteIdentifier(target.Table)
	dataRun(t, peer, "CREATE TABLE "+q+" (id BIGINT PRIMARY KEY, amount DECIMAL(65,38), payload VARBINARY(10), KEY kept(amount)) ENGINE=InnoDB PARTITION BY RANGE(id) (PARTITION earlier VALUES LESS THAN(0), PARTITION source_tail VALUES LESS THAN(40))")
	defer dataRun(t, peer, "DROP TABLE IF EXISTS "+q)
	dataRun(t, peer, "INSERT INTO "+q+" VALUES (-9223372036854775808,0.12345678901234567890123456789012345678,X'0000FF'),(0,NULL,''),(19,-0.12345678901234567890123456789012345678,NULL),(20,2,X'00'),(39,NULL,X'FF')")
	legacy, err := owner.PhysicalInspectMariaDBRangeTailDrop(ctx, target, true)
	if err != nil || !reflect.DeepEqual(legacy.Operations, []string{tableedit.MariaDBRangeTailOperation, tableedit.MariaDBRangeTailDropOperation}) {
		t.Fatalf("legacy inspection disclosed the new split kind: %v", err)
	}
	available, err := owner.PhysicalInspectMariaDBRangeTailSplit(ctx, target, false, false)
	if err != nil || !reflect.DeepEqual(available.Operations, []string{tableedit.MariaDBRangeTailSplitOperation}) {
		t.Fatalf("opted-in inspection did not disclose the exact split kind: %v", err)
	}
	combined, err := owner.PhysicalInspectMariaDB(ctx, target, tableedit.MariaDBPhysicalInspectionOptions{
		AppendTail: true, DropTail: true, SplitTail: true, StorageConversion: true,
	})
	if err != nil || !reflect.DeepEqual(combined.Operations, []string{tableedit.MariaDBRangeTailOperation, tableedit.MariaDBRangeTailDropOperation, tableedit.MariaDBRangeTailSplitOperation}) {
		t.Fatalf("combined inspection crossed the storage fence or omitted a reviewed partition action: %v", err)
	}
	readIDs := func() map[string]mariaDBPartitionIdentity {
		t.Helper()
		baseline, err := owner.StructureLoad(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		layout, ok := mariaDBPhysicalRangeLayout(baseline)
		if !ok {
			t.Fatal("native finite partition layout unavailable")
		}
		ids, err := owner.rangeTailInspection(ctx, baseline, layout)
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	bound := func(name, upper string) tableedit.PhysicalPartitionDefinition {
		return tableedit.PhysicalPartitionDefinition{Name: name, Bound: tableedit.PhysicalBound{Kind: "range", To: []tableedit.PhysicalValue{{Kind: "integer", Value: &upper}}}}
	}
	valid := tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{
		Kind: tableedit.MariaDBRangeTailSplitOperation, Partitions: []string{"source_tail"},
		Definitions: []tableedit.PhysicalPartitionDefinition{bound("new_left", "20"), bound("new_right", "40")},
	}}
	var store tableedit.PhysicalStore
	for _, edit := range []func(*tableedit.PhysicalIntent){
		func(i *tableedit.PhysicalIntent) { i.Partitions = []string{"earlier"} },
		func(i *tableedit.PhysicalIntent) { i.Definitions[0] = bound("new_left", "0") },
		func(i *tableedit.PhysicalIntent) { i.Definitions[1] = bound("new_right", "50") },
		func(i *tableedit.PhysicalIntent) { i.Definitions[0] = bound("Earlier", "20") },
		func(i *tableedit.PhysicalIntent) { i.Algorithm = "COPY" },
	} {
		invalid := valid
		invalid.Intent.Definitions = append([]tableedit.PhysicalPartitionDefinition(nil), valid.Intent.Definitions...)
		edit(&invalid.Intent)
		if p, err := store.Preview(ctx, owner, invalid); err == nil || p.Plan != nil {
			t.Fatal("an unreviewed RANGE split obtained native authority")
		}
	}
	reviewed, err := store.Preview(ctx, owner, valid)
	expected := mariaDBDDLPrefix + "ALTER TABLE " + q + " REORGANIZE PARTITION `source_tail` INTO (PARTITION `new_left` VALUES LESS THAN (20), PARTITION `new_right` VALUES LESS THAN (40));"
	if err != nil || reviewed.Plan == nil || !reviewed.Plan.Destructive || len(reviewed.Plan.SQL) != 1 || reviewed.Plan.SQL[0] != expected ||
		len(reviewed.Plan.Consequences) != 1 || reviewed.Plan.Consequences[0].Object != "source_tail" {
		t.Fatalf("exact native RANGE split preview unavailable: %v", err)
	}
	before := readIDs()
	projection := "SELECT CAST(id AS CHAR),CAST(amount AS CHAR),HEX(payload) FROM " + q
	rows := dataRun(t, owner, projection+" ORDER BY id").Rows
	owner.structureExecuteOverride = func(execute func() error) error {
		if err := execute(); err != nil {
			return err
		}
		other := peer.Execute(ctx, protocol.Command{Type: "execute", SQL: "SET STATEMENT lock_wait_timeout=1 FOR INSERT INTO " + q + " VALUES (24,0,NULL)"})
		if other.Type != "error" || !other.Connected || other.SQLState != "HY000" {
			return fmt.Errorf("competing owner escaped native write locking: %s %s", other.Type, other.SQLState)
		}
		return nil
	}
	apply := tableedit.Apply{PlanID: reviewed.Plan.ID, Digest: reviewed.Plan.Digest, ExecutionID: tableedit.Token()}
	out, err := store.Apply(ctx, owner, apply)
	owner.structureExecuteOverride = nil
	if err != nil || out.Outcome == nil || out.Outcome.State != "applied" || out.Outcome.Steps[0].Message != "" ||
		!out.Outcome.Reconciled || len(out.Outcome.Observed) != 1 || len(out.Outcome.Observed[0].Partitions) != 3 {
		t.Fatalf("locked RANGE split could not be verified: %v, %+v", err, out.Outcome)
	}
	left := dataRun(t, owner, projection+" PARTITION (new_left) ORDER BY id").Rows
	right := dataRun(t, owner, projection+" PARTITION (new_right) ORDER BY id").Rows
	after := readIDs()
	if !reflect.DeepEqual(left, rows[1:3]) || !reflect.DeepEqual(right, rows[3:]) ||
		!reflect.DeepEqual(dataRun(t, owner, projection+" ORDER BY id").Rows, rows) ||
		after["earlier"] != before["earlier"] || after["source_tail"].TableID != 0 ||
		after["new_left"].TableID == 0 || after["new_right"].TableID == 0 || after["new_left"] == after["new_right"] {
		t.Fatal("partition split changed exact data or retained dictionary identities")
	}
	if retained := store.Status().Outcome; retained == nil || retained.ExecutionID != apply.ExecutionID || !reflect.DeepEqual(retained.Observed, out.Outcome.Observed) {
		t.Fatal("original RANGE split receipt was lost")
	}
	if _, err := store.Apply(ctx, owner, apply); err == nil {
		t.Fatal("acknowledged split replayed")
	}
}
