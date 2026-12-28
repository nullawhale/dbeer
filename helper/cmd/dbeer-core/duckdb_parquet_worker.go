package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/duckdb"
	"dbeer/helper/internal/protocol"
)

const parquetWorkerFlag = "--duckdb-parquet-preview-worker"
const parquetWorkerTimeout = 15 * time.Second
const parquetWorkerHardGrace = 2 * time.Second

func hasParquetWorkerMode(args []string) bool {
	for _, argument := range args {
		if strings.HasPrefix(argument, "--duckdb-parquet-preview") || strings.HasPrefix(argument, "--duckdb-parquet-import") {
			return true
		}
	}
	return false
}

func runParquetWorkerCLI(input io.Reader, output io.Writer) error {
	interrupted, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(interrupted, parquetWorkerTimeout)
	defer cancel()
	return runParquetWorker(ctx, input, output, os.TempDir(), duckdb.PreviewParquet)
}

func runParquetImportWorkerCLI(input io.Reader, output io.Writer) error {
	interrupted, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(interrupted, parquetWorkerTimeout)
	defer cancel()
	return duckdb.RunParquetImportWorker(ctx, input, output)
}

type parquetWorkerPreview func(context.Context, protocol.DuckDBParquetPreviewRequest, string) (protocol.DuckDBParquetPreviewResult, error)

func runParquetWorker(ctx context.Context, input io.Reader, output io.Writer, scratch string, preview parquetWorkerPreview) error {
	request, err := readParquetWorkerRequest(ctx, input)
	writer := protocol.NewWriter(output)
	if err != nil {
		return writer.Write(parquetWorkerFailure(request.RequestID, err))
	}
	if err := ctx.Err(); err != nil {
		return writer.Write(parquetWorkerFailure(request.RequestID, err))
	}
	result, err := preview(ctx, request.Preview, scratch)
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		return writer.Write(parquetWorkerFailure(request.RequestID, err))
	}
	if !result.Valid() {
		return writer.Write(parquetWorkerFailure(request.RequestID, nil))
	}
	return writer.Write(protocol.Response{Type: protocol.DuckDBParquetPreviewTerminal, RequestID: request.RequestID, DuckDBParquetPreview: &result})
}

func readParquetWorkerRequest(ctx context.Context, input io.Reader) (protocol.DuckDBParquetPreviewWorkerRequest, error) {
	var empty protocol.DuckDBParquetPreviewWorkerRequest
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	type inputResult struct {
		body []byte
		err  error
	}
	ready := make(chan inputResult, 1)
	go func() {
		body, err := io.ReadAll(io.LimitReader(input, protocol.DuckDBParquetPreviewRequestBytes+1))
		ready <- inputResult{body, err}
	}()
	select {
	case <-ctx.Done():
		return empty, ctx.Err()
	case read := <-ready:
		n := len(read.body)
		if read.err != nil || n < 2 || n > protocol.DuckDBParquetPreviewRequestBytes || read.body[n-1] != '\n' ||
			bytes.ContainsAny(read.body[:n-1], "\r\n") {
			return empty, &protocol.ProtocolError{Message: "The DuckDB Parquet worker requires one newline-terminated request and EOF."}
		}
		return protocol.ParseDuckDBParquetPreviewWorkerRequest(read.body[:n-1])
	}
}

func parquetWorkerFailure(requestID string, cause error) protocol.Response {
	category, detail := "format", "Cannot read a supported preview of the selected DuckDB Parquet file."
	var invalid *protocol.ProtocolError
	var native *adapter.ConnectionError
	switch {
	case errors.Is(cause, context.DeadlineExceeded):
		category, detail = "timeout", "DuckDB Parquet preview timed out."
	case errors.Is(cause, context.Canceled):
		category, detail = "cancelled", "DuckDB Parquet preview was cancelled."
	case errors.As(cause, &invalid):
		requestID, category, detail = invalid.RequestID, "protocol", invalid.Message
	case errors.As(cause, &native):
		category, detail = native.Category, native.Message
	}
	return protocol.ErrorResponse(protocol.Command{RequestID: requestID}, category, detail)
}
