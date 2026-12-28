//go:build cgo && darwin && arm64

package main

import (
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"

	"dbeer/helper/internal/duckdb"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestDuckDBFramedAtomicCreateMigrationRequiresSeparateOwnerAndGrant(t *testing.T) {
	t.Run("create", func(t *testing.T) { testDuckDBFramedAtomicCreateMigration(t, false) })
	if duckdb.AtomicCreateAppendAvailable() {
		t.Run("create-and-append", func(t *testing.T) { testDuckDBFramedAtomicCreateMigration(t, true) })
	}
}

func testDuckDBFramedAtomicCreateMigration(t *testing.T, mixed bool) {
	path := filepath.Join(t.TempDir(), "native migration.duckdb")
	fixture, err := sql.Open("duckdb", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fixture.Close() })
	if _, err := fixture.ExecContext(t.Context(), `CREATE TABLE sentinel(id BIGINT PRIMARY KEY, value BIGINT);
		INSERT INTO sentinel VALUES (9223372036854775807,NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := fixture.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../../protocol/fixtures/duckdb-atomic-create-migration-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var contract struct {
		Load, Preview json.RawMessage
		Plan          tableedit.MigrationPlan
		Typed         struct {
			Drafts []tableedit.Draft
			SQL    []string
			Risk   string
		}
		Mixed struct {
			Load                  json.RawMessage
			AppendObject          tableedit.MigrationObject
			SQL, Risk, AppendRisk string
		}
		Group struct {
			AdditionalObjects []tableedit.MigrationObject
		}
		After struct {
			Capability    string
			Prerequisites [][]string
			Order         []string
		}
		Columns struct {
			Capability, Risk    string
			DuckDBAppendColumns []tableedit.Column
			SQL                 []string
		}
	}
	if err := json.Unmarshal(raw, &contract); err != nil {
		t.Fatal(err)
	}
	load, err := protocol.ParseCommand(contract.Load)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := protocol.ParseCommand(contract.Preview)
	if err != nil {
		t.Fatal(err)
	}
	for i, draft := range contract.Typed.Drafts {
		preview.Structure.Migration.Draft.Objects[i].Draft = draft
	}
	if mixed {
		preview.Structure.Migration.Draft.Objects[1] = contract.Mixed.AppendObject
	}
	input, writer := io.Pipe()
	reader, output := io.Pipe()
	defer input.Close()
	defer writer.Close()
	defer reader.Close()
	defer output.Close()
	ended := make(chan error, 1)
	go func() { ended <- run(input, output) }()
	encoder, decoder := json.NewEncoder(writer), json.NewDecoder(reader)
	replies := make(chan protocol.Response, 4)
	go func() {
		defer close(replies)
		for {
			var response protocol.Response
			if decoder.Decode(&response) != nil {
				return
			}
			select {
			case replies <- response:
			case <-t.Context().Done():
				return
			}
		}
	}()
	send := func(command protocol.Command) {
		t.Helper()
		if err := encoder.Encode(command); err != nil {
			t.Fatal(err)
		}
	}
	read := func() protocol.Response {
		t.Helper()
		select {
		case response, ok := <-replies:
			if !ok {
				t.Fatal("native helper closed")
			}
			return response
		case <-time.After(8 * time.Second):
			t.Fatal("native atomic migration did not settle")
			return protocol.Response{}
		}
	}
	send(protocol.Command{Type: "hello", RequestID: "hello", ProtocolVersion: protocol.Version})
	if reply := read(); reply.Type != "hello.ack" || !slices.Contains(reply.Capabilities, protocol.DuckDBAtomicCreateMigrationCapability) ||
		!slices.Contains(reply.Capabilities, protocol.DuckDBAtomicCreateGroupCapability) ||
		!slices.Contains(reply.Capabilities, protocol.DuckDBStructureInspectionCapability) ||
		contract.After.Capability != protocol.DuckDBAtomicMigrationAfterCapability || !slices.Contains(reply.Capabilities, contract.After.Capability) ||
		contract.Columns.Capability != protocol.DuckDBAtomicMigrationColumnsCapability ||
		slices.Contains(reply.Capabilities, contract.Columns.Capability) != duckdb.AtomicCreateAppendAvailable() ||
		slices.Contains(reply.Capabilities, protocol.DuckDBAtomicCreateAppendGroupCapability) != duckdb.AtomicCreateAppendAvailable() ||
		slices.Contains(reply.Capabilities, protocol.DuckDBAtomicCreateAppendCapability) != duckdb.AtomicCreateAppendAvailable() {
		t.Fatal("helper did not negotiate exact atomic CREATE capability")
	}
	settings := protocol.Connection{Engine: "duckdb", SSLMode: "disable",
		DuckDB: &protocol.DuckDBSettings{Path: path}, Policy: &protocol.ExecutionPolicy{Environment: "development", ReadOnly: true}}
	connect := func(id, purpose string) protocol.Response {
		t.Helper()
		settings.SessionPurpose = purpose
		send(protocol.Command{Type: "connect", RequestID: id, Connection: &settings})
		return read()
	}
	if denied := connect("read-only", protocol.DuckDBAtomicCreateMigrationPurpose); denied.Type != "error" {
		t.Fatal("read-only connection acquired atomic CREATE authority")
	}
	settings.Policy.ReadOnly, settings.DuckDB.ReviewedWrites = false, true
	ordinary := connect("ordinary", "")
	single := connect("single", "structure")
	actor := connect("migration", protocol.DuckDBAtomicCreateMigrationPurpose)
	want := []string{"cancel", "executionPolicy", "operationAssessment", tableedit.Capability,
		protocol.DuckDBReviewedWriteCapability, protocol.DuckDBAtomicCreateMigrationCapability,
		protocol.DuckDBTypedStructureCreateCapability, protocol.DuckDBAtomicCreateGroupCapability}
	if duckdb.AtomicCreateAppendAvailable() {
		want = append(want, protocol.DuckDBAtomicCreateAppendCapability)
	}
	if ordinary.Type != "connect.result" || !slices.Contains(ordinary.Capabilities, protocol.DuckDBAtomicCreateMigrationCapability) ||
		!slices.Contains(ordinary.Capabilities, protocol.DuckDBAtomicCreateGroupCapability) ||
		!slices.Contains(ordinary.Capabilities, contract.After.Capability) || slices.Contains(single.Capabilities, contract.After.Capability) ||
		slices.Contains(ordinary.Capabilities, contract.Columns.Capability) != duckdb.AtomicCreateAppendAvailable() ||
		slices.Contains(single.Capabilities, contract.Columns.Capability) ||
		slices.Contains(ordinary.Capabilities, protocol.DuckDBAtomicCreateAppendCapability) != duckdb.AtomicCreateAppendAvailable() ||
		slices.Contains(ordinary.Capabilities, protocol.DuckDBAtomicCreateAppendGroupCapability) != duckdb.AtomicCreateAppendAvailable() ||
		slices.Contains(ordinary.Capabilities, protocol.StructureMigrationsCapability) || single.Type != "connect.result" ||
		slices.Contains(single.Capabilities, protocol.DuckDBAtomicCreateMigrationCapability) ||
		slices.Contains(single.Capabilities, protocol.DuckDBAtomicCreateAppendCapability) ||
		slices.Contains(single.Capabilities, protocol.DuckDBAtomicCreateAppendGroupCapability) ||
		actor.Type != "connect.result" || actor.SessionID == ordinary.SessionID || actor.TransactionStatus != "idle" || !slices.Equal(actor.Capabilities, want) {
		t.Fatal("normal, single-create and atomic scopes were mixed")
	}
	for _, owner := range []protocol.Response{ordinary, single} {
		wrong := preview
		wrong.SessionID, wrong.RequestID, wrong.QueryID = owner.SessionID, "wrong-"+owner.RequestID, "wrong-query-"+owner.RequestID
		send(wrong)
		if refused := read(); refused.Type != "error" || refused.Category != "capability" {
			t.Fatal("outside owner could prepare a grouped review")
		}
	}
	load.SessionID, preview.SessionID = actor.SessionID, actor.SessionID
	execute := func(c protocol.Command) protocol.Response {
		t.Helper()
		send(c)
		started, reply := read(), read()
		if started.Type != "query.started" || started.SessionID != c.SessionID || started.QueryID != c.QueryID ||
			reply.Type != c.Type+".result" || reply.SessionID != c.SessionID || reply.QueryID != c.QueryID || reply.Structure == nil {
			t.Fatalf("atomic terminal was not correlated: %s %s/%s", c.Type, reply.Type, reply.Category)
		}
		return reply
	}
	loaded := execute(load).Structure.Baseline
	if loaded == nil || !loaded.Target.Create || loaded.DuckDBCatalog != "native migration" {
		t.Fatal("dedicated group could not author before its exact absent target")
	}
	var existing *tableedit.Baseline
	if mixed {
		appendLoad, err := protocol.ParseCommand(contract.Mixed.Load)
		if err != nil {
			t.Fatal(err)
		}
		appendLoad.SessionID = actor.SessionID
		existing = execute(appendLoad).Structure.Baseline
		if existing == nil || existing.Target != contract.Mixed.AppendObject.Target || len(existing.Columns) != 2 ||
			!tableedit.IsDigest(existing.DuckDBColumnAppendTableIdentity) {
			t.Fatal("dedicated mixed migration could not load the existing source")
		}
	}
	bad := protocol.Command{Type: "structure.preview", RequestID: "single-preview", QueryID: "single-query", SessionID: actor.SessionID,
		Structure: &tableedit.Request{BaselineID: loaded.ID, Draft: &contract.Plan.Draft.Objects[0].Draft}}
	send(bad)
	if refused := read(); refused.Type != "error" || refused.Category != "capability" {
		t.Fatal("dedicated grouped owner accepted a single-table plan")
	}
	graph := *preview.Structure.Migration.Draft
	graph.Objects = append(slices.Clone(graph.Objects), contract.Group.AdditionalObjects...)
	if len(contract.After.Prerequisites) != len(graph.Objects) || len(contract.After.Order) != len(graph.Objects) {
		t.Fatal("invalid migration order fixture")
	}
	for i := range graph.Objects {
		graph.Objects[i].After = contract.After.Prerequisites[i]
	}
	graphPreview := preview
	graphPreview.RequestID, graphPreview.QueryID = "ordered", "ordered-query"
	graphPreview.Structure = &tableedit.Request{Migration: &tableedit.MigrationRequest{Draft: &graph}}
	ordered := execute(graphPreview).Structure.Migration.Plan
	if ordered == nil || len(ordered.Steps) != len(graph.Objects) || len(ordered.Baselines) != len(graph.Objects) {
		t.Fatal("missing ordered plan")
	}
	for i, step := range ordered.Steps {
		if step.ObjectID != contract.After.Order[i] || step.Target != ordered.Baselines[i].Target ||
			ordered.Draft.Objects[i].ID != graph.Objects[i].ID || !slices.Equal(ordered.Draft.Objects[i].After, graph.Objects[i].After) {
			t.Fatal("the plan changed the authored graph or the deterministic execution order")
		}
	}
	previous := tableedit.Apply{PlanID: ordered.ID, Digest: ordered.Digest, ExecutionID: "previous"}
	send(protocol.Command{Type: "operation.assess", RequestID: "previous-assess", QueryID: "previous-assess-query", SessionID: actor.SessionID,
		Operations: []protocol.OperationRequest{{Type: "structure.migration.apply", Structure: &previous}}})
	grant := read().Assessment
	if grant == nil || grant.Authorization == "" {
		t.Fatal("ordered plan could not be reviewed")
	}
	// Removing a redundant edge leaves the SQL unchanged and still requires a new review.
	graph.Objects[0].After = graph.Objects[0].After[:1]
	graphPreview.RequestID, graphPreview.QueryID = "changed", "changed-query"
	updated := execute(graphPreview).Structure.Migration.Plan
	if updated == nil || updated.ID == previous.PlanID || updated.Digest == previous.Digest {
		t.Fatal("editing prerequisites reused a reviewed plan")
	}
	send(protocol.Command{Type: "structure.migration.apply", RequestID: "stale", QueryID: "stale-query", SessionID: actor.SessionID,
		Authorization: grant.Authorization, Structure: &tableedit.Request{Migration: &tableedit.MigrationRequest{Apply: &previous}}})
	if denied := read(); denied.Type != "error" || denied.Category != "policy" || !denied.SQLNotExecuted {
		t.Fatal("an old grant reached DDL after a change to the graph")
	}
	if mixed {
		graph.Objects = []tableedit.MigrationObject{contract.Mixed.AppendObject}
		graph.Objects[0].DuckDBAppendColumns = contract.Columns.DuckDBAppendColumns
		graphPreview.RequestID, graphPreview.QueryID = "columns", "columns-query"
		columns := execute(graphPreview).Structure.Migration.Plan
		if columns == nil || len(columns.Baselines) != 1 || len(columns.Steps) != 1 ||
			!slices.Equal(columns.Steps[0].SQL, append([]string{contract.Mixed.SQL}, contract.Columns.SQL...)) ||
			!slices.Equal(columns.Steps[0].Risks, []string{contract.Mixed.AppendRisk, contract.Columns.Risk}) ||
			columns.Baselines[0].DuckDBColumnAppendTableIdentity != existing.DuckDBColumnAppendTableIdentity {
			t.Fatal("the ordered appends lost their SQL, risk or exact shared baseline")
		}
	}
	plan := execute(preview).Structure.Migration.Plan
	if plan == nil || plan.DuckDBAtomicCreate == mixed || plan.DuckDBAtomicCreateAppend != mixed ||
		plan.Engine != "duckdb" || len(plan.Steps) != 2 || mixed && !slices.Equal(plan.Risks, []string{contract.Mixed.Risk}) {
		t.Fatal("atomic full plan marker or bounded grouping missing")
	}
	if mixed && (len(plan.Baselines) != 2 ||
		plan.Baselines[1].DuckDBColumnAppendTableIdentity != existing.DuckDBColumnAppendTableIdentity ||
		plan.Baselines[1].Fingerprint != existing.Fingerprint) {
		t.Fatal("mixed preview omitted the exact existing table proof from its wire baseline")
	}
	for i, step := range plan.Steps {
		sql, risk := contract.Typed.SQL[i], contract.Typed.Risk
		if mixed && i == 1 {
			sql, risk = contract.Mixed.SQL, contract.Mixed.AppendRisk
		}
		if !step.Atomic || !slices.Equal(step.SQL, []string{sql}) || !slices.Equal(step.Risks, []string{risk}) {
			t.Fatal("native preview differs from the exact shared qualified SQL")
		}
	}
	invocation := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: "grouped-apply"}
	cmd := protocol.Command{Type: "structure.migration.apply", RequestID: "unconfirmed", QueryID: "unconfirmed-query", SessionID: actor.SessionID,
		Structure: &tableedit.Request{Migration: &tableedit.MigrationRequest{Apply: &invocation}}}
	send(cmd)
	if denied := read(); denied.Type != "error" || denied.Category != "policy" || !denied.SQLNotExecuted {
		t.Fatal("unconfirmed group reached native DDL")
	}
	send(protocol.Command{Type: "operation.assess", RequestID: "assess", QueryID: "assess-query", SessionID: actor.SessionID,
		Operations: []protocol.OperationRequest{{Type: "structure.migration.apply", Structure: &invocation}}})
	assessment := read()
	if assessment.Assessment == nil || assessment.Assessment.Authorization == "" {
		t.Fatal("dedicated group did not obtain one-use review grant")
	}
	cmd.RequestID, cmd.QueryID, cmd.Authorization = "apply", "apply-query", assessment.Assessment.Authorization
	terminal := execute(cmd).Structure.Migration.Outcome
	if terminal == nil || terminal.DuckDBAtomicCreate == mixed || terminal.DuckDBAtomicCreateAppend != mixed ||
		terminal.State != "applied" || !terminal.ReconciliationRequired ||
		terminal.ExecutionID != invocation.ExecutionID || len(terminal.Steps) != 2 {
		t.Fatal("native group did not deliver an original applied receipt")
	}
	for i, step := range terminal.Steps {
		if step.State != "applied" || len(step.Observed) != 1 || step.Observed[0].Target.Create ||
			step.Observed[0].Target.Table != plan.Steps[i].Target.Table || !tableedit.IsDigest(step.Observed[0].IdentityDigest) {
			t.Fatal("actual migration table identity missing")
		}
		if mixed && i == 1 && (step.Observed[0].IdentityDigest != existing.DuckDBColumnAppendTableIdentity ||
			step.Observed[0].Fingerprint == existing.Fingerprint) {
			t.Fatal("append observation detached from the reviewed native table")
		}
	}
	cmd.RequestID, cmd.QueryID = "repeat", "repeat-query"
	send(cmd)
	if denied := read(); denied.Type != "error" || denied.Category != "policy" {
		t.Fatal("native group grant was reusable")
	}
	// Inspect on the original owner and a different retained structure owner.
	// Neither observation can change the original execution receipt.
	var info syscall.Stat_t
	if err := syscall.Lstat(path, &info); err != nil {
		t.Fatal(err)
	}
	observation := tableedit.DuckDBInspection{
		PlanID: plan.ID, ExecutionID: terminal.ExecutionID, Device: strconv.FormatUint(uint64(uint32(info.Dev)), 10),
		Inode: strconv.FormatUint(info.Ino, 10), Tables: []string{plan.Steps[0].Target.Table, plan.Steps[1].Target.Table},
	}
	inspect := protocol.Command{Type: "structure.migration.reconcile", RequestID: "inspect", QueryID: "inspect-query", SessionID: actor.SessionID,
		Structure: &tableedit.Request{Migration: &tableedit.MigrationRequest{DuckDBInspection: &observation}}}
	result := execute(inspect).Structure.Migration
	if result.Outcome != nil || result.Draft != nil || result.Plan != nil || result.DuckDBInspection == nil ||
		len(result.DuckDBInspection.Objects) != 2 || result.DuckDBInspection.Objects[0].Definition == nil ||
		result.DuckDBInspection.Objects[1].Definition == nil || !reflect.DeepEqual(result.DuckDBInspection.Request, observation) {
		t.Fatal("typed migration inspection missing")
	}
	for _, outside := range []protocol.Response{single, ordinary} {
		inspect.SessionID, inspect.RequestID, inspect.QueryID = outside.SessionID, "inspect-"+outside.RequestID, "inspect-query-"+outside.RequestID
		send(inspect)
		if refused := read(); refused.Type != "error" || refused.Category != "capability" {
			t.Fatal("group inspection on wrong owner")
		}
	}
	observation.Tables = observation.Tables[:1]
	inspect.SessionID, inspect.RequestID, inspect.QueryID = single.SessionID, "inspection-single", "inspect-one"
	one := execute(inspect).Structure.Migration.DuckDBInspection
	if one == nil || len(one.Objects) != 1 || !reflect.DeepEqual(one.Objects[0], result.DuckDBInspection.Objects[0]) {
		t.Fatal("single inspection differs")
	}
	status := protocol.Command{Type: "structure.migration.status", RequestID: "status", QueryID: "status-query", SessionID: actor.SessionID,
		Structure: &tableedit.Request{Migration: &tableedit.MigrationRequest{}}}
	if outcome := execute(status).Structure.Migration.Outcome; !reflect.DeepEqual(outcome, terminal) {
		t.Fatal("original group receipt changed after Status")
	}
	send(protocol.Command{Type: "shutdown", RequestID: "shutdown"})
	if reply := read(); reply.Type != "shutdown.ack" {
		t.Fatal("could not close the framed atomic helper")
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
}
