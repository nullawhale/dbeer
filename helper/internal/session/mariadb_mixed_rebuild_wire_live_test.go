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

func TestMariaDBManagerReviewedMixedRebuildLive(t *testing.T) {
	testMariaDBManagerMixedLayout(t, false)
}

func TestMariaDBManagerReviewedMixedReorderLive(t *testing.T) {
	testMariaDBManagerMixedLayout(t, true)
}

func testMariaDBManagerMixedLayout(t *testing.T, reorder bool) {
	t.Helper()
	settings := mariaDBManagerSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("native metadata admin fixture not enabled")
	}
	ctx := context.Background()
	setup, err := mariadb.Open(ctx, settings)
	if err != nil {
		t.Fatal("native setup owner unavailable")
	}
	defer setup.Close()
	target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("g1_mixed_wire_%d", time.Now().UnixNano())}
	q := mariadb.QuoteIdentifier(target.Schema) + "." + mariadb.QuoteIdentifier(target.Table)
	defer setup.Execute(ctx, protocol.Command{SQL: "DROP TABLE IF EXISTS " + q})
	for _, statement := range []string{
		"CREATE TABLE " + q + " (id INT PRIMARY KEY, label VARCHAR(40) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT NULL, notes TEXT CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci DEFAULT NULL, b VARBINARY(16) DEFAULT NULL, amount DECIMAL(50,20), KEY amount_index(amount)) ENGINE=InnoDB ROW_FORMAT=DYNAMIC DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci",
		"INSERT INTO " + q + " VALUES (1,_utf8mb4 0xF09F8C8D0020,_utf8mb4 0xE282AC,X'00FF',123456789012345678901234567890.12345678901234567890),(2,NULL,'',X'',NULL)",
	} {
		if reply := setup.Execute(ctx, protocol.Command{SQL: statement}); reply.Type != "query.result" {
			t.Fatal("native mixed fixture setup failed")
		}
	}
	manager := New(mariadb.Open)
	defer manager.Close()
	submit(t, manager, protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &settings})
	generic := receive(t, manager)
	if generic.Type != "connect.result" || slices.Contains(generic.Capabilities, protocol.StructureMariaDBMixedRebuildCapability) ||
		slices.Contains(generic.Capabilities, protocol.StructureMariaDBMixedReorderCapability) {
		t.Fatal("ordinary SQL owner advertised the dedicated actuator")
	}
	settings.SessionPurpose = "structure"
	settings.Policy = &protocol.ExecutionPolicy{Environment: "production"}
	submit(t, manager, protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &settings})
	owner := receive(t, manager)
	if owner.Type != "connect.result" || !slices.Contains(owner.Capabilities, protocol.StructureMariaDBMixedRebuildCapability) ||
		!slices.Contains(owner.Capabilities, protocol.StructureMariaDBMixedReorderCapability) ||
		slices.Contains(owner.Capabilities, protocol.StructureReconstructionCapability) {
		t.Fatal("dedicated owner capabilities widened the generic reconstruction surface")
	}
	run := func(c protocol.Command) protocol.Response {
		t.Helper()
		c.SessionID, c.RequestID, c.QueryID = owner.SessionID, tableedit.Token(), tableedit.Token()
		submit(t, manager, c)
		if c.Type == "structure.apply" && c.Authorization != "" {
			// The native WRITE lock can wait five seconds before the exact row proof.
			return mariaDBManagerTerminalWithin(t, manager, 10*time.Second)
		}
		return mariaDBManagerTerminal(t, manager)
	}
	load := func(opted bool) *tableedit.Baseline {
		t.Helper()
		reply := run(protocol.Command{Type: "structure.load", Structure: &tableedit.Request{Target: &target, ObserveMariaDBNumericRebuild: true, ObserveMariaDBMixedRebuild: opted}})
		if reply.Structure == nil || reply.Structure.Baseline == nil || reply.Structure.Baseline.MariaDBMixedRebuildAvailable != opted ||
			reply.Structure.Baseline.MariaDBNumericRebuildAvailable {
			t.Fatal("wire eligibility escaped the exact dedicated observation")
		}
		return reply.Structure.Baseline
	}
	b := load(false)
	draft := tableedit.Draft{AuthoringVersion: 5, Reconstruct: !reorder, AllowDestructive: true, MariaDBMixedRebuild: true}
	statement := "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE " + q
	if reorder {
		draft.ColumnOrder = []string{"id", "b", "label", "notes", "amount"}
		statement += " MODIFY COLUMN `b` varbinary(16) DEFAULT NULL AFTER `id`,"
	}
	statement += " FORCE, ALGORITHM=INPLACE, LOCK=NONE;"
	preview := func() protocol.Response {
		return run(protocol.Command{Type: "structure.preview", Structure: &tableedit.Request{Draft: &draft, BaselineID: b.ID}})
	}
	if refused := preview(); refused.Type != "error" || refused.Category != "unsupported" {
		t.Fatal("a markerless load authorized mixed FORCE")
	}
	b = load(true)
	draft.MariaDBMixedRebuild = false
	if refused := preview(); refused.Type != "error" {
		t.Fatal("the numeric command inherited mixed authority")
	}
	draft.MariaDBMixedRebuild = true
	reviewed := preview()
	if reviewed.Structure == nil || reviewed.Structure.Plan == nil || len(reviewed.Structure.Plan.SQL) != 1 ||
		reviewed.Structure.Plan.SQL[0] != statement {
		t.Fatal("scoped owner failed to preview the exact native rebuild")
	}
	plan := reviewed.Structure.Plan
	execution := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
	assessed := run(protocol.Command{Type: "operation.assess", Operations: []protocol.OperationRequest{{Type: "structure.apply", Structure: &execution}}})
	if assessed.Assessment == nil || assessed.Assessment.Decision != "confirm" || assessed.Assessment.Authorization == "" {
		t.Fatal("reviewed native FORCE did not receive exact authorization")
	}
	command := protocol.Command{Type: "structure.apply", Authorization: assessed.Assessment.Authorization, Structure: &tableedit.Request{Apply: &execution}}
	for _, reply := range []protocol.Response{run(command), run(protocol.Command{Type: "structure.status", Structure: &tableedit.Request{}})} {
		if reply.Structure == nil || reply.Structure.Outcome == nil || reply.Structure.Outcome.State != "applied" ||
			reply.Structure.Outcome.ExecutionID != execution.ExecutionID || reply.Structure.Outcome.Observed == nil ||
			(reply.Structure.Outcome.Observed.Fingerprint != b.Fingerprint) != reorder || reply.Structure.Outcome.Observed.MariaDBMixedRebuildAvailable {
			t.Fatal("original owner lost the exact native observation or projected fresh authoring scope")
		}
		if reorder {
			var observed []string
			for _, column := range reply.Structure.Outcome.Observed.Columns {
				observed = append(observed, column.Name)
			}
			if !slices.Equal(observed, draft.ColumnOrder) {
				t.Fatal("original owner lost the reviewed column order")
			}
		}
	}
	if replay := run(command); replay.Category != "policy" {
		t.Fatal("native mixed FORCE authorization could be replayed")
	}
}
