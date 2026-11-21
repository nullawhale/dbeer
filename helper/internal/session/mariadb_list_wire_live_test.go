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

func TestMariaDBListFramedManagerLive(t *testing.T) {
	settings := mariaDBManagerSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("native metadata admin fixture not enabled")
	}
	ctx := context.Background()
	setup, err := mariadb.Open(ctx, settings)
	if err != nil {
		t.Fatal("native LIST fixture unavailable")
	}
	defer setup.Close()
	target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("list_wire_%d", time.Now().UnixNano())}
	q := mariadb.QuoteIdentifier(target.Schema) + "." + mariadb.QuoteIdentifier(target.Table)
	defer setup.Execute(ctx, protocol.Command{SQL: "DROP TABLE IF EXISTS " + q})
	runSQL := func(sql string) {
		t.Helper()
		if setup.Execute(ctx, protocol.Command{SQL: sql}).Type != "query.result" {
			t.Fatal("fixture statement failed")
		}
	}
	create := func() {
		runSQL("CREATE TABLE " + q + " (id BIGINT PRIMARY KEY, data VARBINARY(8)) ENGINE=InnoDB")
		runSQL("INSERT INTO " + q + " VALUES(-9223372036854775808,X'00FF'),(0,NULL),(9223372036854775807,X'')")
	}
	create()
	manager := New(mariadb.Open)
	defer manager.Close()
	settings.Policy = &protocol.ExecutionPolicy{Environment: "production"}
	send := func(c protocol.Command) protocol.Response {
		t.Helper()
		c.RequestID = tableedit.Token()
		if c.SessionID != "" {
			c.QueryID = tableedit.Token()
		}
		raw, err := json.Marshal(c)
		if err != nil {
			t.Fatal("test frame did not encode")
		}
		decoded, err := protocol.ParseCommand(raw)
		if err != nil {
			t.Fatal("valid LIST frame did not decode")
		}
		submit(t, manager, decoded)
		var r protocol.Response
		if c.Type == "structure.physical.apply" {
			r = mariaDBManagerTerminalWithin(t, manager, 10*time.Second)
		} else {
			r = mariaDBManagerTerminal(t, manager)
		}
		if r.RequestID != c.RequestID {
			t.Fatal("response lost original request binding")
		}
		return r
	}
	connect := func(dedicated bool) string {
		t.Helper()
		now := settings
		if dedicated {
			now.SessionPurpose = "structure"
		}
		r := send(protocol.Command{Type: "connect", Connection: &now})
		if r.Type != "connect.result" || slices.Contains(r.Capabilities, protocol.StructureMariaDBListCapability) != dedicated {
			t.Fatal("dedicated LIST capability was misadvertised")
		}
		return r.SessionID
	}
	physical := func(owner, operation string, input tableedit.PhysicalRequest) protocol.Response {
		t.Helper()
		return send(protocol.Command{Type: "structure.physical." + operation, SessionID: owner, Structure: &tableedit.Request{Physical: &input}})
	}
	payload := func(r protocol.Response) *tableedit.PhysicalReply {
		t.Helper()
		if r.Structure == nil || r.Structure.Physical == nil {
			t.Fatalf("missing LIST reply (%s, %s)", r.Type, r.Category)
		}
		return r.Structure.Physical
	}
	flag := true
	owner, other, generic := connect(true), connect(true), connect(false)
	if physical(generic, "inspect", tableedit.PhysicalRequest{Target: &target, MariaDBList: &flag}).Type != "error" {
		t.Fatal("ordinary SQL owner acquired scoped LIST observation")
	}
	group := func(name string, members ...string) tableedit.PhysicalPartitionDefinition {
		d := tableedit.PhysicalPartitionDefinition{Name: name, Bound: tableedit.PhysicalBound{Kind: "list"}}
		for _, member := range members {
			d.Bound.Values = append(d.Bound.Values, []tableedit.PhysicalValue{{Kind: "integer", Value: &member}})
		}
		return d
	}
	initial := tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{Kind: tableedit.MariaDBListCreateOperation,
		Columns: []string{"id"}, Definitions: []tableedit.PhysicalPartitionDefinition{group("p_low", "-9223372036854775808"), group("p_main", "0", "9223372036854775807")}}}
	extension := tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{Kind: tableedit.MariaDBListAppendOperation,
		Definitions: []tableedit.PhysicalPartitionDefinition{group("p_future", "42", "43")}}}
	legacy := payload(physical(owner, "inspect", tableedit.PhysicalRequest{Target: &target})).Inspection
	if legacy == nil || !slices.Equal(legacy.Operations, []string{"onlineIndex"}) ||
		physical(owner, "preview", tableedit.PhysicalRequest{Draft: &initial}).Type != "error" {
		t.Fatal("unopted-in plain inspection gained LIST authority")
	}
	inspect := func(wanted string) {
		t.Helper()
		r := payload(physical(owner, "inspect", tableedit.PhysicalRequest{Target: &target, MariaDBList: &flag, MariaDBFiniteRangeCreate: &flag, MariaDBHashResize: &flag, MariaDBHashCreate: &flag})).Inspection
		operations := []string{wanted}
		if wanted == tableedit.MariaDBListCreateOperation {
			operations = []string{"onlineIndex", tableedit.MariaDBFiniteRangeCreateOperation, wanted, tableedit.MariaDBHashCreateOperation}
		}
		if r == nil || !slices.Equal(r.Operations, operations) {
			t.Fatal("LIST inspection did not retain the exact matching operation and existing scopes")
		}
	}
	inspect(tableedit.MariaDBListCreateOperation)
	if physical(other, "preview", tableedit.PhysicalRequest{Draft: &initial}).Type != "error" ||
		physical(owner, "preview", tableedit.PhysicalRequest{Draft: &extension}).Type != "error" {
		t.Fatal("LIST authority leaked to another owner or another operation")
	}
	runSQL("DROP TABLE " + q)
	create()
	if physical(owner, "preview", tableedit.PhysicalRequest{Draft: &initial}).Type != "error" {
		t.Fatal("same-name replacement inherited the original LIST observation")
	}
	inspect(tableedit.MariaDBListCreateOperation)
	apply := func(d tableedit.PhysicalDraft, wantedGroups int) {
		t.Helper()
		plan := payload(physical(owner, "preview", tableedit.PhysicalRequest{Draft: &d})).Plan
		if plan == nil || !plan.Destructive {
			t.Fatal("exact reviewed LIST plan unavailable")
		}
		req := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
		assessment := send(protocol.Command{Type: "operation.assess", SessionID: owner, Operations: []protocol.OperationRequest{{Type: "structure.physical.apply", Structure: &req}}}).Assessment
		if assessment == nil || assessment.Decision != "confirm" || assessment.Authorization == "" {
			t.Fatal("missing independent exact LIST apply grant")
		}
		command := protocol.Command{Type: "structure.physical.apply", SessionID: owner, Authorization: assessment.Authorization,
			Structure: &tableedit.Request{Physical: &tableedit.PhysicalRequest{Apply: &req}}}
		result := payload(send(command)).Outcome
		if result == nil || result.State != "applied" || result.ExecutionID != req.ExecutionID ||
			len(result.Observed) != 1 || result.Observed[0].PartitionMethod != "list" || len(result.Observed[0].Partitions) != wantedGroups {
			t.Fatal("apply lost its exact locked LIST result")
		}
		if retained := payload(physical(owner, "status", tableedit.PhysicalRequest{})).Outcome; !reflect.DeepEqual(result, retained) {
			t.Fatal("status did not retain the original LIST receipt")
		}
		if send(command).Category != "policy" {
			t.Fatal("LIST grant could be replayed")
		}
	}
	apply(initial, 2)
	if physical(owner, "inspect", tableedit.PhysicalRequest{Target: &target}).Type != "error" ||
		physical(owner, "preview", tableedit.PhysicalRequest{Draft: &extension}).Type != "error" {
		t.Fatal("ordinary inspect retained previously opted-in LIST evidence")
	}
	inspect(tableedit.MariaDBListAppendOperation)
	apply(extension, 3)
}
