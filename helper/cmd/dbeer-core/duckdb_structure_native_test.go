//go:build cgo && darwin && arm64

package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"dbeer/helper/internal/duckdb"
	"dbeer/helper/internal/exportfile"
	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestDuckDBFramedReviewedStructureCreateRequiresDedicatedOriginalOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "native schema.duckdb")
	settings := protocol.Connection{Engine: "duckdb", SSLMode: "disable", DuckDB: &protocol.DuckDBSettings{Path: path}}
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
			var reply json.RawMessage
			if err := decoder.Decode(&reply); err != nil {
				return
			}
			var response protocol.Response
			if err := json.Unmarshal(reply, &response); err != nil {
				t.Logf("native response did not decode: %v; %s", err, reply)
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
		case reply, open := <-replies:
			if !open {
				t.Fatal("native helper closed")
			}
			return reply
		case <-time.After(5 * time.Second):
			t.Fatal("native structure did not settle")
			return protocol.Response{}
		}
	}
	send(protocol.Command{Type: "hello", RequestID: "hello", ProtocolVersion: protocol.Version})
	hello := read()
	if hello.Type != "hello.ack" || !slices.Contains(hello.Capabilities, protocol.DuckDBStructureCreateCapability) ||
		!slices.Contains(hello.Capabilities, protocol.DuckDBTypedStructureCreateCapability) ||
		!slices.Contains(hello.Capabilities, protocol.DuckDBSchemaWatchCapability) {
		t.Fatal("native CREATE TABLE capability was not negotiated")
	}
	if slices.Contains(hello.Capabilities, protocol.DuckDBReviewedForeignKeyCapability) != duckdb.ReviewedForeignKeyAvailable() {
		t.Fatal("hello did not bind reviewed foreign keys to native descriptor locking")
	}
	send(protocol.Command{Type: "duckdb.create", RequestID: "file", Connection: &settings})
	if reply := read(); reply.Type != "duckdb.create.result" {
		t.Fatal("could not create a disposable DuckDB file", reply.Category)
	}
	watchSettings := settings
	watchSettings.DuckDB = &protocol.DuckDBSettings{Path: path}
	watchSettings.SessionPurpose = protocol.DuckDBSchemaWatchPurpose
	watchSettings.DuckDBSchemaWatchSource = "unknown"
	watchSettings.Policy = &protocol.ExecutionPolicy{Environment: "development", ReadOnly: true}
	send(protocol.Command{Type: "connect", RequestID: "unowned-watch", Connection: &watchSettings})
	if refusal := read(); refusal.Type != "error" || refusal.Category != "capability" {
		t.Fatal("observation opened a standalone managed file")
	}
	settings.SessionPurpose = "structure"
	send(protocol.Command{Type: "connect", RequestID: "readonly", Connection: &settings})
	if reply := read(); reply.Type != "error" || len(reply.Capabilities) != 0 {
		t.Fatal("read-only profile acquired a writable dedicated owner")
	}
	settings.DuckDB.ReviewedWrites = true
	settings.Policy = &protocol.ExecutionPolicy{Environment: "development"}
	send(protocol.Command{Type: "connect", RequestID: "dedicated", Connection: &settings})
	owner := read()
	wantCaps := []string{"cancel", "executionPolicy", "operationAssessment", tableedit.Capability,
		protocol.DuckDBReviewedWriteCapability, protocol.DuckDBStructureCreateCapability, protocol.DuckDBTypedStructureCreateCapability}
	if owner.Type != "connect.result" || owner.TransactionStatus != "idle" || !slices.Equal(owner.Capabilities, wantCaps) {
		t.Fatalf("dedicated owner exposed an unrelated capability: %s / %v", owner.Type, owner.Capabilities)
	}
	settings.SessionPurpose = ""
	send(protocol.Command{Type: "connect", RequestID: "ordinary", Connection: &settings})
	peer := read()
	if peer.Type != "connect.result" || !slices.Contains(peer.Capabilities, protocol.DuckDBStructureCreateCapability) ||
		!slices.Contains(peer.Capabilities, protocol.DuckDBTypedStructureCreateCapability) || slices.Contains(peer.Capabilities, tableedit.Capability) {
		t.Fatal("ordinary managed owner failed to negotiate dedicated entry point")
	}
	if slices.Contains(peer.Capabilities, protocol.DuckDBReviewedForeignKeyCapability) != duckdb.ReviewedForeignKeyAvailable() {
		t.Fatal("ordinary managed owner did not match the helper's reviewed foreign-key capability")
	}
	watchSettings.DuckDBSchemaWatchSource = peer.SessionID
	send(protocol.Command{Type: "connect", RequestID: "watch", Connection: &watchSettings})
	watcher := read()
	if watcher.Type != "connect.result" || !slices.Equal(watcher.Capabilities,
		[]string{"cancel", protocol.SchemaObservationCapability, protocol.DuckDBSchemaWatchCapability}) {
		t.Fatalf("observer admitted a different owner or capability: %s %s %v", watcher.Type, watcher.Category, watcher.Capabilities)
	}
	send(protocol.Command{Type: "execute", RequestID: "watch-raw", QueryID: "watch-raw", SessionID: watcher.SessionID, SQL: "SELECT 1"})
	if refusal := read(); refusal.Type != "error" || refusal.Category != "capability" || !refusal.SQLNotExecuted {
		t.Fatal("dedicated observer admitted arbitrary SQL")
	}
	folder, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	exportPath := filepath.Join(folder, "watch.parquet")
	destination, err := exportfile.CaptureDestination(exportPath)
	if err != nil {
		t.Fatal(err)
	}
	export := protocol.ExportRequest{Format: "parquet", Path: exportPath, Destination: &destination}
	send(protocol.Command{Type: "operation.assess", RequestID: "watch-export-review", QueryID: "watch-export-review", SessionID: watcher.SessionID,
		Operations: []protocol.OperationRequest{{Type: "execute", SQL: "SELECT 1::BIGINT AS id", Export: &export}}})
	if refusal := read(); refusal.Type != "error" || refusal.Category != "capability" {
		t.Fatal("dedicated observer could assess a Parquet export")
	}
	send(protocol.Command{Type: "execute", RequestID: "watch-export", QueryID: "watch-export", SessionID: watcher.SessionID,
		SQL: "SELECT 1::BIGINT AS id", Authorization: "unapproved", Stream: true, ResultValues: protocol.NativeResultValuesFormat, Export: &export})
	if refusal := read(); refusal.Type != "error" || refusal.Category != "capability" || !refusal.SQLNotExecuted {
		t.Fatal("dedicated observer could dispatch Parquet Run to File")
	}
	if _, err := os.Lstat(exportPath); !os.IsNotExist(err) {
		t.Fatal("dedicated observer created a Parquet destination")
	}
	send(protocol.Command{Type: "monitor.schema", RequestID: "watch-preview", QueryID: "watch-preview", SessionID: watcher.SessionID,
		SchemaObservation: &protocol.SchemaObservationRequest{Action: "previewInstall", Tables: []protocol.SchemaObservationTable{}}})
	if refusal := read(); refusal.Type != "error" || refusal.Category != "capability" {
		t.Fatal("DuckDB observer admitted notification installation")
	}
	poll := func(id, name string) string {
		t.Helper()
		target := protocol.SchemaObservationTable{Schema: "main", Name: name}
		send(protocol.Command{Type: "monitor.schema", RequestID: id, QueryID: id, SessionID: watcher.SessionID,
			SchemaObservation: &protocol.SchemaObservationRequest{Action: "poll", Tables: []protocol.SchemaObservationTable{target}}})
		if started := read(); started.Type != "query.started" || started.SessionID != watcher.SessionID || started.QueryID != id {
			t.Fatalf("watch did not route to its original owner: %s %s", started.Type, started.Category)
		}
		reply := read()
		observation := reply.SchemaObservation
		if reply.Type != "monitor.schema.result" || !reply.Connected || reply.TransactionStatus != "idle" ||
			reply.SessionID != watcher.SessionID || reply.QueryID != id || observation == nil || !observation.Valid() || !observation.Complete ||
			observation.Engine != "duckdb" || !slices.Equal(observation.Tables, []protocol.SchemaObservationTable{target}) {
			t.Fatalf("watch lost exact correlated native scope: %s %s %s", reply.Type, reply.Category, reply.Message)
		}
		return observation.Revision
	}
	before, other := poll("before", "scoped"), poll("unrelated-before", "other")
	request := tableedit.Request{Target: &tableedit.Target{Schema: "main", Table: "scoped", Create: true}}
	send(protocol.Command{Type: "structure.load", RequestID: "wrong-owner", QueryID: "wrong-query", SessionID: peer.SessionID, Structure: &request})
	if refusal := read(); refusal.Type != "error" || refusal.Category != "capability" {
		t.Fatal("ordinary owner admitted dedicated structure load")
	}
	send(protocol.Command{Type: "execute", RequestID: "raw", QueryID: "raw-query", SessionID: owner.SessionID, SQL: "CREATE TABLE raw(n BIGINT)"})
	if refusal := read(); refusal.Type != "error" || refusal.Category != "capability" || !refusal.SQLNotExecuted {
		t.Fatal("dedicated structure owner admitted raw SQL")
	}
	structure := func(kind, id string, settings tableedit.Request, authorization string) protocol.Response {
		t.Helper()
		send(protocol.Command{Type: kind, RequestID: id, QueryID: id + "-query", SessionID: owner.SessionID,
			Structure: &settings, Authorization: authorization})
		started := read()
		if started.Type != "query.started" || started.QueryID != id+"-query" || started.SessionID != owner.SessionID {
			t.Fatalf("%s did not dispatch to original native owner: %s / %s", kind, started.Type, started.Category)
		}
		reply := read()
		if reply.Type != kind+".result" || reply.QueryID != started.QueryID || reply.SessionID != owner.SessionID || reply.Structure == nil {
			t.Fatalf("%s did not retain a scope-specific terminal: %s / %s", kind, reply.Type, reply.Category)
		}
		return reply
	}
	load := structure("structure.load", "load", request, "")
	if load.Structure.Baseline == nil || load.Structure.Baseline.DuckDBCatalog != "native schema" || !load.Structure.Baseline.Target.Create {
		t.Fatal("native Load omitted original catalog name or create scope")
	}
	draft := tableedit.Draft{Columns: []tableedit.Column{
		{Name: "flag", Type: tableedit.DataType{Kind: "boolean"}, Nullable: true, Default: tableedit.Default{Kind: "none"}},
		{Name: "id", Type: tableedit.DataType{Kind: "bigint"}, Default: tableedit.Default{Kind: "none"}},
		{Name: "value", Type: tableedit.DataType{Kind: "numeric", Precision: 38, Scale: 38}, Nullable: true, Default: tableedit.Default{Kind: "none"}},
	}, Keys: []tableedit.KeyEdit{{Action: "add", Kind: "primary", Name: "PRIMARY", Columns: []string{"id"}}}}
	plan := structure("structure.preview", "preview", tableedit.Request{BaselineID: load.Structure.Baseline.ID, Draft: &draft}, "").Structure.Plan
	if plan == nil || len(plan.SQL) != 1 || !plan.Target.Create {
		t.Fatal("typed Preview did not yield one retained CREATE")
	}
	apply := tableedit.Apply{PlanID: plan.ID, Digest: plan.Digest, ExecutionID: "native-create"}
	send(protocol.Command{Type: "operation.assess", RequestID: "assessment", QueryID: "assessment-query", SessionID: owner.SessionID,
		Operations: []protocol.OperationRequest{{Type: "structure.apply", Structure: &apply}}})
	review := read()
	if review.Assessment == nil || review.Assessment.Decision != "allow" || review.Assessment.Authorization == "" {
		t.Fatal("exact retained create did not receive a one-use grant", review.Category)
	}
	terminal := structure("structure.apply", "apply", tableedit.Request{Apply: &apply}, review.Assessment.Authorization)
	if terminal.Structure.Outcome == nil || terminal.Structure.Outcome.State != "applied" ||
		terminal.Structure.Outcome.Observed == nil || terminal.Structure.Outcome.Observed.Target.Create ||
		terminal.Structure.Outcome.ExecutionID != apply.ExecutionID {
		t.Fatal("unproven CREATE outcome escaped original owner")
	}
	columns := terminal.Structure.Outcome.Observed.Columns
	if len(columns) != 3 || columns[0].NativeType != "BOOLEAN" || columns[1].Name != "id" || columns[1].Nullable ||
		columns[2].NativeType != "DECIMAL(38,38)" {
		t.Fatal("the framed terminal did not retain exact authored column order, types and key")
	}
	if got := poll("after", "scoped"); got == before || poll("unrelated-after", "other") != other {
		t.Fatal("watch missed the authorized selected DDL or observed an unrelated table")
	}
	send(protocol.Command{Type: "structure.apply", RequestID: "repeat", QueryID: "repeat-query", SessionID: owner.SessionID,
		Structure: &tableedit.Request{Apply: &apply}, Authorization: review.Assessment.Authorization})
	if refusal := read(); refusal.Type != "error" || refusal.Category != "policy" {
		t.Fatal("consumed CREATE grant or plan dispatched twice")
	}
	state := structure("structure.status", "status", tableedit.Request{}, "").Structure.Outcome
	if state == nil || state.State != "applied" || state.ExecutionID != apply.ExecutionID ||
		state.Observed == nil || state.Observed.ID != terminal.Structure.Outcome.Observed.ID {
		t.Fatal("Check Status did not return the original CREATE observation")
	}
	moved := filepath.Join(filepath.Dir(path), "moved.duckdb")
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	send(protocol.Command{Type: "catalog", RequestID: "retire-source", QueryID: "retire-source", SessionID: peer.SessionID,
		Catalog: &protocol.CatalogRequest{Kind: "schemas"}})
	if read().Type != "query.started" {
		t.Fatal("managed source did not begin its identity check")
	}
	if retired := read(); retired.Type != "error" || retired.Connected {
		t.Fatal("managed source survived moving the selected file")
	}
	if err := os.Rename(moved, path); err != nil {
		t.Fatal(err)
	}
	send(protocol.Command{Type: "monitor.schema", RequestID: "watch-retired", QueryID: "watch-retired", SessionID: watcher.SessionID,
		SchemaObservation: &protocol.SchemaObservationRequest{Action: "poll", Tables: []protocol.SchemaObservationTable{{Schema: "main", Name: "scoped"}}}})
	if read().Type != "query.started" {
		t.Fatal("retired observer did not produce its terminal")
	}
	if stopped := read(); stopped.Type != "error" || stopped.Category != "conflict" || stopped.Connected {
		t.Fatal("observer survived retirement of its original source while another writer kept the file open")
	}
	if retained := structure("structure.status", "writer-still-open", tableedit.Request{}, "").Structure.Outcome; retained == nil ||
		retained.ExecutionID != apply.ExecutionID || retained.State != "applied" {
		t.Fatal("retiring a read observer affected the independent structure owner")
	}
	send(protocol.Command{Type: "shutdown", RequestID: "shutdown"})
	if reply := read(); reply.Type != "shutdown.ack" {
		t.Fatal("could not shut down disposable helper")
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
}
