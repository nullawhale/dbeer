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

func TestMariaDBFiniteRangeNormalManagerLive(t *testing.T) {
	settings := mariaDBManagerSettings(t)
	settings.User, settings.Password = os.Getenv("DBEER_TEST_MARIADB_ADMIN_USER"), os.Getenv("DBEER_TEST_MARIADB_ADMIN_PASSWORD")
	if settings.User == "" {
		t.Skip("native metadata admin fixture not enabled")
	}
	ctx := context.Background()
	setup, err := mariadb.Open(ctx, settings)
	if err != nil {
		t.Fatal("native finite RANGE fixture unavailable")
	}
	defer setup.Close()
	target := tableedit.Target{Schema: settings.Database, Table: fmt.Sprintf("finite_range_wire_%d", time.Now().UnixNano())}
	q := mariadb.QuoteIdentifier(target.Schema) + "." + mariadb.QuoteIdentifier(target.Table)
	defer setup.Execute(ctx, protocol.Command{SQL: "DROP TABLE IF EXISTS " + q})
	for _, stmt := range []string{"CREATE TABLE " + q + " (id BIGINT PRIMARY KEY, data VARBINARY(8)) ENGINE=InnoDB", "INSERT INTO " + q + " VALUES(-1,X'00FF'),(0,X''),(9,NULL)"} {
		if r := setup.Execute(ctx, protocol.Command{SQL: stmt}); r.Type != "query.result" {
			t.Fatal("native finite RANGE fixture setup failed")
		}
	}
	manager := New(mariadb.Open)
	defer manager.Close()
	settings.SessionPurpose = "structure"
	settings.Policy = &protocol.ExecutionPolicy{Environment: "production"}
	connect := func() string {
		t.Helper()
		submit(t, manager, protocol.Command{Type: "connect", RequestID: tableedit.Token(), Connection: &settings})
		r := receive(t, manager)
		if r.Type != "connect.result" || !slices.Contains(r.Capabilities, protocol.StructureMariaDBFiniteRangeCreateCapability) ||
			!slices.Contains(r.Capabilities, protocol.StructureMariaDBFiniteRangeRemoveCapability) {
			t.Fatal("missing scoped finite RANGE capability")
		}
		return r.SessionID
	}
	run := func(owner string, c protocol.Command) protocol.Response {
		t.Helper()
		c.SessionID, c.RequestID, c.QueryID = owner, tableedit.Token(), tableedit.Token()
		submit(t, manager, c)
		return mariaDBManagerTerminal(t, manager)
	}
	physical := func(kind string, request tableedit.PhysicalRequest) protocol.Command {
		return protocol.Command{Type: "structure.physical." + kind, Structure: &tableedit.Request{Physical: &request}}
	}
	definition := func(name, cutoff string) tableedit.PhysicalPartitionDefinition {
		return tableedit.PhysicalPartitionDefinition{Name: name, Bound: tableedit.PhysicalBound{
			Kind: "range", To: []tableedit.PhysicalValue{{Kind: "integer", Value: &cutoff}},
		}}
	}
	draft := tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{
		Kind: tableedit.MariaDBFiniteRangeCreateOperation, Columns: []string{"id"},
		Definitions: []tableedit.PhysicalPartitionDefinition{definition("lower", "0"), definition("upper", "10")},
	}}
	owner, other := connect(), connect()
	observed := run(owner, physical("inspect", tableedit.PhysicalRequest{Target: &target}))
	if observed.Structure == nil || observed.Structure.Physical.Inspection == nil ||
		!slices.Equal(observed.Structure.Physical.Inspection.Operations, []string{"onlineIndex"}) ||
		observed.Structure.Physical.Inspection.Objects[0].MariaDBFiniteRangeColumn != "" {
		t.Fatal("legacy inspection leaked a new operation or private source")
	}
	preview := physical("preview", tableedit.PhysicalRequest{Draft: &draft})
	if r := run(owner, preview); r.Type != "error" {
		t.Fatal("unmarked inspection granted finite RANGE preview authority")
	}
	opt := true
	allScopes := tableedit.PhysicalRequest{Target: &target, MariaDBFiniteRangeCreate: &opt,
		MariaDBRangeTail: &opt, MariaDBRangeTailDrop: &opt, MariaDBRangeTailSplit: &opt, MariaDBStorageConversion: &opt}
	observed = run(owner, physical("inspect", allScopes))
	if observed.Structure == nil || observed.Structure.Physical.Inspection == nil ||
		!slices.Equal(observed.Structure.Physical.Inspection.Operations, []string{"onlineIndex", tableedit.MariaDBFiniteRangeCreateOperation}) {
		t.Fatal("scoped finite RANGE inspection was unavailable")
	}
	source := observed.Structure.Physical.Inspection.Objects[0]
	if source.MariaDBFiniteRangeColumn != "id" || !tableedit.IsDigest(source.Identity) || len(source.Partitions) != 0 {
		t.Fatal("eligible original native identity missing")
	}
	if r := run(other, preview); r.Type != "error" {
		t.Fatal("inspection authority crossed native owners")
	}
	storageTarget := tableedit.Target{Schema: target.Schema, Table: target.Table + "_storage"}
	storageTable := mariadb.QuoteIdentifier(storageTarget.Schema) + "." + mariadb.QuoteIdentifier(storageTarget.Table)
	defer setup.Execute(ctx, protocol.Command{SQL: "DROP TABLE IF EXISTS " + storageTable})
	if r := setup.Execute(ctx, protocol.Command{SQL: "CREATE TABLE " + storageTable + " (id INT NOT NULL, amount BIGINT DEFAULT NULL) ENGINE=MyISAM ROW_FORMAT=FIXED"}); r.Type != "query.result" {
		t.Fatal("disjoint native storage inspection fixture unavailable")
	}
	allScopes.Target = &storageTarget
	storage := run(other, physical("inspect", allScopes))
	if storage.Structure == nil || storage.Structure.Physical.Inspection == nil ||
		!slices.Equal(storage.Structure.Physical.Inspection.Operations, []string{"storageEngine"}) ||
		storage.Structure.Physical.Inspection.Objects[0].MariaDBFiniteRangeColumn != "" {
		t.Fatal("combined inspection confused the independent storage and finite RANGE witnesses")
	}
	if r := run(other, preview); r.Type != "error" {
		t.Fatal("storage inspection granted finite RANGE authority")
	}
	reviewed := run(owner, preview)
	if reviewed.Structure == nil || reviewed.Structure.Physical.Plan == nil {
		t.Fatal("scoped native review was unavailable")
	}
	plan := reviewed.Structure.Physical.Plan
	if len(plan.Objects) != 1 || !reflect.DeepEqual(plan.Objects[0], source) {
		t.Fatal("preview did not retain exact inspected native identity")
	}
	invocation := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
	request := physical("apply", tableedit.PhysicalRequest{Apply: &invocation})
	if r := run(owner, request); r.Type != "error" || r.Category != "policy" {
		t.Fatal("unconfirmed finite RANGE ALTER was accepted")
	}
	assessed := run(owner, protocol.Command{Type: "operation.assess", Operations: []protocol.OperationRequest{{Type: "structure.physical.apply", Structure: &invocation}}})
	if assessed.Assessment == nil || assessed.Assessment.Decision != "confirm" || assessed.Assessment.Authorization == "" {
		t.Fatal("exact one-use confirmation unavailable")
	}
	request.Authorization = assessed.Assessment.Authorization
	if r := run(other, request); r.Type != "error" {
		t.Fatal("finite RANGE confirmation crossed owners")
	}
	terminal := run(owner, request)
	if terminal.Structure == nil || terminal.Structure.Physical.Outcome == nil {
		t.Fatal("finite RANGE receipt unavailable")
	}
	outcome := terminal.Structure.Physical.Outcome
	if outcome.State != "applied" || outcome.ExecutionID != invocation.ExecutionID || outcome.PlanID != invocation.PlanID ||
		!outcome.Reconciled || len(outcome.Observed) != 1 || outcome.Observed[0].Identity == source.Identity ||
		len(outcome.Observed[0].Partitions) != 2 || outcome.Observed[0].MariaDBFiniteRangeColumn != "" {
		t.Fatalf("acknowledgement or exact lock-held result was not retained: state=%s steps=%+v reconciled=%t objects=%d refresh=%q",
			outcome.State, outcome.Steps, outcome.Reconciled, len(outcome.Observed), outcome.RefreshError)
	}
	if r := run(owner, request); r.Type != "error" || r.Category != "policy" {
		t.Fatal("finite RANGE confirmation was replayable")
	}
	for _, kind := range []string{"status", "reconcile"} {
		r := run(owner, physical(kind, tableedit.PhysicalRequest{}))
		if r.Structure == nil || !reflect.DeepEqual(r.Structure.Physical.Outcome, outcome) {
			t.Fatal("original owner lost its lock-held receipt")
		}
	}

	remove := tableedit.PhysicalDraft{Version: 1, Target: target, Intent: tableedit.PhysicalIntent{Kind: tableedit.MariaDBFiniteRangeRemoveOperation}}
	removePreview := physical("preview", tableedit.PhysicalRequest{Draft: &remove})
	legacyTail := run(owner, physical("inspect", tableedit.PhysicalRequest{Target: &target, MariaDBRangeTail: &opt}))
	if legacyTail.Structure == nil || legacyTail.Structure.Physical.Inspection == nil ||
		!slices.Equal(legacyTail.Structure.Physical.Inspection.Operations, []string{tableedit.MariaDBRangeTailOperation}) {
		t.Fatal("legacy RANGE inspection leaked the new removal")
	}
	if r := run(owner, removePreview); r.Type != "error" {
		t.Fatal("legacy RANGE inspection granted native inverse authority")
	}
	allScopes.Target, allScopes.MariaDBFiniteRangeRemove = &target, &opt
	reverse := run(owner, physical("inspect", allScopes))
	if reverse.Structure == nil || reverse.Structure.Physical.Inspection == nil || !slices.Equal(reverse.Structure.Physical.Inspection.Operations, []string{
		tableedit.MariaDBRangeTailOperation, tableedit.MariaDBRangeTailDropOperation, tableedit.MariaDBRangeTailSplitOperation, tableedit.MariaDBFiniteRangeRemoveOperation,
	}) {
		t.Fatal("combined inspection omitted native inverse or changed a tail scope")
	}
	partitioned := reverse.Structure.Physical.Inspection.Objects[0]
	if partitioned.Identity != outcome.Observed[0].Identity || partitioned.Fingerprint != outcome.Observed[0].Fingerprint {
		t.Fatal("scoped removal did not capture the partitioned dictionary lineage")
	}
	if r := run(other, removePreview); r.Type != "error" {
		t.Fatal("finite RANGE removal inspection crossed native owners")
	}
	reviewed = run(owner, removePreview)
	if reviewed.Structure == nil || reviewed.Structure.Physical.Plan == nil {
		t.Fatal("scoped native removal review unavailable")
	}
	plan = reviewed.Structure.Physical.Plan
	if len(plan.Objects) != 1 || plan.Objects[0].Identity != partitioned.Identity || len(plan.SQL) != 1 ||
		plan.SQL[0] != "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE "+q+" ALGORITHM=COPY, LOCK=EXCLUSIVE REMOVE PARTITIONING;" {
		t.Fatal("native removal review did not bind its exact inspected target and COPY")
	}
	invocation = tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: tableedit.Token()}
	request = physical("apply", tableedit.PhysicalRequest{Apply: &invocation})
	if r := run(owner, request); r.Type != "error" || r.Category != "policy" {
		t.Fatal("native removal did not require confirmation")
	}
	assessed = run(owner, protocol.Command{Type: "operation.assess", Operations: []protocol.OperationRequest{{Type: "structure.physical.apply", Structure: &invocation}}})
	if assessed.Assessment == nil || assessed.Assessment.Decision != "confirm" || assessed.Assessment.Authorization == "" {
		t.Fatal("native removal exact confirmation unavailable")
	}
	request.Authorization = assessed.Assessment.Authorization
	terminal = run(owner, request)
	if terminal.Structure == nil || terminal.Structure.Physical.Outcome == nil {
		t.Fatal("native removal receipt unavailable")
	}
	outcome = terminal.Structure.Physical.Outcome
	if outcome.State != "applied" || outcome.ExecutionID != invocation.ExecutionID || outcome.PlanID != invocation.PlanID ||
		!outcome.Reconciled || len(outcome.Observed) != 1 || outcome.Observed[0].Identity == partitioned.Identity ||
		len(outcome.Observed[0].Partitions) != 0 {
		t.Fatal("native removal lost its original acknowledgement or lock-held result")
	}
	if r := run(owner, request); r.Type != "error" || r.Category != "policy" {
		t.Fatal("native inverse was replayable")
	}
	for _, kind := range []string{"status", "reconcile"} {
		r := run(owner, physical(kind, tableedit.PhysicalRequest{}))
		if r.Structure == nil || !reflect.DeepEqual(r.Structure.Physical.Outcome, outcome) {
			t.Fatal("exact native removal receipt changed after apply")
		}
	}
}
