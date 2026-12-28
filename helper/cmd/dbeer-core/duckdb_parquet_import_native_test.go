//go:build cgo && darwin && arm64

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"testing"

	dt "dbeer/helper/internal/datatransfer"
	"dbeer/helper/internal/protocol"
)

func TestDuckDBParquetImportWorkerOnlyAcceptsOneSelection(t *testing.T) {
	path, request := workerNativeFixture(t, t.TempDir(), "SELECT i::INTEGER AS id FROM range(103) t(i)")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	encode := func(value any) []byte {
		t.Helper()
		wire, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return wire
	}
	args := []string{parquetImportWorkerFlag}
	var output bytes.Buffer
	selected := encode(request.Preview)
	if err := runCommand(args, bytes.NewReader(selected), &output, "", "", ""); err != nil {
		t.Fatal(err)
	}
	var captured dt.ParquetCapture
	if json.Unmarshal(output.Bytes(), &captured) != nil || len(captured.Revision) != 64 || len(captured.Columns) != 1 ||
		!captured.Columns[0].DuckDBInteger32 || len(captured.Rows) != 103 || len(captured.Rows[102]) != 1 ||
		captured.Rows[102][0].Value == nil || *captured.Rows[102][0].Value != "102" || bytes.Contains(output.Bytes(), []byte(path)) {
		t.Fatal("import worker did not return the full private typed capture")
	}
	wrong := request.Preview
	wrong.FileIdentity.Inode = "1"
	for _, wire := range [][]byte{
		nil, encode(request), encode(wrong), bytes.Repeat(selected, 2),
		append(bytes.Repeat([]byte(" "), protocol.DuckDBParquetPreviewRequestBytes), selected...),
		encode(map[string]any{"path": path, "fileIdentity": request.Preview.FileIdentity, "sql": "SELECT 1"}),
	} {
		output.Reset()
		if err := runCommand(args, bytes.NewReader(wire), &output, "", "", ""); !errors.Is(err, dt.ErrParquetSource) || output.Len() != 0 {
			t.Fatal("a mixed, stale or invalid selection produced a transferable result")
		}
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("the isolated reader modified its selected file")
	}
}
