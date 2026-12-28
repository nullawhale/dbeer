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
    static let rowsCapability = "duckdbReviewedRowsV1"
    static let typedRowsCapability = "duckdbReviewedTypedRowsV1"
    static let tableRowsCapability = "duckdbReviewedTableRowsV1"
    static let scalarRowsCapability = "duckdbReviewedScalarRowsV1"
    static let foreignKeyCapability = "duckdbReviewedForeignKeyV1"
    static let maximumChanges = 32
    static let maximumColumns = 16
    static let maximumValueBytes = 1_024 * 1_024

    static func supportsTypedRows(_ capabilities: Set<String>) -> Bool {
        capabilities.isSuperset(of: [typedRowsCapability, capability, rowsCapability, NativeValue.capability, "gridEditing"])
    }

    static func supportsScalarRows(_ capabilities: Set<String>) -> Bool {
        capabilities.contains(scalarRowsCapability) && supportsTypedRows(capabilities)
    }

    static func supportsTableRows(_ capabilities: Set<String>) -> Bool {
        capabilities.contains(tableRowsCapability) && supportsScalarRows(capabilities) &&
            capabilities.contains(DuckDBColumnDefinition.capability)
    }

    static func needsTableRows(_ metadata: [[String: String]]) -> Bool {
        metadata.contains { !($0["generated"] ?? "").isEmpty || !($0["default"] ?? "").isEmpty }
    }

    static func needsScalarRows(_ types: [String]) -> Bool {
        types.contains(where: DuckDBAppendColumnType.extendedNative)
    }

    static func supportsForeignKeyPicker(_ capabilities: Set<String>) -> Bool {
        capabilities.isSuperset(of: [foreignKeyCapability, capability, NativeValue.capability, "gridEditing"]) &&
            DuckDBCatalogAdmission.supportsFilters(capabilities)
    }

    static func validSource(_ source: SQLResultSource, columns: [ResultColumn]) -> Bool {
        guard validName(source.schema), validName(source.table), validIdentity(source.sourceServerIdentity),
              source.operationSupport == nil, source.readOnlyReason == nil,
              (1...maximumColumns).contains(columns.count), source.columns.count == columns.count,
              distinctNames(source.columns.map(\.name)),
              orderedKeyColumns(source.columns.map(\.primaryKey)) != nil else { return false }
        return columns.indices.allSatisfy { index in
            let witness = source.columns[index]
            let column = columns[index]
            return validName(witness.name) && witness.name.utf8.elementsEqual(column.name.utf8) &&
                witness.tableIndex == index && column.index == index &&
                witness.nativeType == column.nativeType && column.engine == .duckdb &&
                (!witness.generated || witness.primaryKey == 0) &&
                witness.editable == (witness.primaryKey == 0 && !witness.generated) &&
                DuckDBReviewedValueType(nativeType: witness.nativeType) != nil && column.encoding == nil
        }
    }

    static func orderedKeyColumns(_ positions: [Int]) -> [Int]? {
        guard positions.allSatisfy({ (0...positions.count).contains($0) }) else { return nil }
        let indices = positions.indices.filter { positions[$0] > 0 }.sorted { positions[$0] < positions[$1] }
        guard !indices.isEmpty, indices.map({ positions[$0] }) == Array(1...indices.count) else { return nil }
        return indices
    }

    static func needsTypedRows(_ types: [String], keyPositions: [Int] = [], metadata: [[String: String]] = []) -> Bool {
        types != ["BIGINT", "BIGINT"] || keyPositions.filter { $0 > 0 }.count > 1 ||
            metadata.contains { $0["primaryKey"] == "0" && $0["nullable"] == "false" }
    }

    static func sourceMatches(_ source: SQLResultSource, schema: String, table: String) -> Bool {
        source.schema.utf8.elementsEqual(schema.utf8) && source.table.utf8.elementsEqual(table.utf8)
    }

    static func sourceIdentity(result: BackendMessage, table: TableReference, metadata: [[String: String]],
                               supportsTypedRows: Bool = false, supportsScalarRows: Bool = false,
                               supportsTableRows: Bool = false) -> String? {
        guard table.kind == "table", let source = result.source, let columns = result.columns,
              validSource(source, columns: columns), sourceMatches(source, schema: table.schema, table: table.name),
              metadata.count == columns.count, BackendMessage.validID(result.sessionId ?? ""),
              let rows = result.rows, result.nativeValues != nil,
              NativeValue.validMatrix(result.nativeValues, rows: rows.count, columns: columns.count),
              result.storageTokens == nil else { return nil }
        let typed = needsTypedRows(columns.map(\.nativeType), keyPositions: source.columns.map(\.primaryKey), metadata: metadata)
        guard !typed || supportsTypedRows, !needsScalarRows(columns.map(\.nativeType)) || supportsScalarRows,
              !needsTableRows(metadata) || supportsTableRows else { return nil }
        guard source.columns.indices.allSatisfy({ index in
            let witness = source.columns[index]
            let column = metadata[index]
            return column["name"].map { witness.name.utf8.elementsEqual($0.utf8) } == true &&
                column["nativeType"] == witness.nativeType && column["primaryKey"] == String(witness.primaryKey) &&
                column["editable"] == (witness.editable ? "true" : "false") &&
                (column["nullable"] == "false" || witness.primaryKey == 0 && column["nullable"] == "true") &&
                (witness.generated ? supportsTableRows && !(column["generated"] ?? "").isEmpty : column["generated"] == "")
        }) else { return nil }
        return source.sourceServerIdentity
    }

    static func original(_ value: NativeValue, column: ResultColumn, nullable: Bool) -> ChangeValue? {
        guard value.engine == "duckdb", value.nativeType == column.nativeType,
              let type = DuckDBReviewedValueType(nativeType: column.nativeType),
              value.kind == type.nativeKind || value.kind == "null" else { return nil }
        if value.kind == "native", DuckDBAppendColumnType.extendedNative(column.nativeType) {
            guard value.valid, value.matches(column), let text = value.value else { return nil }
            let cell = ChangeValue(kind: "text", value: text)
            return type.normalized(cell, nullable: nullable) == cell ? cell : nil
        }
        guard let flat = value.flatChangeValue(for: column),
              type.normalized(flat, nullable: nullable) == flat else { return nil }
        return flat
    }

    static func editorValue(_ value: ChangeValue, column: ResultColumn, nullable: Bool) -> ChangeValue? {
        DuckDBReviewedValueType(nativeType: column.nativeType)?.normalized(value, nullable: nullable)
    }

    static func admits(_ request: ChangesRequest, supportsTypedRows: Bool = false, supportsScalarRows: Bool = false,
                       supportsTableRows: Bool = false, keyColumns: [Int]? = nil) -> Bool {
        let columns = request.columns
        guard validName(request.schema), validName(request.table), validIdentity(request.sourceServerIdentity),
              (1...maximumColumns).contains(columns.count), (1...maximumChanges).contains(request.changes.count),
              columns.allSatisfy({ $0.engine == .duckdb && validName($0.name) }), distinctNames(columns.map(\.name)),
              !needsTypedRows(columns.map(\.nativeType)) || supportsTypedRows,
              !needsScalarRows(columns.map(\.nativeType)) || supportsScalarRows,
              request.duckDBDefaults == (request.usesDefaultValues ? true : nil),
              request.duckDBDefaults == nil || supportsTableRows && supportsTypedRows,
              withinValueBudget(request) else { return false }
        let types = columns.compactMap { DuckDBReviewedValueType(nativeType: $0.nativeType) }
        guard types.count == columns.count else { return false }
        let ordinals = Dictionary(uniqueKeysWithValues: columns.indices.map { (Data(columns[$0].name.utf8), $0) })
        let candidates = keyColumns ?? Array(columns.indices)
        var possibleKeyColumns = Set(candidates)
        guard !candidates.isEmpty, possibleKeyColumns.count == candidates.count,
              candidates.allSatisfy(columns.indices.contains) else { return false }
        var originalRows: [[ChangeValue]] = []
        for change in request.changes {
            guard change.storageToken == nil,
                  let original = validatedOriginal(change, types: types, ordinals: ordinals,
                    supportsDefaults: request.duckDBDefaults == true, possibleKeys: &possibleKeyColumns) else {
                return false
            }
            originalRows.append(original)
        }
        func distinctRows(_ indices: [Int]) -> Bool {
            var keys = Set<[Data]>()
            return !indices.isEmpty && originalRows.allSatisfy { row in
                let key = indices.compactMap { row[$0].value.map { Data($0.utf8) } }
                return key.count == indices.count && keys.insert(key).inserted
            }
        }
        if let keyColumns {
            return possibleKeyColumns.count == keyColumns.count &&
                (supportsTypedRows || keyColumns.count == 1) && distinctRows(keyColumns)
        }
        // The transport has no key metadata. A native owner checks the actual key.
        if supportsTypedRows { return distinctRows(possibleKeyColumns.sorted()) }
        return possibleKeyColumns.contains { distinctRows([$0]) }
    }

    static func needsRowsCapability(_ request: ChangesRequest) -> Bool {
        request.changes.contains { $0.kind != "update" }
    }

    static func withinValueBudget(_ request: ChangesRequest) -> Bool {
        request.changes.reduce(0) { bytes, change in
            bytes + (change.original ?? []).reduce(0) { $0 + ($1.value?.utf8.count ?? 0) } +
                (change.values ?? []).reduce(0) { $0 + ($1.value.value?.utf8.count ?? 0) }
        } <= maximumValueBytes
    }

    private static func validatedOriginal(_ change: RowChange, types: [DuckDBReviewedValueType], ordinals: [Data: Int],
                                          supportsDefaults: Bool, possibleKeys: inout Set<Int>) -> [ChangeValue]? {
        var assignments: [Int: ChangeValue] = [:]
        for assignment in change.values ?? [] {
            guard let index = ordinals[Data(assignment.column.utf8)], assignments[index] == nil,
                  supportsDefaults && assignment.value == .default ||
                      types[index].normalized(assignment.value, nullable: true) == assignment.value else { return nil }
            assignments[index] = assignment.value
        }
        let values: [ChangeValue]
        switch change.kind {
        case "insert":
            guard change.original == nil, assignments.count == types.count else { return nil }
            values = types.indices.compactMap { assignments[$0] }
        case "update", "delete":
            guard let original = change.original, original.count == types.count,
                  original.indices.allSatisfy({ types[$0].normalized(original[$0], nullable: true) == original[$0] }) else { return nil }
            if change.kind == "update" {
                guard !assignments.isEmpty else { return nil }
                possibleKeys.subtract(assignments.keys)
            } else if change.values != nil { return nil }
            values = original
        default: return nil
        }
        possibleKeys = possibleKeys.filter { values[$0].value != nil }
        return values
    }

    private static func distinctNames(_ names: [String]) -> Bool {
        Set(names.map { name in name.utf8.map { (65...90).contains($0) ? $0 + 32 : $0 } }).count == names.count
    }

    private static func validIdentity(_ value: String?) -> Bool {
        value.map { $0.utf8.count == 64 && $0.utf8.allSatisfy { (48...57).contains($0) || (97...102).contains($0) } } == true
    }

    private static func validName(_ value: String) -> Bool {
        !value.isEmpty && value.utf8.count <= 256 && !value.contains("\0")
    }

}

private enum DuckDBReviewedValueType: Equatable {
    case bigint, integer, boolean, text, blob, decimal(Int, Int), exact(String)

    init?(nativeType: String) {
        switch nativeType {
        case "BIGINT": self = .bigint
        case "INTEGER": self = .integer
        case "BOOLEAN": self = .boolean
        case "VARCHAR": self = .text
        case "BLOB": self = .blob
        default:
            if DuckDBAppendColumnType.extendedNative(nativeType) { self = .exact(nativeType); return }
            guard let (precision, scale) = DuckDBCatalogAdmission.decimalType(nativeType) else { return nil }
            self = .decimal(precision, scale)
        }
    }

    var nativeKind: String {
        switch self {
        case .bigint, .integer: "integer"
        case .boolean: "boolean"
        case .text: "text"
        case .blob: "binary"
        case .decimal: "decimal"
        case .exact(let type): type == "TINYINT" || type == "SMALLINT" ? "integer" : (DuckDBSearchPredicates.kind(type) ?? "native")
        }
    }

    func normalized(_ value: ChangeValue, nullable: Bool) -> ChangeValue? {
        if value == .null { return nullable ? .null : nil }
        guard let input = value.value, value.kind == (self == .blob ? "binary" : "text") else { return nil }
        let normalized: String
        switch self {
        case .bigint:
            guard let parsed = Int64(input) else { return nil }
            normalized = String(parsed)
        case .integer:
            guard let parsed = Int32(input) else { return nil }
            normalized = String(parsed)
        case .boolean:
            guard input == "true" || input == "false" else { return nil }
            normalized = input
        case .text:
            guard input.utf8.count <= DuckDBReviewedWriteAdmission.maximumValueBytes else { return nil }
            normalized = input
        case .blob:
            guard input.utf8.count <= DuckDBReviewedWriteAdmission.maximumValueBytes, let bytes = Data(base64Encoded: input),
                  bytes.base64EncodedString() == input else { return nil }
            normalized = input
        case .exact(let type):
            switch type {
            case "TINYINT":
                guard let parsed = Int8(input) else { return nil }
                normalized = String(parsed)
            case "SMALLINT":
                guard let parsed = Int16(input) else { return nil }
                normalized = String(parsed)
            case "UUID":
                guard let uuid = UUID(uuidString: input) else { return nil }
                normalized = uuid.uuidString.lowercased()
            default:
                guard let exact = DuckDBSearchPredicates.canonical(input, as: type) else { return nil }
                normalized = exact
            }
        case .decimal(let precision, let scale):
            guard let exact = Self.fixedDecimal(input, precision: precision, scale: scale) else { return nil }
            normalized = exact
        }
        return ChangeValue(kind: value.kind, value: normalized)
    }

    private static func fixedDecimal(_ input: String, precision: Int, scale: Int) -> String? {
        guard input.utf8.count <= 80 else { return nil }
        let negative = input.first == "-"
        let magnitude = negative || input.first == "+" ? input.dropFirst() : input[...]
        let parts = magnitude.split(separator: ".", omittingEmptySubsequences: false)
        guard (1...2).contains(parts.count), let whole = parts.first, !whole.isEmpty,
              parts.allSatisfy({ !$0.isEmpty && $0.utf8.allSatisfy { (48...57).contains($0) } }) else { return nil }
        let digits = whole.drop(while: { $0 == "0" })
        let fraction = parts.count == 2 ? parts[1] : ""
        guard digits.utf8.count <= precision - scale, fraction.utf8.count <= scale else { return nil }
        let sign = negative && (!digits.isEmpty || fraction.contains(where: { $0 != "0" })) ? "-" : ""
        let beforePoint = digits.isEmpty ? "0" : String(digits)
        let afterPoint = scale == 0 ? "" : "." + String(fraction) + String(repeating: "0", count: scale - fraction.utf8.count)
        return sign + beforePoint + afterPoint
    }
}
