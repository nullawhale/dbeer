import Foundation

struct DuckDBSettings: Codable, Sendable, Equatable {
    var path: String
    var reviewedWrites: Bool

    init(path: String, reviewedWrites: Bool = false) {
        self.path = path
        self.reviewedWrites = reviewedWrites
    }

    var isValid: Bool { LocalDatabaseFileSettings(path: path).isValid }

    private enum CodingKeys: String, CodingKey { case path, reviewedWrites }

    init(from decoder: Decoder) throws {
        let fields = try decoder.container(keyedBy: CodingKeys.self)
        path = try fields.decode(String.self, forKey: .path)
        reviewedWrites = try fields.decodeIfPresent(Bool.self, forKey: .reviewedWrites) ?? false
    }

    func encode(to encoder: Encoder) throws {
        var fields = encoder.container(keyedBy: CodingKeys.self)
        try fields.encode(path, forKey: .path)
        if reviewedWrites { try fields.encode(true, forKey: .reviewedWrites) }
    }

    static func == (lhs: Self, rhs: Self) -> Bool {
        lhs.reviewedWrites == rhs.reviewedWrites && lhs.path.utf8.elementsEqual(rhs.path.utf8)
    }
}

enum DuckDBReviewedWriteAdmission {
    static let capability = "duckdbReviewedWriteV1"
    static let maximumChanges = 32

    static func validSource(_ source: SQLResultSource, columns: [ResultColumn]) -> Bool {
        guard validName(source.schema), validName(source.table), validIdentity(source.sourceServerIdentity),
              source.operationSupport == nil, source.readOnlyReason == nil,
              source.columns.count == 2, columns.count == 2,
              !source.columns[0].name.utf8.elementsEqual(source.columns[1].name.utf8) else { return false }
        let key = source.columns.filter { $0.primaryKey == 1 && !$0.editable }
        let value = source.columns.filter { $0.primaryKey == 0 && $0.editable }
        return key.count == 1 && value.count == 1 && columns.indices.allSatisfy { index in
            let witness = source.columns[index]
            let column = columns[index]
            return validName(witness.name) && witness.name.utf8.elementsEqual(column.name.utf8) &&
                witness.tableIndex == index && column.index == index &&
                witness.nativeType == "BIGINT" && column.nativeType == "BIGINT" && column.engine == .duckdb &&
                column.encoding == nil && !witness.generated
        }
    }

    static func sourceMatches(_ source: SQLResultSource, schema: String, table: String) -> Bool {
        source.schema.utf8.elementsEqual(schema.utf8) && source.table.utf8.elementsEqual(table.utf8)
    }

    static func sourceIdentity(result: BackendMessage, table: TableReference, metadata: [[String: String]]) -> String? {
        guard table.kind == "table", let source = result.source, let columns = result.columns,
              validSource(source, columns: columns), sourceMatches(source, schema: table.schema, table: table.name),
              metadata.count == columns.count, BackendMessage.validID(result.sessionId ?? ""),
              let rows = result.rows, result.nativeValues != nil,
              NativeValue.validMatrix(result.nativeValues, rows: rows.count, columns: columns.count),
              result.storageTokens == nil else { return nil }
        guard source.columns.indices.allSatisfy({ index in
            let witness = source.columns[index]
            let column = metadata[index]
            return column["name"].map { witness.name.utf8.elementsEqual($0.utf8) } == true &&
                column["nativeType"] == "BIGINT" && column["primaryKey"] == String(witness.primaryKey) &&
                column["editable"] == (witness.editable ? "true" : "false") &&
                column["nullable"] == (witness.editable ? "true" : "false") &&
                column["generated"] == ""
        }) else { return nil }
        return source.sourceServerIdentity
    }

    static func original(_ value: NativeValue, column: ResultColumn, nullable: Bool) -> ChangeValue? {
        guard value.engine == "duckdb", value.nativeType == "BIGINT",
              (value.kind == "integer" || value.kind == "null"), let flat = value.flatChangeValue(for: column),
              validChangeValue(flat, nullable: nullable) else { return nil }
        return flat
    }

    static func editorValue(_ value: ChangeValue) -> ChangeValue? {
        if value == .null { return .null }
        guard value.kind == "text", let text = value.value, let integer = Int64(text) else { return nil }
        return ChangeValue(kind: "text", value: String(integer))
    }

    static func admits(_ request: ChangesRequest) -> Bool {
        guard validName(request.schema), validName(request.table), validIdentity(request.sourceServerIdentity),
              request.columns.count == 2, (1...maximumChanges).contains(request.changes.count),
              request.columns.allSatisfy({ $0.engine == .duckdb && $0.nativeType == "BIGINT" && validName($0.name) }),
              !request.columns[0].name.utf8.elementsEqual(request.columns[1].name.utf8),
              let target = request.changes.first?.values?.first?.column,
              let targetIndex = request.columns.firstIndex(where: { $0.name.utf8.elementsEqual(target.utf8) }) else { return false }
        var keys: Set<String> = []
        return request.changes.allSatisfy { change in
            guard change.kind == "update", change.storageToken == nil,
                  let original = change.original, original.count == 2,
                  validChangeValue(original[targetIndex], nullable: true),
                  validChangeValue(original[1 - targetIndex], nullable: false),
                  let key = original[1 - targetIndex].value, keys.insert(key).inserted,
                  let assignments = change.values, assignments.count == 1,
                  assignments[0].column.utf8.elementsEqual(target.utf8),
                  validChangeValue(assignments[0].value, nullable: true) else { return false }
            return true
        }
    }

    private static func validChangeValue(_ value: ChangeValue, nullable: Bool) -> Bool {
        if value == .null { return nullable }
        guard value.kind == "text", let text = value.value, let parsed = Int64(text) else { return false }
        return text == String(parsed)
    }

    private static func validIdentity(_ value: String?) -> Bool {
        value.map { $0.utf8.count == 64 && $0.utf8.allSatisfy { (48...57).contains($0) || (97...102).contains($0) } } == true
    }

    private static func validName(_ value: String) -> Bool {
        !value.isEmpty && value.utf8.count <= 256 && !value.contains("\0")
    }

}
