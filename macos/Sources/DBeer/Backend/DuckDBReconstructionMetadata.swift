import Foundation

extension DuckDBReconstructionAdmission {
    static let metadataCapability = "duckdbReconstructionMetadataV1"

    static func needsMetadata(_ baseline: StructureBaseline) -> Bool {
        baseline.duckDBComments != nil || baseline.indexes?.isEmpty == false || baseline.columns.contains {
            $0.defaultExpression != nil || $0.duckDBGeneratedExpression != nil
        }
    }

    static func needsMetadata(_ draft: StructureDraft) -> Bool {
        draft.authoringVersion == 4 && (draft.columns.contains { $0.default.kind != "none" || !$0.nullable } ||
            draft.changes?.contains { $0.default != nil } == true)
    }

    static func validIndexes(_ indexes: [StructureIndex], columns: [StructureObservedColumn]) -> Bool {
        guard indexes.count <= 16, Set(indexes.map { folded($0.name) }).count == indexes.count else { return false }
        let generated = Set(columns.filter { $0.duckDBGeneratedExpression != nil }.map { Data($0.name.utf8) })
        return indexes.indices.allSatisfy { i in
            let index = indexes[i]
            return (i == 0 || indexes[i - 1].name.utf8.lexicographicallyPrecedes(index.name.utf8)) &&
                !index.columns.contains(where: { generated.contains(Data($0.utf8)) }) &&
                DuckDBARTIndexAdmission.validARTIndex(index, columns: columns)
        }
    }

    static func projectedMetadata(_ base: StructureBaseline, draft: StructureDraft)
        -> (indexes: [StructureIndex], comments: DuckDBTableComments?)? {
        guard let original = base.indexes, validIndexes(original, columns: base.columns),
              base.duckDBComments?.valid(columnCount: base.columns.count) != false else { return nil }
        let columns = orderedColumns(base, draft: draft)
        guard !columns.isEmpty else { return nil }
        let sources: [String?]
        if draft.authoringVersion == 4 {
            guard let projection = columnProjection(base, draft) else { return nil }
            sources = projection.sources
        } else {
            sources = columns.map(\.name)
        }
        guard preservesViews(base, columns: columns, sources: sources) else { return nil }
        var names = [Data: String]()
        var comments = [String?](repeating: nil, count: columns.count)
        for i in columns.indices {
            guard let source = sources[i] else { continue }
            names[Data(source.utf8)] = columns[i].name
            if let old = base.columns.firstIndex(where: { $0.name.utf8.elementsEqual(source.utf8) }) {
                comments[i] = base.duckDBComments?.columns[old]
            }
        }
        var result: [StructureIndex] = []
        for var index in original {
            let functions = index.definition?.artFunctions ?? [:]
            var renamed: [Data: DuckDBARTFunction] = [:]
            var operands: [String] = []
            for name in index.columns {
                let key = Data(name.utf8)
                guard let target = names[key] else { return nil }
                operands.append(target)
                renamed[Data(target.utf8)] = functions[key]
            }
            index.columns = operands
            index.definition = DuckDBARTIndexAdmission.artDefinition(operands, functions: renamed)
            result.append(index)
        }
        guard validIndexes(result, columns: columns) else { return nil }
        let annotations = DuckDBTableComments(table: base.duckDBComments?.table, columns: comments)
        return (result, annotations.valid(columnCount: columns.count) ? annotations : nil)
    }

    static func metadataStatements(_ base: StructureBaseline, draft: StructureDraft, target: String,
                                   columns: [StructureObservedColumn]) -> [String]? {
        guard let metadata = projectedMetadata(base, draft: draft) else { return nil }
        var result: [String] = []
        func comment(_ target: String, _ text: String) {
            let literal = text.replacingOccurrences(of: "'", with: "''", options: .literal)
            result.append("COMMENT ON \(target) IS '\(literal)';")
        }
        if let annotations = metadata.comments {
            if let table = annotations.table { comment("TABLE " + target, table) }
            for (i, text) in annotations.columns.enumerated() {
                if let text { comment("COLUMN " + target + "." + DuckDBColumnDefinition.quote(columns[i].name), text) }
            }
        }
        for index in metadata.indexes {
            let prefix = index.unique ? "CREATE UNIQUE INDEX " : "CREATE INDEX "
            let operands = index.renderARTExpressions().joined(separator: ", ")
            result.append(prefix + DuckDBColumnDefinition.quote(index.name) + " ON " + target + " USING ART (" + operands + ");")
        }
        return result
    }
}
