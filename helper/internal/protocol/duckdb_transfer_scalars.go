package protocol

import "dbeer/helper/internal/duckscalar"

const DuckDBTransferScalarsCapability = "duckdbTransferScalarsV1"
const DuckDBTransferFilePairCapability = "duckdbTransferFilePairV1"

// Keep the portable date/time names for database-to-database mappings.
// The remaining names describe exact DuckDB destinations only.
func DuckDBTransferKind(native string) string {
	switch native {
	case "DATE":
		return "date"
	case "TIMESTAMP":
		return "timestamp"
	case "TIMESTAMP WITH TIME ZONE":
		return "timestampTZ"
	case "FLOAT":
		return "duckdbFloatBits"
	case "DOUBLE":
		return "duckdbDoubleBits"
	}
	return duckscalar.Kind(native)
}

func duckDBTransferNative(kind string) string {
	switch kind {
	case "date":
		return "DATE"
	case "timestamp":
		return "TIMESTAMP"
	case "timestampTZ":
		return "TIMESTAMP WITH TIME ZONE"
	case "duckdbFloatBits":
		return "FLOAT"
	case "duckdbDoubleBits":
		return "DOUBLE"
	case "duckdbDate", "duckdbTimestamp":
		return ""
	}
	return duckscalar.NativeType(kind)
}

func (column TransferColumn) DuckDBScalar() bool {
	return duckDBTransferNative(column.Type) != ""
}

func (column TransferColumn) DuckDBOnly() bool {
	return column.DuckDBInteger32 || !TransferTypeValid(column.Type)
}
