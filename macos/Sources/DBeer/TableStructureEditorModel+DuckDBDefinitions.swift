import Foundation

struct DuckDBVirtualColumn {
    enum Operation: String, CaseIterable {
        case copy = "Copy", lower = "Lowercase", upper = "Uppercase"
        case add = "+", subtract = "−", multiply = "×"

        static func available(_ type: StructureDataType) -> [Self] {
            switch type.kind {
            case "text": [.copy, .lower, .upper]
            case "integer", "bigint": [.copy, .add, .subtract, .multiply]
            default: [.copy]
            }
        }

        var symbol: String? {
            switch self {
            case .add: "+"
            case .subtract: "-"
            case .multiply: "*"
            default: nil
            }
        }
    }

    var source: String
    var operation: Operation = .copy
    var operand: Int32 = 1

    var expression: String {
        let quoted = DuckDBColumnDefinition.quote(source)
        if let symbol = operation.symbol { return "(\(quoted) \(symbol) \(operand))" }
        switch operation {
        case .lower: return "lower(\(quoted))"
        case .upper: return "upper(\(quoted))"
        default: return quoted
        }
    }

    static func parse(_ column: StructureColumn, in columns: [StructureColumn]) -> Self? {
        guard let source = DuckDBColumnDefinition.source(column, in: columns),
              let expression = column.generated?.expression else { return nil }
        let operand = expression.dropLast().split(separator: " ").last.flatMap { Int32($0) } ?? 1
        for operation in Operation.available(column.type) {
            let item = Self(source: source, operation: operation, operand: operand)
            if item.expression.utf8.elementsEqual(expression.utf8) { return item }
        }
        return nil
    }
}

extension TableStructureEditorModel {
    func duckDBGeneratedSources(at index: Int) -> [String] {
        let columns = draft.columns
        guard columns.indices.contains(index) else { return [] }
        let column = columns[index]
        guard let native = DuckDBAppendColumnType.nativeType(column.type),
              !(draft.keys ?? []).contains(where: { key in
                  (key.columns ?? []).contains { StructureTarget.sameIdentifier($0, column.name) }
              }) else { return [] }
        return columns.indices.compactMap { i in
            guard i != index, columns[i].generated == nil, StructureTarget.identifier(columns[i].name),
                  DuckDBAppendColumnType.nativeType(columns[i].type) == native else { return nil }
            return columns[i].name
        }
    }

    func setDuckDBDefault(_ value: StructureDefault, at index: Int) {
        guard canEditDuckDBCreateDraft, duckDBColumnDefinitionsAvailable, draft.columns.indices.contains(index) else { return }
        var edited = draft
        edited.columns[index].generated = nil
        edited.columns[index].default = value
        updateDuckDBCreateDraft(edited, keyOrder: duckDBCreatePrimaryKeyColumns)
    }

    func setDuckDBGeneration(_ value: DuckDBVirtualColumn, at index: Int) {
        guard canEditDuckDBCreateDraft, duckDBColumnDefinitionsAvailable,
              duckDBGeneratedSources(at: index).contains(where: { StructureTarget.sameIdentifier($0, value.source) }),
              DuckDBVirtualColumn.Operation.available(draft.columns[index].type).contains(value.operation) else { return }
        var edited = draft
        edited.columns[index].nullable = true
        edited.columns[index].default = .init(kind: "none")
        edited.columns[index].generated = .init(storage: "virtual", expression: value.expression)
        updateDuckDBCreateDraft(edited, keyOrder: duckDBCreatePrimaryKeyColumns)
    }
}
