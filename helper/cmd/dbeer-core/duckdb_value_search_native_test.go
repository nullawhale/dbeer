//go:build cgo && darwin && arm64

package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	_ "github.com/duckdb/duckdb-go/v2"
)

func TestDuckDBFramedValueSearchUsesDedicatedExactOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "value-search.duckdb")
	database, err := sql.Open("duckdb", path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.ExecContext(t.Context(), `CREATE TABLE choices(id BIGINT, v VARCHAR, b BLOB, amount DECIMAL(38,9), unsupported MAP(VARCHAR, BIGINT));
		INSERT INTO choices VALUES
			(-9223372036854775808, 'NULL', system.main.from_hex('00ff'), 12345678901234567890123456789.012345678, map {'k': 42}),
			(2, NULL, NULL, NULL, NULL), (3,'null', system.main.from_hex('00fe'), 0.000000001, NULL),
			(4, '', system.main.from_hex(''), NULL, NULL);
		CREATE TABLE abundant(id BIGINT);
		INSERT INTO abundant SELECT 7 FROM system.main.range(201);
		CREATE TABLE keyed(id BIGINT PRIMARY KEY, shadow BIGINT, payload VARCHAR);
		INSERT INTO keyed VALUES (-9223372036854775808,-9223372036854775808,'original'),(7,8,'other');
		CREATE TABLE compound(id BIGINT, pair BIGINT, PRIMARY KEY(id,pair));
		INSERT INTO compound VALUES (-9223372036854775808,7);
		CREATE TABLE scalar_key(id DECIMAL(38,9) PRIMARY KEY);
		INSERT INTO scalar_key VALUES (-9223372036854775808), (-9223372036854775808.000000001);
		CREATE TABLE time_key(id TIMESTAMP_NS PRIMARY KEY, label VARCHAR);
		INSERT INTO time_key VALUES ('1969-12-31 23:59:59.999999999','before'),('1970-01-01 00:00:00','after');
		CREATE VIEW choices_view AS SELECT id FROM choices;
		CHECKPOINT`); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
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
	encoder := json.NewEncoder(writer)
	send := func(command protocol.Command) {
		t.Helper()
		if err := encoder.Encode(command); err != nil {
			t.Fatal(err)
		}
	}
	read := func() protocol.Response {
		t.Helper()
		select {
		case response := <-replies:
			return response
		case <-time.After(5 * time.Second):
			t.Fatal("DuckDB value search helper did not settle")
			return protocol.Response{}
		}
	}
	send(protocol.Command{Type: "hello", RequestID: "hello", ProtocolVersion: protocol.Version})
	if reply := read(); reply.Type != "hello.ack" || !slices.Contains(reply.Capabilities, protocol.DuckDBValueSearchCapability) ||
		!slices.Contains(reply.Capabilities, protocol.DuckDBSearchPredicatesCapability) ||
		!slices.Contains(reply.Capabilities, protocol.DuckDBSearchScalarMatchesCapability) ||
		!slices.Contains(reply.Capabilities, protocol.DuckDBFreshSampleCapability) {
		t.Fatal("native helper did not advertise value search")
	}
	connection := protocol.Connection{Engine: "duckdb", SSLMode: "disable",
		DuckDB: &protocol.DuckDBSettings{Path: path}, Policy: &protocol.ExecutionPolicy{Environment: "unspecified", ReadOnly: true}}
	send(protocol.Command{Type: "connect", RequestID: "ordinary", Connection: &connection})
	ordinary := read()
	if ordinary.Type != "connect.result" || slices.Contains(ordinary.Capabilities, protocol.DuckDBValueSearchCapability) ||
		!slices.Contains(ordinary.Capabilities, protocol.DuckDBFreshSampleCapability) {
		t.Fatalf("ordinary DuckDB owner result: %s, %s, %s, %v", ordinary.Type, ordinary.Category, ordinary.Message, ordinary.Capabilities)
	}
	connection.SessionPurpose = protocol.DuckDBValueSearchPurpose
	send(protocol.Command{Type: "connect", RequestID: "search", Connection: &connection})
	owner := read()
	wantCaps := []string{"catalog", "cancel", "serverReadOnly", protocol.NativeResultValuesCapability,
		protocol.DuckDBReadOnlyCapability, protocol.DuckDBCatalogCapability, protocol.DuckDBBrowseCapability,
		protocol.BrowseFilterTreeCapability, protocol.DuckDBBrowseFiltersCapability, protocol.DuckDBValueSearchCapability}
	if owner.Type != "connect.result" || owner.SessionID == ordinary.SessionID || owner.TransactionStatus != "idle" ||
		!reflect.DeepEqual(owner.Capabilities, wantCaps) {
		t.Fatalf("DuckDB search owner scope drifted: %s, %v", owner.Type, owner.Capabilities)
	}
	send(protocol.Command{Type: "catalog", RequestID: "source-browse", SessionID: ordinary.SessionID, QueryID: "source-browse",
		ResultValues: protocol.NativeResultValuesFormat, Catalog: &protocol.CatalogRequest{
			Kind: "browse", Schema: "main", Object: "choices", ObjectKind: "table"}})
	if started, result := read(), read(); started.Type != "query.started" || result.Type != "query.result" ||
		result.SessionID != ordinary.SessionID || len(result.NativeValues) != 4 {
		t.Fatal("ordinary stored table Browse failed")
	}
	sample := protocol.Command{Type: "catalog", RequestID: "dedicated-sample", SessionID: owner.SessionID, QueryID: "dedicated-sample",
		ResultValues: protocol.NativeResultValuesFormat, Catalog: &protocol.CatalogRequest{
			Kind: protocol.DuckDBFreshSampleCatalogKind, Schema: "main", Object: "choices", ObjectKind: "table",
			DuckDBProfileSample: &protocol.DuckDBProfileSampleRequest{SourceQueryID: "source-browse", Column: "b", RowLimit: 2}}}
	send(sample)
	if refused := read(); refused.Type != "error" || refused.Category != "capability" || !refused.SQLNotExecuted {
		t.Fatal("DuckDB search owner admitted a sample for an unrelated table owner")
	}
	sample.RequestID, sample.QueryID, sample.SessionID = "ordinary-sample", "ordinary-sample", ordinary.SessionID
	send(sample)
	if started, result := read(), read(); started.Type != "query.started" || result.Type != "query.result" ||
		result.QueryID != sample.QueryID || result.SessionID != sample.SessionID || result.TransactionStatus != "idle" ||
		len(result.NativeValues) != 2 || result.RowCount != 3 || !result.Truncated ||
		len(result.Columns) != 1 || result.Columns[0].Name != "b" || result.Columns[0].NativeType != "BLOB" {
		t.Fatal("ordinary keyless native sample lost its exact column or bounded receipt")
	}
	send(protocol.Command{Type: "execute", RequestID: "raw", SessionID: owner.SessionID, QueryID: "raw", SQL: "SELECT 1"})
	if refused := read(); refused.Type != "error" || refused.Category != "capability" || !refused.SQLNotExecuted {
		t.Fatal("DuckDB search owner admitted raw SQL")
	}
	exact := "42"
	const sqlWithParameter = "SELECT :input"
	parameters := []protocol.QueryParameter{{Name: "input", Type: "integer", Value: &exact}}
	operations := []protocol.OperationRequest{{Type: "execute", SQL: sqlWithParameter, Parameters: parameters}}
	send(protocol.Command{Type: "operation.assess", RequestID: "typed-review", QueryID: "typed-review",
		SessionID: ordinary.SessionID, Operations: operations})
	review := read()
	if review.Assessment == nil || review.Assessment.Authorization == "" {
		t.Fatal("ordinary owner did not receive its typed approval")
	}
	send(protocol.Command{Type: "operation.assess", RequestID: "wrong-typed-review", QueryID: "wrong-typed-review",
		SessionID: owner.SessionID, Operations: operations})
	if refused := read(); refused.Type != "error" || refused.Category != "capability" {
		t.Fatal("DuckDB search owner admitted typed review")
	}
	execute := protocol.Command{Type: "execute", RequestID: "wrong-typed-execute", QueryID: "wrong-typed-execute",
		SessionID: owner.SessionID, SQL: sqlWithParameter, Parameters: parameters, Authorization: review.Assessment.Authorization,
		ResultValues: protocol.NativeResultValuesFormat}
	send(execute)
	if refused := read(); refused.Type != "error" || refused.Category != "capability" || !refused.SQLNotExecuted || refused.SessionID != owner.SessionID {
		t.Fatal("DuckDB search owner admitted bound SQL using the ordinary owner's approval")
	}
	execute.RequestID, execute.QueryID, execute.SessionID = "original-typed-execute", "original-typed-execute", ordinary.SessionID
	send(execute)
	if started := read(); started.Type != "query.started" || started.SessionID != ordinary.SessionID {
		t.Fatal("original typed approval was lost across owners")
	}
	if reported := read(); reported.Type != "query.result" || reported.SessionID != ordinary.SessionID ||
		len(reported.NativeValues) != 1 || len(reported.NativeValues[0]) != 1 || reported.NativeValues[0][0].Kind != "integer" {
		t.Fatal("original owner could not complete its typed execution")
	}
	browse := func(id, table, column, operator string, value *string) protocol.Command {
		return protocol.Command{Type: "catalog", RequestID: id, SessionID: owner.SessionID, QueryID: id, Stream: true,
			ResultValues: protocol.NativeResultValuesFormat, Catalog: &protocol.CatalogRequest{
				Kind: "browse", Schema: "main", Object: table, ObjectKind: "table",
				FilterExpression: &protocol.CatalogFilterExpression{Kind: "condition",
					Condition: &protocol.CatalogFilter{Column: column, Operator: operator, Value: value}},
			}}
	}
	for id, command := range []protocol.Command{
		browse("untyped", "choices", "v", "isNull", nil),
		browse("paging", "choices", "v", "isNull", nil),
		browse("view", "choices_view", "v", "isNull", nil),
	} {
		switch id {
		case 0:
			command.ResultValues = ""
		case 1:
			command.Catalog.Page = 1
		case 2:
			command.Catalog.ObjectKind = "view"
		}
		send(command)
		if refused := read(); refused.Type != "error" || refused.Category != "capability" {
			t.Fatalf("DuckDB search owner admitted an unrelated catalog shape: %s", command.RequestID)
		}
	}
	objects := protocol.Command{Type: "catalog", RequestID: "objects", QueryID: "objects", SessionID: owner.SessionID,
		Catalog: &protocol.CatalogRequest{Kind: "objects", Schema: "main", ObjectKind: "table"}}
	send(objects)
	if read().Type != "query.started" {
		t.Fatal("DuckDB table inventory did not start")
	}
	if result := read(); result.Type != "query.result" || result.RowCount != 6 || len(result.Rows) != 6 ||
		slices.ContainsFunc(result.Rows, func(row []*string) bool { return len(row) != 5 || row[1] == nil || *row[1] != "table" }) {
		t.Fatal("DuckDB search table inventory included a non-table")
	}
	for index, test := range []struct {
		name, column, op, input, kind, exact string
	}{
		{"literal null", "v", "eq", "NULL", "text", "NULL"},
		{"empty text", "v", "eq", "", "text", ""},
		{"contains", "v", "contains", "ULL", "text", "NULL"},
		{"SQL null", "v", "isNull", "", "null", ""},
		{"binary", "b", "eq", "AP8=", "binary", "AP8="},
		{"empty binary", "b", "eq", "", "binary", ""},
		{"BIGINT", "id", "eq", "-9223372036854775808", "integer", "-9223372036854775808"},
		{"DECIMAL", "amount", "eq", "12345678901234567890123456789.012345678", "decimal", "12345678901234567890123456789.012345678"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var operand *string
			if test.op != "isNull" {
				operand = &test.input
			}
			id := "value" + strconv.Itoa(index)
			send(browse(id, "choices", test.column, test.op, operand))
			if read().Type != "query.started" {
				t.Fatal("typed DuckDB search did not start")
			}
			result := read()
			if result.Type != "query.result" || result.RequestID != id || result.QueryID != id || result.SessionID != owner.SessionID ||
				result.SQL != "" || result.RowCount != 1 || len(result.Columns) != 1 || result.Columns[0].Name != test.column ||
				len(result.NativeValues) != 1 || len(result.NativeValues[0]) != 1 {
				t.Fatalf("typed search lost its exact projection or original query scope: %s, %v", result.Type, result.Category)
			}
			cell := result.NativeValues[0][0]
			if cell.Kind != test.kind || (test.kind == "null" && cell.Value != nil) ||
				(test.kind != "null" && (cell.Value == nil || *cell.Value != test.exact)) {
				t.Fatalf("typed search did not retain the native scalar kind or exact value: %#v", cell)
			}
		})
	}
	seven := "7"
	send(browse("bounded", "abundant", "id", "eq", &seven))
	if read().Type != "query.started" {
		t.Fatal("bounded DuckDB search did not start")
	}
	if result := read(); result.Type != "query.result" || result.RowCount != 200 || len(result.NativeValues) != 200 {
		t.Fatal("DuckDB search did not enforce the 200-row observation limit")
	}
	connection.DuckDBSearchMatches = true
	send(protocol.Command{Type: "connect", RequestID: "search-match-owner", Connection: &connection})
	matchOwner := read()
	if matchOwner.Type != "connect.result" || !slices.Contains(matchOwner.Capabilities, protocol.DuckDBSearchMatchOpenCapability) ||
		slices.Contains(matchOwner.Capabilities, protocol.DuckDBSearchScalarMatchesCapability) {
		t.Fatal("same native read-only instance did not offer reviewed re-open", matchOwner.Message)
	}
	findExact := func(id, table, column string) protocol.Response {
		t.Helper()
		key := "-9223372036854775808"
		command := browse(id, table, column, "eq", &key)
		command.SessionID = matchOwner.SessionID
		send(command)
		if read().Type != "query.started" {
			t.Fatal("original search did not start")
		}
		result := read()
		if result.Type != "query.result" || result.RowCount != 1 || result.SessionID != matchOwner.SessionID {
			t.Fatal("the exact current observation did not settle", result.Message)
		}
		return result
	}
	original := findExact("key-match", "keyed", "id")
	if !protocol.ValidDuckDBSearchMatchReceipt(original.DuckDBSearchMatch) ||
		findExact("not-pk", "keyed", "shadow").DuckDBSearchMatch != "" ||
		findExact("composite", "compound", "id").DuckDBSearchMatch != "" ||
		findExact("scalar-legacy", "scalar_key", "id").DuckDBSearchMatch != "" ||
		findExact("keyless", "choices", "id").DuckDBSearchMatch != "" {
		t.Fatal("exact match authority was issued outside the native singleton primary-key scope")
	}
	reopen := connection
	reopen.SessionPurpose, reopen.DuckDBSearchMatches, reopen.DuckDBSearchMatchOpen = "", false, original.DuckDBSearchMatch
	send(protocol.Command{Type: "connect", RequestID: "open-original-match", Connection: &reopen})
	target := read()
	if target.Type != "connect.result" || target.SessionID == matchOwner.SessionID ||
		!slices.Contains(target.Capabilities, protocol.DuckDBBrowseCapability) ||
		slices.Contains(target.Capabilities, protocol.DuckDBValueSearchCapability) ||
		slices.Contains(target.Capabilities, protocol.DuckDBReviewedWriteCapability) {
		t.Fatal("reopen did not create an independent ordinary read-only connection", target.Message)
	}
	key := "-9223372036854775808"
	guarded := browse("original-result", "keyed", "id", "eq", &key)
	guarded.SessionID = target.SessionID
	send(guarded)
	if started, result := read(), read(); started.Type != "query.started" || result.Type != "query.result" ||
		result.SessionID != target.SessionID || len(result.NativeValues) != 1 || len(result.Columns) != 3 ||
		*result.NativeValues[0][2].Value != "original" || result.DuckDBSearchMatch != "" {
		t.Fatal("ordinary result lost original read-only match")
	}
	send(protocol.Command{Type: "connect", RequestID: "replay", Connection: &reopen})
	if result := read(); result.Type != "error" || result.Category != "conflict" {
		t.Fatal("a consumed original receipt was replayed")
	}
	connection.DuckDBSearchScalarMatches = true
	send(protocol.Command{Type: "connect", RequestID: "scalar-owner", Connection: &connection})
	matchOwner = read()
	if matchOwner.Type != "connect.result" || !slices.Contains(matchOwner.Capabilities, protocol.DuckDBSearchMatchOpenCapability) ||
		!slices.Contains(matchOwner.Capabilities, protocol.DuckDBSearchScalarMatchesCapability) {
		t.Fatal("the scalar search opt-in was not paired with the dedicated owner")
	}
	decimal := findExact("decimal-match", "scalar_key", "id")
	if !protocol.ValidDuckDBSearchMatchReceipt(decimal.DuckDBSearchMatch) || !decimal.ValidDuckDBSearchObservation() ||
		*decimal.NativeValues[0][0].Value != "-9223372036854775808.000000000" {
		t.Fatal("the scalar search receipt lost the original DECIMAL scale")
	}
	reopen.DuckDBSearchMatchOpen = decimal.DuckDBSearchMatch
	send(protocol.Command{Type: "connect", RequestID: "open-scalar-match", Connection: &reopen})
	if result := read(); result.Type != "connect.result" || result.SessionID == matchOwner.SessionID ||
		slices.Contains(result.Capabilities, protocol.DuckDBSearchScalarMatchesCapability) {
		t.Fatal("the exact scalar key did not reopen on an independent ordinary owner")
	}
	connection.DuckDBSearchPredicates = true
	send(protocol.Command{Type: "connect", RequestID: "predicates", Connection: &connection})
	matchOwner = read()
	if matchOwner.Type != "connect.result" || !slices.Contains(matchOwner.Capabilities, protocol.DuckDBSearchPredicatesCapability) {
		t.Fatal("the extended predicates were not negotiated")
	}
	lower, upper := "1969-12-31 23:59:59.999999999", "1970-01-01 00:00:00"
	interval := browse("clock-range", "time_key", "id", "gte", &lower)
	interval.SessionID = matchOwner.SessionID
	interval.Catalog.FilterExpression = &protocol.CatalogFilterExpression{Kind: "and", Children: []protocol.CatalogFilterExpression{
		*interval.Catalog.FilterExpression, *browse("clock-end", "time_key", "id", "lte", &upper).Catalog.FilterExpression}}
	send(interval)
	if started, r := read(), read(); started.Type != "query.started" || r.Type != "query.result" || r.RowCount != 2 || r.DuckDBSearchMatch != "" || len(r.Columns) != 1 {
		t.Fatal("the interval was not limited to its one projection")
	}
	clock := browse("clock-match", "time_key", "id", "eq", &lower)
	clock.SessionID = matchOwner.SessionID
	send(clock)
	started, observation := read(), read()
	if started.Type != "query.started" || !observation.ValidDuckDBSearchObservation() || !protocol.ValidDuckDBSearchMatchReceipt(observation.DuckDBSearchMatch) {
		t.Fatal("missing timestamp receipt")
	}
	reopen.DuckDBSearchMatchOpen = observation.DuckDBSearchMatch
	send(protocol.Command{Type: "connect", RequestID: "open-clock", Connection: &reopen})
	joined := read()
	if joined.Type != "connect.result" || !slices.Contains(joined.Capabilities, protocol.DuckDBSearchPredicatesCapability) ||
		slices.Contains(joined.Capabilities, protocol.DuckDBValueSearchCapability) {
		t.Fatal("the original key cannot be filtered on the detached owner")
	}
	clock.RequestID, clock.QueryID, clock.SessionID = "clock-recheck", "clock-recheck", joined.SessionID
	send(clock)
	if started, r := read(), read(); started.Type != "query.started" || r.Type != "query.result" || r.RowCount != 1 || len(r.Columns) != 2 || *r.Rows[0][1] != "before" {
		t.Fatal("the bound timestamp drifted during reopen")
	}
	send(protocol.Command{Type: "shutdown", RequestID: "shutdown"})
	if read().Type != "shutdown.ack" || <-ended != nil {
		t.Fatal("DuckDB search helper did not shut down")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("DuckDB value search changed the selected file")
	}
}
