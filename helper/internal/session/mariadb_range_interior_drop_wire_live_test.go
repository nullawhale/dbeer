package session

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"dbeer/helper/internal/mariadb"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestMariaDBRangeInteriorDropFramedManagerLive(t *testing.T) {
	settings := mariaDBManagerSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("native metadata admin fixture not enabled")
	}
	ctx := context.Background()
	setup, err := mariadb.Open(ctx, settings)
	if err != nil {
		t.Fatal("native RANGE fixture unavailable")
	}
	defer setup.Close()
	target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("range_interior_wire_%d", time.Now().UnixNano())}
	q := mariadb.QuoteIdentifier(target.Schema) + "." + mariadb.QuoteIdentifier(target.Table)
	create := "CREATE TABLE " + q + " (id INT PRIMARY KEY, data VARBINARY(8), KEY keep_data(data)) ENGINE=InnoDB " +
		"PARTITION BY RANGE(id) (PARTITION p_low VALUES LESS THAN (0), PARTITION p_mid VALUES LESS THAN (10), " +
		"PARTITION p_next VALUES LESS THAN (20), PARTITION p_high VALUES LESS THAN (40))"
	insert := "INSERT INTO " + q + " VALUES(-1,X'00FF'),(0,X''),(9,NULL),(10,X''),(19,X'AA'),(20,NULL)"
	execute := func(sql string) protocol.Response {
		t.Helper()
		r := setup.Execute(ctx, protocol.Command{SQL: sql})
		if r.Type != "query.result" {
			t.Fatal("fixture SQL did not complete")
		}
		return r
	}
	defer setup.Execute(ctx, protocol.Command{SQL: "DROP TABLE IF EXISTS " + q})
	execute(create)
	execute(insert)

	manager := New(mariadb.Open)
	defer manager.Close()
	settings.SessionPurpose = "structure"
	settings.Policy = &protocol.ExecutionPolicy{Environment: "production"}
	framed := func(command protocol.Command) {
		t.Helper()
		raw, err := json.Marshal(command)
		if err != nil {
			t.Fatal("frame did not encode")
		}
		decoded, err := protocol.ParseCommand(raw)
		if err != nil {
			t.Fatalf("valid frame failed native decoding: %v", err)
		}
		submit(t, manager, decoded)
	}
	connect := func() string {
		t.Helper()
		framed(protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &settings})
		r := receive(t, manager)
		if r.Type != "connect.result" || !slices.Contains(r.Capabilities, protocol.StructureMariaDBRangeInteriorDropCapability) {
			t.Fatal("missing dedicated interior partition DROP capability")
		}
		return r.SessionID
	}
	run := func(owner string, command protocol.Command) protocol.Response {
		t.Helper()
		command.SessionID, command.RequestID, command.QueryID = owner, tableedit.Token(), tableedit.Token()
		framed(command)
		return mariaDBManagerTerminal(t, manager)
	}
	physical := func(kind string, payload tableedit.PhysicalRequest) protocol.Command {
		return protocol.Command{Type: "structure.physical." + kind, Structure: &tableedit.Request{Physical: &payload}}
	}
	owner, other := connect(), connect()
	opt := true
	kind := tableedit.MariaDBRangeInteriorDropOperation
	requestFor := func(kind, selected string) protocol.Command {
		intent := tableedit.PhysicalIntent{Kind: kind, Partitions: []string{selected}}
		if kind == "dropPartition" {
			intent.Algorithm, intent.Lock = "INPLACE", "EXCLUSIVE"
		}
		draft := tableedit.PhysicalDraft{Version: 1, Target: target, Intent: intent}
		return physical("preview", tableedit.PhysicalRequest{Draft: &draft})
	}
	preview := requestFor(kind, "p_mid")
	truncated := run(owner, physical("inspect", tableedit.PhysicalRequest{Target: &target, MariaDBRangeTruncate: &opt}))
	if truncated.Structure == nil || truncated.Structure.Physical.Inspection == nil ||
		!slices.Equal(truncated.Structure.Physical.Inspection.Operations, []string{tableedit.MariaDBRangeTruncateOperation}) ||
		run(owner, preview).Type != "error" {
		t.Fatal("TRUNCATE inspection conferred DROP authority")
	}
	inspect := func() tableedit.PhysicalObject {
		t.Helper()
		r := run(owner, physical("inspect", tableedit.PhysicalRequest{Target: &target, MariaDBRangeInteriorDrop: &opt, MariaDBList: &opt}))
		if r.Structure == nil || r.Structure.Physical.Inspection == nil ||
			!slices.Equal(r.Structure.Physical.Inspection.Operations, []string{kind}) {
			t.Fatal("the scoped source could not be inspected")
		}
		return r.Structure.Physical.Inspection.Objects[0]
	}
	source := inspect()
	if !tableedit.IsDigest(source.Identity) || len(source.Partitions) != 4 || run(other, preview).Type != "error" {
		t.Fatal("the exact original layout was unavailable or transferred to another owner")
	}
	for _, command := range []protocol.Command{
		requestFor(kind, "p_low"), requestFor(kind, "p_high"), requestFor(kind, "P_MID"),
		requestFor(tableedit.MariaDBRangeTruncateOperation, "p_mid"), requestFor("dropPartition", "p_mid"),
	} {
		if r := run(owner, command); r.Type != "error" {
			t.Fatal("an unselected or generic path acquired partition authority")
		}
	}
	execute("DROP TABLE " + q)
	execute(create)
	execute(insert)
	if r := run(owner, preview); r.Type != "error" {
		t.Fatal("equivalent replacement inherited the inspected lineage")
	}
	source = inspect()
	reviewed := run(owner, preview)
	if reviewed.Structure == nil || reviewed.Structure.Physical.Plan == nil {
		t.Fatal("exact DROP review unavailable")
	}
	plan := reviewed.Structure.Physical.Plan
	if !plan.Destructive || len(plan.Objects) != 1 || !reflect.DeepEqual(plan.Objects[0], source) ||
		!slices.Equal(plan.SQL, []string{"SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE " + q + " DROP PARTITION " + mariadb.QuoteIdentifier("p_mid") + ";"}) ||
		len(plan.Consequences) != 1 || plan.Consequences[0].Kind != "dataLoss" || plan.Consequences[0].Object != "p_mid" {
		t.Fatal("review lost the inspected source, precise native statement or loss consequence")
	}
	invocation := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
	request := physical("apply", tableedit.PhysicalRequest{Apply: &invocation})
	if r := run(owner, request); r.Type != "error" || r.Category != "policy" {
		t.Fatal("DROP proceeded without exact authorization")
	}
	assessed := run(owner, protocol.Command{Type: "operation.assess", Operations: []protocol.OperationRequest{{Type: request.Type, Structure: &invocation}}})
	if assessed.Assessment == nil || assessed.Assessment.Decision != "confirm" || assessed.Assessment.Authorization == "" {
		t.Fatal("irrevocable DROP did not require exact confirmation")
	}
	request.Authorization = assessed.Assessment.Authorization
	terminal := run(owner, request)
	if terminal.Structure == nil || terminal.Structure.Physical.Outcome == nil {
		t.Fatal("acknowledgement unavailable")
	}
	outcome := terminal.Structure.Physical.Outcome
	if outcome.State != "applied" || outcome.ExecutionID != invocation.ExecutionID || outcome.PlanID != invocation.PlanID ||
		!outcome.Reconciled || len(outcome.Observed) != 1 || outcome.Observed[0].Identity == source.Identity ||
		outcome.Observed[0].Fingerprint == source.Fingerprint ||
		!reflect.DeepEqual(outcome.Observed[0].Partitions, slices.Delete(slices.Clone(source.Partitions), 1, 2)) ||
		!reflect.DeepEqual(outcome.Observed[0].Columns, source.Columns) || !reflect.DeepEqual(outcome.Observed[0].Indexes, source.Indexes) {
		t.Fatal("exact lock-held DROP result unavailable")
	}
	if r := run(owner, request); r.Type != "error" || r.Category != "policy" {
		t.Fatal("consumed DROP authority was replayed")
	}
	for _, kind := range []string{"status", "reconcile"} {
		r := run(owner, physical(kind, tableedit.PhysicalRequest{}))
		if r.Structure == nil || !reflect.DeepEqual(r.Structure.Physical.Outcome, outcome) {
			t.Fatal("original owner lost the exact terminal receipt")
		}
	}
	r := run(other, physical("status", tableedit.PhysicalRequest{}))
	if r.Structure == nil || r.Structure.Physical.Outcome != nil {
		t.Fatal("another owner received an interior DROP receipt")
	}
	rows := execute("SELECT id,HEX(data) FROM " + q + " ORDER BY id").Rows
	low, firstNext, lastNext, high, bytes, empty, medium := "-1", "10", "19", "20", "00FF", "", "AA"
	if !reflect.DeepEqual(rows, [][]*string{{&low, &bytes}, {&firstNext, &empty}, {&lastNext, &medium}, {&high, nil}}) {
		t.Fatal("native DROP did not remove only the reviewed rows")
	}
}
