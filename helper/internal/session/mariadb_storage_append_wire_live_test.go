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

func TestMariaDBManagerNativeStorageAppendRequiresOptedLoadLive(t *testing.T) {
	settings := mariaDBManagerSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("requires an owned native metadata fixture")
	}
	ctx := context.Background()
	setup, err := mariadb.Open(ctx, settings)
	if err != nil {
		t.Fatal("could not open the setup owner")
	}
	defer setup.Close()
	ordinary := New(mariadb.Open)
	defer ordinary.Close()
	submit(t, ordinary, protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &settings})
	if connected := receive(t, ordinary); connected.Type != "connect.result" ||
		slices.Contains(connected.Capabilities, protocol.StructureMariaDBNativeStorageAppendCapability) {
		t.Fatal("a generic MariaDB owner advertised dedicated COPY admission")
	}
	for engine, options := range map[string]string{"Aria": "ENGINE=Aria PAGE_CHECKSUM=1 ROW_FORMAT=PAGE TRANSACTIONAL=1", "MyISAM": "ENGINE=MyISAM ROW_FORMAT=FIXED"} {
		t.Run(engine, func(t *testing.T) {
			target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("g1_storage_wire_%d", time.Now().UnixNano())}
			q := mariadb.QuoteIdentifier(target.Schema) + "." + mariadb.QuoteIdentifier(target.Table)
			defer setup.Execute(ctx, protocol.Command{SQL: "DROP TABLE IF EXISTS " + q})
			for _, sql := range []string{"CREATE TABLE " + q + "(id BIGINT) " + options, "INSERT INTO " + q + " VALUES (NULL),(NULL),(9007199254740993)"} {
				if r := setup.Execute(ctx, protocol.Command{SQL: sql}); r.Type != "query.result" {
					t.Fatal("fixture setup failed")
				}
			}
			manager := New(mariadb.Open)
			defer manager.Close()
			connection := settings
			connection.SessionPurpose = "structure"
			connection.Policy = &protocol.ExecutionPolicy{Environment: "production"}
			submit(t, manager, protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &connection})
			connected := receive(t, manager)
			if connected.Type != "connect.result" || !slices.Contains(connected.Capabilities, protocol.StructureMariaDBNativeStorageAppendCapability) ||
				slices.Contains(connected.Capabilities, protocol.StructureAdvancedKindsCapability) || slices.Contains(connected.Capabilities, protocol.StructureDestructiveCapability) {
				t.Fatal("the native storage workflow lacks independent MariaDB capability admission")
			}
			run := func(c protocol.Command) protocol.Response {
				t.Helper()
				c.SessionID, c.RequestID, c.QueryID = connected.SessionID, tableedit.Token(), tableedit.Token()
				submit(t, manager, c)
				deadline := time.NewTimer(30 * time.Second)
				defer deadline.Stop()
				for {
					select {
					case r, ok := <-manager.Responses():
						if !ok || r.RequestID != c.RequestID {
							t.Fatal("lost the matching structure reply")
						}
						if r.Type != "query.started" {
							return r
						}
					case <-deadline.C:
						t.Fatalf("native storage manager timed out during %s", c.Type)
					}
				}
			}
			if old := run(protocol.Command{Type: "structure.load", Structure: &tableedit.Request{Target: &target}}); old.Type != "error" || old.Category != "unsupported" {
				t.Fatal("a legacy read opened nontransactional structure authoring")
			}
			reconcile := target
			reconcile.Create, reconcile.Reconcile = true, true
			created := run(protocol.Command{Type: "structure.load", Structure: &tableedit.Request{Target: &reconcile, MariaDBCreateEngine: engine}})
			if created.Structure == nil || created.Structure.Baseline == nil || !created.Structure.Baseline.ObservedExplicitMariaDBCreate(engine) {
				t.Fatal("explicit-create reconciliation changed its read-only observation")
			}
			draft := tableedit.Draft{AuthoringVersion: 4, AllowDestructive: true, Columns: []tableedit.Column{{Name: "extra", Type: tableedit.DataType{Kind: "integer"}, Nullable: true, Default: tableedit.Default{Kind: "null"}}}}
			preview := func(id string) protocol.Response {
				return run(protocol.Command{Type: "structure.preview", Structure: &tableedit.Request{BaselineID: id, Draft: &draft}})
			}
			if old := preview(created.Structure.Baseline.ID); old.Type != "error" || old.Category != "unsupported" {
				t.Fatal("an unrelated explicit-create baseline opened COPY")
			}
			loaded := run(protocol.Command{Type: "structure.load", Structure: &tableedit.Request{Target: &target, ObserveMariaDBNativeStorageAppend: true}})
			if loaded.Structure == nil || loaded.Structure.Baseline == nil || !loaded.Structure.Baseline.ObservedExplicitMariaDBCreate(engine) {
				t.Fatal("scoped load did not project exact storage or exposed generic advanced actions")
			}
			columns := loaded.Structure.Baseline.Columns
			if len(columns) != 1 || columns[0].NativeType != "bigint(20)" || !columns[0].Nullable ||
				columns[0].DefaultExpression != nil && *columns[0].DefaultExpression != "NULL" ||
				columns[0].Unsigned != nil || columns[0].Charset != nil || columns[0].Collation != nil {
				t.Fatal("the scoped observation did not match the Swift native column fence")
			}
			prepared := preview(loaded.Structure.Baseline.ID)
			if prepared.Structure == nil || prepared.Structure.Plan == nil || !prepared.Structure.Plan.Destructive || !prepared.Structure.Plan.IsMariaDBNativeStorageAppend() {
				t.Fatal("scoped COPY did not produce a reviewed destructive plan")
			}
			plan := prepared.Structure.Plan
			invocation := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
			assessment := run(protocol.Command{Type: "operation.assess", Operations: []protocol.OperationRequest{{Type: "structure.apply", Structure: &invocation}}})
			if assessment.Assessment == nil || assessment.Assessment.Decision != "confirm" || assessment.Assessment.Authorization == "" {
				t.Fatal("COPY did not require exact confirmation")
			}
			applied := run(protocol.Command{Type: "structure.apply", Authorization: assessment.Assessment.Authorization, Structure: &tableedit.Request{Apply: &invocation}})
			if applied.Structure == nil || applied.Structure.Outcome == nil || applied.Structure.Outcome.State != "applied" || applied.Structure.Outcome.Observed == nil ||
				!applied.Structure.Outcome.Observed.ObservedExplicitMariaDBCreate(engine) || len(applied.Structure.Outcome.Observed.Columns) != 2 {
				t.Fatal("acknowledged COPY lost the proven native observation")
			}
			status := run(protocol.Command{Type: "structure.status", Structure: &tableedit.Request{}})
			if status.Structure == nil || status.Structure.Outcome == nil || status.Structure.Outcome.ExecutionID != invocation.ExecutionID ||
				status.Structure.Outcome.Observed == nil || !status.Structure.Outcome.Observed.ObservedExplicitMariaDBCreate(engine) {
				t.Fatal("original-owner status lost exact scoped COPY evidence")
			}
		})
	}
}
