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

func TestMariaDBManagerStorageConversionRequiresOptedInspectLive(t *testing.T) {
	settings := mariaDBManagerSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("requires disposable native catalog metadata credentials")
	}
	ctx := context.Background()
	setup, err := mariadb.Open(ctx, settings)
	if err != nil {
		t.Fatal("could not open the fixture owner")
	}
	defer setup.Close()
	ordinary := New(mariadb.Open)
	defer ordinary.Close()
	submit(t, ordinary, protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &settings})
	if connected := receive(t, ordinary); connected.Type != "connect.result" ||
		slices.Contains(connected.Capabilities, protocol.StructureMariaDBStorageConversionCapability) {
		t.Fatal("the generic session advertised the dedicated storage capability")
	}

	target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("scoped_storage_%d", time.Now().UnixNano())}
	q := mariadb.QuoteIdentifier(target.Schema) + "." + mariadb.QuoteIdentifier(target.Table)
	defer setup.Execute(ctx, protocol.Command{SQL: "DROP TABLE IF EXISTS " + q})
	for _, sql := range []string{"CREATE TABLE " + q + "(n BIGINT) ENGINE=InnoDB ROW_FORMAT=DYNAMIC", "INSERT INTO " + q + " VALUES (NULL),(NULL),(9007199254740993)"} {
		if response := setup.Execute(ctx, protocol.Command{SQL: sql}); response.Type != "query.result" {
			t.Fatal("could not create the native storage fixture")
		}
	}
	manager := New(mariadb.Open)
	defer manager.Close()
	settings.SessionPurpose = "structure"
	settings.Policy = &protocol.ExecutionPolicy{Environment: "production"}
	submit(t, manager, protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &settings})
	connected := receive(t, manager)
	if connected.Type != "connect.result" || !slices.Contains(connected.Capabilities, protocol.StructureMariaDBStorageConversionCapability) {
		t.Fatal("the authenticated structure owner omitted the storage capability")
	}
	run := func(c protocol.Command) protocol.Response {
		t.Helper()
		c.SessionID, c.RequestID, c.QueryID = connected.SessionID, tableedit.Token(), tableedit.Token()
		submit(t, manager, c)
		timeout := time.NewTimer(30 * time.Second)
		defer timeout.Stop()
		for {
			select {
			case reply, ok := <-manager.Responses():
				if !ok || reply.RequestID != c.RequestID {
					t.Fatal("lost the matching physical storage reply")
				}
				if reply.Type != "query.started" {
					return reply
				}
			case <-timeout.C:
				t.Fatal("physical storage owner timed out")
			}
		}
	}
	request := func(action string, physical tableedit.PhysicalRequest) protocol.Command {
		return protocol.Command{Type: "structure.physical." + action, Structure: &tableedit.Request{Physical: &physical}}
	}
	on := true
	for _, test := range []struct {
		source, destination, options string
		operations                   []string
	}{{"InnoDB", "MyISAM", "ENGINE=MyISAM ROW_FORMAT=FIXED", []string{"onlineIndex", "storageEngine"}},
		{"MyISAM", "InnoDB", "ENGINE=InnoDB ROW_FORMAT=DYNAMIC", []string{"storageEngine"}}} {
		draft := tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{
			Kind: "storageEngine", Engine: test.destination, Algorithm: "COPY", Lock: "EXCLUSIVE"}}
		legacy := run(request("inspect", tableedit.PhysicalRequest{Target: &target}))
		if legacy.Type != "error" && (legacy.Structure == nil || legacy.Structure.Physical == nil ||
			legacy.Structure.Physical.Inspection == nil || slices.Contains(legacy.Structure.Physical.Inspection.Operations, "storageEngine")) {
			t.Fatal("legacy physical inspection projected a scoped storage action")
		}
		if refused := run(request("preview", tableedit.PhysicalRequest{Draft: &draft})); refused.Type != "error" {
			t.Fatal("legacy physical owner prepared COPY without a negotiated inspection")
		}
		inspected := run(request("inspect", tableedit.PhysicalRequest{Target: &target, MariaDBRangeTail: &on, MariaDBRangeTailDrop: &on,
			MariaDBRangeTailSplit: &on, MariaDBStorageConversion: &on}))
		if inspected.Structure == nil || inspected.Structure.Physical == nil || inspected.Structure.Physical.Inspection == nil {
			t.Fatal("scoped inspection failed with existing RANGE flags present")
		}
		observation := inspected.Structure.Physical.Inspection
		if !slices.Equal(observation.Operations, test.operations) || len(observation.Objects) != 1 || observation.Objects[0].StorageEngine != test.source {
			t.Fatal("scoped inspection did not expose only the exact native engine and supported operations")
		}
		preview := run(request("preview", tableedit.PhysicalRequest{Draft: &draft}))
		if preview.Structure == nil || preview.Structure.Physical == nil || preview.Structure.Physical.Plan == nil {
			t.Fatal("scoped physical COPY did not produce a review")
		}
		plan := preview.Structure.Physical.Plan
		want := "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE " + q + " " + test.options + ", ALGORITHM=COPY, LOCK=EXCLUSIVE;"
		if len(plan.SQL) != 1 || plan.SQL[0] != want || plan.TransactionMode != "implicitCommit" || !plan.Destructive {
			t.Fatal("physical COPY review lost its exact SQL, transaction mode or explicit approval")
		}
		invocation := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
		command := request("apply", tableedit.PhysicalRequest{Apply: &invocation})
		approval := run(protocol.Command{Type: "operation.assess", Operations: []protocol.OperationRequest{{Type: command.Type, Structure: &invocation}}})
		if approval.Assessment == nil || approval.Assessment.Decision != "confirm" || approval.Assessment.Authorization == "" {
			t.Fatal("missing exact physical COPY confirmation")
		}
		command.Authorization = approval.Assessment.Authorization
		for _, reply := range []protocol.Response{run(command), run(request("status", tableedit.PhysicalRequest{}))} {
			if reply.Structure == nil || reply.Structure.Physical == nil || reply.Structure.Physical.Outcome == nil {
				t.Fatal("physical owner lost known COPY acknowledgement")
			}
			outcome := reply.Structure.Physical.Outcome
			if outcome.ExecutionID != invocation.ExecutionID || outcome.PlanID != plan.ID || outcome.State != "applied" ||
				!outcome.Reconciled || len(outcome.Observed) != 1 || outcome.Observed[0].StorageEngine != test.destination {
				t.Fatal("original physical owner lost the exact destination receipt")
			}
		}
		if replay := run(command); replay.Category != "policy" {
			t.Fatal("the consumed physical COPY grant could be replayed")
		}
	}
}
