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
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestDuckDBFramedAtomicCreateMigrationRequiresSeparateOwnerAndGrant(t *testing.T) {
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
	if reply := read(); reply.Type != "hello.ack" || !slices.Contains(reply.Capabilities, protocol.DuckDBAtomicCreateMigrationCapability) {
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
		protocol.DuckDBReviewedWriteCapability, protocol.DuckDBAtomicCreateMigrationCapability}
	if ordinary.Type != "connect.result" || !slices.Contains(ordinary.Capabilities, protocol.DuckDBAtomicCreateMigrationCapability) ||
		slices.Contains(ordinary.Capabilities, protocol.StructureMigrationsCapability) || single.Type != "connect.result" ||
		slices.Contains(single.Capabilities, protocol.DuckDBAtomicCreateMigrationCapability) ||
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
		if started.Type != "query.started" || started.SessionID != actor.SessionID || started.QueryID != c.QueryID ||
			reply.Type != c.Type+".result" || reply.SessionID != actor.SessionID || reply.QueryID != c.QueryID || reply.Structure == nil {
			t.Fatalf("atomic terminal was not correlated: %s %s/%s", c.Type, reply.Type, reply.Category)
		}
		return reply
	}
	loaded := execute(load).Structure.Baseline
	if loaded == nil || !loaded.Target.Create || loaded.DuckDBCatalog != "native migration" {
		t.Fatal("dedicated group could not author before its exact absent target")
	}
	bad := protocol.Command{Type: "structure.preview", RequestID: "single-preview", QueryID: "single-query", SessionID: actor.SessionID,
		Structure: &tableedit.Request{BaselineID: loaded.ID, Draft: &contract.Plan.Draft.Objects[0].Draft}}
	send(bad)
	if refused := read(); refused.Type != "error" || refused.Category != "capability" {
		t.Fatal("dedicated grouped owner accepted a single-table plan")
	}
	plan := execute(preview).Structure.Migration.Plan
	if plan == nil || !plan.DuckDBAtomicCreate || plan.Engine != "duckdb" || len(plan.Steps) != 2 {
		t.Fatal("atomic full plan marker or bounded grouping missing")
	}
	for i, step := range plan.Steps {
		if !step.Atomic || !slices.Equal(step.SQL, contract.Plan.Steps[i].SQL) {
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
	if terminal == nil || !terminal.DuckDBAtomicCreate || terminal.State != "applied" || !terminal.ReconciliationRequired ||
		terminal.ExecutionID != invocation.ExecutionID || len(terminal.Steps) != 2 {
		t.Fatal("native group did not deliver an original applied receipt")
	}
	for i, step := range terminal.Steps {
		if step.State != "applied" || len(step.Observed) != 1 || step.Observed[0].Target.Create ||
			step.Observed[0].Target.Table != contract.Plan.Steps[i].Target.Table || !tableedit.IsDigest(step.Observed[0].IdentityDigest) {
			t.Fatal("actual newly created table identity missing")
		}
	}
	cmd.RequestID, cmd.QueryID = "repeat", "repeat-query"
	send(cmd)
	if denied := read(); denied.Type != "error" || denied.Category != "policy" {
		t.Fatal("native group grant was reusable")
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
