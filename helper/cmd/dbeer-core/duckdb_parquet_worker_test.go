package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/duckdb"
	"dbeer/helper/internal/productidentity"
	"dbeer/helper/internal/protocol"
)

type parquetWorkerFixture struct {
	Command   json.RawMessage
	Success   json.RawMessage
	Cancelled json.RawMessage
}

func readParquetWorkerFixture(t *testing.T) parquetWorkerFixture {
	t.Helper()
	data, err := os.ReadFile("../../../protocol/fixtures/duckdb-selected-parquet-preview-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture parquetWorkerFixture
	if json.Unmarshal(data, &fixture) != nil {
		t.Fatal("invalid worker fixture")
	}
	var compact bytes.Buffer
	if json.Compact(&compact, fixture.Command) != nil {
		t.Fatal("invalid worker command fixture")
	}
	fixture.Command = append(compact.Bytes(), '\n')
	return fixture
}

func exactParquetWorkerWire(t *testing.T, data, expected []byte) {
	t.Helper()
	var actual, want map[string]any
	if len(data) > protocol.DuckDBParquetPreviewResponseBytes || bytes.Count(data, []byte{'\n'}) != 1 || !bytes.HasSuffix(data, []byte{'\n'}) ||
		json.Unmarshal(data, &actual) != nil || json.Unmarshal(expected, &want) != nil || !reflect.DeepEqual(actual, want) {
		t.Fatalf("worker reply does not match its single exact frame: %s", data)
	}
}

func TestDuckDBParquetWorkerModePrecedesOrdinaryDispatch(t *testing.T) {
	for _, args := range [][]string{
		{parquetWorkerFlag, "--mcp"}, {"--language-server", parquetWorkerFlag}, {parquetWorkerFlag + "=other"}, {parquetWorkerFlag, "--build-info"},
		{parquetImportWorkerFlag, "--mcp"}, {parquetImportWorkerFlag, parquetWorkerFlag}, {parquetImportWorkerFlag + "=other"},
	} {
		var output bytes.Buffer
		if err := runCommand(args, forbiddenProductInput{t}, &output, "", "", ""); err == nil || output.Len() != 0 {
			t.Fatal("mixed worker invocation fell back to ordinary helper processing")
		}
	}
	var output bytes.Buffer
	for _, worker := range []string{parquetWorkerFlag, parquetImportWorkerFlag} {
		if err := runCommand([]string{worker}, forbiddenProductInput{t}, &output, "invalid-metadata", "", ""); err != productidentity.ErrInvalid || output.Len() != 0 {
			t.Fatal("worker bypassed compiled helper identity checks")
		}
	}
	fixture := readParquetWorkerFixture(t)
	input := `{"type":"hello","requestId":"hello","protocolVersion":6}` + "\n" + string(fixture.Command) +
		`{"type":"shutdown","requestId":"shutdown"}` + "\n"
	replies := runMessages(t, input)
	if len(replies) != 3 || replies[0].Type != "hello.ack" || slices.Contains(replies[0].Capabilities, protocol.DuckDBParquetPreviewCapability) != duckdb.Available() ||
		slices.Contains(replies[0].Capabilities, protocol.DuckDBTransferParquetCapability) != duckdb.Available() ||
		replies[1].Type != "error" || replies[1].Category != "protocol" || replies[1].RequestID != "parquet-preview-1" || replies[2].Type != "shutdown.ack" {
		t.Fatal("ordinary helper accepted a worker operation or advertised incorrect support")
	}
}

func TestDuckDBParquetWorkerRequiresExactlyOneFramedRequest(t *testing.T) {
	fixture := readParquetWorkerFixture(t)
	for _, input := range []string{
		"", strings.TrimSuffix(string(fixture.Command), "\n"), string(fixture.Command) + "\n", string(fixture.Command) + string(fixture.Command),
		`{"type":"hello","requestId":"hello","protocolVersion":6}` + "\n",
		`{"type":"connect","requestId":"connect","connection":{"engine":"duckdb"}}` + "\n",
		`{"type":"execute","requestId":"exec","sessionId":"owner","queryId":"query","sql":"SELECT 1"}` + "\n",
		strings.Repeat(" ", protocol.DuckDBParquetPreviewRequestBytes+1) + string(fixture.Command),
	} {
		var output bytes.Buffer
		err := runParquetWorker(t.Context(), strings.NewReader(input), &output, "", func(context.Context, protocol.DuckDBParquetPreviewRequest, string) (protocol.DuckDBParquetPreviewResult, error) {
			t.Fatal("nonexclusive or ordinary command reached the native worker")
			return protocol.DuckDBParquetPreviewResult{}, nil
		})
		var reply protocol.Response
		if err != nil || bytes.Count(output.Bytes(), []byte{'\n'}) != 1 || json.Unmarshal(output.Bytes(), &reply) != nil ||
			reply.Type != "error" || reply.Category != "protocol" || reply.Connected || reply.OutcomeUnknown {
			t.Fatal("worker did not return a single known protocol refusal")
		}
	}
}

func TestDuckDBParquetWorkerWaitsForEOFAndReturnsExactResult(t *testing.T) {
	fixture := readParquetWorkerFixture(t)
	var expected protocol.DuckDBParquetPreviewResult
	if json.Unmarshal(fixture.Success, &expected) != nil {
		t.Fatal("invalid expected Parquet worker fixture")
	}
	input, pipe := io.Pipe()
	defer input.Close()
	defer pipe.Close()
	dispatched := make(chan protocol.DuckDBParquetPreviewRequest, 1)
	ended := make(chan error, 1)
	var output bytes.Buffer
	go func() {
		ended <- runParquetWorker(t.Context(), input, &output, "synthetic worker root", func(_ context.Context, request protocol.DuckDBParquetPreviewRequest, scratch string) (protocol.DuckDBParquetPreviewResult, error) {
			if scratch != "synthetic worker root" {
				return protocol.DuckDBParquetPreviewResult{}, io.ErrUnexpectedEOF
			}
			dispatched <- request
			return expected, nil
		})
	}()
	if _, err := pipe.Write(fixture.Command); err != nil {
		t.Fatal(err)
	}
	select {
	case <-dispatched:
		t.Fatal("worker executed before proving EOF")
	case <-time.After(15 * time.Millisecond):
	}
	_ = pipe.Close()
	select {
	case request := <-dispatched:
		if request.FileIdentity.Inode != "42" || request.Path != "/synthetic/selected notes.parquet" {
			t.Fatal("worker lost the exact selected path and identity")
		}
	case <-time.After(time.Second):
		t.Fatal("worker never admitted its one complete frame")
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	exactParquetWorkerWire(t, output.Bytes(), fixture.Success)
}

func TestDuckDBParquetWorkerCancelAndInputDeadline(t *testing.T) {
	fixture := readParquetWorkerFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var output bytes.Buffer
	if err := runParquetWorker(ctx, bytes.NewReader(fixture.Command), &output, "", func(context.Context, protocol.DuckDBParquetPreviewRequest, string) (protocol.DuckDBParquetPreviewResult, error) {
		cancel()
		return protocol.DuckDBParquetPreviewResult{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	exactParquetWorkerWire(t, output.Bytes(), fixture.Cancelled)
	input, pipe := io.Pipe()
	defer input.Close()
	defer pipe.Close()
	deadline, done := context.WithTimeout(t.Context(), 15*time.Millisecond)
	defer done()
	output.Reset()
	if err := runParquetWorker(deadline, input, &output, "", func(context.Context, protocol.DuckDBParquetPreviewRequest, string) (protocol.DuckDBParquetPreviewResult, error) {
		t.Fatal("worker read through a stalled input deadline")
		return protocol.DuckDBParquetPreviewResult{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	var reply protocol.Response
	if json.Unmarshal(output.Bytes(), &reply) != nil || reply.Type != "error" || reply.RequestID != "" || reply.Category != "timeout" || reply.OutcomeUnknown {
		t.Fatal("worker did not complete stalled input with a known timeout")
	}
}
