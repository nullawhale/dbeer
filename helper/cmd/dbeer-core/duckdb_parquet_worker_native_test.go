//go:build cgo && darwin && arm64

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"dbeer/helper/internal/protocol"
	_ "github.com/duckdb/duckdb-go/v2"
	"golang.org/x/sys/unix"
)

func TestDuckDBParquetWorkerNativeChild(t *testing.T) {
	if os.Getenv("DBEER_TEST_PARQUET_WORKER_MAIN") != "1" {
		t.Skip("worker subprocess entry point")
	}
	os.Args = []string{os.Args[0], parquetWorkerFlag}
	main()
	os.Exit(0)
}

func workerNativeFixtureParent(t *testing.T) string {
	t.Helper()
	base, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	parent, err := os.MkdirTemp(base, "worker-cli-fixture-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(parent) })
	return parent
}

func workerNativeFixture(t *testing.T, parent, query string) (string, protocol.DuckDBParquetPreviewWorkerRequest) {
	t.Helper()
	path := filepath.Join(parent, "synthetic selected's.parquet")
	database, err := sql.Open("duckdb", "")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	destination := "'" + strings.ReplaceAll(path, "'", "''") + "'"
	if _, err := database.ExecContext(t.Context(), "COPY ("+query+") TO "+destination+" (FORMAT PARQUET)"); err != nil {
		t.Fatal(err)
	}
	var stat unix.Stat_t
	if err := unix.Stat(path, &stat); err != nil {
		t.Fatal(err)
	}
	return path, protocol.DuckDBParquetPreviewWorkerRequest{
		Type: protocol.DuckDBParquetPreviewCommand, ProtocolVersion: protocol.Version, RequestID: "parquet-preview-1",
		Preview: protocol.DuckDBParquetPreviewRequest{Path: path, FileIdentity: protocol.DuckDBAgentFileIdentity{
			Device: strconv.FormatUint(uint64(uint32(stat.Dev)), 10), Inode: strconv.FormatUint(stat.Ino, 10),
		}},
	}
}

func workerNativeCommand(ctx context.Context, scratch string) *exec.Cmd {
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDuckDBParquetWorkerNativeChild$")
	command.Env = append(os.Environ(), "DBEER_TEST_PARQUET_WORKER_MAIN=1", "TMPDIR="+scratch)
	return command
}

func TestDuckDBParquetWorkerNativeCLIReadAndIdentityRefusal(t *testing.T) {
	parent := workerNativeFixtureParent(t)
	scratch := filepath.Join(parent, "worker-only")
	if err := os.Mkdir(scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	path, request := workerNativeFixture(t, parent, `SELECT 1::BIGINT AS id, (-9007199254740993.0001)::DECIMAL(38,4) AS amount
		UNION ALL SELECT 2::BIGINT, NULL::DECIMAL(38,4)`)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	invoke := func(input []byte) []byte {
		t.Helper()
		ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
		defer stop()
		command := workerNativeCommand(ctx, scratch)
		command.Stdin = bytes.NewReader(input)
		var stderr bytes.Buffer
		command.Stderr = &stderr
		output, err := command.Output()
		if err != nil || stderr.Len() != 0 {
			t.Fatalf("worker CLI emitted an unframed failure: %v, %s", err, stderr.Bytes())
		}
		return output
	}
	encode := func(r protocol.DuckDBParquetPreviewWorkerRequest) []byte {
		t.Helper()
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return append(data, '\n')
	}
	exactParquetWorkerWire(t, invoke(encode(request)), readParquetWorkerFixture(t).Success)
	request.Preview.FileIdentity.Inode = "1"
	var out protocol.Response
	if json.Unmarshal(invoke(encode(request)), &out) != nil || out.RequestID != request.RequestID || out.Type != "error" || out.Category != "file" ||
		out.OutcomeUnknown || out.Connected || strings.Contains(out.Message, path) {
		t.Fatal("changed picker identity did not return a redacted known file refusal")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("actual worker changed the selected source file")
	}
	entries, err := os.ReadDir(scratch)
	if err != nil || len(entries) != 0 {
		t.Fatal("actual worker left its private copy after a known terminal")
	}
}

func TestDuckDBParquetWorkerNativeHardWatchdog(t *testing.T) {
	if os.Getenv("DBEER_TEST_PARQUET_WORKER_WATCHDOG") != "1" {
		t.Skip("explicit worker blocked-stdout proof")
	}
	parent := workerNativeFixtureParent(t)
	_, request := workerNativeFixture(t, parent, `SELECT repeat('x', 8192) AS payload FROM range(100)`)
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 24*time.Second)
	defer stop()
	command := workerNativeCommand(ctx, parent)
	command.Stdin = bytes.NewReader(append(data, '\n'))
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close()
	command.Stderr = io.Discard
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	// Hold the read end open and leave the bounded but pipe-filling result
	// unread. The worker must exit on its own hard watchdog before the parent.
	var terminated *exec.ExitError
	if err := command.Wait(); !errors.As(err, &terminated) || terminated.ExitCode() != 124 || ctx.Err() != nil {
		t.Fatalf("blocked stdout did not settle through the worker watchdog: %v", err)
	}
}
