import Foundation

let structureMariaDBStoredAppendCapability = "tableStructureMariaDBStoredAppendV1"

extension StructureDraft {
    var hasMariaDBStoredAppendShape: Bool {
        guard authoringVersion == 2, columns.count == 1, let column = columns.first,
              (changes ?? []).isEmpty, (keys ?? []).isEmpty, (indexes ?? []).isEmpty,
              renameTable == nil, !dropTable, !hasReconstructionIntent, mariaDBCreateEngine == nil, !mariaDBTimestampHistory else { return false }
        return column.nullable && ["integer", "bigint"].contains(column.type.kind) && column.default.kind == "none" &&
            column.identity == nil && column.generated?.storage == "stored"
    }

    func mariaDBStoredAppendColumn(in baseline: StructureBaseline) -> StructureColumn? {
        guard hasMariaDBStoredAppendShape, baseline.engine == "mariadb", !baseline.target.create, baseline.advanced == nil,
              baseline.dependencyProof == true, baseline.columns.count < 128, let column = columns.first,
              !baseline.columns.contains(where: { $0.name.caseInsensitiveCompare(column.name) == .orderedSame }),
              let expression = column.generated?.expression,
              baseline.permitsMariaDBVirtualExpression(expression, target: column.name) else { return nil }
        return column
    }
}

extension StructurePlan {
    func matchesMariaDBStoredAppend(_ draft: StructureDraft, baseline: StructureBaseline) -> Bool {
        guard draft.mariaDBStoredAppend, let column = draft.mariaDBStoredAppendColumn(in: baseline),
              let expression = column.generated?.expression, target == baseline.target, baselineId.utf8.elementsEqual(baseline.id.utf8),
              destructive == true, !droppedTarget, resultTarget == nil, validationChecks.isEmpty,
              sql.count == 1, consequences.count == 1, let effect = consequences.first, effect.kind == "valueGeneration",
              effect.object.utf8.elementsEqual(column.name.utf8) else { return false }
        let quote = { (identifier: String) in "`" + identifier.replacingOccurrences(of: "`", with: "``", options: .literal) + "`" }
        let qualified = quote(target.schema) + "." + quote(target.table)
        let type = column.type.kind == "integer" ? "INT" : "BIGINT"
        let exact = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(qualified) ADD COLUMN \(quote(column.name)) \(type) GENERATED ALWAYS AS (\(expression)) STORED, ALGORITHM=COPY, LOCK=EXCLUSIVE;"
        return sql[0].utf8.elementsEqual(exact.utf8)
    }
}
