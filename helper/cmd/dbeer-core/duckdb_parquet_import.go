package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"

	dt "dbeer/helper/internal/datatransfer"
	"dbeer/helper/internal/protocol"
)

const parquetImportWorkerFlag = "--duckdb-parquet-import-worker"

// Do not open the selected inode in the main helper. On Darwin even closing
// a rejected file can release the process's existing DuckDB lock.
func readParquetTransfer(ctx context.Context, request protocol.DuckDBParquetPreviewRequest) (dt.ParquetCapture, error) {
	var empty dt.ParquetCapture
	executable, err := os.Executable()
	if err != nil || !request.Valid() {
		return empty, dt.ErrParquetSource
	}
	body, err := json.Marshal(request)
	if err != nil || len(body) >= protocol.DuckDBParquetPreviewRequestBytes {
		return empty, dt.ErrParquetSource
	}
	ctx, cancel := context.WithTimeout(ctx, parquetWorkerTimeout+parquetWorkerHardGrace)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, parquetImportWorkerFlag)
	cmd.Stdin = bytes.NewReader(body)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = time.Second
	pipe, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return empty, dt.ErrParquetSource
	}
	const limit = protocol.MaxDuckDBTransferTargetBytes + 256<<10
	raw, readErr := io.ReadAll(io.LimitReader(pipe, limit+1))
	_ = pipe.Close()
	if err = cmd.Wait(); err != nil || readErr != nil || len(raw) > limit || ctx.Err() != nil {
		return empty, dt.ErrParquetSource
	}
	var capture dt.ParquetCapture
	if json.Unmarshal(raw, &capture) != nil {
		return empty, dt.ErrParquetSource
	}
	return capture, nil
}
