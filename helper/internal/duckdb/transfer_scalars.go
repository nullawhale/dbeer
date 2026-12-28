//go:build cgo && darwin && arm64

package duckdb

import (
	"strings"

	dt "dbeer/helper/internal/datatransfer"
	"dbeer/helper/internal/duckscalar"
	"dbeer/helper/internal/protocol"
)

func portableTransferScalar(native string, column *protocol.TransferColumn) bool {
	switch native {
	case "UTINYINT", "USMALLINT", "UINTEGER":
		column.Type = "integer"
	case "UBIGINT":
		column.Type, column.Precision = "decimal", 20
	case "HUGEINT", "UHUGEINT":
		column.Type, column.Precision = "decimal", 39
	case "DATE":
		column.Type = "date"
	case "TIMESTAMP_S", "TIMESTAMP_MS", "TIMESTAMP":
		column.Type = "timestamp"
	case "TIMESTAMP WITH TIME ZONE":
		column.Type = "timestampTZ"
	case "TIME", "TIME_NS", "TIMESTAMP_NS", "UUID":
		column.Type = "text"
	default:
		return false
	}
	return true
}

func parquetTransferKind(native string) string {
	switch native {
	case "TINYINT", "SMALLINT", "UTINYINT", "USMALLINT", "UINTEGER", "UBIGINT",
		"DATE", "TIME", "TIMESTAMP", "TIMESTAMP_NS", "UUID", "FLOAT", "DOUBLE", "TIMESTAMP WITH TIME ZONE":
		return protocol.DuckDBTransferKind(native)
	}
	return ""
}

// Native metadata is checked against the selected table (or the flat
// Parquet schema), independently of the user's column mapping. In particular
// TIME_NS and TIMESTAMP_NS never pass through a microsecond date parser.
func transferNativeCell(native string, value protocol.NativeValue) (protocol.CellValue, error) {
	if !value.Valid() || value.Engine != "duckdb" || value.NativeType != native || value.TypeIdentity != "" {
		return protocol.CellValue{}, dt.ErrInvalid
	}
	if value.Kind == "null" {
		return protocol.CellValue{Kind: "null"}, nil
	}
	if value.Value == nil {
		return protocol.CellValue{}, dt.ErrInvalid
	}
	cell := protocol.CellValue{Kind: "text", Value: value.Value}
	expected := duckscalar.ValueKind(native)
	switch native {
	case "BIGINT", "INTEGER":
		expected = "integer"
	case "BLOB":
		expected, cell.Kind = "binary", "binary"
	case "VARCHAR":
		expected = "text"
	case "FLOAT", "DOUBLE", "TIMESTAMP WITH TIME ZONE":
		expected = profileRepresentationKind(native)
		if native == "TIMESTAMP WITH TIME ZONE" {
			instant, ok := strings.CutSuffix(*value.Value, "+00")
			if canonical, valid := duckscalar.Canonical("TIMESTAMP", instant); !ok || !valid || canonical != instant {
				return protocol.CellValue{}, dt.ErrInvalid
			}
			utc := strings.Replace(instant, " ", "T", 1) + "Z"
			cell.Value = &utc
		}
	default:
		if _, _, decimal := transferDecimal(native); decimal {
			expected = "decimal"
		} else if canonical, ok := duckscalar.Canonical(native, *value.Value); !ok || canonical != *value.Value {
			return protocol.CellValue{}, dt.ErrInvalid
		}
	}
	if expected == "" || expected != value.Kind {
		return protocol.CellValue{}, dt.ErrInvalid
	}
	return cell, nil
}
