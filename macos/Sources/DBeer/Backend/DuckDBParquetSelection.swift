import Foundation

struct DuckDBParquetSelection: Codable, Equatable, Sendable {
    let path: String
    let fileIdentity: DuckDBAgentFileIdentity

    var valid: Bool {
        DuckDBSettings(path: path).isValid && fileIdentity.isValid &&
            URL(fileURLWithPath: path).pathExtension.lowercased() == "parquet" &&
            URL(fileURLWithPath: path).standardizedFileURL.path.utf8.elementsEqual(path.utf8)
    }
}

extension DataTransferColumn {
    var parquetNativeType: String? {
        switch type {
        case "integer": duckDBInteger32 == true ? "INTEGER" : "BIGINT"
        case "text": "VARCHAR"
        case "binary": "BLOB"
        case "boolean": "BOOLEAN"
        case "decimal": "DECIMAL(\(precision ?? 0),\(scale ?? 0))"
        default: DuckDBTransferScalars.native(type)
        }
    }

    static func sameDuckDBColumns(_ lhs: [Self]?, _ rhs: [Self]?) -> Bool {
        guard let lhs, let rhs, lhs.count == rhs.count else { return false }
        return zip(lhs, rhs).allSatisfy { first, second in
            // Go omits the zero decimal scale when returning a column.
            first.valid && second.valid && first.sourceIndex == second.sourceIndex &&
                first.name.utf8.elementsEqual(second.name.utf8) && first.type == second.type &&
                first.nullable == second.nullable && first.precision == second.precision &&
                (first.scale ?? 0) == (second.scale ?? 0) && first.duckDBInteger32 == second.duckDBInteger32
        }
    }
}

extension DataTransferReply {
    func matchesDuckDBCreate(target: DataTransferEndpoint) -> Bool {
        guard let sql, let columns, DuckDBTransferTargetAdmission.allowsColumns(columns), let path = target.connection.duckdb?.path,
              duckDBAppend == nil, !outcomeUnknown, !tableCreated, rowsWritten == 0 else { return false }
        func quoted(_ identifier: String) -> String {
            "\"" + identifier.replacingOccurrences(of: "\"", with: "\"\"", options: .literal) + "\""
        }
        let catalog = URL(fileURLWithPath: path).deletingPathExtension().lastPathComponent
        let relation = [catalog, target.schema, target.table].map(quoted).joined(separator: ".")
        let fields = columns.map { quoted($0.name) + " " + ($0.parquetNativeType ?? "") + ($0.nullable ? "" : " NOT NULL") }
        let expected = "CREATE TABLE \(relation) (" + fields.joined(separator: ", ") + ");"
        return sql.utf8.elementsEqual(expected.utf8)
    }
}
