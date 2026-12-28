//go:build cgo && darwin && arm64

package main

import (
	"bytes"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"dbeer/helper/internal/exportfile"
	"dbeer/helper/internal/protocol"
)

func TestDuckDBFramedRunToFileCompleteAndFenced(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(dir, "local.duckdb")
	external := filepath.Join(dir, "unshared.txt")
	if err := os.WriteFile(external, []byte("unshared contents"), 0600); err != nil {
		t.Fatal(err)
	}
	fixture, err := sql.Open("duckdb", source)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	for _, statement := range []string{
		"CREATE SEQUENCE counter START 10",
		"CREATE MACRO main.lower(x) AS nextval('counter')",
		"CREATE MACRO main.upper(x) AS (SELECT content FROM read_text('" + strings.ReplaceAll(external, "'", "''") + "'))",
		"CHECKPOINT",
	} {
		if _, err := fixture.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := fixture.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(source)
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
				t.Fatal("helper reply stream closed")
			}
			return response
		case <-time.After(10 * time.Second):
			t.Fatal("Run to File did not settle")
			return protocol.Response{}
		}
	}
	send(protocol.Command{Type: "hello", RequestID: "hello", ProtocolVersion: protocol.Version})
	hello := read()
	if hello.Type != "hello.ack" || !slices.Contains(hello.Capabilities, protocol.DuckDBRunToFileCapability) {
		t.Fatal("native Run to File was not negotiated")
	}
	connection := protocol.Connection{Engine: "duckdb", SSLMode: "disable", DuckDB: &protocol.DuckDBSettings{Path: source},
		Policy: &protocol.ExecutionPolicy{Environment: "unspecified", ReadOnly: true}}
	send(protocol.Command{Type: "connect", RequestID: "owner", Connection: &connection})
	owner := read()
	if owner.Type != "connect.result" || !slices.Contains(owner.Capabilities, protocol.DuckDBRunToFileCapability) {
		t.Fatal("ordinary read-only owner did not negotiate Run to File")
	}

	destination := func(name, format string) protocol.ExportRequest {
		t.Helper()
		path := filepath.Join(dir, name+"."+format)
		captured, err := exportfile.CaptureDestination(path)
		if err != nil {
			t.Fatal(err)
		}
		return protocol.ExportRequest{Path: path, Format: format, Destination: &captured}
	}
	assessment := func(id, query string, request protocol.ExportRequest) protocol.Response {
		send(protocol.Command{Type: "operation.assess", RequestID: "assess-" + id, QueryID: "review-" + id, SessionID: owner.SessionID,
			Operations: []protocol.OperationRequest{{Type: "execute", SQL: query, Export: &request}}})
		return read()
	}
	execute := func(id, query, token string, request protocol.ExportRequest, stream bool, afterMetadata ...func()) (protocol.Response, int64, bool) {
		t.Helper()
		queryID := "run-" + id
		send(protocol.Command{Type: "execute", RequestID: id, QueryID: queryID, SessionID: owner.SessionID,
			SQL: query, Authorization: token, Export: &request, ResultValues: protocol.NativeResultValuesFormat, Stream: stream})
		var progressed int64
		var started bool
		for {
			reply := read()
			if reply.RequestID != id || reply.QueryID != queryID || reply.SessionID != owner.SessionID {
				t.Fatalf("uncorrelated Run to File frame: %s", reply.Type)
			}
			switch reply.Type {
			case "query.started":
				started = true
			case "query.chunk", "query.progress":
				if reply.Type == "query.chunk" && len(reply.Columns) != 0 {
					for _, hook := range afterMetadata {
						hook()
					}
					afterMetadata = nil
				}
				if reply.Type == "query.progress" {
					progressed = reply.RowCount
				}
				send(protocol.Command{Type: "stream.ack", RequestID: "ack-" + id + "-" + strconv.Itoa(reply.Sequence),
					QueryID: queryID, SessionID: owner.SessionID, Sequence: reply.Sequence})
			default:
				return reply, progressed, started
			}
		}
	}
	grant := func(id, query string, request protocol.ExportRequest) string {
		t.Helper()
		r := assessment(id, query, request)
		if r.Type != "operation.assessment" || r.Assessment == nil || r.Assessment.Decision != "allow" || r.Assessment.Authorization == "" {
			t.Fatalf("operation did not receive exact read approval: %s %s", r.Type, r.Message)
		}
		return r.Assessment.Authorization
	}
	parquet := slices.Contains(hello.Capabilities, protocol.DuckDBParquetRunToFileCapability)
	if parquet != slices.Contains(owner.Capabilities, protocol.DuckDBParquetRunToFileCapability) ||
		!parquet && os.Getenv("DBEER_REQUIRE_DUCKDB_PARQUET_EXPORT") == "1" {
		t.Fatal("native held-descriptor Parquet export was required but unavailable")
	}
	formats := []string{"csv", "json"}
	if parquet {
		formats = append(formats, "parquet")
	}

	const query = `SELECT i, '9007199254740993.1200'::DECIMAL(38,4) AS amount, from_hex('00ff') AS bytes,
      CASE i % 3 WHEN 0 THEN NULL WHEN 1 THEN '' ELSE 'NULL' END AS distinction FROM range(4700) AS sample(i)`
	for _, format := range formats {
		request := destination("complete", format)
		token := grant(format, query, request)
		r, progressed, started := execute("full-"+format, query, token, request, true)
		if !started || r.Type != "query.result" || !r.Streamed || r.ExportPath != request.Path || r.ExportFormat != format ||
			r.ExportRowCount != 4700 || progressed != 4700 || !r.Truncated || r.DisplayedRowCount != 1000 ||
			r.RowCount != 4700 || len(r.ResultSets) != 1 || r.ResultSets[0].RowCount != 4700 {
			t.Fatalf("%s complete export lost ACK/full count: type=%s category=%s exported=%d progressed=%d displayed=%d (%s)", format, r.Type, r.Category, r.ExportRowCount, progressed, r.DisplayedRowCount, r.Message)
		}
		saved, err := os.ReadFile(request.Path)
		if err != nil {
			t.Fatal(err)
		}
		if format == "csv" {
			cells, err := csv.NewReader(bytes.NewReader(saved)).ReadAll()
			if err != nil || len(cells) != 4701 || !slices.Equal(cells[1], []string{"0", "9007199254740993.1200", "AP8=", "\\N"}) ||
				cells[2][3] != "" || cells[3][3] != "NULL" || cells[4700][0] != "4699" {
				t.Fatal("CSV lost an exact cell, row, or NULL distinction")
			}
		} else if format == "parquet" {
			verifyRunToFileParquet(t, request.Path, saved)
		} else {
			var exported struct {
				Version            int
				NativeValuesFormat string
				ResultSets         []struct {
					Metadata protocol.ResultSet
					Rows     []struct {
						Values       []*string
						NativeValues []protocol.NativeValue
					}
				}
			}
			if err := json.Unmarshal(saved, &exported); err != nil || exported.Version != 2 ||
				exported.NativeValuesFormat != protocol.NativeResultValuesFormat || len(exported.ResultSets) != 1 {
				t.Fatal("JSON did not publish the standard native result envelope")
			}
			set := exported.ResultSets[0]
			if len(set.Rows) != 4700 || set.Metadata.Truncated || set.Metadata.RowCount != 4700 ||
				set.Metadata.DisplayedRowCount != 4700 || set.Rows[0].Values[3] != nil ||
				set.Rows[0].NativeValues[3].Kind != "null" || *set.Rows[0].NativeValues[1].Value != "9007199254740993.1200" ||
				*set.Rows[0].NativeValues[2].Value != "AP8=" || *set.Rows[1].NativeValues[3].Value != "" ||
				*set.Rows[2].NativeValues[3].Value != "NULL" || *set.Rows[4699].NativeValues[0].Value != "4699" {
				t.Fatal("JSON lost exact native row data or marked complete data truncated")
			}
		}
		if replay, _, began := execute("repeat-"+format, query, token, request, false); began || !replay.SQLNotExecuted {
			t.Fatal("a used file export grant dispatched twice")
		}
	}
	if parquet {
		parameterExport := destination("parquet-parameter", "parquet")
		parameter := "1"
		send(protocol.Command{Type: "operation.assess", RequestID: "parquet-bound", QueryID: "review-parquet-bound", SessionID: owner.SessionID,
			Operations: []protocol.OperationRequest{{Type: "execute", SQL: "SELECT $value::BIGINT AS n", Export: &parameterExport,
				Parameters: []protocol.QueryParameter{{Name: "value", Type: "integer", Value: &parameter}}}}})
		if r := read(); r.Type != "error" || r.Category != "capability" || r.Assessment != nil {
			t.Fatal("a typed-binding request acquired a Parquet export authorization")
		}
		const scalars = `SELECT true AS flag, -128::SMALLINT AS small, 127::TINYINT AS tiny, 123::INTEGER AS signed_int,
			255::UTINYINT AS u8, 65535::USMALLINT AS u16, 4294967295::UINTEGER AS u32, 18446744073709551615::UBIGINT AS u64,
			0.125::FLOAT AS ratio, -1.25::DOUBLE AS score, DATE '2024-02-29' AS day_value, TIME '12:34:56.123456' AS clock_value,
			TIMESTAMP '2024-02-29 12:34:56.123456' AS stamp, TIMESTAMP_NS '2024-02-29 12:34:56.123456789' AS nanos,
			TIMESTAMPTZ '2024-02-29 12:34:56+03' AS absolute_time, UUID '6d46f045-8231-4f4b-9cbd-04db6ec307c6' AS token`
		typed := destination("parquet-typed", "parquet")
		typedResult, _, _ := execute("parquet-typed", scalars, grant("parquet-typed", scalars, typed), typed, false)
		if typedResult.Type != "query.result" || typedResult.ExportRowCount != 1 || typedResult.ExportPath != typed.Path {
			t.Fatal("extended scalar Parquet result did not round trip", typedResult.Type, typedResult.Message)
		}
		for i, unsupported := range []string{"SELECT 1::HUGEINT AS unsupported", "SELECT 1::BIGINT AS V, 2::BIGINT AS v"} {
			id := "parquet-unsupported-" + strconv.Itoa(i)
			request := destination(id, "parquet")
			r, _, _ := execute(id, unsupported, grant(id, unsupported, request), request, false)
			if r.Type != "error" || r.Category != "export" || r.ExportPublication != "notPublished" || !r.Connected {
				t.Fatalf("unproven Parquet shape escaped the typed scope: %+v", r)
			}
			if _, err := os.Lstat(request.Path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("an unproven Parquet file was published")
			}
		}
		raced := destination("parquet-late-peer", "parquet")
		r, _, _ := execute("parquet-late-peer", query, grant("parquet-late-peer", query, raced), raced, true, func() {
			if err := os.WriteFile(raced.Path, []byte("peer-owned destination"), 0600); err != nil {
				t.Fatal(err)
			}
		})
		if r.Type != "error" || r.Category != "export" || r.ExportPublication != "notPublished" || !r.SQLCompleted {
			t.Fatalf("late Parquet occupancy did not preserve the acknowledged SQL/export distinction: %+v", r)
		}
		if b, err := os.ReadFile(raced.Path); err != nil || string(b) != "peer-owned destination" {
			t.Fatal("Parquet publication replaced the late destination peer")
		}
		request := destination("parquet-empty", "parquet")
		empty := "SELECT 1::BIGINT AS n WHERE false"
		r, _, _ = execute("parquet-empty", empty, grant("parquet-empty", empty, request), request, false)
		if r.Type != "query.result" || r.ExportRowCount != 0 || r.ExportPath != request.Path {
			t.Fatalf("native zero-row Parquet lost schema or exact receipt: %+v", r)
		}
	}
	request := destination("exact", "csv")
	if r, _, began := execute("no-grant", "SELECT 1", "", request, false); began || !r.SQLNotExecuted {
		t.Fatal("unreviewed export dispatched")
	}
	token := grant("bound-path", "SELECT 1", request)
	changed := destination("unapproved", "csv")
	if r, _, began := execute("changed-path", "SELECT 1", token, changed, false); began || !r.SQLNotExecuted {
		t.Fatal("reviewed export changed its destination")
	}
	token = grant("late-occupancy", "SELECT 1", request)
	if err := os.WriteFile(request.Path, []byte("peer bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if r, _, _ := execute("occupied", "SELECT 1", token, request, true); !r.SQLNotExecuted || r.ExportPublication != "notPublished" {
		t.Fatal("an occupied destination reached SQL execution")
	}
	if peer, err := os.ReadFile(request.Path); err != nil || string(peer) != "peer bytes" {
		t.Fatal("export replaced the peer path")
	}
	collision := destination("null-marker-collision", "csv")
	marker := "CSV-NULL"
	collision.NullMarker = &marker
	const colliding = "SELECT CASE i WHEN 1400 THEN 'CSV-NULL' ELSE i::VARCHAR END FROM range(1600) AS sample(i)"
	token = grant("collision", colliding, collision)
	if r, _, began := execute("collision", colliding, token, collision, true); !began || r.Type != "error" ||
		r.Category != "export" || r.Message != exportfile.ErrNullCollision.Error() {
		t.Fatal("late CSV NULL marker collision was not identified")
	}
	if _, err := os.Lstat(collision.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("partial CSV published after a late NULL marker collision")
	}

	cancelFormats := []string{"json"}
	if parquet {
		cancelFormats = append(cancelFormats, "parquet")
	}
	for _, format := range cancelFormats {
		cancelled := destination("cancelled", format)
		const longRead = "SELECT i FROM range(1000000) AS sample(i)"
		token = grant("cancel-"+format, longRead, cancelled)
		send(protocol.Command{Type: "execute", RequestID: "cancelled-" + format, QueryID: "long-read-" + format, SessionID: owner.SessionID,
			SQL: longRead, Authorization: token, Export: &cancelled, ResultValues: protocol.NativeResultValuesFormat, Stream: true})
		if start := read(); start.Type != "query.started" || start.QueryID != "long-read-"+format {
			t.Fatal("export did not start before cancellation")
		}
		for {
			frame := read()
			if frame.Type == "query.progress" && frame.RowCount == 4096 {
				// Hold this specific credit while cancelling so publication cannot win the race.
				send(protocol.Command{Type: "cancel", RequestID: "stop-export-" + format, QueryID: "long-read-" + format, SessionID: owner.SessionID})
				break
			}
			if frame.Type != "query.chunk" || frame.QueryID != "long-read-"+format {
				t.Fatal("unexpected frame before export cancellation")
			}
			send(protocol.Command{Type: "stream.ack", RequestID: "long-ack-" + format + "-" + strconv.Itoa(frame.Sequence),
				QueryID: frame.QueryID, SessionID: owner.SessionID, Sequence: frame.Sequence})
		}
		var stopped, retired bool
		for range 2 {
			frame := read()
			stopped = stopped || frame.Type == "cancel.ack" && frame.RequestID == "stop-export-"+format
			retired = retired || frame.Type == "error" && frame.Category == "cancelled" &&
				frame.RequestID == "cancelled-"+format && frame.QueryID == "long-read-"+format && !frame.OutcomeUnknown &&
				(format != "parquet" || frame.ExportPublication == "notPublished")
		}
		if !stopped || !retired {
			t.Fatal("cancelled export lost its terminal or Stop acknowledgement")
		}
		if _, err := os.Lstat(cancelled.Path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("cancelled export published a final file")
		}
	}

	for i, blocked := range []string{"SELECT upper('share')", "SELECT lower('share')"} {
		id := strconv.Itoa(i)
		request := destination("macro-"+id, "json")
		token := grant("macro-"+id, blocked, request)
		if r, _, began := execute("macro-"+id, blocked, token, request, true); !began || r.Type != "error" || r.ExportPath != "" {
			t.Fatal("a stored macro escaped native read-only/external-file policy")
		}
		if _, err := os.Lstat(request.Path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("a refused macro published output")
		}
	}
	for i, blocked := range []string{"COPY (SELECT 1) TO '" + filepath.Join(dir, "unexpected.csv") + "'", "SELECT 1; SELECT 2"} {
		if r := assessment("unsafe-"+strconv.Itoa(i), blocked, changed); r.Assessment == nil || r.Assessment.Decision != "deny" || r.Assessment.Authorization != "" {
			t.Fatal("non-read or multiple SQL statements acquired an export grant")
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, "unexpected.csv")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("raw COPY wrote a file")
	}
	send(protocol.Command{Type: "disconnect", RequestID: "close-ordinary", SessionID: owner.SessionID})
	if read().Type != "disconnect.ack" {
		t.Fatal("ordinary owner did not disconnect")
	}

	for _, mode := range []string{"agent", "managed"} {
		scoped := connection
		scoped.DuckDB = &protocol.DuckDBSettings{Path: source, ReviewedWrites: mode == "managed"}
		scoped.Policy = &protocol.ExecutionPolicy{Environment: "unspecified", ReadOnly: mode != "managed"}
		if mode == "agent" {
			info, err := os.Stat(source)
			if err != nil {
				t.Fatal(err)
			}
			identity := info.Sys().(*syscall.Stat_t)
			scoped.DuckDBFileIdentity = &protocol.DuckDBAgentFileIdentity{
				Device: strconv.FormatUint(uint64(uint32(identity.Dev)), 10), Inode: strconv.FormatUint(identity.Ino, 10),
			}
		}
		send(protocol.Command{Type: "connect", RequestID: mode, Connection: &scoped})
		owner = read()
		if owner.Type != "connect.result" || slices.Contains(owner.Capabilities, protocol.DuckDBRunToFileCapability) {
			t.Fatalf("scoped owner failed to connect or offered Run to File: %s", mode)
		}
		if r := assessment(mode, "SELECT 1", changed); r.Type != "error" || r.Assessment != nil {
			t.Fatal("scoped owner acquired file export authority")
		}
		if r, _, began := execute("raw-"+mode, "SELECT 1", "irrelevant", changed, true); began || !r.SQLNotExecuted {
			t.Fatal("scoped owner dispatched file export")
		}
		send(protocol.Command{Type: "disconnect", RequestID: "close-" + mode, SessionID: owner.SessionID})
		if read().Type != "disconnect.ack" {
			t.Fatal("scoped owner did not disconnect")
		}
	}
	if after, err := os.ReadFile(source); err != nil || !bytes.Equal(before, after) {
		t.Fatal("read-only export changed its source file")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".dbeer-export-") {
			t.Fatal("a private export staging entry was retained")
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("headless helper did not finish")
	}
}

func verifyRunToFileParquet(t *testing.T, path string, file []byte) {
	t.Helper()
	if !bytes.HasPrefix(file, []byte("PAR1")) || !bytes.HasSuffix(file, []byte("PAR1")) {
		t.Fatal("the native output is missing its Parquet header or footer")
	}
	db, err := sql.Open("duckdb", "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.QueryContext(t.Context(), "SELECT i, amount::VARCHAR, hex(bytes), distinction FROM read_parquet(?)", path)
	if err != nil {
		t.Fatal("independent native library could not reopen the complete export", err)
	}
	defer rows.Close()
	i := int64(0)
	for rows.Next() {
		var key int64
		var amount, blob string
		var value sql.NullString
		if err := rows.Scan(&key, &amount, &blob, &value); err != nil {
			t.Fatal(err)
		}
		if key != i || amount != "9007199254740993.1200" || blob != "00FF" ||
			(value.Valid != (i%3 != 0)) || i%3 == 1 && value.String != "" || i%3 == 2 && value.String != "NULL" {
			t.Fatalf("Parquet lost an exact native field in result row %d", i)
		}
		i++
	}
	if err := rows.Err(); err != nil || i != 4700 {
		t.Fatal("Parquet contains incomplete result data", err)
	}
}
