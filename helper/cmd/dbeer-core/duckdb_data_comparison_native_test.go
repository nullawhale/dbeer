//go:build cgo && darwin && arm64

package main

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	tc "dbeer/helper/internal/tablecapture"
)

func TestDuckDBFramedTableDataComparisonRetainsReadOnlyExactReport(t *testing.T) {
	seed := func(name, blob string) *protocol.DataReadSide {
		t.Helper()
		path := filepath.Join(t.TempDir(), name)
		db, err := sql.Open("duckdb", path)
		if err != nil {
			t.Fatal(err)
		}
		for _, query := range []string{
			"CREATE TABLE items (key_col BIGINT PRIMARY KEY, amount DECIMAL(38,18), bytes BLOB, note VARCHAR)",
			"INSERT INTO items VALUES (-9223372036854775808,'12345678901234567890.123456789012345678',from_hex('" + blob + "'),'NULL')," +
				"(42,NULL,NULL,NULL),(9223372036854775807,NULL,from_hex(''),'')",
		} {
			if _, err := db.ExecContext(t.Context(), query); err != nil {
				_ = db.Close()
				t.Fatal(err)
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			after, err := os.ReadFile(path)
			if err != nil || !slices.Equal(after, content) {
				t.Error("report mutated the selected native file")
			}
		})
		return &protocol.DataReadSide{
			Connection: protocol.Connection{Engine: "duckdb", SSLMode: "disable", DuckDB: &protocol.DuckDBSettings{Path: path},
				Policy: &protocol.ExecutionPolicy{Environment: "unspecified", ReadOnly: true}},
			Table: tc.Table{Schema: "main", Name: "items"},
		}
	}
	left, right := seed("left.duckdb", "0000FF"), seed("right.duckdb", "00FEFF")
	input, writer := io.Pipe()
	reader, output := io.Pipe()
	defer input.Close()
	defer writer.Close()
	defer reader.Close()
	defer output.Close()
	done := make(chan error, 1)
	go func() { done <- run(input, output) }()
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
	exchange := func(c protocol.Command) protocol.Response {
		t.Helper()
		if err := encoder.Encode(c); err != nil {
			t.Fatal(err)
		}
		select {
		case r, open := <-replies:
			if !open || r.RequestID != c.RequestID {
				t.Fatal("missing native report frame")
			}
			return r
		case <-time.After(5 * time.Second):
			t.Fatal("native comparison did not settle")
			return protocol.Response{}
		}
	}
	hello := exchange(protocol.Command{Type: "hello", RequestID: "hello", ProtocolVersion: protocol.Version})
	if !slices.Contains(hello.Capabilities, protocol.DuckDBDataComparisonCapability) {
		t.Fatal("native report capability not negotiated")
	}
	requestID := 0
	call := func(kind string, request protocol.DataComparisonRequest) protocol.Response {
		t.Helper()
		requestID++
		return exchange(protocol.Command{Type: "data." + kind, RequestID: fmt.Sprintf("report-%d", requestID), DataComparison: &request})
	}
	wait := func(operation string, request protocol.DataComparisonRequest) *protocol.DataComparisonResponse {
		t.Helper()
		start := call(operation, request)
		if start.DataComparison == nil {
			t.Fatalf("%s did not start: %s", operation, start.Category)
		}
		id := start.DataComparison.JobID
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			state := call("status", protocol.DataComparisonRequest{JobID: id}).DataComparison
			if state != nil && state.State != "pending" && state.State != "running" {
				if state.State != "completed" {
					t.Fatalf("native comparison did not complete: %s / %s", state.State, state.Code)
				}
				return state
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("native comparison timed out")
		return nil
	}
	closeJob := func(job string) {
		t.Helper()
		if reply := call("close", protocol.DataComparisonRequest{JobID: job}); reply.DataComparison == nil || reply.DataComparison.State != "closed" {
			t.Fatal("native report did not close")
		}
		// The close acknowledgement precedes asynchronous artifact removal.
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if call("status", protocol.DataComparisonRequest{JobID: job}).Type == "error" {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("closed report retained its artifacts")
	}

	describe := wait("describe", protocol.DataComparisonRequest{Source: left, Target: right})
	if describe.Descriptors == nil || describe.Descriptors.Source.Columns[0].PrimaryKey != 1 ||
		describe.Descriptors.Target.Columns[2].Encoding != "base64" || describe.Descriptors.Source.Digest == describe.Descriptors.Target.Digest {
		t.Fatal("native data report lost side-specific source identity or exact metadata")
	}
	closeJob(describe.JobID)
	filters := []tc.Filter{}
	left.Filters, right.Filters = &filters, &filters
	left.DescriptorDigest, right.DescriptorDigest = describe.Descriptors.Source.Digest, describe.Descriptors.Target.Digest
	left.ReadLimit, right.ReadLimit = 3, 3
	request := protocol.DataComparisonRequest{Source: left, Target: right, Originals: "allColumns", Columns: []tc.Mapping{
		{Source: "key_col", Target: "key_col", Key: true}, {Source: "amount", Target: "amount"},
		{Source: "bytes", Target: "bytes"}, {Source: "note", Target: "note"},
	}}
	full := wait("start", request)
	summary := full.Summary
	if summary == nil || summary.ModelDigest == "" || !summary.Comparison.Complete || summary.Comparison.ChangedRows != 1 ||
		summary.Comparison.EqualRows != 2 || summary.KeyColumns != 1 || summary.Source.Consistency != "repeatableRead" ||
		summary.Target.Rendering != "duckdbNativeScalarV1" || summary.Source.ObservedAtLeast != 3 || summary.Target.ObservedAtLeast != 3 {
		t.Fatalf("native report did not retain exact snapshots and difference: %+v", summary)
	}
	page := call("page", protocol.DataComparisonRequest{JobID: full.JobID, Limit: 10}).DataComparison
	if page == nil || page.Page == nil {
		t.Fatal("reporting page missing")
	}
	var blobRef string
	for _, row := range page.Page.Rows {
		if row.Kind == "changed" && len(row.Cells) == 4 && row.Cells[2].Different && row.Cells[2].Left != nil {
			blobRef = row.Cells[2].Left.ValueRef
		}
	}
	if blobRef == "" {
		t.Fatal("native difference did not retain the changed BLOB")
	}
	value := call("value", protocol.DataComparisonRequest{JobID: full.JobID, ValueRef: blobRef}).DataComparison
	if value == nil || value.Value == nil {
		t.Fatal("exact retained BLOB unavailable")
	}
	decoded, err := base64.StdEncoding.DecodeString(value.Value.DataBase64)
	if err != nil || string(decoded) != "AAD/" {
		t.Fatal("retained report changed the binary representation")
	}
	if reply := call("plan", protocol.DataComparisonRequest{JobID: full.JobID, ModelDigest: summary.ModelDigest}); reply.Type != "error" {
		t.Fatal("read-only DuckDB report acquired a synchronization plan")
	}
	closeJob(full.JobID)

	left.ReadLimit, right.ReadLimit = 1, 1
	bounded := wait("start", request)
	if bounded.Summary == nil || bounded.Summary.Comparison.Complete || bounded.Summary.Comparison.FullEquality ||
		bounded.Summary.Source.StoredRows != 1 || bounded.Summary.Source.ObservedAtLeast != 2 ||
		bounded.Summary.Target.ObservedAtLeast != 2 || !slices.Equal(bounded.Summary.Source.PartialReasons, []string{"readLimit"}) {
		t.Fatal("bounded report upgraded partial comparison to complete evidence")
	}
	closeJob(bounded.JobID)
	if stopped := exchange(protocol.Command{Type: "shutdown", RequestID: "shutdown"}); stopped.Type != "shutdown.ack" {
		t.Fatal("could not shut down disposable helper")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
