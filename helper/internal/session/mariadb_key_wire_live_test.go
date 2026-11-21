package session

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/mariadb"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestMariaDBKeyCreateAndResizeFramedManagerLive(t *testing.T) {
	settings := mariaDBManagerSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("native metadata admin fixture not enabled")
	}
	ctx := context.Background()
	setup, err := mariadb.Open(ctx, settings)
	if err != nil {
		t.Fatal("native KEY fixture unavailable")
	}
	defer setup.Close()
	target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("key_wire_%d", time.Now().UnixNano())}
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
	execute("CREATE TABLE " + q + " (id BIGINT PRIMARY KEY, b VARBINARY(8), KEY keep_bytes(b)) ENGINE=InnoDB")
	execute("INSERT INTO " + q + " VALUES(-9223372036854775808,X'00FF'),(-9,X''),(0,NULL),(42,X'AA'),(9223372036854775807,NULL)")
	rowSQL := "SELECT id,HEX(b) FROM " + q + " ORDER BY id"
	before := execute(rowSQL).Rows
	baseline, err := setup.(tableedit.Adapter).StructureLoad(ctx, target)
	if err != nil || baseline.NativeTargetID == "" {
		t.Fatal("native ordinary identity unavailable")
	}

	manager := New(mariadb.Open)
	defer manager.Close()
	settings.Policy = &protocol.ExecutionPolicy{Environment: "production"}
	framed := func(c protocol.Command) {
		t.Helper()
		frame, err := json.Marshal(c)
		if err != nil {
			t.Fatal("KEY command did not encode")
		}
		decoded, err := protocol.ParseCommand(frame)
		if err != nil {
			t.Fatal("KEY command did not decode")
		}
		submit(t, manager, decoded)
	}
	connect := func(purpose string) string {
		t.Helper()
		conn := settings
		conn.SessionPurpose = purpose
		framed(protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &conn})
		r := receive(t, manager)
		if r.Type != "connect.result" ||
			slices.Contains(r.Capabilities, protocol.StructureMariaDBKeyCreateCapability) != (purpose == "structure") ||
			slices.Contains(r.Capabilities, protocol.StructureMariaDBKeyResizeCapability) != (purpose == "structure") {
			t.Fatal("KEY capabilities missed or escaped the dedicated owner")
		}
		return r.SessionID
	}
	run := func(owner string, c protocol.Command) protocol.Response {
		t.Helper()
		c.SessionID, c.RequestID, c.QueryID = owner, tableedit.Token(), tableedit.Token()
		framed(c)
		return mariaDBManagerTerminalWithin(t, manager, 15*time.Second)
	}
	physical := func(kind string, payload tableedit.PhysicalRequest) protocol.Command {
		return protocol.Command{Type: "structure.physical." + kind, Structure: &tableedit.Request{Physical: &payload}}
	}
	read := func(r protocol.Response) *tableedit.PhysicalReply {
		t.Helper()
		if r.Structure == nil || r.Structure.Physical == nil {
			t.Fatalf("physical result unavailable (%s, %s)", r.Type, r.Category)
		}
		return r.Structure.Physical
	}
	preview := func(kind string, count int) protocol.Command {
		d := tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{Kind: kind, Count: count}}
		return physical("preview", tableedit.PhysicalRequest{Draft: &d})
	}
	apply := func(owner string, p *tableedit.PhysicalPlan) *tableedit.PhysicalOutcome {
		t.Helper()
		invocation := tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()}
		cmd := physical("apply", tableedit.PhysicalRequest{Apply: &invocation})
		if r := run(owner, cmd); r.Type != "error" || r.Category != "policy" {
			t.Fatal("KEY ALTER lacked enforced authorization")
		}
		a := run(owner, protocol.Command{Type: "operation.assess", Operations: []protocol.OperationRequest{{Type: cmd.Type, Structure: &invocation}}}).Assessment
		if a == nil || a.Decision != "confirm" || a.Authorization == "" {
			t.Fatal("KEY ALTER was not explicitly reviewed")
		}
		cmd.Authorization = a.Authorization
		o := read(run(owner, cmd)).Outcome
		if o == nil || o.State != "applied" || !o.Reconciled || len(o.Observed) != 1 || o.ExecutionID != invocation.ExecutionID ||
			o.PlanID != p.ID || !reflect.DeepEqual(o.Consequences, p.Consequences) || run(owner, cmd).Type != "error" {
			t.Fatal("the exact retained receipt or one-use authorization changed")
		}
		for _, action := range []string{"status", "reconcile"} {
			if r := read(run(owner, physical(action, tableedit.PhysicalRequest{}))).Outcome; !reflect.DeepEqual(r, o) {
				t.Fatal("later observation rewrote the original KEY evidence")
			}
		}
		return o
	}

	creator, resizer, ordinary := connect("structure"), connect("structure"), connect("")
	yes := true
	create := preview(tableedit.MariaDBKeyCreateOperation, 3)
	if run(creator, create).Type != "error" ||
		run(ordinary, physical("inspect", tableedit.PhysicalRequest{Target: &target, MariaDBKeyCreate: &yes})).Type != "error" {
		t.Fatal("unscoped or ordinary owner acquired KEY creation")
	}
	mixed := tableedit.PhysicalRequest{Target: &target, MariaDBFiniteRangeCreate: &yes, MariaDBList: &yes,
		MariaDBHashCreate: &yes, MariaDBKeyCreate: &yes, MariaDBKeyResize: &yes}
	inspection := read(run(creator, physical("inspect", mixed))).Inspection
	want := []string{"onlineIndex", tableedit.MariaDBFiniteRangeCreateOperation, tableedit.MariaDBListCreateOperation,
		tableedit.MariaDBHashCreateOperation, tableedit.MariaDBKeyCreateOperation}
	if inspection == nil || len(inspection.Objects) != 1 || !slices.Equal(inspection.Operations, want) || run(resizer, create).Type != "error" {
		t.Fatal("independent creation scopes or original owner isolation changed")
	}
	source := inspection.Objects[0]
	if source.MariaDBKeyCreateColumn != "id" || source.MariaDBHashCreateColumn != "id" || source.MariaDBFiniteRangeColumn != "id" ||
		source.Identity != tableedit.Fingerprint(baseline.NativeTargetID) || source.Fingerprint != baseline.Fingerprint {
		t.Fatal("inspection lost its original ordinary identity or candidate markers")
	}
	p := read(run(creator, create)).Plan
	if p == nil || !p.Destructive || len(p.Objects) != 1 || p.Objects[0].Identity != source.Identity ||
		p.Objects[0].MariaDBKeyCreateColumn != "id" || p.Objects[0].MariaDBHashCreateColumn != "" || p.Objects[0].MariaDBFiniteRangeColumn != "" ||
		!slices.Equal(p.SQL, []string{"SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE " + q + " ALGORITHM=COPY, LOCK=EXCLUSIVE PARTITION BY KEY (`id`) PARTITIONS 3;"}) {
		t.Fatal("review lost the exact initial native COPY and its own witness")
	}
	initial := apply(creator, p)
	check := func(object tableedit.PhysicalObject, original string, count int) {
		t.Helper()
		if object.Target != target || object.Identity == original || object.PartitionMethod != "key" ||
			object.PartitionKeyCount != 1 || !slices.Equal(object.PartitionColumns, []string{"id"}) ||
			object.MariaDBKeyCreateColumn != "" || len(object.Partitions) != count {
			t.Fatal("KEY result lacked exact new identities and native scope")
		}
		for i, partition := range object.Partitions {
			if partition.Name != "p"+strconv.Itoa(i) || partition.Method != "key" || partition.Description != strconv.Itoa(i+1) {
				t.Fatal("default native partition identities changed shape")
			}
		}
		suffix := "PARTITION BY KEY (`id`)\nPARTITIONS " + strconv.Itoa(count)
		switch object.Definition {
		case source.Definition + "\n " + suffix:
			t.Log("native KEY definition starts its appended partition clause on an indented line")
		case source.Definition + "\n" + suffix:
			t.Log("native KEY definition starts its appended partition clause on an unindented line")
		default:
			t.Fatal("native KEY definition did not append the independently retained table body")
		}
	}
	check(initial.Observed[0], source.Identity, 3)
	grow := preview(tableedit.MariaDBKeyResizeOperation, 4)
	if run(resizer, grow).Type != "error" ||
		run(resizer, physical("inspect", tableedit.PhysicalRequest{Target: &target, MariaDBHashResize: &yes})).Type != "error" {
		t.Fatal("HASH or detached owner acquired KEY resize")
	}
	resized := read(run(resizer, physical("inspect", tableedit.PhysicalRequest{Target: &target, MariaDBKeyResize: &yes}))).Inspection
	if resized == nil || len(resized.Objects) != 1 || resized.Objects[0].Identity != initial.Observed[0].Identity ||
		!slices.Equal(resized.Operations, []string{tableedit.MariaDBKeyResizeOperation}) ||
		run(resizer, preview(tableedit.MariaDBKeyResizeOperation, 3)).Type != "error" {
		t.Fatal("resize lost the exact inspected default KEY layout or admitted unchanged count")
	}
	p = read(run(resizer, grow)).Plan
	if p == nil || !slices.Equal(p.SQL, []string{"SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE " + q + " ADD PARTITION PARTITIONS 1;"}) ||
		len(p.Objects) != 1 || p.Objects[0].Identity != initial.Observed[0].Identity || !strings.Contains(strings.Join(p.Risks, " "), "MariaDB determines KEY partition placement") {
		t.Fatal("resize did not retain exact original KEY lineage and native clause")
	}
	current := apply(resizer, p)
	check(current.Observed[0], initial.Observed[0].Identity, 4)
	if !reflect.DeepEqual(read(run(creator, physical("status", tableedit.PhysicalRequest{}))).Outcome, initial) ||
		!reflect.DeepEqual(before, execute(rowSQL).Rows) {
		t.Fatal("second owner changed the previous receipt or retained rows")
	}
}
