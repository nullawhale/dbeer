import Foundation

enum DuckDBTransferSourceAdmission {
    static let capability = "duckdbTransferSourceV1"

    static func allows(_ connection: ConnectionSettings) -> Bool {
        connection.engine == .duckdb && connection.hasValidNativeFields && connection.policy.readOnly &&
            connection.duckdb?.reviewedWrites == false && connection.duckdbFileIdentity == nil && connection.sessionPurpose == nil
    }
}

enum DuckDBTransferTargetAdmission {
    static let capability = "duckdbTransferTargetV1"
    static let booleanCapability = "duckdbTransferBooleanTargetV1"
    static let appendCapability = "duckdbTransferAppendV1"
    static let parquetCapability = "duckdbTransferParquetV1"
    static let types = ["text", "integer", "decimal", "binary", "boolean"]

    static func allows(_ connection: ConnectionSettings) -> Bool {
        connection.engine == .duckdb && connection.hasValidNativeFields && !connection.policy.readOnly &&
            connection.duckdb?.reviewedWrites == true && connection.duckdbFileIdentity == nil && connection.sessionPurpose == nil
    }

    static func allowsColumns(_ columns: [DataTransferColumn]) -> Bool {
        guard (1...16).contains(columns.count),
              columns.allSatisfy({ $0.valid && (types.contains($0.type) || $0.isDuckDBScalar) && ($0.precision ?? 0) <= 38 }) else { return false }
        let names = columns.map { Data($0.name.utf8.map { (65...90).contains($0) ? $0 + 32 : $0 }) }
        return Set(names).count == names.count
    }
}

struct DuckDBTransferAppend: Codable, Equatable, Sendable {
    var catalog: String
    var table: String
    var columns: [DataTransferColumn]
    var nativeTypes: [String]
    var primaryKey: [Int]
    var rows: Int
    var digest: String

    var valid: Bool {
        guard DataTransferColumn.validName(catalog), DataTransferColumn.validName(table),
              !["temp", "system"].contains(catalog.lowercased()), (0...10_000).contains(rows),
              DuckDBTransferTargetAdmission.allowsColumns(columns), nativeTypes.count == columns.count,
              DataTransferRequest.validDigest(digest), Set(primaryKey).count == primaryKey.count,
              primaryKey.allSatisfy({ columns.indices.contains($0) && !columns[$0].nullable &&
                  !["FLOAT", "DOUBLE"].contains(nativeTypes[$0]) }) else { return false }
        return columns.enumerated().allSatisfy { i, column in
            guard column.sourceIndex == i, column.duckDBInteger32 == nil else { return false }
            switch column.type {
            case "integer": return ["INTEGER", "BIGINT"].contains(nativeTypes[i])
            case "text": return nativeTypes[i] == "VARCHAR"
            case "binary": return nativeTypes[i] == "BLOB"
            case "boolean": return nativeTypes[i] == "BOOLEAN"
            case "decimal": return nativeTypes[i] == "DECIMAL(\(column.precision ?? 0),\(column.scale ?? 0))"
            default: return DuckDBTransferScalars.native(column.type) == nativeTypes[i]
            }
        }
    }

    func matches(_ mapping: [DataTransferColumn]) -> Bool {
        guard valid, mapping.count == columns.count, Set(mapping.map(\.sourceIndex)).count == columns.count else { return false }
        return mapping.enumerated().allSatisfy { i, column in
            let target = columns[i]
            return column.valid && column.duckDBInteger32 == nil && target.name.utf8.elementsEqual(column.name.utf8) && target.type == column.type &&
                target.nullable == column.nullable && target.precision == column.precision && (target.scale ?? 0) == (column.scale ?? 0)
        }
    }

    func sameSnapshot(as original: Self) -> Bool {
        self == original && catalog.utf8.elementsEqual(original.catalog.utf8) &&
            table.utf8.elementsEqual(original.table.utf8) && matches(original.columns)
    }

    var statement: String {
        func quote(_ name: String) -> String { "\"" + name.replacingOccurrences(of: "\"", with: "\"\"") + "\"" }
        let target = [catalog, "main", table].map(quote).joined(separator: ".")
        let fields = columns.map { quote($0.name) }.joined(separator: ", ")
        let values = nativeTypes.map { $0 == "BLOB" ? "system.main.from_base64(CAST(? AS VARCHAR))" : "CAST(? AS \($0))" }
        return "INSERT INTO \(target) (\(fields)) VALUES (\(values.joined(separator: ", ")));"
    }
}

struct DataTransferEndpoint: Codable, Equatable, Sendable {
    var connection: ConnectionSettings
    var schema: String
    var table: String
    var valid: Bool {
        if connection.engine == .duckdb {
            return DuckDBTransferTargetAdmission.allows(connection) && schema == "main" && DataTransferColumn.validName(table)
        }
        return [.postgresql, .mysql, .mariadb].contains(connection.engine) && connection.sessionPurpose == nil &&
            DataTransferColumn.validName(schema) && DataTransferColumn.validName(table)
    }
    var validSource: Bool {
        guard connection.engine == .duckdb else { return valid }
        return DuckDBTransferSourceAdmission.allows(connection) &&
            DataTransferColumn.validName(schema) && DataTransferColumn.validName(table)
    }
}
struct DataTransferColumn: Codable, Equatable, Sendable, Identifiable {
    var sourceIndex: Int
    var name: String
    var type: String
    var nullable: Bool
    var precision: Int?
    var scale: Int?
    var duckDBInteger32: Bool? = nil
    var id: Int { sourceIndex }
    static let types = ["text", "integer", "decimal", "real", "boolean", "date", "timestamp", "timestampTZ", "json", "binary"]
    var isDuckDBScalar: Bool { DuckDBTransferScalars.native(type) != nil }
    static func validName(_ name: String) -> Bool { !name.isEmpty && validText(name, limit: 1_024) }
    static func validText(_ text: String, limit: Int) -> Bool { text.utf8.count <= limit && !text.contains("\0") }
    var valid: Bool {
        if let duckDBInteger32, !duckDBInteger32 || type != "integer" { return false }
        guard (0..<256).contains(sourceIndex), Self.validName(name), Self.types.contains(type) || isDuckDBScalar else { return false }
        if type == "decimal" {
            guard let precision, (1...1_000).contains(precision) else { return false }
            return (0...precision).contains(scale ?? 0)
        }
        return (precision ?? 0) == 0 && (scale ?? 0) == 0
    }
}
struct DataTransferDiagnostic: Codable, Equatable, Sendable {
    var row: Int
    var column: Int
    var message: String
}
struct DataTransferRequest: Codable, Equatable, Sendable {
    var mode: String?
    var source: DataTransferEndpoint?
    var target: DataTransferEndpoint?
    var headers: [String]?
    var rows: [[ChangeValue]]?
    var columns: [DataTransferColumn]?
    var jobId: String?
    var planDigest: String?
    var sourceDigest: String?
    var confirmed: Bool?
    var duckDBAppend: Bool?
    var targetDigest: String?
    var duckDBParquet: DuckDBParquetSelection?
    var duckDBScalars: Bool?
    var duckDBFilePair: Bool?
    var usesDuckDB: Bool { target?.connection.engine == .duckdb || source?.connection.engine == .duckdb }
    var transportConnections: [ConnectionSettings] { [source?.connection, target?.connection].compactMap { $0 } }
    static func validDigest(_ value: String?) -> Bool {
        guard let value else { return false }
        return value.utf8.count == 64 && value.utf8.allSatisfy { (48...57).contains($0) || (97...102).contains($0) }
    }
    func valid(for kind: String) -> Bool {
        guard (mode == "parquet") == (duckDBParquet != nil) else { return false }
        if ["transfer.status", "transfer.cancel", "transfer.close", "transfer.apply"].contains(kind) {
            guard jobId.map(BackendMessage.validID) == true, mode == nil, source == nil, target == nil,
                  headers == nil, rows == nil, columns == nil, sourceDigest == nil,
                  duckDBAppend == nil, targetDigest == nil, duckDBScalars == nil, duckDBFilePair == nil else { return false }
            return kind == "transfer.apply" ? Self.validDigest(planDigest) && confirmed == true : planDigest == nil && confirmed == nil
        }
        guard ["transfer.describe", "transfer.preview"].contains(kind), jobId == nil, planDigest == nil,
              confirmed == nil, target?.valid == true else { return false }
        let duckDBTarget = target?.connection.engine == .duckdb
        if let duckDBScalars, !duckDBScalars || !usesDuckDB { return false }
        if let duckDBFilePair {
            guard duckDBFilePair, duckDBScalars == true, mode == "table", duckDBTarget, source?.connection.engine == .duckdb,
                  let a = source?.connection.duckdb?.path, let b = target?.connection.duckdb?.path,
                  DuckDBTransferScalars.distinctPaths(a, b) else { return false }
        }
        if let duckDBAppend {
            guard duckDBAppend, duckDBTarget, kind == "transfer.preview" ? Self.validDigest(targetDigest) : targetDigest == nil else { return false }
        } else if targetDigest != nil { return false }
        let width: Int
        if mode == "parquet" {
            guard duckDBTarget, duckDBParquet?.valid == true, source == nil, headers == nil, rows == nil,
                  kind == "transfer.preview" ? Self.validDigest(sourceDigest) : sourceDigest == nil else { return false }
            width = 16
        } else if mode == "csv" {
            guard source == nil, sourceDigest == nil, let headers, let rows,
                  (1...256).contains(headers.count), headers.allSatisfy({ DataTransferColumn.validText($0, limit: 1_024) }),
                  (0...10_000).contains(rows.count) else { return false }
            width = headers.count
            var size = 0
            for row in rows {
                guard row.count == width else { return false }
                for cell in row {
                    guard ["text", "binary", "null"].contains(cell.kind), cell.kind == "null" ? cell.value == nil : cell.value != nil else { return false }
                    if let value = cell.value {
                        size += value.utf8.count
                        guard size <= 4 * 1_024 * 1_024, DataTransferColumn.validText(value, limit: 4 * 1_024 * 1_024) else { return false }
                        if cell.kind == "binary", Data(base64Encoded: value)?.base64EncodedString() != value { return false }
                    }
                }
            }
        } else if mode == "table" {
            guard source?.validSource == true, headers == nil, rows == nil,
                  !duckDBTarget || source?.connection.engine != .duckdb || duckDBFilePair == true,
                  kind == "transfer.preview" ? Self.validDigest(sourceDigest) : sourceDigest == nil else { return false }
            width = 256
        } else { return false }
        if kind == "transfer.describe" { return columns == nil }
        guard let columns, (1...256).contains(columns.count), columns.allSatisfy({ $0.valid && $0.sourceIndex < width }),
              (mode == "parquet" || duckDBFilePair == true) && duckDBAppend == nil || !columns.contains(where: { $0.duckDBInteger32 != nil }),
              duckDBFilePair == nil || columns.enumerated().allSatisfy({ $0.offset == $0.element.sourceIndex }),
              !duckDBTarget || DuckDBTransferTargetAdmission.allowsColumns(columns),
              duckDBTarget ? (duckDBScalars == true || !columns.contains(where: \.isDuckDBScalar)) :
                columns.allSatisfy({ DataTransferColumn.types.contains($0.type) }),
              Set(columns.map(\.sourceIndex)).count == columns.count,
              Set(columns.map { Data($0.name.utf8) }).count == columns.count else { return false }
        return true
    }
}
struct DataTransferReply: Codable, Equatable, Sendable {
    var jobId: String
    var state: String
    var phase: String
    var code: String?
    var message: String?
    var columns: [DataTransferColumn]?
    var diagnostics: [DataTransferDiagnostic]?
    var sql: String?
    var planDigest: String?
    var sourceDigest: String?
    var rowsRead: Int64
    var rowsWritten: Int64
    var notices: [String]
    var tableCreated: Bool
    var outcomeUnknown: Bool
    var duckDBAppend: DuckDBTransferAppend?
    var valid: Bool {
        if let target = duckDBAppend {
            guard target.valid, !tableCreated, rowsRead <= 10_000 else { return false }
            if state == "ready" || state == "completed" {
                guard target.matches(columns ?? []), rowsRead > 0, target.rows + Int(rowsRead) <= 10_000,
                      sql?.utf8.elementsEqual(target.statement.utf8) == true, DataTransferRequest.validDigest(planDigest),
                      rowsWritten == (state == "completed" ? rowsRead : 0) else { return false }
            }
        }
        guard BackendMessage.validID(jobId), ["pending", "running", "described", "ready", "completed", "failed", "cancelled", "outcomeUnknown", "closed"].contains(state),
              DataTransferColumn.validText(phase, limit: 128),
              rowsRead >= 0, rowsWritten >= 0, rowsWritten <= rowsRead, (columns?.count ?? 0) <= 256,
              columns?.allSatisfy(\.valid) != false, (diagnostics?.count ?? 0) <= 100,
              notices.count <= 32, notices.allSatisfy({ DataTransferColumn.validText($0, limit: 4_096) }),
              DataTransferColumn.validText(sql ?? "", limit: 1_024 * 1_024),
              DataTransferColumn.validText(message ?? "", limit: 4_096), DataTransferColumn.validText(code ?? "", limit: 128),
              diagnostics?.allSatisfy({ $0.row >= 0 && $0.column >= 0 && DataTransferColumn.validText($0.message, limit: 4_096) }) != false,
              !outcomeUnknown || state == "outcomeUnknown" || state == "closed" else { return false }
        return state != "ready" || DataTransferRequest.validDigest(planDigest) && sql?.isEmpty == false && (diagnostics?.isEmpty ?? true)
    }
}
