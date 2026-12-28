import Foundation

enum DuckDBTransferScalars {
    static let capability = "duckdbTransferScalarsV1"
    static let filePairCapability = "duckdbTransferFilePairV1"

    static func distinctPaths(_ source: String, _ target: String) -> Bool {
        for suffix in ["", ".wal", ".wal.checkpoint"] {
            if (source + suffix).caseInsensitiveCompare(target) == .orderedSame ||
                (target + suffix).caseInsensitiveCompare(source) == .orderedSame { return false }
        }
        return true
    }

    static func matchesFilePair(_ source: [DataTransferColumn], target: DuckDBTransferAppend?) -> Bool {
        guard DuckDBTransferTargetAdmission.allowsColumns(source),
              source.enumerated().allSatisfy({ $0.offset == $0.element.sourceIndex }) else { return false }
        guard let target else { return true }
        guard target.valid, source.count == target.columns.count else { return false }
        return source.enumerated().allSatisfy { i, column in
            column.name.utf8.elementsEqual(target.columns[i].name.utf8) &&
                column.parquetNativeType == target.nativeTypes[i] && column.nullable == target.columns[i].nullable
        }
    }
    static let types: [String] = DuckDBAppendColumnType.allCases.compactMap { type in
        guard DuckDBAppendColumnType.extendedKind(type.rawValue) else { return nil }
        switch type {
        case .duckdbDate: return "date"
        case .duckdbTimestamp: return "timestamp"
        default: return type.rawValue
        }
    } + ["timestampTZ", "duckdbFloatBits", "duckdbDoubleBits"]

    static func native(_ kind: String) -> String? {
        guard types.contains(kind) else { return nil }
        return switch kind {
        case "date": "DATE"
        case "timestamp": "TIMESTAMP"
        case "timestampTZ": "TIMESTAMP WITH TIME ZONE"
        case "duckdbFloatBits": "FLOAT"
        case "duckdbDoubleBits": "DOUBLE"
        default: DuckDBAppendColumnType(rawValue: kind)?.label
        }
    }

    static func label(_ kind: String) -> String {
        switch kind {
        case "duckdbFloatBits": "FLOAT (8 hex digits)"
        case "duckdbDoubleBits": "DOUBLE (16 hex digits)"
        case "timestampTZ": "TIMESTAMPTZ (RFC 3339)"
        default: native(kind) ?? kind
        }
    }
}
