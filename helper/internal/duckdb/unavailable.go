//go:build !cgo || !darwin || !arm64

package duckdb

import (
	"context"
	"errors"
	"io"

	"dbeer/helper/internal/adapter"
	"dbeer/helper/internal/protocol"
)

func Available() bool { return false }

func ExplainAvailable() bool { return false }

func PreviewParquet(context.Context, protocol.DuckDBParquetPreviewRequest, string) (protocol.DuckDBParquetPreviewResult, error) {
	return protocol.DuckDBParquetPreviewResult{}, &adapter.ConnectionError{Category: "capability", Message: "DuckDB Parquet preview is unavailable in this helper build."}
}

func RunParquetImportWorker(context.Context, io.Reader, io.Writer) error {
	return errors.New("DuckDB Parquet import is unavailable in this helper build.")
}

func Create(context.Context, string) error {
	return &adapter.ConnectionError{Category: "capability", Message: "DuckDB is unavailable in this helper build."}
}

func RunLogicalRestoreWorker(context.Context, io.Reader, io.Writer) error {
	return errors.New("DuckDB logical restore is unavailable in this helper build.")
}

func Open(context.Context, protocol.Connection) (adapter.Session, error) {
	return nil, &adapter.ConnectionError{Category: "capability", Message: "DuckDB is unavailable in this helper build."}
}

func OpenTransferSource(ctx context.Context, settings protocol.Connection) (adapter.Session, error) {
	return Open(ctx, settings)
}

func OpenTransferTarget(ctx context.Context, settings protocol.Connection, _ bool) (adapter.Session, error) {
	return Open(ctx, settings)
}

func ParquetRunToFileAvailable() bool { return false }
