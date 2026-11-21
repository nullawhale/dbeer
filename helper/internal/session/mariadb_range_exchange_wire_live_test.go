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

func TestMariaDBRangeExchangeNormalManagerLive(t *testing.T) {
	settings := mariaDBManagerSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("native metadata admin fixture not enabled")
	}
	ctx := context.Background()
	peer, err := mariadb.Open(ctx, settings)
	if err != nil {
		t.Fatal("native exchange fixture unavailable")
	}
	defer peer.Close()
	source := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("exchange_wire_%d", time.Now().UnixNano())}
	stage := tableedit.Target{Schema: source.Schema, Table: source.Table + "_stage"}
	qualify := func(target tableedit.Target) string {
		return mariadb.QuoteIdentifier(target.Schema) + "." + mariadb.QuoteIdentifier(target.Table)
	}
	q, x := qualify(source), qualify(stage)
	definition := " (id BIGINT PRIMARY KEY, payload VARBINARY(8), KEY retained(payload)) ENGINE=InnoDB"
	create := "CREATE TABLE " + q + definition + " PARTITION BY RANGE(id) (PARTITION low VALUES LESS THAN(0), PARTITION high VALUES LESS THAN(10))"
	createStage := "CREATE TABLE " + x + definition
	exec := func(sql string) protocol.Response {
		t.Helper()
		result := peer.Execute(ctx, protocol.Command{Type: "execute", SQL: sql})
		if result.Type != "query.result" {
			t.Fatal("native exchange fixture SQL failed")
		}
		return result
	}
	defer peer.Execute(ctx, protocol.Command{SQL: "DROP TABLE IF EXISTS " + q + "," + x})
	exec(create)
	exec(createStage)
	insert := "INSERT INTO " + q + " VALUES(-1,X'00FF'),(0,NULL)"
	exec(insert)
	exec("INSERT INTO " + x + " VALUES(2,X''),(9,X'FF')")

	manager := New(mariadb.Open)
	defer manager.Close()
	settings.SessionPurpose = "structure"
	settings.Policy = &protocol.ExecutionPolicy{Environment: "production"}
	connect := func() string {
		t.Helper()
		submit(t, manager, protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &settings})
		r := receive(t, manager)
		if r.Type != "connect.result" || !slices.Contains(r.Capabilities, protocol.StructureMariaDBRangeExchangeCapability) {
			t.Fatal("missing scoped exchange capability")
		}
		return r.SessionID
	}
	run := func(owner string, c protocol.Command) protocol.Response {
		t.Helper()
		c.SessionID, c.RequestID, c.QueryID = owner, tableedit.Token(), tableedit.Token()
		submit(t, manager, c)
		if c.Type == "structure.physical.apply" && c.Authorization != "" {
			// The reviewed ALTER can wait five seconds for its native table locks.
			return mariaDBManagerTerminalWithin(t, manager, 10*time.Second)
		}
		return mariaDBManagerTerminal(t, manager)
	}
	physical := func(kind string, request tableedit.PhysicalRequest) protocol.Command {
		return protocol.Command{Type: "structure.physical." + kind, Structure: &tableedit.Request{Physical: &request}}
	}
	owner, other := connect(), connect()
	opt := true
	draft := tableedit.PhysicalDraft{Version: 1, Target: source, Intent: tableedit.PhysicalIntent{
		Kind: tableedit.MariaDBRangeExchangeOperation, Child: &stage, Partitions: []string{"high"},
	}}
	preview := physical("preview", tableedit.PhysicalRequest{Draft: &draft})
	inspect := func(payload tableedit.PhysicalRequest) *tableedit.PhysicalInspection {
		t.Helper()
		payload.Target = &source
		result := run(owner, physical("inspect", payload))
		if result.Structure == nil || result.Structure.Physical.Inspection == nil || len(result.Structure.Physical.Inspection.Objects) != 1 {
			t.Fatal("missing native inspection")
		}
		return result.Structure.Physical.Inspection
	}
	legacy := inspect(tableedit.PhysicalRequest{MariaDBFiniteRangeRemove: &opt, MariaDBRangeTruncate: &opt})
	if slices.Contains(legacy.Operations, tableedit.MariaDBRangeExchangeOperation) || run(owner, preview).Type != "error" {
		t.Fatal("legacy inspection granted exchange authority")
	}
	only := inspect(tableedit.PhysicalRequest{MariaDBRangeExchange: &opt})
	if !slices.Equal(only.Operations, []string{tableedit.MariaDBRangeExchangeOperation}) ||
		only.Objects[0].Identity != legacy.Objects[0].Identity || run(other, preview).Type != "error" {
		t.Fatal("scoped inspection lost original lineage or crossed owners")
	}
	exec("DROP TABLE " + q)
	exec(create)
	exec(insert)
	if run(owner, preview).Type != "error" {
		t.Fatal("same-name partitioned replacement inherited the original inspection")
	}
	combined := inspect(tableedit.PhysicalRequest{MariaDBFiniteRangeRemove: &opt, MariaDBRangeTruncate: &opt, MariaDBRangeExchange: &opt})
	if !slices.Equal(combined.Operations, []string{tableedit.MariaDBFiniteRangeRemoveOperation, tableedit.MariaDBRangeTruncateOperation, tableedit.MariaDBRangeExchangeOperation}) ||
		combined.Objects[0].Identity == only.Objects[0].Identity {
		t.Fatal("combined inspection omitted an independent operation or used stale lineage")
	}
	reviewed := run(owner, preview)
	if reviewed.Structure == nil || reviewed.Structure.Physical.Plan == nil {
		t.Fatal("missing exact exchange review")
	}
	plan := reviewed.Structure.Physical.Plan
	if len(plan.Objects) != 2 || plan.Objects[0].Identity != combined.Objects[0].Identity ||
		plan.Objects[1].Target != stage || len(plan.SQL) != 1 ||
		plan.SQL[0] != "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE "+q+" EXCHANGE PARTITION `high` WITH TABLE "+x+";" {
		t.Fatal("the plan did not bind the exact pair, source identity and SQL")
	}
	call := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
	apply := physical("apply", tableedit.PhysicalRequest{Apply: &call})
	if rejected := run(owner, apply); rejected.Type != "error" || rejected.Category != "policy" {
		t.Fatal("exchange ran without confirmation")
	}
	assessed := run(owner, protocol.Command{Type: "operation.assess", Operations: []protocol.OperationRequest{{Type: "structure.physical.apply", Structure: &call}}})
	if assessed.Assessment == nil || assessed.Assessment.Decision != "confirm" || assessed.Assessment.Authorization == "" {
		t.Fatal("missing one-use exchange confirmation")
	}
	apply.Authorization = assessed.Assessment.Authorization
	if run(other, apply).Type != "error" {
		t.Fatal("exchange confirmation crossed owners")
	}
	applied := run(owner, apply)
	if applied.Structure == nil || applied.Structure.Physical.Outcome == nil {
		t.Fatal("missing original exchange receipt")
	}
	got := applied.Structure.Physical.Outcome
	if got.PlanID != plan.ID || got.ExecutionID != call.ExecutionID || got.State != "applied" || !got.Reconciled ||
		len(got.Observed) != 2 || got.Observed[0].Target != source || got.Observed[1].Target != stage ||
		got.Observed[0].Identity == plan.Objects[0].Identity || got.Observed[1].Identity == plan.Objects[1].Identity ||
		got.Observed[0].Fingerprint != plan.Objects[0].Fingerprint || got.Observed[1].Fingerprint != plan.Objects[1].Fingerprint {
		t.Fatal("known exchange result lost the original pair or swapped identities")
	}
	for _, r := range []struct{ table, count string }{{q + " PARTITION(low)", "1"}, {q + " PARTITION(high)", "2"}, {x, "1"}} {
		rows := exec("SELECT COUNT(*) FROM " + r.table).Rows
		if len(rows) != 1 || rows[0][0] == nil || *rows[0][0] != r.count {
			t.Fatal("exchange did not swap only the native selected objects")
		}
	}
	exec("DROP TABLE " + x)
	exec(createStage)
	if run(owner, apply).Type != "error" {
		t.Fatal("exchange confirmation was replayable")
	}
	for _, kind := range []string{"status", "reconcile"} {
		observation := run(owner, physical(kind, tableedit.PhysicalRequest{}))
		if observation.Structure == nil || !reflect.DeepEqual(observation.Structure.Physical.Outcome, got) {
			t.Fatal("the original pair was overwritten after releasing the locks")
		}
	}
}
