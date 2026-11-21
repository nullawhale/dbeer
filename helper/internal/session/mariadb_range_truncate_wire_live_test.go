package session

import (
	"context"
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

func TestMariaDBRangeTruncateNormalManagerLive(t *testing.T) {
	settings := mariaDBManagerSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("native metadata admin fixture not enabled")
	}
	ctx := context.Background()
	setup, err := mariadb.Open(ctx, settings)
	if err != nil {
		t.Fatal("native RANGE truncate fixture unavailable")
	}
	defer setup.Close()
	target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("range_truncate_wire_%d", time.Now().UnixNano())}
	q := mariadb.QuoteIdentifier(target.Schema) + "." + mariadb.QuoteIdentifier(target.Table)
	create := "CREATE TABLE " + q + " (id INT PRIMARY KEY, data VARBINARY(8)) ENGINE=InnoDB " +
		"PARTITION BY RANGE(id) (PARTITION lower VALUES LESS THAN (0), PARTITION upper VALUES LESS THAN (10))"
	insert := "INSERT INTO " + q + " VALUES(-1,X'00FF'),(0,X''),(9,NULL)"
	execute := func(sql string) protocol.Response {
		t.Helper()
		r := setup.Execute(ctx, protocol.Command{SQL: sql})
		if r.Type != "query.result" {
			t.Fatal("the exact fixture SQL did not complete")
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
	connect := func() string {
		t.Helper()
		submit(t, manager, protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &settings})
		r := receive(t, manager)
		if r.Type != "connect.result" || !slices.Contains(r.Capabilities, protocol.StructureMariaDBRangeTruncateCapability) {
			t.Fatal("missing scoped RANGE truncate capability")
		}
		return r.SessionID
	}
	run := func(owner string, c protocol.Command) protocol.Response {
		t.Helper()
		c.SessionID, c.RequestID, c.QueryID = owner, tableedit.Token(), tableedit.Token()
		submit(t, manager, c)
		if c.Type == "structure.physical.apply" && c.Authorization != "" {
			return mariaDBManagerTerminalWithin(t, manager, 10*time.Second)
		}
		return mariaDBManagerTerminal(t, manager)
	}
	physical := func(kind string, request tableedit.PhysicalRequest) protocol.Command {
		return protocol.Command{Type: "structure.physical." + kind, Structure: &tableedit.Request{Physical: &request}}
	}
	owner, other := connect(), connect()
	opt := true
	legacy := run(owner, physical("inspect", tableedit.PhysicalRequest{Target: &target, MariaDBRangeTail: &opt}))
	if legacy.Structure == nil || legacy.Structure.Physical.Inspection == nil ||
		slices.Contains(legacy.Structure.Physical.Inspection.Operations, tableedit.MariaDBRangeTruncateOperation) {
		t.Fatal("legacy scope acquired an unrequested truncate operation")
	}
	draft := tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{
		Kind: tableedit.MariaDBRangeTruncateOperation, Partitions: []string{"upper"},
	}}
	preview := physical("preview", tableedit.PhysicalRequest{Draft: &draft})
	if r := run(owner, preview); r.Type != "error" {
		t.Fatal("legacy scope could preview truncate")
	}
	inspect := func() tableedit.PhysicalObject {
		t.Helper()
		r := run(owner, physical("inspect", tableedit.PhysicalRequest{Target: &target, MariaDBRangeTruncate: &opt}))
		if r.Structure == nil || r.Structure.Physical.Inspection == nil ||
			!slices.Equal(r.Structure.Physical.Inspection.Operations, []string{tableedit.MariaDBRangeTruncateOperation}) {
			t.Fatal("explicit RANGE truncate inspection unavailable")
		}
		return r.Structure.Physical.Inspection.Objects[0]
	}
	source := inspect()
	if !tableedit.IsDigest(source.Identity) || len(source.Partitions) != 2 {
		t.Fatal("original native partition identities unavailable")
	}
	if r := run(other, preview); r.Type != "error" {
		t.Fatal("inspection crossed native owners")
	}
	execute("DROP TABLE " + q)
	execute(create)
	execute(insert)
	if r := run(owner, preview); r.Type != "error" {
		t.Fatal("a recreated table inherited original review")
	}
	source = inspect()
	remove := tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{Kind: tableedit.MariaDBFiniteRangeRemoveOperation}}
	removePreview := physical("preview", tableedit.PhysicalRequest{Draft: &remove})
	if r := run(owner, removePreview); r.Type != "error" {
		t.Fatal("truncate-only inspection granted the remove-partitioning scope")
	}
	removedOnly := run(owner, physical("inspect", tableedit.PhysicalRequest{Target: &target, MariaDBFiniteRangeRemove: &opt}))
	if removedOnly.Structure == nil || removedOnly.Structure.Physical.Inspection == nil ||
		!slices.Equal(removedOnly.Structure.Physical.Inspection.Operations, []string{tableedit.MariaDBFiniteRangeRemoveOperation}) ||
		removedOnly.Structure.Physical.Inspection.Objects[0].Identity != source.Identity {
		t.Fatal("remove-only inspection lost its independent partition lineage")
	}
	if r := run(owner, preview); r.Type != "error" {
		t.Fatal("remove-only inspection granted the truncate scope")
	}
	both := run(owner, physical("inspect", tableedit.PhysicalRequest{Target: &target, MariaDBRangeTruncate: &opt, MariaDBFiniteRangeRemove: &opt}))
	if both.Structure == nil || both.Structure.Physical.Inspection == nil ||
		!slices.Equal(both.Structure.Physical.Inspection.Operations, []string{tableedit.MariaDBFiniteRangeRemoveOperation, tableedit.MariaDBRangeTruncateOperation}) ||
		both.Structure.Physical.Inspection.Objects[0].Identity != source.Identity {
		t.Fatal("combined scope changed the shared native dictionary witness")
	}
	reviewed := run(owner, preview)
	if reviewed.Structure == nil || reviewed.Structure.Physical.Plan == nil {
		t.Fatal("typed truncate review unavailable")
	}
	plan := reviewed.Structure.Physical.Plan
	if len(plan.Objects) != 1 || !reflect.DeepEqual(plan.Objects[0], source) {
		t.Fatal("preview did not retain exact original object")
	}
	invocation := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
	request := physical("apply", tableedit.PhysicalRequest{Apply: &invocation})
	if r := run(owner, request); r.Type != "error" || r.Category != "policy" {
		t.Fatal("truncate ran without confirmation")
	}
	assessed := run(owner, protocol.Command{Type: "operation.assess", Operations: []protocol.OperationRequest{{Type: "structure.physical.apply", Structure: &invocation}}})
	if assessed.Assessment == nil || assessed.Assessment.Decision != "confirm" || assessed.Assessment.Authorization == "" {
		t.Fatal("exact one-use authority missing")
	}
	request.Authorization = assessed.Assessment.Authorization
	terminal := run(owner, request)
	if terminal.Structure == nil || terminal.Structure.Physical.Outcome == nil {
		t.Fatal("acknowledgement unavailable")
	}
	outcome := terminal.Structure.Physical.Outcome
	if outcome.State != "applied" || outcome.ExecutionID != invocation.ExecutionID || outcome.PlanID != invocation.PlanID ||
		!outcome.Reconciled || len(outcome.Observed) != 1 || outcome.Observed[0].Identity == source.Identity ||
		outcome.Observed[0].Fingerprint != source.Fingerprint || outcome.Observed[0].Definition != source.Definition ||
		!reflect.DeepEqual(outcome.Observed[0].Partitions, source.Partitions) ||
		!reflect.DeepEqual(outcome.Observed[0].Columns, source.Columns) || !reflect.DeepEqual(outcome.Observed[0].Indexes, source.Indexes) {
		t.Fatal("exact lock-held partition result unavailable")
	}
	if r := run(owner, request); r.Type != "error" || r.Category != "policy" {
		t.Fatal("truncate authority was replayable")
	}
	for _, kind := range []string{"status", "reconcile"} {
		r := run(owner, physical(kind, tableedit.PhysicalRequest{}))
		if r.Structure == nil || !reflect.DeepEqual(r.Structure.Physical.Outcome, outcome) {
			t.Fatal("original owner lost the exact receipt")
		}
	}
	rows := execute("SELECT COUNT(*) FROM " + q + " PARTITION (upper)").Rows
	if len(rows) != 1 || rows[0][0] == nil || *rows[0][0] != "0" {
		t.Fatal("native truncation did not affect the reviewed partition")
	}
}
