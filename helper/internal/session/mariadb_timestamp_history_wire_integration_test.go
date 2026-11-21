package session

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"dbeer/helper/internal/mariadb"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestMariaDBManagerTimestampHistoryScopesWireAndRetainsReceiptLive(t *testing.T) {
	settings := mariaDBManagerSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("native metadata admin fixture not enabled")
	}
	ctx := context.Background()
	setup, err := mariadb.Open(ctx, settings)
	if err != nil {
		t.Fatal("native setup unavailable")
	}
	defer setup.Close()
	target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("timestamp_history_wire_%d", time.Now().UnixNano()), Create: true}
	qualified := mariadb.QuoteIdentifier(target.Schema) + "." + mariadb.QuoteIdentifier(target.Table)
	defer setup.Execute(ctx, protocol.Command{SQL: "DROP TABLE IF EXISTS " + qualified})
	other := tableedit.Target{Schema: target.Schema, Table: target.Table + "_explicit", Create: true, Reconcile: true}
	quotedOther := mariadb.QuoteIdentifier(other.Schema) + "." + mariadb.QuoteIdentifier(other.Table)
	defer setup.Execute(ctx, protocol.Command{SQL: "DROP TABLE IF EXISTS " + quotedOther})
	if response := setup.Execute(ctx, protocol.Command{SQL: "CREATE TABLE " + quotedOther + " (id INT PRIMARY KEY, start_at TIMESTAMP(6) GENERATED ALWAYS AS ROW START, end_at TIMESTAMP(6) GENERATED ALWAYS AS ROW END, PERIOD FOR SYSTEM_TIME(start_at,end_at)) ENGINE=InnoDB WITH SYSTEM VERSIONING"}); response.Type != "query.result" {
		t.Fatal("explicit-period comparison fixture unavailable")
	}

	manager := New(mariadb.Open)
	defer manager.Close()
	settings.SessionPurpose = "structure"
	settings.Policy = &protocol.ExecutionPolicy{Environment: "production"}
	connect := func() string {
		t.Helper()
		submit(t, manager, protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &settings})
		result := receive(t, manager)
		if result.Type != "connect.result" || !slices.Contains(result.Capabilities, protocol.StructureMariaDBTimestampHistoryCapability) ||
			slices.Contains(result.Capabilities, protocol.StructureDestructiveCapability) {
			t.Fatal("missing isolated timestamp-history capability")
		}
		return result.SessionID
	}
	run := func(session string, command protocol.Command) protocol.Response {
		t.Helper()
		command.SessionID, command.RequestID, command.QueryID = session, tableedit.Token(), tableedit.Token()
		submit(t, manager, command)
		return mariaDBManagerTerminal(t, manager)
	}
	owner, observer := connect(), connect()
	loaded := run(owner, protocol.Command{Type: "structure.load", Structure: &tableedit.Request{Target: &target}})
	if loaded.Structure == nil || loaded.Structure.Baseline == nil || !loaded.Structure.Baseline.Target.Create ||
		loaded.Structure.Baseline.MariaDBTimestampHistory {
		t.Fatal("unmarked empty create baseline unavailable")
	}
	draft := tableedit.Draft{
		AuthoringVersion: 3, MariaDBTimestampHistory: true,
		Columns: []tableedit.Column{
			{Name: "id", Type: tableedit.DataType{Kind: "integer"}, Default: tableedit.Default{Kind: "none"}},
			{Name: "amount", Type: tableedit.DataType{Kind: "bigint"}, Nullable: true, Default: tableedit.Default{Kind: "null"}},
		},
		Keys: []tableedit.KeyEdit{{Action: "add", Kind: "primary", Name: "PRIMARY", Columns: []string{"id"}}},
	}
	preview := run(owner, protocol.Command{Type: "structure.preview", Structure: &tableedit.Request{BaselineID: loaded.Structure.Baseline.ID, Draft: &draft}})
	if preview.Structure == nil || preview.Structure.Plan == nil || len(preview.Structure.Plan.Consequences) != 1 || preview.Structure.Plan.Consequences[0].Kind != "timestampHistory" {
		t.Fatal("scoped timestamp-history review unavailable")
	}
	plan := preview.Structure.Plan
	invocation := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
	apply := protocol.Command{Type: "structure.apply", Structure: &tableedit.Request{Apply: &invocation}}
	if response := run(owner, apply); response.Type != "error" || response.Category != "policy" {
		t.Fatal("unconfirmed timestamp-history CREATE was not refused")
	}
	assessment := run(owner, protocol.Command{Type: "operation.assess", Operations: []protocol.OperationRequest{{Type: "structure.apply", Structure: &invocation}}})
	if assessment.Assessment == nil || assessment.Assessment.Decision != "confirm" || assessment.Assessment.Authorization == "" {
		t.Fatal("missing one-use timestamp-history confirmation")
	}
	apply.Authorization = assessment.Assessment.Authorization
	if response := run(observer, apply); response.Type != "error" {
		t.Fatal("confirmation crossed physical structure owners")
	}
	checkReceipt := func(response protocol.Response) {
		t.Helper()
		if response.Structure == nil || response.Structure.Outcome == nil {
			t.Fatal("original timestamp-history receipt missing")
		}
		outcome := response.Structure.Outcome
		if outcome.State != "applied" || outcome.ExecutionID != invocation.ExecutionID || outcome.PlanID != invocation.PlanID ||
			len(outcome.Steps) != 1 || outcome.Steps[0].State != "applied" || outcome.Observed == nil || !outcome.Observed.MariaDBTimestampHistory {
			t.Fatal("timestamp-history receipt or typed observation was lost")
		}
	}
	checkReceipt(run(owner, apply))
	if replay := run(owner, apply); replay.Type != "error" || replay.Category != "policy" {
		t.Fatal("timestamp-history confirmation could be replayed")
	}

	target.Reconcile = true
	load := protocol.Command{Type: "structure.load", Structure: &tableedit.Request{Target: &target}}
	if unmarked := run(observer, load); unmarked.Type != "error" || unmarked.Category != "unsupported" {
		t.Fatal("ordinary structure wire admitted history metadata")
	}
	load.Structure.ReconcileMariaDBTimestampHistory = true
	current := run(observer, load)
	if current.Structure == nil || current.Structure.Baseline == nil || !current.Structure.Baseline.MariaDBTimestampHistory ||
		current.Structure.Baseline.Target.Create || current.Structure.Outcome != nil {
		t.Fatal("explicit read did not project the implicit timestamp proof independently")
	}
	ordinary := tableedit.Draft{Columns: []tableedit.Column{{Name: "extra", Type: tableedit.DataType{Kind: "integer"}, Nullable: true, Default: tableedit.Default{Kind: "none"}}}}
	if next := run(observer, protocol.Command{Type: "structure.preview", Structure: &tableedit.Request{BaselineID: current.Structure.Baseline.ID, Draft: &ordinary}}); next.Type != "error" {
		t.Fatal("read-only reconciliation enabled advanced authoring")
	}
	load.Structure.Target = &other
	if explicit := run(observer, load); explicit.Type != "error" || explicit.Category != "unsupported" {
		t.Fatal("explicit timestamp period was admitted as implicit history")
	}
	checkReceipt(run(owner, protocol.Command{Type: "structure.status", Structure: &tableedit.Request{}}))
}
