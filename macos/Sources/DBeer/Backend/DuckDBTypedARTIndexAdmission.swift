import Foundation

extension DuckDBARTIndexAdmission {
    static let typedCreate = "Choose ordered columns for one ART index. The table, its other indexes and up to 1,000 rows within 8 MiB are verified."
    static let typedDrop = "Select one ART index to remove. The table, its other indexes and up to 1,000 rows within 8 MiB are verified."
    static let typedUniqueRisk = "UNIQUE rejects repeated combinations of non-NULL index values. Rows with a NULL index value can repeat."
    static let typedUniqueDropRisk = "Removing this UNIQUE index allows duplicate combinations of its indexed values."

    private static func foldedARTName(_ name: String) -> Data {
        Data(name.utf8.map { (65...90).contains($0) ? $0 + 32 : $0 })
    }

    static func validTypedInventory(_ baseline: StructureBaseline, removing: Bool) -> Bool {
        let columns = baseline.columns
        guard baseline.limitations == [removing ? typedDrop : typedCreate], (3...16).contains(columns.count),
              let indexes = baseline.indexes, indexes.count <= 16,
              let keys = baseline.keys, keys.count == 1, let primary = keys.first,
              StructureTarget.columns(primary.columns),
              primary == StructureKey(kind: "primary", name: "PRIMARY", columns: primary.columns, supported: false),
              Set(columns.map { foldedARTName($0.name) }).count == columns.count,
              Set(indexes.map { foldedARTName($0.name) }).count == indexes.count else { return false }
        let required = Set(columns.filter { !$0.nullable }.map { Data($0.name.utf8) })
        guard primary.columns.allSatisfy({ required.contains(Data($0.utf8)) }),
              columns.allSatisfy({ column in
                  StructureTarget.identifier(column.name) && DuckDBAppendColumnType.admitsNativeType(column.nativeType) &&
                      column == StructureObservedColumn(name: column.name, nativeType: column.nativeType,
                                                        nullable: column.nullable, canModify: false)
              }) else { return false }
        for (i, index) in indexes.enumerated() {
            guard validARTIndex(index, columns: columns),
                  i == 0 || indexes[i - 1].name.utf8.lexicographicallyPrecedes(index.name.utf8) else { return false }
        }
        return true
    }

    static func typedDraft(name: String, columns: [String], unique: Bool? = nil,
                           functions: [Data: DuckDBARTFunction] = [:]) -> StructureDraft {
        let definition = artDefinition(columns, functions: functions)
        let edit = StructureIndexEdit(action: "add", name: name, columns: definition == nil ? columns : nil,
                                      unique: unique, definition: definition)
        return .init(columns: [], indexes: [edit], authoringVersion: definition == nil ? nil : 3)
    }

    static func validTypedDraft(_ draft: StructureDraft, for baseline: StructureBaseline, removing: Bool = false) -> Bool {
        typedResult(draft, baseline, removing: removing) != nil
    }

    private static func typedResult(_ draft: StructureDraft, _ baseline: StructureBaseline, removing: Bool) -> [StructureIndex]? {
        guard baseline.columns.count > 2, validBaselineShape(baseline, removing: removing),
              draft.valid, let edit = draft.indexes?.first, var result = baseline.indexes else { return nil }
        if removing {
            guard draft == dropDraft(name: edit.name),
                  let position = result.firstIndex(where: { $0.name.utf8.elementsEqual(edit.name.utf8) }) else { return nil }
            result.remove(at: position)
        } else {
            guard result.count < 16, let added = addedARTIndex(draft), validARTIndex(added, columns: baseline.columns),
                  !result.contains(where: { foldedARTName($0.name) == foldedARTName(edit.name) }) else { return nil }
            result.append(added)
            result.sort { $0.name.utf8.lexicographicallyPrecedes($1.name.utf8) }
        }
        return result
    }

    static func matchesTypedPlan(_ plan: StructurePlan, _ draft: StructureDraft, _ baseline: StructureBaseline, removing: Bool) -> Bool {
        guard validTypedDraft(draft, for: baseline, removing: removing), let edit = draft.indexes?.first, let catalog = baseline.duckDBCatalog,
              plan.baselineId.utf8.elementsEqual(baseline.id.utf8), plan.target == baseline.target, plan.destructive == (removing || draft.requiresIndexAuthoring),
              plan.sql.count == 1, plan.resultTarget == nil, !plan.droppedTarget,
              plan.consequences.isEmpty, plan.validationChecks.isEmpty else { return false }
        func quote(_ name: String) -> String { "\"" + name.replacingOccurrences(of: "\"", with: "\"\"", options: .literal) + "\"" }
        var risks = [removing ? typedDrop : typedCreate]
        let statement: String
        if removing {
            let selected = baseline.indexes?.first { $0.name.utf8.elementsEqual(edit.name.utf8) }
            if selected?.definition != nil { risks.append(expressionDropRisk) }
            if selected?.unique == true { risks.append(typedUniqueDropRisk) }
            statement = "DROP INDEX " + [catalog, plan.target.schema, edit.name].map(quote).joined(separator: ".") + ";"
        } else {
            guard let added = addedARTIndex(draft) else { return false }
            if added.definition != nil { risks.append(expressionRisk) }
            if edit.unique == true { risks.append(typedUniqueRisk) }
            let prefix = edit.unique == true ? "CREATE UNIQUE INDEX" : "CREATE INDEX"
            let table = [catalog, plan.target.schema, plan.target.table].map(quote).joined(separator: ".")
            let columns = added.renderARTExpressions().joined(separator: ", ")
            statement = "\(prefix) \(quote(edit.name)) ON \(table) USING ART (\(columns));"
        }
        return plan.risks == risks && plan.sql[0].utf8.elementsEqual(statement.utf8)
    }

    static func observesTyped(_ observed: StructureBaseline, _ target: StructureTarget, _ draft: StructureDraft,
                              _ original: StructureBaseline?, removing: Bool) -> Bool {
        guard observed.valid, validBaselineShape(observed, removing: removing), observed.target == target,
              draft.valid, let edit = draft.indexes?.first, let indexes = observed.indexes else { return false }
        guard let original else {
            // Workspace refresh has already validated the receipt against the retained baseline.
            if removing {
                return draft == dropDraft(name: edit.name) && !indexes.contains { foldedARTName($0.name) == foldedARTName(edit.name) }
            }
            guard let expected = addedARTIndex(draft), validARTIndex(expected, columns: observed.columns) else { return false }
            return indexes.contains { StructureTarget.intentBytes($0) == StructureTarget.intentBytes(expected) }
        }
        guard let expected = typedResult(draft, original, removing: removing), original.target == observed.target,
              original.fingerprint != observed.fingerprint, original.duckDBARTIndexTableIdentity == observed.duckDBARTIndexTableIdentity,
              original.duckDBCatalog?.utf8.elementsEqual(observed.duckDBCatalog?.utf8 ?? "".utf8) == true else { return false }
        return StructureTarget.intentBytes(original.columns) == StructureTarget.intentBytes(observed.columns) &&
            StructureTarget.intentBytes(original.keys) == StructureTarget.intentBytes(observed.keys) &&
            StructureTarget.intentBytes(expected) == StructureTarget.intentBytes(indexes)
    }
}
