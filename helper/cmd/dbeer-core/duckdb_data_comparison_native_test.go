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
		typedTable := "CREATE TABLE typed (part INTEGER, label VARCHAR, payload BLOB, flag BOOLEAN, PRIMARY KEY(part,label))"
		if name == "right.duckdb" {
			typedTable = "CREATE TABLE typed (payload BLOB, label VARCHAR, flag BOOLEAN, part INTEGER, PRIMARY KEY(part,label))"
		}
		for _, query := range []string{
			"CREATE TABLE items (key_col BIGINT PRIMARY KEY, amount DECIMAL(38,18), bytes BLOB, note VARCHAR)",
			"INSERT INTO items VALUES (-9223372036854775808,'12345678901234567890.123456789012345678',from_hex('" + blob + "'),'NULL')," +
				"(42,NULL,NULL,NULL),(9223372036854775807,NULL,from_hex(''),'')",
			typedTable,
			"INSERT INTO typed(part,label,payload,flag) VALUES (1,'key'||chr(0)||'a',from_hex('" + blob + "'),true), (1,'key'||chr(0)||'b',NULL,false)",
			"CREATE TABLE different_type (part BIGINT, label VARCHAR, payload BLOB, flag BOOLEAN, PRIMARY KEY(part,label))",
			"INSERT INTO different_type SELECT part,label,payload,flag FROM typed",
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
	if !slices.Contains(hello.Capabilities, protocol.DuckDBDataComparisonCapability) ||
		!slices.Contains(hello.Capabilities, protocol.DuckDBDataComparisonScalarKeysCapability) ||
		!slices.Contains(hello.Capabilities, protocol.DuckDBDataComparisonExtendedCapability) ||
		!slices.Contains(hello.Capabilities, protocol.DuckDBReviewedScalarRowsCapability) {
		t.Fatal("native report capability not negotiated")
	}
	requestID := 0
	call := func(kind string, request protocol.DataComparisonRequest) protocol.Response {
		t.Helper()
		requestID++
		return exchange(protocol.Command{Type: "data." + kind, RequestID: fmt.Sprintf("report-%d", requestID), DataComparison: &request})
	}
	settle := func(operation string, request protocol.DataComparisonRequest) *protocol.DataComparisonResponse {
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
				return state
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("native comparison timed out")
		return nil
	}
	wait := func(operation string, request protocol.DataComparisonRequest) *protocol.DataComparisonResponse {
		t.Helper()
		state := settle(operation, request)
		if state.State != "completed" {
			t.Fatalf("native comparison did not complete: %s / %s", state.State, state.Code)
		}
		return state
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
	if reply := call("duckdbPreview", protocol.DataComparisonRequest{JobID: full.JobID, ModelDigest: summary.ModelDigest}); reply.Type != "error" {
		t.Fatal("read-only DuckDB report acquired write authority")
	}
	closeJob(full.JobID)
	checkDuckDBFramedDataSync(t, request, call, wait, closeJob)

	left.ReadLimit, right.ReadLimit = 1, 1
	bounded := wait("start", request)
	if bounded.Summary == nil || bounded.Summary.Comparison.Complete || bounded.Summary.Comparison.FullEquality ||
		bounded.Summary.Source.StoredRows != 1 || bounded.Summary.Source.ObservedAtLeast != 2 ||
		bounded.Summary.Target.ObservedAtLeast != 2 || !slices.Equal(bounded.Summary.Source.PartialReasons, []string{"readLimit"}) {
		t.Fatal("bounded report upgraded partial comparison to complete evidence")
	}
	closeJob(bounded.JobID)

	left.Table.Name, right.Table.Name = "typed", "typed"
	left.Filters, right.Filters = nil, nil
	left.DescriptorDigest, right.DescriptorDigest = "", ""
	left.ReadLimit, right.ReadLimit = 0, 0
	typed := protocol.DataComparisonRequest{Source: left, Target: right, DuckDBScalarKeys: true}
	alias := *left
	alias.Connection.DuckDB = &protocol.DuckDBSettings{Path: filepath.Join(t.TempDir(), "aliased.duckdb")}
	if err := os.Symlink(left.Connection.DuckDB.Path, alias.Connection.DuckDB.Path); err != nil {
		t.Fatal(err)
	}
	aliased := settle("describe", protocol.DataComparisonRequest{Source: left, Target: &alias, DuckDBScalarKeys: true})
	if aliased.State != "failed" || aliased.Descriptors != nil {
		t.Fatal("the same resolved DuckDB file passed as distinct comparison sides")
	}
	closeJob(aliased.JobID)
	shapes := wait("describe", typed)
	if shapes.Descriptors == nil || shapes.Descriptors.Source.Columns[0].PrimaryKey != 1 ||
		shapes.Descriptors.Target.Columns[3].PrimaryKey != 1 || shapes.Descriptors.Target.Columns[1].PrimaryKey != 2 {
		t.Fatal("framed descriptor confused physical and declared native key order")
	}
	closeJob(shapes.JobID)
	differentSide := *right
	differentSide.Table.Name = "different_type"
	different := wait("describe", protocol.DataComparisonRequest{Source: left, Target: &differentSide, DuckDBScalarKeys: true})
	closeJob(different.JobID)
	left.Filters, right.Filters, differentSide.Filters = &filters, &filters, &filters
	left.DescriptorDigest, right.DescriptorDigest = shapes.Descriptors.Source.Digest, shapes.Descriptors.Target.Digest
	differentSide.DescriptorDigest = different.Descriptors.Target.Digest
	left.ReadLimit, right.ReadLimit, differentSide.ReadLimit = 2, 2, 2
	typed.Originals = "allColumns"
	typed.Columns = []tc.Mapping{{Source: "part", Target: "part", Key: true}, {Source: "label", Target: "label", Key: true},
		{Source: "payload", Target: "payload"}, {Source: "flag", Target: "flag"}}
	wrong := typed
	wrong.Target = &differentSide
	rejected := settle("start", wrong)
	if rejected.State != "failed" || rejected.Code != "unsupportedKeyMapping" || rejected.Summary != nil {
		t.Fatal("different native types for a key part produced a comparison report")
	}
	closeJob(rejected.JobID)
	wrong = typed
	wrong.Columns = slices.Clone(typed.Columns)
	wrong.Columns[1].Key = false
	partialKey := settle("start", wrong)
	if partialKey.State != "failed" || partialKey.Summary != nil {
		t.Fatal("a proper prefix of the declared native key produced a comparison report")
	}
	closeJob(partialKey.JobID)
	result := wait("start", typed)
	if result.Summary == nil || result.Summary.KeyColumns != 2 || result.Summary.Comparison.ChangedRows != 1 ||
		result.Summary.Comparison.EqualRows != 1 || result.Summary.Comparison.AmbiguousRows != 0 || !result.Summary.Comparison.Complete {
		t.Fatal("framed comparison did not match exact composite keys with shared prefixes")
	}
	if reply := call("plan", protocol.DataComparisonRequest{JobID: result.JobID, ModelDigest: result.Summary.ModelDigest}); reply.Type != "error" {
		t.Fatal("typed read-only DuckDB report acquired a synchronization plan")
	}
	closeJob(result.JobID)
	if stopped := exchange(protocol.Command{Type: "shutdown", RequestID: "shutdown"}); stopped.Type != "shutdown.ack" {
		t.Fatal("could not shut down disposable helper")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// The two originals remain immutable. A separate disposable copy must be
// explicitly selected as a managed target and inspected again before Apply.
func checkDuckDBFramedDataSync(t *testing.T, request protocol.DataComparisonRequest,
	call func(string, protocol.DataComparisonRequest) protocol.Response,
	wait func(string, protocol.DataComparisonRequest) *protocol.DataComparisonResponse,
	closeJob func(string)) {
	t.Helper()
	raw, err := os.ReadFile(request.Target.Connection.DuckDB.Path)
	if err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(t.TempDir(), "managed.duckdb")
	if err = os.WriteFile(copyPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	left := protocol.DataReadSide{Connection: request.Source.Connection, Table: request.Source.Table}
	right := protocol.DataReadSide{Connection: request.Target.Connection, Table: request.Target.Table}
	right.Connection.DuckDB = &protocol.DuckDBSettings{Path: copyPath, ReviewedWrites: true}
	right.Connection.Policy = &protocol.ExecutionPolicy{Environment: "production"}
	sync := protocol.DataComparisonRequest{Source: &left, Target: &right, DuckDBScalarKeys: true, DuckDBExtended: true, DuckDBSync: true}
	description := wait("describe", sync)
	left.DescriptorDigest = description.Descriptors.Source.Digest
	right.DescriptorDigest = description.Descriptors.Target.Digest
	closeJob(description.JobID)
	left.Filters, right.Filters = request.Source.Filters, request.Target.Filters
	left.ReadLimit, right.ReadLimit = 3, 3
	sync.Originals, sync.Columns = request.Originals, request.Columns
	diff := wait("start", sync)
	review := protocol.DataComparisonRequest{JobID: diff.JobID, ModelDigest: diff.Summary.ModelDigest}
	if call("plan", review).Type != "error" {
		t.Fatal("managed comparison returned arbitrary synchronization SQL")
	}
	preview := call("duckdbPreview", review).DataComparison
	if preview == nil || preview.DuckDBReview == nil || preview.DuckDBReview.Outcome != "preview" || preview.DuckDBReview.Changes == nil ||
		len(preview.DuckDBReview.Changes.Changes) != 1 || !preview.DuckDBReview.Changes.Valid() {
		t.Fatal("missing bound change preview")
	}
	changes := preview.DuckDBReview.Changes
	change := changes.Changes[0]
	if change.Kind != "update" || len(change.Original) != 4 || len(change.Values) != 1 || change.Values[0].Column != "bytes" ||
		change.Values[0].Value.Kind != "binary" || *change.Values[0].Value.Value != "AAD/" || *change.Original[2].Value != "AP7/" {
		t.Fatal("native BLOB original or assignment did not survive the wire")
	}
	review.ReviewDigest = protocol.DuckDBDataReviewDigest(diff.JobID, review.ModelDigest, *changes)
	review.Confirmed = true
	if review.ReviewDigest != preview.DuckDBReview.ReviewDigest {
		t.Fatal("review digest changed")
	}
	data, err := os.ReadFile(copyPath)
	if err != nil || !slices.Equal(raw, data) {
		t.Fatal("read-only preview mutated the managed copy", err)
	}
	result := call("duckdbApply", review).DataComparison
	if result == nil || result.DuckDBReview == nil || result.DuckDBReview.Outcome != "applied" ||
		result.DuckDBReview.AppliedCount != 1 || result.DuckDBReview.ReviewDigest != review.ReviewDigest {
		t.Fatal("managed target failed to acknowledge exact changes")
	}
	if call("duckdbApply", review).Type != "error" {
		t.Fatal("framed comparison repeated an apply")
	}
	closeJob(diff.JobID)
}
