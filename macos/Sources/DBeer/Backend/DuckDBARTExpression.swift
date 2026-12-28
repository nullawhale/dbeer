import Foundation

enum DuckDBARTFunction: String, CaseIterable, Sendable {
    case lower, upper, trim, length, year

    func accepts(_ nativeType: String) -> Bool {
        switch self {
        case .lower, .upper, .trim, .length: nativeType == "VARCHAR"
        case .year: ["DATE", "TIMESTAMP", "TIMESTAMP_S", "TIMESTAMP_MS", "TIMESTAMP_NS"].contains(nativeType)
        }
    }
}

extension StructureIndexDefinition {
    var artFunctions: [Data: DuckDBARTFunction] {
        var result: [Data: DuckDBARTFunction] = [:]
        for term in terms {
            if let column = term.column, let option = term.options?.first, option.name == "duckDBFunction",
               let function = DuckDBARTFunction(rawValue: option.value) {
                result[Data(column.utf8)] = function
            }
        }
        return result
    }
}

extension StructureIndex {
    var displayARTTerms: [String] {
        let functions = definition?.artFunctions ?? [:]
        return columns.map { name in
            guard let function = functions[Data(name.utf8)] else { return name }
            return "\(function.rawValue)(\(name))"
        }
    }

    func renderARTExpressions() -> [String] {
        let functions = definition?.artFunctions ?? [:]
        return columns.map { name in
            let quoted = "\"" + name.replacingOccurrences(of: "\"", with: "\"\"", options: .literal) + "\""
            guard let function = functions[Data(name.utf8)] else { return quoted }
            return "(system.main.\(function.rawValue)(\(quoted)))"
        }
    }
}

extension DuckDBARTIndexAdmission {
    static let expressionCapability = "duckdbARTExpressionV1"
    static let expressionRisk = "DuckDB computes the selected functions for existing rows and future writes. Review the resulting index values."
    static let expressionDropRisk = "Removing this index also removes its computed keys."

    static func artDefinition(_ inputs: [String], functions: [Data: DuckDBARTFunction]) -> StructureIndexDefinition? {
        guard inputs.contains(where: { functions[Data($0.utf8)] != nil }) else { return nil }
        return .init(method: "ART", terms: inputs.map { name in
            guard let function = functions[Data(name.utf8)] else { return .init(column: name) }
            return .init(column: name, options: [.init(name: "duckDBFunction", value: function.rawValue)])
        })
    }

    static func validARTIndex(_ index: StructureIndex, columns: [StructureObservedColumn]) -> Bool {
        guard StructureTarget.identifier(index.name), StructureTarget.columns(index.columns), index.columns.count <= 16,
              !index.supported, index.owner == nil else { return false }
        let functions = index.definition?.artFunctions ?? [:]
        guard index.definition == artDefinition(index.columns, functions: functions) else { return false }
        return index.columns.allSatisfy { name in
            guard let column = columns.first(where: { $0.name.utf8.elementsEqual(name.utf8) }) else { return false }
            return functions[Data(name.utf8)]?.accepts(column.nativeType) ?? true
        }
    }

    // Saved drafts do not carry a trusted schema. Validate the complete shape
    // here and check every input type again against the live baseline on load.
    static func addedARTIndex(_ draft: StructureDraft) -> StructureIndex? {
        guard draft.valid, let edit = draft.indexes?.first,
              let inputs = edit.columns ?? edit.definition?.terms.compactMap(\.column),
              (1...16).contains(inputs.count), StructureTarget.columns(inputs) else { return nil }
        let functions = edit.definition?.artFunctions ?? [:]
        guard draft == typedDraft(name: edit.name, columns: inputs, unique: edit.unique, functions: functions) else { return nil }
        return .init(name: edit.name, columns: inputs, unique: edit.unique == true, supported: false, definition: edit.definition)
    }
}
