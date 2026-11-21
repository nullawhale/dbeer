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

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/mariadb"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

type mariaDBHashWireOwner struct {
	*mariadb.Session
	loseAcknowledgement bool
}

func (o *mariaDBHashWireOwner) PhysicalExecute(ctx context.Context, plan tableedit.PhysicalPlan, progress func(int, string)) []tableedit.Execution {
	if !o.loseAcknowledgement {
		return o.Session.PhysicalExecute(ctx, plan, progress)
	}
	executions := o.Session.PhysicalExecute(ctx, plan, nil)
	if len(executions) == 1 && executions[0].State == "applied" && executions[0].PhysicalObservation != nil {
		return []tableedit.Execution{{State: "unknown", Message: "Fixture withheld the terminal acknowledgement."}}
	}
	return executions
}

func TestMariaDBHashResizeFramedManagerLive(t *testing.T) {
	settings := mariaDBManagerSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("native metadata admin fixture not enabled")
	}
	ctx := context.Background()
	setup, err := mariadb.Open(ctx, settings)
	if err != nil {
		t.Fatal("native HASH fixture unavailable")
	}
	defer setup.Close()
	target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("hash_resize_wire_%d", time.Now().UnixNano())}
	q := mariadb.QuoteIdentifier(target.Schema) + "." + mariadb.QuoteIdentifier(target.Table)
	execute := func(sql string) protocol.Response {
		t.Helper()
		r := setup.Execute(ctx, protocol.Command{SQL: sql})
		if r.Type != "query.result" {
			t.Fatal("fixture SQL did not complete")
		}
		return r
	}
	create := func() {
		execute("CREATE TABLE " + q + " (id BIGINT PRIMARY KEY, data VARBINARY(8), KEY keep_data(data)) ENGINE=InnoDB PARTITION BY HASH(id) PARTITIONS 2")
		execute("INSERT INTO " + q + " VALUES(-9223372036854775808,X'00FF'),(-7,X''),(0,NULL),(9,X'AA'),(9223372036854775807,NULL)")
	}
	defer setup.Execute(ctx, protocol.Command{SQL: "DROP TABLE IF EXISTS " + q})
	create()
	rowSQL := "SELECT id,HEX(data) FROM " + q + " ORDER BY id"
	rows := execute(rowSQL).Rows

	loseNextAcknowledgement := false
	manager := New(func(ctx context.Context, settings protocol.Connection) (adapter.Session, error) {
		s, err := mariadb.Open(ctx, settings)
		if err != nil {
			return nil, err
		}
		return &mariaDBHashWireOwner{s.(*mariadb.Session), loseNextAcknowledgement}, nil
	})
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
	connect := func(lose bool) string {
		t.Helper()
		loseNextAcknowledgement = lose
		framed(protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &settings})
		r := receive(t, manager)
		if r.Type != "connect.result" || !slices.Contains(r.Capabilities, protocol.StructureMariaDBHashResizeCapability) {
			t.Fatal("missing dedicated HASH resize owner capability")
		}
		return r.SessionID
	}
	run := func(owner string, command protocol.Command) protocol.Response {
		t.Helper()
		command.SessionID, command.RequestID, command.QueryID = owner, tableedit.Token(), tableedit.Token()
		framed(command)
		if command.Type == "structure.physical.apply" && command.Authorization != "" {
			return mariaDBManagerTerminalWithin(t, manager, 10*time.Second)
		}
		return mariaDBManagerTerminal(t, manager)
	}
	physical := func(kind string, request tableedit.PhysicalRequest) protocol.Command {
		return protocol.Command{Type: "structure.physical." + kind, Structure: &tableedit.Request{Physical: &request}}
	}
	payload := func(r protocol.Response) *tableedit.PhysicalReply {
		t.Helper()
		if r.Structure == nil || r.Structure.Physical == nil {
			t.Fatalf("physical response unavailable (%s, %s)", r.Type, r.Category)
		}
		return r.Structure.Physical
	}
	owner, other := connect(false), connect(true)
	ordinarySettings := settings
	ordinarySettings.SessionPurpose = ""
	framed(protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &ordinarySettings})
	ordinary := receive(t, manager)
	if ordinary.Type != "connect.result" || slices.Contains(ordinary.Capabilities, protocol.StructureMariaDBHashResizeCapability) {
		t.Fatal("HASH resize capability escaped the dedicated structure owner")
	}
	opt := true
	if run(ordinary.SessionID, physical("inspect", tableedit.PhysicalRequest{Target: &target, MariaDBHashResize: &opt})).Type != "error" {
		t.Fatal("ordinary SQL owner acquired scoped HASH catalog evidence")
	}
	kind := tableedit.MariaDBHashResizeOperation
	preview := func(intent tableedit.PhysicalIntent) protocol.Command {
		draft := tableedit.PhysicalDraft{Version: 1, Target: target, Intent: intent}
		return physical("preview", tableedit.PhysicalRequest{Draft: &draft})
	}
	grow := preview(tableedit.PhysicalIntent{Kind: kind, Count: 4})
	for _, inspect := range []tableedit.PhysicalRequest{
		{Target: &target}, {Target: &target, MariaDBRangeInteriorDrop: &opt}, {Target: &target, MariaDBRangeTruncate: &opt},
	} {
		if run(owner, physical("inspect", inspect)).Type != "error" || run(owner, grow).Type != "error" {
			t.Fatal("unscoped or RANGE inspection conferred HASH resize authority")
		}
	}
	inspect := func(owner string) tableedit.PhysicalObject {
		t.Helper()
		p := payload(run(owner, physical("inspect", tableedit.PhysicalRequest{
			Target: &target, MariaDBHashResize: &opt, MariaDBRangeInteriorDrop: &opt, MariaDBList: &opt,
		}))).Inspection
		if p == nil || len(p.Objects) != 1 || !slices.Equal(p.Operations, []string{kind}) {
			t.Fatal("the exact HASH source could not be inspected")
		}
		return p.Objects[0]
	}
	source := inspect(owner)
	if !tableedit.IsDigest(source.Identity) || len(source.Partitions) != 2 || source.PartitionMethod != "hash" ||
		run(other, grow).Type != "error" ||
		run(owner, preview(tableedit.PhysicalIntent{Kind: kind, Count: 2})).Type != "error" ||
		run(owner, preview(tableedit.PhysicalIntent{Kind: "addHashPartitions", Count: 2, Algorithm: "INPLACE", Lock: "EXCLUSIVE"})).Type != "error" {
		t.Fatal("an unchanged count, generic HASH operation or different owner got scoped authority")
	}
	execute("DROP TABLE " + q)
	create()
	if r := run(owner, grow); r.Type != "error" {
		t.Fatal("equivalent replacement inherited the inspected lineage")
	}
	source = inspect(owner)
	planFor := func(owner string, request protocol.Command, source tableedit.PhysicalObject, clause string) *tableedit.PhysicalPlan {
		t.Helper()
		p := payload(run(owner, request)).Plan
		if p == nil || !p.Destructive || !reflect.DeepEqual(p.Objects, []tableedit.PhysicalObject{source}) ||
			!slices.Equal(p.SQL, []string{"SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE " + q + clause + ";"}) ||
			len(p.Consequences) != 1 || p.Consequences[0].Kind != "partitionLayout" || p.Consequences[0].Object != target.Table {
			t.Fatal("review lost its native source, exact clause or redistribution consequence")
		}
		return p
	}
	apply := func(owner string, p *tableedit.PhysicalPlan) *tableedit.PhysicalOutcome {
		t.Helper()
		invocation := tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()}
		request := physical("apply", tableedit.PhysicalRequest{Apply: &invocation})
		if r := run(owner, request); r.Type != "error" || r.Category != "policy" {
			t.Fatal("HASH resize proceeded without exact authorization")
		}
		assessed := run(owner, protocol.Command{Type: "operation.assess", Operations: []protocol.OperationRequest{{Type: request.Type, Structure: &invocation}}})
		if assessed.Assessment == nil || assessed.Assessment.Decision != "confirm" || assessed.Assessment.Authorization == "" {
			t.Fatal("HASH resize did not require exact confirmation")
		}
		request.Authorization = assessed.Assessment.Authorization
		o := payload(run(owner, request)).Outcome
		if o == nil || o.ExecutionID != invocation.ExecutionID || o.PlanID != p.ID || !reflect.DeepEqual(o.Consequences, p.Consequences) {
			t.Fatal("original execution identity or consequence was lost")
		}
		if r := run(owner, request); r.Type != "error" || r.Category != "policy" {
			t.Fatal("consumed HASH resize authorization was replayed")
		}
		return o
	}
	retained := func(owner, action string) *tableedit.PhysicalOutcome {
		return payload(run(owner, physical(action, tableedit.PhysicalRequest{}))).Outcome
	}
	applied := apply(owner, planFor(owner, grow, source, " ADD PARTITION PARTITIONS 2"))
	if applied.State != "applied" || !applied.Reconciled || len(applied.Observed) != 1 ||
		applied.Observed[0].Identity == source.Identity || len(applied.Observed[0].Partitions) != 4 ||
		!reflect.DeepEqual(applied.Observed[0].Columns, source.Columns) || !reflect.DeepEqual(applied.Observed[0].Indexes, source.Indexes) ||
		!reflect.DeepEqual(retained(owner, "status"), applied) || !reflect.DeepEqual(retained(owner, "reconcile"), applied) ||
		retained(other, "status") != nil || !reflect.DeepEqual(rows, execute(rowSQL).Rows) {
		t.Fatal("known HASH resize failed to retain its verified layout, exact rows or original owner receipt")
	}
	source = inspect(other)
	shrink := preview(tableedit.PhysicalIntent{Kind: kind, Count: 3})
	unknown := apply(other, planFor(other, shrink, source, " COALESCE PARTITION 1"))
	if unknown.State != "outcomeUnknown" || unknown.Reconciled || len(unknown.Observed) != 0 ||
		!reflect.DeepEqual(retained(other, "status"), unknown) || run(other, shrink).Type != "error" {
		t.Fatal("an unacknowledged resize was observed or replayed automatically")
	}
	reconciled := retained(other, "reconcile")
	if reconciled == nil || reconciled.State != "outcomeUnknown" || !reconciled.Reconciled ||
		reconciled.ExecutionID != unknown.ExecutionID || reconciled.PlanID != unknown.PlanID ||
		!reflect.DeepEqual(reconciled.Steps, unknown.Steps) || !reflect.DeepEqual(reconciled.Consequences, unknown.Consequences) ||
		len(reconciled.Observed) != 1 || reconciled.Observed[0].Identity == source.Identity ||
		len(reconciled.Observed[0].Partitions) != 3 || !reflect.DeepEqual(reconciled, retained(other, "status")) ||
		!reflect.DeepEqual(applied, retained(owner, "status")) || !reflect.DeepEqual(rows, execute(rowSQL).Rows) {
		t.Fatal("explicit catalog read changed the original acknowledgement or exact rows")
	}
}
