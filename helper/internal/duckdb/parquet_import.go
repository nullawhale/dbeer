//go:build cgo && darwin && arm64

package duckdb

import (
	"context"
	"encoding/json"
	"io"
	"os"

	dt "dbeer/helper/internal/datatransfer"
	"dbeer/helper/internal/protocol"
	db "github.com/duckdb/duckdb-go-bindings"
)

// This entry point runs only in the isolated one-shot file reader. It cannot
// open a transfer target or accept a SQL string from the parent.
func RunParquetImportWorker(ctx context.Context, input io.Reader, output io.Writer) error {
	body, err := io.ReadAll(io.LimitReader(input, protocol.DuckDBParquetPreviewRequestBytes))
	if err != nil {
		return dt.ErrParquetSource
	}
	request, ok := protocol.ParseDuckDBParquetSelection(body)
	if !ok {
		return dt.ErrParquetSource
	}
	device, inode, _ := request.FileIdentity.Numbers()
	choice := parquetSelection{Path: request.Path, Identity: fileIdentity{device: int32(device), inode: inode}}
	capture, err := withSelectedParquet(ctx, choice, os.TempDir(), readTransferParquet)
	if err != nil || ctx.Err() != nil {
		return dt.ErrParquetSource
	}
	return json.NewEncoder(output).Encode(capture)
}

func readTransferParquet(ctx context.Context, path string, original backupSnapshotFile) (dt.ParquetCapture, error) {
	var captured dt.ParquetCapture
	err := withLogicalNativeOwner(ctx, nil, []string{path}, func(conn db.Connection) error {
		if err := logicalNativeExec(ctx, conn, "BEGIN TRANSACTION READ ONLY"); err != nil {
			return err
		}
		literal := logicalLiteral(path)
		if err := admitParquetNativeMetadata(ctx, conn, literal); err != nil {
			return err
		}
		s := &Session{conn: conn}
		_, counts, err := s.catalogQuery(ctx, `SELECT num_rows::BIGINT FROM system.main.parquet_file_metadata(`+literal+`)`)
		if err != nil || len(counts) != 1 || len(counts[0]) != 1 {
			return errParquetFormat
		}
		n, ok := counts[0][0].(int64)
		if !ok || n < 0 || n > protocol.MaxTransferInputRows {
			return errParquetLimit
		}

		// Check the names and flat repetition levels before reading rows.
		// SELECT * can otherwise silently disambiguate duplicate field names.
		_, schema, err := s.catalogQuery(ctx, `SELECT name,duckdb_type,repetition_type,num_children::BIGINT
			FROM system.main.parquet_schema(`+literal+`) LIMIT 18`)
		if err != nil || len(schema) < 2 || len(schema) > protocol.MaxDuckDBTransferTargetColumns+1 || len(schema[0]) != 4 ||
			schema[0][1] != nil || schema[0][3] != int64(len(schema)-1) {
			return errParquetFormat
		}
		var shape []tableReadColumn
		seen := map[string]bool{}
		for i, field := range schema[1:] {
			if len(field) != 4 || field[3] != nil || field[2] != "OPTIONAL" && field[2] != "REQUIRED" {
				return errParquetFormat
			}
			name, _ := field[0].(string)
			nativeType, _ := field[1].(string)
			folded := foldCatalogIdentifier(name)
			if !validTransferName(name) || seen[folded] || !protocol.DuckDBChangeNativeType(nativeType) && parquetTransferKind(nativeType) == "" {
				return errParquetFormat
			}
			seen[folded] = true
			column := protocol.TransferColumn{SourceIndex: i, Name: name, Nullable: field[2] == "OPTIONAL"}
			switch nativeType {
			case "BIGINT", "INTEGER":
				column.Type = "integer"
				column.DuckDBInteger32 = nativeType == "INTEGER"
			case "BLOB":
				column.Type = "binary"
			case "BOOLEAN":
				column.Type = "boolean"
			case "VARCHAR":
				column.Type = "text"
			default:
				if scalar := parquetTransferKind(nativeType); scalar != "" {
					column.Type = scalar
					break
				}
				column.Type = "decimal"
				column.Precision, column.Scale, _ = transferDecimal(nativeType)
			}
			if !column.ValidDuckDBTarget() || column.DuckDBNativeType() != nativeType {
				return errParquetFormat
			}
			captured.Columns = append(captured.Columns, column)
			shape = append(shape, tableReadColumn{name, nativeType})
		}
		captured.Rows = make([][]protocol.CellValue, 0, n)
		total := 0
		err = s.readTableRows(ctx, "SELECT * FROM system.main.read_parquet("+literal+") LIMIT 10001", shape, func(row []protocol.NativeValue) error {
			if int64(len(captured.Rows)) >= n || len(row) != len(shape) {
				return errParquetFormat
			}
			cells := make([]protocol.CellValue, len(row))
			for j, value := range row {
				column := captured.Columns[j]
				cell, err := transferNativeCell(shape[j].nativeType, value)
				if err != nil {
					return errParquetFormat
				}
				cells[j] = cell
				if _, err := dt.Normalize(cells[j], column, "duckdb"); err != nil {
					return errParquetFormat
				}
			}
			raw, err := json.Marshal(cells)
			total += len(raw)
			if err != nil || total > protocol.MaxDuckDBTransferTargetBytes {
				return errParquetLimit
			}
			captured.Rows = append(captured.Rows, cells)
			return nil
		})
		if err != nil || int64(len(captured.Rows)) != n {
			return errParquetFormat
		}
		return nil
	})
	if err != nil {
		return dt.ParquetCapture{}, err
	}
	stat := original.stat
	captured.Revision = dt.Digest([]any{"parquet-file-v1", stat.Dev, stat.Ino, stat.Size, stat.Mode, stat.Mtim, stat.Ctim, original.sum})
	return captured, nil
}
