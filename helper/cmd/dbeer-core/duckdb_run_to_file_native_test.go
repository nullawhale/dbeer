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
	if hello := read(); hello.Type != "hello.ack" || !slices.Contains(hello.Capabilities, protocol.DuckDBRunToFileCapability) {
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
	execute := func(id, query, token string, request protocol.ExportRequest, stream bool) (protocol.Response, int64, bool) {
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
	const query = `SELECT i, '9007199254740993.1200'::DECIMAL(38,4) AS amount, from_hex('00ff') AS bytes,
      CASE i % 3 WHEN 0 THEN NULL WHEN 1 THEN '' ELSE 'NULL' END AS distinction FROM range(4700) AS sample(i)`
	for _, format := range []string{"csv", "json"} {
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

	cancelled := destination("cancelled", "json")
	const longRead = "SELECT i FROM range(1000000) AS sample(i)"
	token = grant("cancel", longRead, cancelled)
	send(protocol.Command{Type: "execute", RequestID: "cancelled", QueryID: "long-read", SessionID: owner.SessionID,
		SQL: longRead, Authorization: token, Export: &cancelled, ResultValues: protocol.NativeResultValuesFormat, Stream: true})
	if start := read(); start.Type != "query.started" || start.QueryID != "long-read" {
		t.Fatal("export did not start before cancellation")
	}
	for {
		frame := read()
		if frame.Type == "query.progress" && frame.RowCount == 4096 {
			// Hold this specific credit while cancelling so publication cannot win the race.
			send(protocol.Command{Type: "cancel", RequestID: "stop-export", QueryID: "long-read", SessionID: owner.SessionID})
			break
		}
		if frame.Type != "query.chunk" || frame.QueryID != "long-read" {
			t.Fatal("unexpected frame before export cancellation")
		}
		send(protocol.Command{Type: "stream.ack", RequestID: "long-ack-" + strconv.Itoa(frame.Sequence),
			QueryID: frame.QueryID, SessionID: owner.SessionID, Sequence: frame.Sequence})
	}
	var stopped, retired bool
	for range 2 {
		frame := read()
		stopped = stopped || frame.Type == "cancel.ack" && frame.RequestID == "stop-export"
		retired = retired || frame.Type == "error" && frame.Category == "cancelled" &&
			frame.RequestID == "cancelled" && frame.QueryID == "long-read" && !frame.OutcomeUnknown
	}
	if !stopped || !retired {
		t.Fatal("cancelled export lost its terminal or Stop acknowledgement")
	}
	if _, err := os.Lstat(cancelled.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cancelled export published a final file")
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
