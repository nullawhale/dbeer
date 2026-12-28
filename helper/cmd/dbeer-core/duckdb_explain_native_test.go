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
	"strings"
	"syscall"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
)

func TestDuckDBFramedExplainKeepsReviewedReadAndOriginalTerminal(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "reviewed plan.duckdb")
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
		case <-time.After(5 * time.Second):
			t.Fatal("DuckDB Explain did not settle")
			return protocol.Response{}
		}
	}
	send(protocol.Command{Type: "hello", RequestID: "hello", ProtocolVersion: protocol.Version})
	if hello := read(); hello.Type != "hello.ack" || !slices.Contains(hello.Capabilities, protocol.DuckDBExplainCapability) ||
		!slices.Contains(hello.Capabilities, protocol.DuckDBOperationSupportCapability) ||
		!slices.Contains(hello.Capabilities, protocol.DuckDBScalarParametersCapability) ||
		!slices.Contains(hello.Capabilities, protocol.DuckDBExactParametersCapability) ||
		!slices.Contains(hello.Capabilities, protocol.DuckDBWorkingCopyExplainCapability) ||
		!slices.Contains(hello.Capabilities, protocol.DuckDBWorkingCopyExplainCTECapability) ||
		!slices.Contains(hello.Capabilities, protocol.DuckDBWorkingCopyDMLCapability) ||
		!slices.Contains(hello.Capabilities, protocol.DuckDBRawExplainFormatsCapability) ||
		!slices.Contains(hello.Capabilities, protocol.DuckDBAdditionalRawExplainFormatsCapability) {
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
	if _, err := database.ExecContext(t.Context(), "CREATE TABLE witness(id INTEGER PRIMARY KEY, payload BIGINT); INSERT INTO witness VALUES (1,7)"); err != nil {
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
	scalarSettings := settings
	scalarSettings.DuckDBScalarParameters = true
	send(protocol.Command{Type: "connect", RequestID: "owner", Connection: &scalarSettings, DuckDBOperationSupport: true})
	owner := read()
	if owner.Type != "connect.result" || owner.Engine != "duckdb" || owner.ExplainSupport == nil || !owner.ExplainSupport.Valid() ||
		!slices.Contains(owner.Capabilities, protocol.DuckDBOperationSupportCapability) ||
		owner.OperationSupport == nil || !owner.OperationSupport.Valid() ||
		!slices.Contains(owner.OperationSupport.Operations, protocol.OperationAvailability{Operation: "explain.selection", State: "available"}) ||
		!slices.Contains(owner.Capabilities, protocol.VisualExplainCapability) || !slices.Contains(owner.Capabilities, protocol.DuckDBExplainCapability) ||
		!slices.Contains(owner.Capabilities, protocol.DuckDBWorkingCopyExplainCapability) ||
		!slices.Contains(owner.Capabilities, protocol.DuckDBWorkingCopyExplainCTECapability) ||
		!slices.Contains(owner.Capabilities, protocol.DuckDBWorkingCopyDMLCapability) ||
		!slices.Contains(owner.Capabilities, protocol.DuckDBRawExplainFormatsCapability) ||
		!slices.Contains(owner.Capabilities, protocol.DuckDBAdditionalRawExplainFormatsCapability) ||
		!slices.Contains(owner.Capabilities, protocol.ExplainParametersCapability) || !slices.Contains(owner.Capabilities, protocol.QueryParametersCapability) ||
		!slices.Contains(owner.Capabilities, protocol.DuckDBExactParametersCapability) ||
		!slices.Contains(owner.Capabilities, protocol.DuckDBScalarParametersCapability) ||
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
	const query = "SELECT i % 3 AS k, count(*) FROM range(1000) AS source(i) GROUP BY k ORDER BY k"
	// Even identical selections in the same file require fresh grants with
	// the original source range and the actual chosen target session.
	selected := makeRequest("SELECT :n AS n", "analyze")
	value := "7"
	selected.Parameters = []protocol.QueryParameter{{Name: "n", Type: "integer", Value: &value}}
	selected.Context.TargetDocumentID = "selected-target"
	selected.Context.RangeLocation = 17
	selectionReview := assess("selected", selected)
	if selectionReview.Assessment == nil || selectionReview.Assessment.Decision != "confirm" || selectionReview.Assessment.Authorization == "" {
		t.Fatal("selected read did not receive an independent assessment")
	}
	selected.Context.RangeLocation = 42
	send(protocol.Command{Type: "explain.run", RequestID: "moved", QueryID: "moved", SessionID: owner.SessionID, Explain: &selected,
		Authorization: selectionReview.Assessment.Authorization})
	if denied := read(); denied.Type != "error" || !denied.SQLNotExecuted {
		t.Fatal("a moved selection reused the previous approval")
	}
	selectionReview = assess("moved", selected)
	if selectionReview.Assessment == nil || selectionReview.Assessment.Decision != "confirm" || selectionReview.Assessment.Authorization == "" {
		t.Fatal("second selection was not reviewed independently")
	}
	send(protocol.Command{Type: "explain.run", RequestID: "selected", QueryID: "selected", SessionID: owner.SessionID, Explain: &selected,
		Authorization: selectionReview.Assessment.Authorization})
	if started, done := read(), read(); started.Type != "query.started" || done.Type != "explain.result" ||
		done.Explain == nil || !done.Explain.Valid() || !done.SQLCompleted || done.SessionID != owner.SessionID {
		t.Fatal("selected read did not settle on its original target")
	}
	for _, mode := range []string{"plan", "analyze"} {
		request := makeRequest(query, mode)
		review := assess(mode, request)
		want, prefix := "allow", "EXPLAIN (FORMAT JSON)\n"
		if mode == "analyze" {
			want, prefix = "confirm", "EXPLAIN (ANALYZE, FORMAT JSON)\n"
		}
		if review.Type != "operation.assessment" || review.Assessment == nil || review.Assessment.Decision != want ||
			review.Assessment.Authorization == "" || len(review.Assessment.Operations) != 1 {
			t.Fatal("Explain lost per-mode reviewed authorization")
		}
		op := review.Assessment.Operations[0]
		if op.Kind != "read" || op.Explain == nil || op.Explain.SQL != prefix+query {
			t.Fatal("the review did not retain the exact original input")
		}
		command := protocol.Command{Type: "explain.run", RequestID: mode, QueryID: "q-" + mode, SessionID: owner.SessionID,
			Explain: &request, Authorization: review.Assessment.Authorization}
		send(command)
		started, terminal := read(), read()
		if started.Type != "query.started" || started.QueryID != command.QueryID || terminal.Type != "explain.result" ||
			terminal.RequestID != mode || terminal.SessionID != owner.SessionID || terminal.QueryID != command.QueryID ||
			terminal.Explain == nil || terminal.Explain.Mode != mode || terminal.Explain.Status != "tree" ||
			!terminal.Connected || !terminal.SQLCompleted || terminal.TransactionStatus != "idle" {
			t.Fatalf("framed DuckDB Explain terminal lost owner, shape or ACK: %s %s", terminal.Type, terminal.Message)
		}
		command.RequestID, command.QueryID = "repeat-"+mode, "repeat-q-"+mode
		send(command)
		if forbidden := read(); forbidden.Type != "error" || !forbidden.SQLNotExecuted {
			t.Fatal("a used Explain grant dispatched twice")
		}
	}
	for i, sql := range []string{"SELECT 1; SELECT 2", "DELETE FROM unsupported", "SELECT * FROM '/synthetic/unshared.parquet'"} {
		if refusal := assess("blocked-"+strconv.Itoa(i), makeRequest(sql, "analyze")); refusal.Type != "error" || refusal.Assessment != nil {
			t.Fatal("unsafe target acquired an Analyze review")
		}
	}
	send(protocol.Command{Type: "connect", RequestID: "copy-same-file-peer", Connection: &settings})
	sameFilePeer := read()
	if sameFilePeer.Type != "connect.result" || sameFilePeer.SessionID == owner.SessionID || sameFilePeer.OperationSupport != nil ||
		slices.Contains(sameFilePeer.Capabilities, protocol.DuckDBScalarParametersCapability) ||
		!slices.Contains(sameFilePeer.Capabilities, protocol.DuckDBReadOnlyCapability) ||
		!slices.Contains(sameFilePeer.Capabilities, protocol.DuckDBWorkingCopyExplainCapability) {
		t.Fatal("ordinary profile and editor connections could not share the original file")
	}
	instant := "1970-01-01 05:29:59.999999+05:30"
	instantParameters := []protocol.QueryParameter{{Name: "moment", Type: "duckdbTimestampTZ", Value: &instant}}
	const instantSQL = "SELECT :moment AS instant"
	for _, kind := range []string{"execute", "explain.run"} {
		op := protocol.OperationRequest{Type: kind, SQL: instantSQL, Parameters: instantParameters}
		if kind == "explain.run" {
			plan := makeRequest(instantSQL, "analyze")
			plan.Context.SessionID, plan.Parameters = sameFilePeer.SessionID, instantParameters
			op = protocol.OperationRequest{Type: kind, Explain: &plan}
		}
		send(protocol.Command{Type: "operation.assess", RequestID: "old-scalar-" + kind, QueryID: "old-scalar-" + kind,
			SessionID: sameFilePeer.SessionID, Operations: []protocol.OperationRequest{op}})
		if denied := read(); denied.Type != "error" || denied.Category != "capability" || denied.Assessment != nil {
			t.Fatal("scalar intent crossed over to a legacy connection on the same file")
		}
		send(protocol.Command{Type: kind, RequestID: "old-run-" + kind, QueryID: "old-run-" + kind,
			SessionID: sameFilePeer.SessionID, SQL: op.SQL, Parameters: op.Parameters, Explain: op.Explain})
		if denied := read(); denied.Type != "error" || denied.Category != "capability" || !denied.SQLNotExecuted {
			t.Fatal("scalar dispatch did not stop at the legacy owner")
		}
	}
	const copySQL = "UPDATE main.witness SET payload=-42 WHERE id=1 RETURNING id"
	for _, sql := range []string{"SELECT 42", "WITH v AS (SELECT 1) INSERT INTO witness VALUES (2,9)",
		"UPDATE witness SET payload=(WITH v AS (SELECT 1) SELECT * FROM v)", "EXPLAIN " + copySQL,
		"UPDATE witness SET payload=?", copySQL + "; DELETE FROM witness"} {
		request := makeRequest(sql, "analyze")
		request.DuckDBWorkingCopy = true
		if refusal := assess("copy-unsupported", request); refusal.Type != "error" || refusal.Assessment != nil {
			t.Fatal("unscoped target acquired a working-copy approval")
		}
	}
	for _, scope := range []string{"without-grant", "changed-sql", "changed-context", "changed-disposition", "changed-mode", "plan", "analyze"} {
		mode := "analyze"
		if scope == "plan" {
			mode = "plan"
		}
		request := makeRequest(copySQL, mode)
		request.DuckDBWorkingCopy = true
		authorization := ""
		if scope != "without-grant" {
			review := assess("copy-"+scope, request)
			decision, prefix := "confirm", "EXPLAIN (ANALYZE, FORMAT JSON)\n"
			if mode == "plan" {
				decision, prefix = "allow", "EXPLAIN (FORMAT JSON)\n"
			}
			if review.Type != "operation.assessment" || review.Assessment == nil || review.Assessment.Decision != decision ||
				review.Assessment.Authorization == "" || len(review.Assessment.Operations) != 1 {
				t.Fatal("working-copy approval lost the exact selected mode and disposition", scope, review.Type, review.Category)
			}
			op := review.Assessment.Operations[0]
			if op.Kind != "read" || op.Explain == nil || op.Explain.DuckDBWorkingCopy != "update" ||
				op.Explain.DML != nil || op.Explain.SQL != prefix+copySQL {
				t.Fatal("working-copy preview did not retain the exact reviewed target", scope)
			}
			authorization = review.Assessment.Authorization
		}
		switch scope {
		case "changed-sql":
			request.SQL += " "
			request.Context.RangeLength++
		case "changed-context":
			request.Context.ProfileID = "other"
		case "changed-disposition":
			request.DuckDBWorkingCopy = false
		case "changed-mode":
			request.Mode = "plan"
		}
		command := protocol.Command{Type: "explain.run", RequestID: "copy-run-" + scope, QueryID: "copy-query-" + scope,
			SessionID: owner.SessionID, Explain: &request, Authorization: authorization}
		send(command)
		if scope != "plan" && scope != "analyze" {
			if refusal := read(); refusal.Type != "error" || !refusal.SQLNotExecuted {
				t.Fatal("a different or unapproved scope dispatched", scope)
			}
			continue
		}
		started, terminal := read(), read()
		if started.Type != "query.started" || terminal.Type != "explain.result" || terminal.SessionID != owner.SessionID ||
			terminal.Explain == nil || terminal.Explain.DuckDBWorkingCopy != "update" || terminal.Explain.Mode != mode ||
			terminal.Explain.Status != "tree" || !terminal.Explain.Valid() || !terminal.SQLCompleted ||
			terminal.ExplainDML != nil || terminal.OutcomeUnknown || terminal.TransactionStatus != "idle" {
			t.Fatal("working-copy result did not keep scope or acknowledge the original idle owner", scope, terminal.Type, terminal.Category)
		}
		command.RequestID, command.QueryID = "copy-repeat-"+scope, "copy-repeat-query-"+scope
		send(command)
		if refusal := read(); refusal.Type != "error" || !refusal.SQLNotExecuted {
			t.Fatal("a working-copy grant was replayed", scope)
		}
	}
	const insertCTE = "WITH changed AS (INSERT INTO main.witness (id,payload) VALUES (2,42) RETURNING *) SELECT * FROM changed"
	ordinaryCTE := makeRequest(insertCTE, "analyze")
	if refusal := assess("ordinary-cte-explain", ordinaryCTE); refusal.Type != "error" || refusal.Assessment != nil {
		t.Fatal("ordinary Explain accepted explicit writable CTE SQL")
	}
	send(protocol.Command{Type: "execute", RequestID: "ordinary-cte", QueryID: "ordinary-cte-query", SessionID: owner.SessionID, SQL: insertCTE})
	if refusal := read(); refusal.Type != "error" || !refusal.SQLNotExecuted {
		t.Fatal("ordinary read-only SQL accepted an outer SELECT with a writable CTE")
	}
	for i, sql := range []string{"WITH changed AS (SELECT 1) SELECT * FROM changed",
		"WITH changed AS (WITH read_before AS (SELECT 1) INSERT INTO main.witness VALUES (2,42) RETURNING *) SELECT * FROM changed",
		strings.Replace(insertCTE, ") SELECT *", "), another AS (INSERT INTO main.witness VALUES (3,7) RETURNING *) SELECT *", 1),
		strings.Replace(insertCTE, "SELECT * FROM changed", "SELECT 1", 1),
		strings.Replace(insertCTE, "(2,42)", "(2,?)", 1)} {
		request := makeRequest(sql, "analyze")
		request.DuckDBWorkingCopy = true
		if refused := assess("copy-bad-cte-"+strconv.Itoa(i), request); refused.Type != "error" || refused.Assessment != nil {
			t.Fatal("an unproven writable CTE acquired copy authorization", i)
		}
	}
	for _, mode := range []string{"plan", "analyze"} {
		request := makeRequest(insertCTE, mode)
		request.DuckDBWorkingCopy = true
		decision, prefix := "allow", "EXPLAIN (FORMAT JSON)\n"
		if mode == "analyze" {
			decision, prefix = "confirm", "EXPLAIN (ANALYZE, FORMAT JSON)\n"
		}
		review := assess("cte-"+mode, request)
		if review.Assessment == nil || review.Assessment.Decision != decision || review.Assessment.Authorization == "" ||
			len(review.Assessment.Operations) != 1 {
			t.Fatal("the reviewed CTE did not retain the proposed mode", mode)
		}
		op := review.Assessment.Operations[0]
		if op.Kind != "read" || op.Explain == nil || op.Explain.DML != nil ||
			op.Explain.DuckDBWorkingCopy != "insertCTE" || op.Explain.SQL != prefix+insertCTE {
			t.Fatal("the reviewed CTE did not retain its exact copy disposition and SQL", mode)
		}
		command := protocol.Command{Type: "explain.run", RequestID: "run-cte-" + mode,
			QueryID: "run-cte-query-" + mode, SessionID: owner.SessionID, Explain: &request, Authorization: review.Assessment.Authorization}
		send(command)
		started, terminal := read(), read()
		if started.Type != "query.started" || terminal.Type != "explain.result" || terminal.Explain == nil ||
			terminal.Explain.DuckDBWorkingCopy != "insertCTE" || terminal.Explain.Mode != mode || !terminal.Explain.Valid() ||
			terminal.SessionID != owner.SessionID || terminal.TransactionStatus != "idle" || !terminal.SQLCompleted || terminal.OutcomeUnknown {
			t.Fatal("the exact CTE working-copy plan lost its retained source or native completion", mode, terminal.Category)
		}
		command.RequestID, command.QueryID = "replay-cte-"+mode, "replay-cte-query-"+mode
		send(command)
		if refused := read(); refused.Type != "error" || !refused.SQLNotExecuted {
			t.Fatal("the one-use CTE review was replayed", mode)
		}
	}
	for _, scope := range []string{"changed-value", "changed-type", "changed-null", "changed-owner", "unchanged"} {
		const sql = "WITH changed AS (UPDATE main.witness SET payload=:amount WHERE id=:id RETURNING *) SELECT * FROM changed"
		const prepared = "EXPLAIN (ANALYZE, FORMAT JSON)\nWITH changed AS (UPDATE main.witness SET payload=CAST($1 AS HUGEINT) WHERE id=CAST($2 AS BIGINT) RETURNING *) SELECT * FROM changed"
		request := makeRequest(sql, "analyze")
		request.DuckDBWorkingCopy = true
		id, amount := "1", "9007199254740993"
		request.Parameters = []protocol.QueryParameter{{Name: "id", Type: "integer", Value: &id}, {Name: "amount", Type: "hugeint", Value: &amount}}
		review := assess("copy-bound-"+scope, request)
		if review.Assessment == nil || review.Assessment.Decision != "confirm" || review.Assessment.Authorization == "" ||
			len(review.Assessment.Operations) != 1 || review.Assessment.Operations[0].Explain == nil ||
			review.Assessment.Operations[0].Explain.SQL != prepared || review.Assessment.Operations[0].Explain.DuckDBWorkingCopy != "updateCTE" {
			t.Fatal("bound update CTE lost its prepared slots or review")
		}
		switch scope {
		case "changed-value":
			amount = "9007199254740992"
		case "changed-type":
			request.Parameters[1].Type = "integer"
		case "changed-null":
			request.Parameters[1].Value = nil
		case "changed-owner":
			request.Context.SessionID = sameFilePeer.SessionID
		}
		command := protocol.Command{Type: "explain.run", RequestID: "copy-bound-" + scope, QueryID: "copy-bound-run-" + scope,
			SessionID: request.Context.SessionID, Explain: &request, Authorization: review.Assessment.Authorization}
		send(command)
		if scope == "unchanged" {
			started, terminal := read(), read()
			if started.Type != "query.started" || terminal.Type != "explain.result" || terminal.Explain == nil ||
				terminal.Explain.DuckDBWorkingCopy != "updateCTE" || terminal.TransactionStatus != "idle" || terminal.SessionID != owner.SessionID ||
				!terminal.SQLCompleted || terminal.OutcomeUnknown {
				t.Fatal("approved bound CTE did not complete")
			}
			command.RequestID, command.QueryID = "copy-bound-replay", "copy-bound-run-replay"
			send(command)
		}
		if refused := read(); refused.Type != "error" || !refused.SQLNotExecuted {
			t.Fatal("changed or replayed bound CTE dispatched")
		}
	}
	send(protocol.Command{Type: "execute", RequestID: "copy-sibling-read", QueryID: "copy-sibling-query",
		SessionID: sameFilePeer.SessionID, SQL: "SELECT payload FROM main.witness WHERE id=1",
		ResultValues: protocol.NativeResultValuesFormat})
	siblingStarted, siblingReceipt := read(), read()
	if siblingStarted.Type != "query.started" || siblingReceipt.Type != "query.result" ||
		siblingReceipt.SessionID != sameFilePeer.SessionID || len(siblingReceipt.Rows) != 1 ||
		len(siblingReceipt.Rows[0]) != 1 || siblingReceipt.Rows[0][0] == nil || *siblingReceipt.Rows[0][0] != "7" {
		t.Fatal("the still-connected profile owner did not retain its original value")
	}
	send(protocol.Command{Type: "disconnect", RequestID: "copy-close-same-file-peer", SessionID: sameFilePeer.SessionID})
	if read().Type != "disconnect.ack" {
		t.Fatal("same-file peer did not disconnect")
	}

	peerSettings := settings
	peerSettings.DuckDB = &protocol.DuckDBSettings{Path: filepath.Join(t.TempDir(), "another.duckdb")}
	send(protocol.Command{Type: "duckdb.create", RequestID: "copy-create-peer", Connection: &peerSettings})
	if read().Type != "duckdb.create.result" {
		t.Fatal("failed to create an independent source owner fixture")
	}
	send(protocol.Command{Type: "connect", RequestID: "copy-connect-peer", Connection: &peerSettings})
	peer := read()
	if peer.Type != "connect.result" || peer.SessionID == owner.SessionID {
		t.Fatal("failed to open an independent ordinary owner")
	}
	foreign := makeRequest(copySQL, "analyze")
	foreign.DuckDBWorkingCopy = true
	foreignReview := assess("copy-cross-owner", foreign)
	if foreignReview.Assessment == nil || foreignReview.Assessment.Authorization == "" {
		t.Fatal("the original owner could not assess working-copy Explain")
	}
	foreign.Context.SessionID = peer.SessionID
	send(protocol.Command{Type: "explain.run", RequestID: "copy-cross-owner", QueryID: "copy-cross-query",
		SessionID: peer.SessionID, Explain: &foreign, Authorization: foreignReview.Assessment.Authorization})
	if refused := read(); refused.Type != "error" || !refused.SQLNotExecuted {
		t.Fatal("working-copy grant migrated to another selected file")
	}
	send(protocol.Command{Type: "disconnect", RequestID: "copy-close-peer", SessionID: peer.SessionID})
	if read().Type != "disconnect.ack" {
		t.Fatal("independent owner did not disconnect")
	}
	parameter := func(name, kind, value string) protocol.QueryParameter {
		return protocol.QueryParameter{Name: name, Type: kind, Value: &value}
	}
	const exactRead = "SELECT :id AS big, :label AS text, :decision AS ok, :amount AS amount, :day AS day, :at AS moment, :nothing AS nil_value, :id AS repeated"
	parameters := []protocol.QueryParameter{
		parameter("decision", "boolean", "false"),
		parameter("label", "text", "é '' :not_sql"),
		parameter("id", "integer", "9223372036854775807"),
		parameter("amount", "decimal", "-9223372036854771.5807000000000000000000"),
		parameter("day", "date", "0001-01-01"),
		parameter("at", "timestamp", "9999-12-31 23:59:59.123456"),
		{Name: "nothing", Type: "integer"},
	}
	assessRead := func(id, sql string, values []protocol.QueryParameter) protocol.Response {
		send(protocol.Command{Type: "operation.assess", RequestID: "assess-" + id, QueryID: "review-" + id, SessionID: owner.SessionID,
			Operations: []protocol.OperationRequest{{Type: "execute", SQL: sql, Parameters: values}}})
		return read()
	}
	executeRead := func(id, sql, grant string, values []protocol.QueryParameter) {
		send(protocol.Command{Type: "execute", RequestID: id, QueryID: "query-" + id, SessionID: owner.SessionID,
			SQL: sql, Parameters: values, Authorization: grant, ResultValues: protocol.NativeResultValuesFormat})
	}
	mustRefuse := func(reply protocol.Response) {
		t.Helper()
		if reply.Type != "error" || !reply.SQLNotExecuted {
			t.Fatal("an unapproved bound operation dispatched", reply.Type, reply.Category)
		}
	}
	executeRead("no-grant", exactRead, "", parameters)
	mustRefuse(read())
	instantReview := assessRead("instant", instantSQL, instantParameters)
	if instantReview.Assessment == nil || instantReview.Assessment.Authorization == "" {
		t.Fatal("time-zone binding could not be reviewed")
	}
	instant = "1969-12-31 23:59:59.999999Z"
	executeRead("equivalent-instant", instantSQL, instantReview.Assessment.Authorization, instantParameters)
	mustRefuse(read())
	instantReview = assessRead("instant-again", instantSQL, instantParameters)
	if instantReview.Assessment == nil || instantReview.Assessment.Authorization == "" {
		t.Fatal("replacement instant could not be reviewed")
	}
	executeRead("instant", instantSQL, instantReview.Assessment.Authorization, instantParameters)
	if started, done := read(), read(); started.Type != "query.started" || done.Type != "query.result" || len(done.NativeValues) != 1 ||
		len(done.NativeValues[0]) != 1 || done.NativeValues[0][0].NativeType != "TIMESTAMP WITH TIME ZONE" ||
		done.NativeValues[0][0].Value == nil || *done.NativeValues[0][0].Value != "1969-12-31 23:59:59.999999+00" {
		t.Fatal("authorized instant changed offset or precision")
	}
	const nanosRead = "SELECT :nanos"
	nanos := []protocol.QueryParameter{parameter("nanos", "timestamp_ns", "2024-02-29 12:34:56.123456789")}
	nanosReview := assessRead("nanos", nanosRead, nanos)
	if nanosReview.Assessment == nil || nanosReview.Assessment.Authorization == "" {
		t.Fatal("exact nanosecond review was unavailable")
	}
	nanos[0] = parameter("nanos", "timestamp_ns", "2024-02-29 12:34:56.123456788")
	executeRead("changed-nanos", nanosRead, nanosReview.Assessment.Authorization, nanos)
	mustRefuse(read())
	for _, scope := range []string{"value", "type", "null", "sql", "unused", "original"} {
		frozen := append(slices.Clone(parameters), parameter("unused", "text", "retained"))
		approved := assessRead(scope, exactRead, frozen)
		if approved.Assessment == nil || approved.Assessment.Authorization == "" || approved.Assessment.Decision != "allow" ||
			len(approved.Assessment.Operations) != 1 || len(approved.Assessment.Operations[0].Statements) != 1 ||
			approved.Assessment.Operations[0].Statements[0].End != len(exactRead) {
			t.Fatal("bound review did not authorize one exact source range", approved.Category)
		}
		query := exactRead
		switch scope {
		case "value":
			frozen[0] = parameter("decision", "boolean", "true")
		case "type":
			frozen[0].Type = "text"
		case "null":
			frozen[0].Value = nil
		case "sql":
			query += " "
		case "unused":
			frozen[len(frozen)-1] = parameter("unused", "text", "edited")
		}
		executeRead(scope, query, approved.Assessment.Authorization, frozen)
		if scope != "original" {
			mustRefuse(read())
			continue
		}
		started, terminal := read(), read()
		if started.Type != "query.started" || terminal.Type != "query.result" || terminal.SessionID != owner.SessionID || terminal.TransactionStatus != "idle" ||
			len(terminal.NativeValues) != 1 || len(terminal.NativeValues[0]) != 8 || len(terminal.Rows) != 1 {
			t.Fatal("exact parameter values lost their owner or typed row", terminal.Type, terminal.Category, terminal.TransactionStatus, len(terminal.NativeValues), len(terminal.Rows))
		}
		wantTypes := []string{"BIGINT", "VARCHAR", "BOOLEAN", "DECIMAL(38,22)", "DATE", "TIMESTAMP", "BIGINT", "BIGINT"}
		want := []string{"9223372036854775807", "é '' :not_sql", "false", "-9223372036854771.5807000000000000000000",
			"0001-01-01", "9999-12-31 23:59:59.123456", "", "9223372036854775807"}
		for i, value := range terminal.NativeValues[0] {
			if value.Engine != "duckdb" || value.NativeType != wantTypes[i] || i == 6 && (value.Kind != "null" || terminal.Rows[0][i] != nil) ||
				i != 6 && (terminal.Rows[0][i] == nil || *terminal.Rows[0][i] != want[i]) {
				t.Fatal("typed bound value drifted", i, value.NativeType, value.Kind)
			}
		}
		executeRead("used-grant", query, approved.Assessment.Authorization, frozen)
		mustRefuse(read())
	}
	for _, sql := range []string{"SELECT :id, $1", "SELECT :id, ?", "SELECT :id; SELECT 2", "SELECT read_text(:label)"} {
		result := assessRead("invalid-"+strconv.Itoa(len(sql)), sql, parameters)
		if result.Assessment != nil && result.Assessment.Decision != "deny" {
			t.Fatal("unscoped parameterized SQL acquired a review", result.Category)
		}
	}
	const boundPlan = "SELECT i % 3 AS k, count(*) FROM range(1000) AS source(i) WHERE i < :limit GROUP BY k ORDER BY k"
	for _, mode := range []string{"plan", "analyze"} {
		request := makeRequest(boundPlan, mode)
		request.Parameters = []protocol.QueryParameter{parameter("limit", "integer", "47")}
		approved := assess("bound-"+mode, request)
		wantDecision := "allow"
		if mode == "analyze" {
			wantDecision = "confirm"
		}
		if approved.Assessment == nil || approved.Assessment.Decision != wantDecision || approved.Assessment.Authorization == "" ||
			!strings.Contains(approved.Assessment.Operations[0].Explain.SQL, "i < CAST($1 AS BIGINT)") ||
			strings.Contains(approved.Assessment.Operations[0].Explain.SQL, "47") {
			t.Fatal("typed Explain review changed wrapper or interpolated its value", mode, approved.Category)
		}
		bound := protocol.Command{Type: "explain.run", RequestID: "bound-" + mode, QueryID: "bound-query-" + mode, SessionID: owner.SessionID,
			Explain: &request, Authorization: approved.Assessment.Authorization}
		request.Parameters[0] = parameter("limit", "integer", "48")
		send(bound)
		mustRefuse(read())
		request.Parameters[0] = parameter("limit", "integer", "47")
		review := assess("bound-confirmed-"+mode, request)
		if review.Assessment == nil || review.Assessment.Authorization == "" {
			t.Fatal("could not independently review the original SQL and value again")
		}
		bound.Authorization = review.Assessment.Authorization
		bound.RequestID, bound.QueryID = "bound-exact-"+mode, "bound-exact-query-"+mode
		send(bound)
		started, terminal := read(), read()
		if started.Type != "query.started" || terminal.Type != "explain.result" || terminal.SessionID != owner.SessionID ||
			terminal.Explain == nil || terminal.Explain.Mode != mode || terminal.Explain.Status != "tree" || !terminal.SQLCompleted {
			t.Fatal("native bound Explain did not complete with the selected shape", mode, terminal.Type, terminal.Category)
		}
	}

	for format, rawPrefix := range map[string]string{
		"text": "╭", "graphviz": "digraph G {", "html": "<!DOCTYPE html>", "mermaid": "flowchart TD", "yaml": "- name:",
	} {
		for _, mode := range []string{"plan", "analyze"} {
			id := "raw-" + format + "-" + mode
			request := makeRequest(boundPlan, mode)
			request.DuckDBFormat = format
			request.Parameters = []protocol.QueryParameter{parameter("limit", "integer", "47")}
			command := protocol.Command{Type: "explain.run", RequestID: id, QueryID: id, SessionID: owner.SessionID, Explain: &request}
			send(command)
			mustRefuse(read())
			review := assess(id, request)
			wantDecision, prefix := "allow", "EXPLAIN ("
			if mode == "analyze" {
				wantDecision, prefix = "confirm", "EXPLAIN (ANALYZE, "
			}
			if review.Assessment == nil || review.Assessment.Decision != wantDecision || review.Assessment.Authorization == "" ||
				len(review.Assessment.Operations) != 1 {
				t.Fatal("raw Explain lost its approval", format, mode, review.Category)
			}
			preview := review.Assessment.Operations[0].Explain
			if preview == nil || !preview.Support.Valid() || preview.Format != format || preview.DuckDBWorkingCopy != "" ||
				preview.Support.Format != "json" || preview.SQL != prefix+"FORMAT "+strings.ToUpper(format)+")\n"+
				strings.Replace(boundPlan, ":limit", "CAST($1 AS BIGINT)", 1) {
				t.Fatal("raw preview rewrote the wrong selection", format, mode)
			}
			command.RequestID, command.QueryID = "substitute-"+id, "substitute-"+id
			command.Authorization = review.Assessment.Authorization
			altered := request
			altered.DuckDBFormat = "graphviz"
			if format == "graphviz" {
				altered.DuckDBFormat = "text"
			}
			command.Explain = &altered
			send(command)
			mustRefuse(read())

			review = assess("exact-"+id, request)
			if review.Assessment == nil || review.Assessment.Authorization == "" {
				t.Fatal("failed to independently review exact raw scope", format, mode, review.Category)
			}
			command.RequestID, command.QueryID = "exact-"+id, "exact-"+id
			command.Authorization, command.Explain = review.Assessment.Authorization, &request
			send(command)
			started, terminal := read(), read()
			result := terminal.Explain
			if started.Type != "query.started" || started.QueryID != command.QueryID || terminal.RequestID != command.RequestID ||
				terminal.Type != "explain.result" || terminal.SessionID != owner.SessionID || terminal.TransactionStatus != "idle" ||
				!terminal.Connected || !terminal.SQLCompleted || terminal.OutcomeUnknown || result == nil || !result.Valid() ||
				result.Format != format || result.Status != "rawOnly" || result.Mode != mode || !result.Complete ||
				len(result.Roots) != 0 || len(result.Nodes) != 0 || len(result.Metrics) != 0 ||
				!strings.HasPrefix(strings.TrimSpace(result.Raw), rawPrefix) {
				t.Fatal("raw Explain did not settle on the reviewed original owner", format, mode, terminal.Type, terminal.Category)
			}
			command.RequestID, command.QueryID = "replay-"+id, "replay-"+id
			send(command)
			mustRefuse(read())
		}
	}
	for _, sql := range []string{"INSERT INTO witness VALUES (2, 9)", "SELECT 1; SELECT 2"} {
		request := makeRequest(sql, "analyze")
		request.DuckDBFormat = "text"
		if refusal := assess("raw-refusal", request); refusal.Type != "error" || refusal.Assessment != nil {
			t.Fatal("non-read acquired the raw native format review")
		}
	}
	const longSQL = "SELECT sum(a.i*b.i) FROM range(150000) a(i), range(150000) b(i)"
	long := makeRequest(longSQL, "analyze")
	review := assess("cancel", long)
	if review.Assessment == nil || review.Assessment.Decision != "confirm" || review.Assessment.Authorization == "" {
		t.Fatal("long read did not receive an Analyze review")
	}
	send(protocol.Command{Type: "explain.run", RequestID: "cancelled-analyze", QueryID: "long-analyze", SessionID: owner.SessionID,
		Explain: &long, Authorization: review.Assessment.Authorization})
	if reply := read(); reply.Type != "query.started" || reply.QueryID != "long-analyze" {
		t.Fatal("prepared Analyze did not start on the original owner")
	}
	send(protocol.Command{Type: "cancel", RequestID: "stop", QueryID: "long-analyze", SessionID: owner.SessionID})
	var acknowledgement, cancelled bool
	for range 2 {
		reply := read()
		if reply.RequestID == "stop" {
			acknowledgement = reply.Type == "cancel.ack" && reply.QueryID == "long-analyze"
		}
		if reply.RequestID == "cancelled-analyze" {
			cancelled = reply.Type == "error" && reply.Category == "cancelled" && reply.Connected && !reply.OutcomeUnknown
		}
	}
	if !acknowledgement || !cancelled {
		t.Fatal("Analyze cancellation lost its original idle read owner")
	}
	send(protocol.Command{Type: "execute", RequestID: "owner-reused", QueryID: "after-stop", SessionID: owner.SessionID,
		SQL: "SELECT 42::BIGINT", ResultValues: protocol.NativeResultValuesFormat})
	started, retained := read(), read()
	if started.Type != "query.started" || retained.Type != "query.result" || retained.TransactionStatus != "idle" ||
		len(retained.Rows) != 1 || retained.Rows[0][0] == nil || *retained.Rows[0][0] != "42" {
		t.Fatal("the same owner could not read after Analyze cancellation")
	}
	send(protocol.Command{Type: "disconnect", RequestID: "close-ordinary", SessionID: owner.SessionID})
	if read().Type != "disconnect.ack" {
		t.Fatal("the ordinary owner did not disconnect")
	}
	for _, scope := range []string{"managed", "agent"} {
		scoped := settings
		scoped.DuckDB = &protocol.DuckDBSettings{Path: path, ReviewedWrites: scope == "managed"}
		scoped.Policy = &protocol.ExecutionPolicy{Environment: "unspecified", ReadOnly: scope != "managed"}
		if scope == "agent" {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			identity := info.Sys().(*syscall.Stat_t)
			scoped.DuckDBFileIdentity = &protocol.DuckDBAgentFileIdentity{
				Device: strconv.FormatUint(uint64(uint32(identity.Dev)), 10), Inode: strconv.FormatUint(identity.Ino, 10),
			}
		}
		send(protocol.Command{Type: "connect", RequestID: "owner-" + scope, Connection: &scoped})
		owner = read()
		if owner.Type != "connect.result" || owner.ExplainSupport != nil ||
			slices.Contains(owner.Capabilities, protocol.VisualExplainCapability) || slices.Contains(owner.Capabilities, protocol.DuckDBExplainCapability) ||
			slices.Contains(owner.Capabilities, protocol.DuckDBWorkingCopyExplainCapability) ||
			slices.Contains(owner.Capabilities, protocol.DuckDBWorkingCopyExplainCTECapability) ||
			slices.Contains(owner.Capabilities, protocol.DuckDBWorkingCopyDMLCapability) ||
			slices.Contains(owner.Capabilities, protocol.DuckDBRawExplainFormatsCapability) ||
			slices.Contains(owner.Capabilities, protocol.DuckDBAdditionalRawExplainFormatsCapability) {
			t.Fatal("a scoped owner could not connect or was offered Explain")
		}
		scopeCapability := protocol.DuckDBReviewedWriteCapability
		if scope == "agent" {
			scopeCapability = protocol.DuckDBAgentFileIdentityCapability
		}
		if !slices.Contains(owner.Capabilities, scopeCapability) {
			t.Fatal("the owner scope was lost while adding Explain")
		}
		if slices.Contains(owner.Capabilities, protocol.ExplainParametersCapability) || slices.Contains(owner.Capabilities, protocol.QueryParametersCapability) ||
			slices.Contains(owner.Capabilities, protocol.DuckDBExactParametersCapability) ||
			assessRead("bound-scoped-"+scope, exactRead, parameters).Category != "capability" {
			t.Fatal("a nonordinary owner acquired a typed query review")
		}
		executeRead("bound-direct-"+scope, exactRead, "unexpected", parameters)
		if refusal := read(); refusal.Category != "capability" || !refusal.SQLNotExecuted {
			t.Fatal("a nonordinary owner executed a typed query")
		}
		request := makeRequest(copySQL, "analyze")
		request.DuckDBWorkingCopy = true
		if refusal := assess("scoped-"+scope, request); refusal.Type != "error" || refusal.Category != "capability" || refusal.Assessment != nil {
			t.Fatal("a scoped owner acquired an Explain review")
		}
		send(protocol.Command{Type: "explain.run", RequestID: "direct-" + scope, QueryID: "query-" + scope,
			SessionID: owner.SessionID, Explain: &request, Authorization: "unexpected"})
		if refusal := read(); refusal.Type != "error" || refusal.Category != "capability" || !refusal.SQLNotExecuted || !refusal.Connected {
			t.Fatal("a scoped owner ran a raw Explain")
		}
		send(protocol.Command{Type: "disconnect", RequestID: "close-" + scope, SessionID: owner.SessionID})
		if read().Type != "disconnect.ack" {
			t.Fatal("a scoped owner did not disconnect")
		}
	}
	send(protocol.Command{Type: "shutdown", RequestID: "shutdown"})
	if read().Type != "shutdown.ack" {
		t.Fatal("headless helper did not acknowledge shutdown")
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	files, listErr := os.ReadDir(directory)
	if err != nil || listErr != nil || !bytes.Equal(before, after) || len(files) != 1 {
		t.Fatal("Explain changed database bytes or created an output file")
	}
}
