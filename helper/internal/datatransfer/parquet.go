package datatransfer

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"

	"dbeer/helper/internal/protocol"
)

// ParquetCapture is private to the isolated reader and its parent. The app
// receives a description and a digest, never an editable matrix of values.
type ParquetCapture struct {
	Revision string                    `json:"revision"`
	Columns  []protocol.TransferColumn `json:"columns"`
	Rows     [][]protocol.CellValue    `json:"rows"`
}

var ErrParquetSource = errors.New("Choose a local Parquet file up to 16 MiB with at most 10,000 rows, 8 MiB of values and 1–16 plain supported columns.")
var ErrParquetChanged = errors.New("The selected Parquet file changed or is no longer available. Read the columns again.")

type ParquetReader func(context.Context, protocol.DuckDBParquetPreviewRequest) (ParquetCapture, error)

func (m *Manager) parquetSource(ctx context.Context, selected protocol.DuckDBParquetPreviewRequest, expected string) (ParquetCapture, string, error) {
	var empty ParquetCapture
	refusal := ErrParquetSource
	if expected != "" {
		refusal = ErrParquetChanged
	}
	if m.options.ReadParquet == nil || !selected.Valid() {
		return empty, "", refusal
	}
	capture, err := m.options.ReadParquet(ctx, selected)
	if ctx.Err() != nil {
		return empty, "", ctx.Err()
	}
	if err != nil || capture.Rows == nil || len(capture.Rows) > protocol.MaxTransferInputRows || len(capture.Columns) == 0 ||
		len(capture.Columns) > protocol.MaxDuckDBTransferTargetColumns || ValidateColumns(capture.Columns, "duckdb") != nil {
		return empty, "", refusal
	}
	if raw, err := hex.DecodeString(capture.Revision); err != nil || len(raw) != 32 || hex.EncodeToString(raw) != capture.Revision {
		return empty, "", refusal
	}
	for i, column := range capture.Columns {
		if column.SourceIndex != i || !column.ValidDuckDBTarget() {
			return empty, "", refusal
		}
	}
	total := 0
	for _, row := range capture.Rows {
		if ctx.Err() != nil {
			return empty, "", ctx.Err()
		}
		if len(row) != len(capture.Columns) {
			return empty, "", refusal
		}
		for i, cell := range row {
			if _, err := Normalize(cell, capture.Columns[i], "duckdb"); err != nil {
				return empty, "", refusal
			}
		}
		raw, err := json.Marshal(row)
		total += len(raw)
		if err != nil || total > protocol.MaxDuckDBTransferTargetBytes {
			return empty, "", refusal
		}
	}
	digest := Digest([]any{"duckdb-parquet-transfer-v1", selected, capture})
	if expected != "" && digest != expected {
		return empty, "", ErrParquetChanged
	}
	return capture, digest, nil
}

func parquetMapping(source, columns []protocol.TransferColumn, target *protocol.DuckDBTransferAppend) bool {
	if len(source) != len(columns) {
		return false
	}
	for i, column := range columns {
		if column.SourceIndex < 0 || column.SourceIndex >= len(source) {
			return false
		}
		expected := source[column.SourceIndex]
		if target != nil {
			if target.NativeTypes[i] != expected.DuckDBNativeType() {
				return false
			}
			// A required source may populate a nullable destination. Every
			// imported row is checked against destination nullability too.
			expected.Nullable = column.Nullable
			expected.DuckDBInteger32 = false
		}
		expected.Name = column.Name
		if expected != column {
			return false
		}
	}
	return true
}
