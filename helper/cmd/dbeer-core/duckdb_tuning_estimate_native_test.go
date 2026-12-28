//go:build cgo && darwin && arm64

package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	"dbeer/helper/internal/tableedit"
)

func TestDuckDBFramedTuningRequiresExactOrdinaryEstimate(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "tuning fixture.duckdb")
	settings := protocol.Connection{Engine: "duckdb", SSLMode: "disable", DuckDB: &protocol.DuckDBSettings{Path: path},
		Policy: &protocol.ExecutionPolicy{Environment: "unspecified", ReadOnly: true}}
	input, writer := io.Pipe()
	reader, output := io.Pipe()
	defer input.Close()
	defer writer.Close()
	defer reader.Close()
	defer output.Close()
	ended := make(chan error, 1)
	go func() { ended <- run(input, output) }()
	encoder := json.NewEncoder(writer)
	replies := make(chan protocol.Response, 8)
	go func() {
		defer close(replies)
		decoder := json.NewDecoder(reader)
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
				t.Fatal("headless helper reply stream closed")
			}
			return response
		case <-time.After(45 * time.Second):
			t.Fatal("DuckDB Estimate inspection did not settle")
			return protocol.Response{}
		}
	}
	send(protocol.Command{Type: "hello", RequestID: "hello", ProtocolVersion: protocol.Version})
	if hello := read(); hello.Type != "hello.ack" || !slices.Contains(hello.Capabilities, protocol.DuckDBExplainCapability) ||
		!slices.Contains(hello.Capabilities, protocol.DuckDBTuningInspectCapability) || !slices.Contains(hello.Capabilities, protocol.DuckDBTuningTrialCapability) {
		t.Fatal("compiled native Explain did not negotiate")
	}
	send(protocol.Command{Type: "duckdb.create", RequestID: "create", Connection: &settings})
	if read().Type != "duckdb.create.result" {
		t.Fatal("explicit test file creation failed")
	}
	database, err := sql.Open("duckdb", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(t.Context(), "CREATE TABLE main.sample(id BIGINT PRIMARY KEY, lookup_key BIGINT NOT NULL); INSERT INTO main.sample SELECT i, i * 5 FROM system.main.range(20000) t(i)"); err != nil {
		database.Close()
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	send(protocol.Command{Type: "connect", RequestID: "owner", Connection: &settings})
	owner := read()
	if owner.Type != "connect.result" || owner.Engine != "duckdb" || owner.ExplainSupport == nil || !owner.ExplainSupport.Valid() ||
		!slices.Contains(owner.Capabilities, protocol.VisualExplainCapability) || !slices.Contains(owner.Capabilities, protocol.DuckDBExplainCapability) ||
		!slices.Contains(owner.Capabilities, protocol.DuckDBTuningInspectCapability) || !slices.Contains(owner.Capabilities, protocol.DuckDBTuningTrialCapability) ||
		owner.TransactionStatus != "idle" {
		t.Fatal("only the exact native read-only mode should be offered")
	}
	makeRequest := func(sql, mode string) protocol.ExplainRequest {
		return protocol.ExplainRequest{SQL: sql, Mode: mode, Context: &protocol.ExplainContext{
			DocumentID: "doc", TargetDocumentID: "doc", ProfileID: "profile", RangeLength: len(sql),
			SessionID: owner.SessionID, TransactionStatus: "idle",
		}}
	}
	assess := func(id string, request protocol.ExplainRequest) protocol.Response {
		send(protocol.Command{Type: "operation.assess", RequestID: "assess-" + id, QueryID: "review-" + id, SessionID: owner.SessionID,
			Operations: []protocol.OperationRequest{{Type: "explain.run", Explain: &request}}})
		return read()
	}
	const sql = "SELECT id FROM main.sample WHERE lookup_key = 515"
	estimate := func(id string) protocol.TuningInspectRequest {
		t.Helper()
		request := makeRequest(sql, "plan")
		review := assess(id, request)
		if review.Assessment == nil || review.Assessment.Decision != "allow" {
			t.Fatal("read-only Estimate unavailable", review.Type, review.Message)
		}
		queryID := "estimate-" + id
		send(protocol.Command{Type: "explain.run", RequestID: id, SessionID: owner.SessionID, QueryID: queryID,
			Explain: &request, Authorization: review.Assessment.Authorization})
		started, captured := read(), read()
		if started.Type != "query.started" || captured.Type != "explain.result" || !captured.SQLCompleted ||
			captured.QueryID != queryID || captured.Explain == nil {
			t.Fatal("original Estimate failed", started.Type, captured.Type, captured.Message)
		}
		return protocol.TuningInspectRequest{Version: 1, EstimateQueryID: queryID, Source: request, Capture: *captured.Explain,
			Target: tableedit.Target{Schema: "main", Table: "sample"}}
	}
	inspectionCount := 0
	inspect := func(request protocol.TuningInspectRequest, session string) protocol.Response {
		t.Helper()
		inspectionCount++
		queryID := "inspection-" + strconv.Itoa(inspectionCount)
		send(protocol.Command{Type: "tuning.inspect", RequestID: "request-" + queryID, SessionID: session, QueryID: queryID,
			TuningInspect: &request})
		started, terminal := read(), read()
		if started.Type != "query.started" || terminal.QueryID != queryID || terminal.SessionID != session {
			t.Fatal("read-only inspection lost operation correlation", started.Type, terminal.Type)
		}
		return terminal
	}
	first := estimate("first")
	second := estimate("second")
	if stale := inspect(first, owner.SessionID); stale.Type != "error" || stale.Category != "conflict" || !stale.SQLNotExecuted {
		t.Fatal("first byte-identical Estimate retained framed authority", stale.Type, stale.Message)
	}
	known := inspect(second, owner.SessionID)
	if known.Type != "tuning.inspect.result" || known.SessionID != owner.SessionID || known.QueryID != "inspection-2" ||
		known.TransactionStatus != "idle" || known.TuningInspection == nil || !known.TuningInspection.Valid() ||
		known.TuningInspection.DuckDBART == nil || known.TuningInspection.DuckDBART.Column != "lookup_key" {
		t.Fatal("typed tuning insight lost native evidence or original context", known.Type, known.Message)
	}
	trial := protocol.TuningValidationRequest{Version: 1, Original: second.Source, Variant: second.Source, Target: second.Target,
		MetadataFingerprint: known.TuningInspection.MetadataFingerprint, MaxRows: 1000, MaxBytes: 1 << 20, TimeoutMS: 30000, Comparison: "multiset",
		DuckDBTrial: &protocol.DuckDBTuningTrial{EstimateQueryID: second.EstimateQueryID, Column: "lookup_key", EstimatedRows: known.TuningInspection.DuckDBART.EstimatedRows}}
	trialCommand := protocol.Command{Type: "tuning.validate", RequestID: "trial", SessionID: owner.SessionID, QueryID: "trial-query", TuningValidation: &trial}
	send(trialCommand)
	if denied := read(); denied.Type != "error" || !denied.SQLNotExecuted {
		t.Fatal("unreviewed copy trial", denied.Type, denied.Message)
	}
	send(protocol.Command{Type: "operation.assess", RequestID: "trial-assessment", QueryID: "review-trial", SessionID: owner.SessionID,
		Operations: []protocol.OperationRequest{{Type: "tuning.validate", TuningValidation: &trial}}})
	review := read()
	if review.Assessment == nil || !review.Assessment.Policy.ReadOnly || review.Assessment.Decision != "confirm" || review.Assessment.Authorization == "" ||
		len(review.Assessment.Operations) != 1 || review.Assessment.Operations[0].Kind != "read" {
		t.Fatal("copy trial did not require a separate confirmation", review.Type, review.Message)
	}
	trialCommand.RequestID = "approved-trial"
	trialCommand.QueryID = "approved-trial-query"
	trialCommand.Authorization = review.Assessment.Authorization
	send(trialCommand)
	started, terminal := read(), read()
	if started.Type != "query.started" || terminal.Type != "tuning.validate.result" || terminal.TuningValidation == nil ||
		!terminal.TuningValidation.Valid() || terminal.TuningValidation.DuckDBTrial == nil ||
		terminal.TuningValidation.DuckDBTrial.Trial != *trial.DuckDBTrial || terminal.TuningValidation.State != "observedEqual" ||
		terminal.TuningValidation.DuckDBTrial.DraftDigest != "" || terminal.SessionID != owner.SessionID {
		t.Fatal("private trial lost correlation or bypassed editor limits", started.Type, terminal.Type, terminal.Message)
	}
	trialCommand.RequestID = "replay-trial"
	trialCommand.QueryID = "replay-trial-query"
	send(trialCommand)
	if denied := read(); denied.Type != "error" || !denied.SQLNotExecuted {
		t.Fatal("replayed copy trial", denied.Type)
	}
	send(protocol.Command{Type: "connect", RequestID: "peer", Connection: &settings})
	peer := read()
	if peer.Type != "connect.result" || peer.SessionID == owner.SessionID {
		t.Fatal("independent same-file read-only owner not established", peer.Type)
	}
	foreign := second
	source := *foreign.Source.Context
	source.SessionID = peer.SessionID
	foreign.Source.Context = &source
	if refused := inspect(foreign, peer.SessionID); refused.Type != "error" || refused.Category != "conflict" || !refused.SQLNotExecuted {
		t.Fatal("independent owner could reuse a captured Estimate", refused.Type, refused.Message)
	}
	send(protocol.Command{Type: "tuning.setting.observe", RequestID: "settings", SessionID: owner.SessionID, QueryID: "settings-query",
		TuningSettingObservation: &protocol.TuningSettingObservationRequest{Version: 1, Name: "work_mem",
			Context: protocol.ExplainContext{DocumentID: "doc", TargetDocumentID: "doc", ProfileID: "profile",
				SessionID: owner.SessionID, RangeLength: len(sql), TransactionStatus: "transaction"}}})
	if denied := read(); denied.Type != "error" || !denied.SQLNotExecuted {
		t.Fatal("inspect-only owner obtained settings scope", denied.Type, denied.Message)
	}
	searchSettings := settings
	searchSettings.SessionPurpose = protocol.DuckDBValueSearchPurpose
	send(protocol.Command{Type: "connect", RequestID: "search-owner", Connection: &searchSettings})
	search := read()
	if search.Type != "connect.result" || slices.Contains(search.Capabilities, protocol.DuckDBTuningInspectCapability) {
		t.Fatal("dedicated search owner negotiated tuning scope", search.Type, search.Capabilities)
	}
	source.SessionID = search.SessionID
	send(protocol.Command{Type: "tuning.inspect", RequestID: "search-inspect", SessionID: search.SessionID,
		QueryID: "search-inspect-query", TuningInspect: &foreign})
	if refused := read(); refused.Type != "error" || refused.Category != "capability" || !refused.SQLNotExecuted {
		t.Fatal("dedicated search owner exercised tuning scope", refused.Type, refused.Message)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("read-only Estimate inspection changed the database", err)
	}
	writer.Close()
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
}
