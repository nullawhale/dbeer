package session

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/mariadb"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestMariaDBAutoIncrementEnableNormalManagerLive(t *testing.T) {
	settings := mariaDBManagerSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("requires the disposable native metadata fixture")
	}
	ctx := context.Background()
	setup, err := mariadb.Open(ctx, settings)
	if err != nil {
		t.Fatal("native setup owner unavailable")
	}
	defer setup.Close()
	target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("id_enable_wire_%d", time.Now().UnixNano())}
	qualified := mariadb.QuoteIdentifier(target.Schema) + "." + mariadb.QuoteIdentifier(target.Table)
	execute := func(sql string) protocol.Response {
		return setup.Execute(ctx, protocol.Command{SQL: sql})
	}
	if r := execute("CREATE TABLE " + qualified + " (id BIGINT NOT NULL COMMENT 'keep', payload VARBINARY(8), PRIMARY KEY(id)) ENGINE=InnoDB"); r.Type != "query.result" {
		t.Fatal("cannot create the disposable dictionary fixture")
	}
	defer execute("DROP TABLE " + qualified)
	if r := execute("INSERT INTO " + qualified + " (id,payload) VALUES (9007199254740993,X'6300')"); r.Type != "query.result" {
		t.Fatal("cannot write the disposable fixture")
	}
	manager := New(mariadb.Open)
	defer manager.Close()
	settings.SessionPurpose = "structure"
	settings.Policy = &protocol.ExecutionPolicy{Environment: "production"}
	submit(t, manager, protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &settings})
	connected := receive(t, manager)
	if connected.Type != "connect.result" || !slices.Contains(connected.Capabilities, protocol.StructureMariaDBAutoIncrementEnableCapability) ||
		slices.Contains(connected.Capabilities, protocol.StructureDestructiveCapability) {
		t.Fatal("the normal manager offered an unproven general destructive capability")
	}
	run := func(command protocol.Command) protocol.Response {
		t.Helper()
		command.RequestID, command.QueryID, command.SessionID = tableedit.Token(), tableedit.Token(), connected.SessionID
		submit(t, manager, command)
		return mariaDBManagerTerminal(t, manager)
	}
	load := func(observe bool) *tableedit.Baseline {
		t.Helper()
		r := run(protocol.Command{Type: "structure.load", Structure: &tableedit.Request{Target: &target, ObserveMariaDBAutoIncrementEnable: observe}})
		if r.Structure == nil || r.Structure.Baseline == nil || len(r.Structure.Baseline.Columns) != 2 {
			t.Fatal("normal manager lost the native baseline")
		}
		return r.Structure.Baseline
	}
	draft := tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, Changes: []tableedit.ColumnChange{{Name: "id", Identity: &tableedit.Identity{Kind: "autoIncrement"}}}}
	legacy := load(false)
	if legacy.Columns[0].MariaDBAutoIncrementEnableDefinition != "" {
		t.Fatal("an older client was sent the new observation field")
	}
	if refused := run(protocol.Command{Type: "structure.preview", Structure: &tableedit.Request{BaselineID: legacy.ID, Draft: &draft}}); refused.Type != "error" || refused.Category != "unsupported" {
		t.Fatal("the helper accepted native COPY without an opted-in owner load")
	}
	b := load(true)
	definition := mariadb.QuoteIdentifier("id") + " bigint(20) NOT NULL AUTO_INCREMENT COMMENT 'keep'"
	raw, err := json.Marshal(b)
	if err != nil || !strings.Contains(string(raw), "mariaDBAutoIncrementEnableDefinition") || strings.Contains(string(raw), "NativeTargetID") ||
		b.Columns[0].MariaDBAutoIncrementEnableDefinition != definition || b.Columns[1].MariaDBAutoIncrementEnableDefinition != "" {
		t.Fatal("the opted observation did not expose only the exact retained declaration")
	}
	preview := run(protocol.Command{Type: "structure.preview", Structure: &tableedit.Request{BaselineID: b.ID, Draft: &draft}})
	if preview.Structure == nil || preview.Structure.Plan == nil || !preview.Structure.Plan.Destructive {
		t.Fatal("normal preview lost the confirmed effect")
	}
	p := preview.Structure.Plan
	expected := "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE " + qualified + " MODIFY COLUMN " + definition + ", ALGORITHM=COPY, LOCK=EXCLUSIVE;"
	if len(p.SQL) != 1 || p.SQL[0] != expected {
		t.Fatal("the preview differed from the checked native declaration")
	}
	invocation := tableedit.Apply{PlanID: p.ID, Digest: p.Digest, ExecutionID: tableedit.Token()}
	review := run(protocol.Command{Type: "operation.assess", Operations: []protocol.OperationRequest{{Type: "structure.apply", Structure: &invocation}}})
	if review.Assessment == nil || review.Assessment.Decision != "confirm" || review.Assessment.Authorization == "" {
		t.Fatal("scoped native enablement did not require review")
	}
	command := protocol.Command{Type: "structure.apply", Authorization: review.Assessment.Authorization, Structure: &tableedit.Request{Apply: &invocation}}
	applied := run(command)
	if applied.Structure == nil || applied.Structure.Outcome == nil || applied.Structure.Outcome.State != "applied" ||
		applied.Structure.Outcome.Observed == nil || applied.Structure.Outcome.Steps[0].Message != "" ||
		applied.Structure.Outcome.Observed.Columns[0].MariaDBAutoIncrementEnableDefinition != "" {
		t.Fatal("the reviewed owner did not verify COPY")
	}
	status := run(protocol.Command{Type: "structure.status", Structure: &tableedit.Request{}})
	if status.Structure == nil || status.Structure.Outcome == nil || status.Structure.Outcome.ExecutionID != invocation.ExecutionID {
		t.Fatal("normal status lost the exact owner execution")
	}
	if r := execute("INSERT INTO " + qualified + " (payload) VALUES (X'61')"); r.Type != "query.result" {
		t.Fatal("first generated insert failed")
	}
	check := execute("SELECT CAST(LAST_INSERT_ID() AS CHAR)")
	if len(check.Rows) != 1 || len(check.Rows[0]) != 1 || check.Rows[0][0] == nil || *check.Rows[0][0] != "9007199254740994" {
		t.Fatal("the initial allocation crossed the exact checked range")
	}
	if replay := run(command); replay.Category != "policy" {
		t.Fatal("normal manager replayed the consumed authority")
	}
}
