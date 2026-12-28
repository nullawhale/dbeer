import Foundation

extension DuckDBReconstructionAdmission {
    static let dropColumnRisk = "Dropping columns permanently deletes their values. Verify the omitted columns before applying."
    static let requireColumnRisk = "Every existing row must satisfy the new NOT NULL constraints. A NULL cancels the entire rebuild."
    static let keyRemovalRisk = "Replacing or removing a constraint can allow values that the original constraint rejected."

    static func risks(_ draft: StructureDraft) -> [String] {
        let changes = draft.changes ?? []
        var result = [risk]
        if changes.contains(where: { $0.type != nil }) { result.append(conversionRisk) }
        if changes.contains(where: \.drop) { result.append(dropColumnRisk) }
        if changes.contains(where: { $0.nullable == false }) { result.append(requireColumnRisk) }
        if let key = draft.keys?.first, key.action != "add" { result.append(keyRemovalRisk) }
        return result
    }

    static func columnDraft(changes: [StructureColumnChange] = [], columns: [StructureColumn] = []) -> StructureDraft {
        .init(columns: columns, changes: changes.isEmpty ? nil : changes, allowDestructive: true, authoringVersion: 4)
    }

    static func validColumnDraft(_ draft: StructureDraft) -> Bool {
        let changes = draft.changes ?? []
        guard draft.valid, changes.count <= 16, draft.columns.count <= 16,
              draft == columnDraft(changes: changes, columns: draft.columns),
              draft.columns.allSatisfy({
                  $0.generated == nil && $0.identity == nil && ($0.nullable || $0.default.kind != "none") &&
                  $0 == .init(name: $0.name, type: $0.type, nullable: $0.nullable, default: $0.default) &&
                  DuckDBColumnDefinition.sql($0, in: draft.columns) != nil
              }) else { return false }
        return changes.allSatisfy { change in
            guard change == StructureColumnChange(name: change.name, nullable: change.nullable, default: change.default, type: change.type,
                                                   renameTo: change.renameTo, drop: change.drop) else { return false }
            guard let type = change.type else { return true }
            guard let kind = DuckDBAppendColumnType(rawValue: type.kind) else { return false }
            return numericTypes.contains(kind) && DuckDBAppendColumnType.nativeType(type) != nil
        }
    }

    struct ColumnProjection {
        var columns = [StructureObservedColumn]()
        var sources = [String?]()
        var casts = [Bool]()
        var keys: [StructureKey]

        func expressions(quote: (String) -> String) -> [String] {
            columns.indices.compactMap { index in
                guard columns[index].duckDBGeneratedExpression == nil else { return nil }
                let value = sources[index].map(quote) ?? columns[index].defaultExpression ?? "NULL"
                return casts[index] ? "CAST(\(value) AS \(columns[index].nativeType))" : value
            }
        }
    }

    // Work in UTF-8 bytes throughout. A renamed local operand never changes
    // the referenced column of a foreign key with the same spelling.
    static func columnProjection(_ baseline: StructureBaseline, _ draft: StructureDraft) -> ColumnProjection? {
        guard validColumnDraft(draft), let keys = baseline.keys else { return nil }
        let primaryNames = keys.first(where: { $0.kind == "primary" })?.columns ?? []
        var changes = Dictionary(uniqueKeysWithValues: (draft.changes ?? []).map { (Data($0.name.utf8), $0) })
        let protected = Set(keys.flatMap(\.columns).map { Data($0.utf8) })
        let convertible = Set(convertibleColumns(baseline).map { Data($0.name.utf8) })
        var renamed = [Data: String]()
        var result = ColumnProjection(keys: keys)
        for var column in baseline.columns {
            let name = column.name
            let bytes = Data(name.utf8)
            let change = changes.removeValue(forKey: bytes)
            if change?.drop == true {
                guard !protected.contains(bytes) else { return nil }
                continue
            }
            if column.duckDBGeneratedExpression != nil,
               change?.type != nil || change?.default != nil || change?.nullable != nil { return nil }
            if let type = change?.type {
                guard convertible.contains(bytes), let native = DuckDBAppendColumnType.nativeType(type),
                      column.nativeType != native else { return nil }
                column.nativeType = native
            }
            if let nullable = change?.nullable {
                guard column.nullable != nullable,
                      !nullable || !primaryNames.contains(where: { $0.utf8.elementsEqual(name.utf8) }) else { return nil }
                column.nullable = nullable
            }
            if let value = change?.default {
                guard let type = DuckDBColumnDefinition.type(column.nativeType),
                      let expression = DuckDBColumnDefinition.defaultExpression(.init(name: name, type: type,
                        nullable: column.nullable, default: value)) else { return nil }
                let replacement = expression.isEmpty ? nil : expression
                guard replacement.map({ Data($0.utf8) }) != column.defaultExpression.map({ Data($0.utf8) }) else { return nil }
                column.defaultExpression = replacement
            }
            if let newName = change?.renameTo {
                column.name = newName
                renamed[bytes] = newName
            }
            result.columns.append(column)
            result.sources.append(name)
            result.casts.append(change?.type != nil)
        }
        guard changes.isEmpty, (1...DuckDBStructureCreateAdmission.maximumColumns).contains(result.columns.count + draft.columns.count) else { return nil }
        let recipes = baseline.columns.compactMap(DuckDBColumnDefinition.storedColumn)
        guard recipes.count == baseline.columns.count else { return nil }
        let stored = Set(result.sources.compactMap { $0.map { Data($0.utf8) } })
        for i in result.columns.indices where result.columns[i].duckDBGeneratedExpression != nil {
            guard let original = result.sources[i],
                  let column = recipes.first(where: { $0.name.utf8.elementsEqual(original.utf8) }),
                  var generation = DuckDBVirtualColumn.parse(column, in: recipes),
                  stored.contains(Data(generation.source.utf8)) else { return nil }
            if let next = renamed[Data(generation.source.utf8)] {
                generation.source = next
                result.columns[i].duckDBGeneratedExpression = generation.expression
            }
        }
        for item in draft.columns {
            guard let observed = DuckDBColumnDefinition.observation(item) else { return nil }
            result.columns.append(observed)
            result.sources.append(nil)
            result.casts.append(true)
        }
        guard Set(result.columns.map { folded($0.name) }).count == result.columns.count else { return nil }
        for i in keys.indices {
            result.keys[i].columns = keys[i].columns.map { renamed[Data($0.utf8)] ?? $0 }
        }
        guard DuckDBColumnDefinition.validObservation(result.columns, keys: result.keys, table: baseline.target.table) else { return nil }
        return result
    }

    static func observesColumnEdits(_ draft: StructureDraft, in baseline: StructureBaseline) -> Bool {
        let names = Set((draft.changes ?? []).compactMap(\.renameTo).map { Data($0.utf8) })
        for change in draft.changes ?? [] {
            if change.drop {
                if !names.contains(Data(change.name.utf8)), baseline.columns.contains(where: { $0.name.utf8.elementsEqual(change.name.utf8) }) {
                    return false
                }
                continue
            }
            let name = change.renameTo ?? change.name
            guard let column = baseline.columns.first(where: { $0.name.utf8.elementsEqual(name.utf8) }) else { return false }
            if let type = change.type, DuckDBAppendColumnType.nativeType(type) != column.nativeType { return false }
            if let nullable = change.nullable, nullable != column.nullable { return false }
            if let value = change.default, DuckDBColumnDefinition.storedColumn(column)?.default != value { return false }
        }
        guard baseline.columns.count >= draft.columns.count else { return false }
        return zip(baseline.columns.suffix(draft.columns.count), draft.columns).allSatisfy { observed, added in
            guard let expected = DuckDBColumnDefinition.observation(added) else { return false }
            return StructureTarget.intentBytes(expected) == StructureTarget.intentBytes(observed)
        }
    }
}
