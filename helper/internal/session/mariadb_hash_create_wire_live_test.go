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

func TestMariaDBInitialHashCreateFramedManagerLive(t *testing.T) {
	settings := mariaDBManagerSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("native metadata admin fixture not enabled")
	}
	ctx := context.Background()
	setup, err := mariadb.Open(ctx, settings)
	if err != nil {
		t.Fatal("native initial HASH fixture unavailable")
	}
	defer setup.Close()
	target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("hash_create_wire_%d", time.Now().UnixNano())}
	q := mariadb.QuoteIdentifier(target.Schema) + "." + mariadb.QuoteIdentifier(target.Table)
	execute := func(sql string) protocol.Response {
		t.Helper()
		r := setup.Execute(ctx, protocol.Command{SQL: sql})
		if r.Type != "query.result" {
			t.Fatal("fixture SQL did not complete")
		}
		return r
	}
	defer setup.Execute(ctx, protocol.Command{SQL: "DROP TABLE IF EXISTS " + q})
	create := func() {
		execute("CREATE TABLE " + q + " (id BIGINT PRIMARY KEY, b VARBINARY(8), KEY kept(b)) ENGINE=InnoDB")
		execute("INSERT INTO " + q + " VALUES(-9223372036854775808,X'00FF'),(-9,X''),(0,NULL),(42,X'AA'),(9223372036854775807,NULL)")
	}
	create()
	rowSQL := "SELECT id,HEX(b) FROM " + q + " ORDER BY id"
	rows := execute(rowSQL).Rows
	native := func() tableedit.Baseline {
		t.Helper()
		b, err := setup.(tableedit.Adapter).StructureLoad(ctx, target)
		if err != nil || b.NativeTargetID == "" {
			t.Fatal("ordinary native dictionary identity unavailable")
		}
		return b
	}
	old := native()

	manager := New(mariadb.Open)
	defer manager.Close()
	settings.Policy = &protocol.ExecutionPolicy{Environment: "production"}
	framed := func(command protocol.Command) {
		t.Helper()
		raw, err := json.Marshal(command)
		if err != nil {
			t.Fatal("frame did not encode")
		}
		decoded, err := protocol.ParseCommand(raw)
		if err != nil {
			t.Fatal("a valid initial HASH frame was refused")
		}
		submit(t, manager, decoded)
	}
	connect := func(purpose string) string {
		t.Helper()
		copy := settings
		copy.SessionPurpose = purpose
		framed(protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &copy})
		r := receive(t, manager)
		if r.Type != "connect.result" || slices.Contains(r.Capabilities, protocol.StructureMariaDBHashCreateCapability) != (purpose == "structure") {
			t.Fatal("initial HASH capability escaped or missed its dedicated owner")
		}
		return r.SessionID
	}
	run := func(owner string, command protocol.Command) protocol.Response {
		t.Helper()
		command.SessionID, command.RequestID, command.QueryID = owner, tableedit.Token(), tableedit.Token()
		framed(command)
		return mariaDBManagerTerminalWithin(t, manager, 15*time.Second)
	}
	physical := func(kind string, request tableedit.PhysicalRequest) protocol.Command {
		return protocol.Command{Type: "structure.physical." + kind, Structure: &tableedit.Request{Physical: &request}}
	}
	reply := func(r protocol.Response) *tableedit.PhysicalReply {
		t.Helper()
		if r.Structure == nil || r.Structure.Physical == nil {
			t.Fatalf("physical result unavailable (%s, %s)", r.Type, r.Category)
		}
		return r.Structure.Physical
	}

	owner, other, ordinary := connect("structure"), connect("structure"), connect("")
	opt := true
	kind := tableedit.MariaDBHashCreateOperation
	draft := tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{Kind: kind, Count: 3}}
	preview := physical("preview", tableedit.PhysicalRequest{Draft: &draft})
	if run(owner, preview).Type != "error" || run(ordinary, physical("inspect", tableedit.PhysicalRequest{Target: &target, MariaDBHashCreate: &opt})).Type != "error" {
		t.Fatal("an uninspected or ordinary owner acquired CREATE authority")
	}
	rangeOnly := reply(run(owner, physical("inspect", tableedit.PhysicalRequest{Target: &target, MariaDBFiniteRangeCreate: &opt}))).Inspection
	if rangeOnly == nil || len(rangeOnly.Objects) != 1 || rangeOnly.Objects[0].MariaDBHashCreateColumn != "" ||
		slices.Contains(rangeOnly.Operations, kind) || run(owner, preview).Type != "error" {
		t.Fatal("RANGE witness was admitted as initial HASH evidence")
	}
	inspect := func() tableedit.PhysicalObject {
		t.Helper()
		p := reply(run(owner, physical("inspect", tableedit.PhysicalRequest{
			Target: &target, MariaDBHashCreate: &opt, MariaDBFiniteRangeCreate: &opt, MariaDBHashResize: &opt,
		}))).Inspection
		if p == nil || len(p.Objects) != 1 ||
			!slices.Equal(p.Operations, []string{"onlineIndex", tableedit.MariaDBFiniteRangeCreateOperation, kind}) ||
			p.Objects[0].MariaDBHashCreateColumn != "id" || p.Objects[0].MariaDBFiniteRangeColumn != "id" ||
			len(p.Objects[0].Partitions) != 0 {
			t.Fatal("the two independent ordinary scopes were not intact")
		}
		return p.Objects[0]
	}
	source := inspect()
	if source.Identity != tableedit.Fingerprint(old.NativeTargetID) || source.Fingerprint != old.Fingerprint || run(other, preview).Type != "error" {
		t.Fatal("the exact original dictionary witness was missing or transferable")
	}
	execute("DROP TABLE " + q)
	create()
	if run(owner, preview).Type != "error" {
		t.Fatal("an equivalent replacement inherited the old ordinary identity")
	}
	source = inspect()
	p := reply(run(owner, preview)).Plan
	ddl := "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE " + q + " ALGORITHM=COPY, LOCK=EXCLUSIVE PARTITION BY HASH (`id`) PARTITIONS 3;"
	if p == nil || !slices.Equal(p.SQL, []string{ddl}) || !p.Destructive || len(p.Objects) != 1 ||
		p.Objects[0].Identity != source.Identity || p.Objects[0].Fingerprint != source.Fingerprint ||
		p.Objects[0].MariaDBHashCreateColumn != "id" || p.Objects[0].MariaDBFiniteRangeColumn != "" || p.Objects[0].Identity == tableedit.Fingerprint(old.NativeTargetID) {
		t.Fatal("review lost its exact current dictionary or scoped SQL")
	}
	invocation := tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()}
	apply := physical("apply", tableedit.PhysicalRequest{Apply: &invocation})
	if r := run(owner, apply); r.Type != "error" || r.Category != "policy" {
		t.Fatal("copy proceeded without exact authorization")
	}
	assessment := run(owner, protocol.Command{Type: "operation.assess", Operations: []protocol.OperationRequest{{Type: apply.Type, Structure: &invocation}}})
	if assessment.Assessment == nil || assessment.Assessment.Decision != "confirm" || assessment.Assessment.Authorization == "" {
		t.Fatal("copy did not require exact confirmation")
	}
	apply.Authorization = assessment.Assessment.Authorization
	outcome := reply(run(owner, apply)).Outcome
	if outcome == nil || outcome.ExecutionID != invocation.ExecutionID || outcome.PlanID != p.ID || outcome.State != "applied" ||
		!outcome.Reconciled || len(outcome.Observed) != 1 || outcome.Observed[0].Identity == source.Identity ||
		outcome.Observed[0].PartitionMethod != "hash" || len(outcome.Observed[0].Partitions) != 3 ||
		outcome.Observed[0].MariaDBHashCreateColumn != "" || !reflect.DeepEqual(outcome.Consequences, p.Consequences) {
		t.Fatal("exact original owner did not retain acknowledged HASH layout")
	}
	if run(owner, apply).Type != "error" || !reflect.DeepEqual(rows, execute(rowSQL).Rows) {
		t.Fatal("the consumed authorization was replayable or rows drifted")
	}
	for _, action := range []string{"status", "reconcile"} {
		if observed := reply(run(owner, physical(action, tableedit.PhysicalRequest{}))).Outcome; !reflect.DeepEqual(observed, outcome) {
			t.Fatal("status or reconcile rewrote the original locked result")
		}
	}
	if read := reply(run(other, physical("status", tableedit.PhysicalRequest{}))).Outcome; read != nil {
		t.Fatal("another owner acquired the retained execution")
	}
}
