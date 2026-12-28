import Foundation

/// A typed column recipe is the only source of SQL for a default or a
/// generated column. Reopen stored expressions only after an exact round trip.
enum DuckDBColumnDefinition {
    static let capability = "duckdbColumnDefinitionsV1"

    static func needed(_ draft: StructureDraft) -> Bool {
        draft.columns.contains { $0.default.kind != "none" || $0.generated != nil }
    }

    // Mirrors Draft.RequiresEffectConfirmation for the admitted CREATE forms.
    static func requiresConfirmation(_ draft: StructureDraft) -> Bool {
        draft.columns.contains { $0.default.kind == "expression" || $0.generated != nil }
    }

    static func type(_ native: String) -> StructureDataType? {
        if let (precision, scale) = DuckDBCatalogAdmission.decimalType(native) {
            return .init(kind: "numeric", precision: precision, scale: scale)
        }
        return DuckDBAppendColumnType.allCases.first { $0 != .numeric && $0.label == native }?.initialType
    }

    static func quote(_ name: String) -> String {
        "\"" + name.replacingOccurrences(of: "\"", with: "\"\"", options: .literal) + "\""
    }

    static func literalKind(_ type: StructureDataType) -> String? {
        guard let native = DuckDBAppendColumnType.nativeType(type) else { return nil }
        switch native {
        case "BLOB": return nil
        case "VARCHAR", "UUID": return "text"
        case "BOOLEAN": return "boolean"
        default: return DuckDBSearchPredicates.kind(native) == "native" ? "text" : "numeric"
        }
    }

    static func defaultExpression(_ column: StructureColumn) -> String? {
        let d = column.default
        guard d.valid, let native = DuckDBAppendColumnType.nativeType(column.type) else { return nil }
        if d.kind == "none" { return "" }
        if d.kind == "null" { return column.nullable ? "NULL" : nil }
        guard let value = d.value else { return nil }
        if d.kind == "expression" {
            if native == "DATE", value == "CURRENT_DATE" { return value }
            if native == "TIMESTAMP", ["CURRENT_TIMESTAMP", "now()"].contains(value) { return value }
            return nil
        }
        guard d.kind == literalKind(column.type) else { return nil }
        if native == "VARCHAR" {
            return "'" + value.replacingOccurrences(of: "'", with: "''", options: .literal) + "'"
        }
        let cell = ChangeValue(kind: "text", value: value)
        let result = ResultColumn(index: 0, name: column.name, engine: .duckdb, nativeType: native)
        guard DuckDBReviewedWriteAdmission.editorValue(cell, column: result, nullable: false) == cell else { return nil }
        if d.kind == "text" || native == "HUGEINT" || native == "UHUGEINT" { return "CAST('\(value)' AS \(native))" }
        return value
    }

    private static func storedDefault(_ column: StructureObservedColumn, as type: StructureDataType) -> StructureDefault? {
        guard let expression = column.defaultExpression else { return .init(kind: "none") }
        guard expression.utf8.count <= 8194 else { return nil }
        if expression == "NULL" { return .init(kind: "null") }
        if ["CURRENT_DATE", "CURRENT_TIMESTAMP", "now()"].contains(expression) {
            return .init(kind: "expression", value: expression)
        }
        if column.nativeType == "VARCHAR", expression.count >= 2, expression.first == "'", expression.last == "'" {
            return .init(kind: "text", value: String(expression.dropFirst().dropLast())
                .replacingOccurrences(of: "''", with: "'", options: .literal))
        }
        guard let kind = literalKind(type) else { return nil }
        let suffix = "' AS " + column.nativeType + ")"
        if expression.hasPrefix("CAST('"), expression.hasSuffix(suffix) {
            return .init(kind: kind, value: String(expression.dropFirst(6).dropLast(suffix.count)))
        }
        return .init(kind: kind, value: expression)
    }

    static func source(_ column: StructureColumn, in columns: [StructureColumn]) -> String? {
        guard let generated = column.generated, generated.storage == "virtual", generated.valid,
              let expression = generated.expression, column.nullable, column.default.kind == "none",
              column.identity == nil, let native = DuckDBAppendColumnType.nativeType(column.type) else { return nil }
        for other in columns where other.generated == nil && !StructureTarget.sameIdentifier(other.name, column.name) {
            guard StructureTarget.identifier(other.name), DuckDBAppendColumnType.nativeType(other.type) == native else { continue }
            let name = quote(other.name)
            if expression.utf8.elementsEqual(name.utf8) { return other.name }
            if native == "VARCHAR",
               ["lower(\(name))", "upper(\(name))"].contains(where: { expression.utf8.elementsEqual($0.utf8) }) {
                return other.name
            }
            if native == "INTEGER" || native == "BIGINT" {
                for op in [" + ", " - ", " * "] {
                    let prefix = "(" + name + op
                    guard expression.utf8.starts(with: prefix.utf8), expression.last == ")" else { continue }
                    let operand = expression.dropFirst(prefix.count).dropLast()
                    if let n = Int32(operand), expression.utf8.elementsEqual((prefix + String(n) + ")").utf8) {
                        return other.name
                    }
                }
            }
        }
        return nil
    }

    static func sql(_ column: StructureColumn, in columns: [StructureColumn]) -> String? {
        guard column.identity == nil, StructureTarget.identifier(column.name),
              let native = DuckDBAppendColumnType.nativeType(column.type),
              let expression = defaultExpression(column) else { return nil }
        let base = quote(column.name) + " " + native
        if let generation = column.generated {
            guard source(column, in: columns) != nil, let value = generation.expression else { return nil }
            return base + " GENERATED ALWAYS AS (" + value + ") VIRTUAL"
        }
        return base + (column.nullable ? "" : " NOT NULL") + (expression.isEmpty ? "" : " DEFAULT " + expression)
    }

    static func observation(_ column: StructureColumn) -> StructureObservedColumn? {
        guard let native = DuckDBAppendColumnType.nativeType(column.type), let expression = defaultExpression(column) else { return nil }
        return .init(name: column.name, nativeType: native, nullable: column.nullable,
                     defaultExpression: expression.isEmpty ? nil : expression, canModify: false,
                     duckDBGeneratedExpression: column.generated?.expression)
    }

    static func valid(_ columns: [StructureColumn], keys: [StructureKey], table: String) -> Bool {
        guard (1...DuckDBStructureCreateAdmission.maximumColumns).contains(columns.count) else { return false }
        let members = Set(keys.flatMap(\.columns).map { Data($0.utf8) })
        var stripped: [StructureObservedColumn] = []
        for column in columns {
            guard !members.contains(Data(column.name.utf8)) || column.generated == nil,
                  sql(column, in: columns) != nil, let native = DuckDBAppendColumnType.nativeType(column.type) else { return false }
            stripped.append(.init(name: column.name, nativeType: native, nullable: column.nullable, canModify: false))
        }
        return DuckDBReconstructionAdmission.validTableDefinition(columns: stripped, keys: keys, table: table)
    }

    static func storedColumn(_ item: StructureObservedColumn) -> StructureColumn? {
        guard let type = type(item.nativeType), let value = storedDefault(item, as: type) else { return nil }
        let column = StructureColumn(name: item.name, type: type, nullable: item.nullable, default: value,
            generated: item.duckDBGeneratedExpression.map { .init(storage: "virtual", expression: $0) })
        guard let expected = observation(column),
              StructureTarget.intentBytes(expected) == StructureTarget.intentBytes(item) else { return nil }
        return column
    }

    static func validObservation(_ observed: [StructureObservedColumn], keys: [StructureKey], table: String) -> Bool {
        let columns = observed.compactMap(storedColumn)
        return columns.count == observed.count && valid(columns, keys: keys, table: table)
    }
}
