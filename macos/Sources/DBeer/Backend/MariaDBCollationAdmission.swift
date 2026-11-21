import Foundation

let structureMariaDBCollationCapability = "tableStructureMariaDBCollationV1"

enum MariaDBStructureCollation: String, CaseIterable {
    case binary = "utf8mb4_bin"
    case unicode = "utf8mb4_unicode_ci"
}

extension StructureObservedColumn {
    var mariaDBCollationNativeType: String? {
        let pattern = #"\Avarchar\([1-9][0-9]{0,4}\)\z"#
        guard nullable, defaultExpression == nil || defaultExpression == "NULL",
              nativeType.range(of: pattern, options: .regularExpression) != nil,
              let width = Int(nativeType.dropFirst("varchar(".count).dropLast()), width <= 16_383 else { return nil }
        return nativeType
    }
}

extension StructureBaseline {
    var hasMariaDBCollationEvidence: Bool { columns.contains { $0.mariaDBCollation != nil } }

    var mariaDBCollationColumns: [StructureObservedColumn] {
        guard engine == "mariadb", !target.create, advanced == nil, dependencyProof == true else { return [] }
        let candidates = columns.filter { $0.mariaDBCollation != nil }
        guard candidates.allSatisfy({ column in
            guard let source = column.mariaDBCollation, MariaDBStructureCollation(rawValue: source) != nil,
                  column.mariaDBCollationNativeType != nil,
                  columns.filter({ StructureTarget.sameIdentifier($0.name, column.name) }).count == 1 else { return false }
            let indexedColumns = (keys ?? []).flatMap(\.columns) + (indexes ?? []).flatMap(\.columns)
            return !indexedColumns.contains { StructureTarget.sameIdentifier($0, column.name) }
        }) else { return [] }
        return candidates
    }
}

extension StructureDraft {
    var mariaDBCollationChange: StructureColumnChange? {
        guard authoringVersion == 4, mariaDBCreateEngine == nil, let change = mariaDBStandaloneColumnChange,
              let collation = change.collation, collation.schema.isEmpty, MariaDBStructureCollation(rawValue: collation.name) != nil,
              change == .init(name: change.name, collation: collation) else { return nil }
        return change
    }

    func mariaDBCollationColumn(in baseline: StructureBaseline) -> StructureObservedColumn? {
        guard let change = mariaDBCollationChange,
              let column = baseline.mariaDBCollationColumns.first(where: { StructureTarget.sameIdentifier($0.name, change.name) }),
              column.mariaDBCollation != change.collation?.name else { return nil }
        return column
    }
}

extension StructurePlan {
    func matchesMariaDBCollation(_ draft: StructureDraft, baseline: StructureBaseline) -> Bool {
        guard draft.allowDestructive == true, let column = draft.mariaDBCollationColumn(in: baseline),
              let type = column.mariaDBCollationNativeType, let collation = draft.mariaDBCollationChange?.collation?.name,
              target == baseline.target, baselineId.utf8.elementsEqual(baseline.id.utf8),
              destructive == true, !droppedTarget, resultTarget == nil, validationChecks.isEmpty,
              sql.count == 1, consequences.count == 1, let consequence = consequences.first,
              consequence.kind == "typeConversion",
              consequence.object.utf8.elementsEqual((target.table + "." + column.name).utf8),
              consequence.message == "String comparisons and sort order use the new collation. The column retains its character set and stored bytes." else { return false }
        let quote = { (identifier: String) in "`" + identifier.replacingOccurrences(of: "`", with: "``", options: .literal) + "`" }
        let qualified = quote(target.schema) + "." + quote(target.table)
        let expected = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(qualified) MODIFY COLUMN \(quote(column.name)) \(type) CHARACTER SET utf8mb4 COLLATE \(collation) DEFAULT NULL, ALGORITHM=INSTANT, LOCK=NONE;"
        return sql[0].utf8.elementsEqual(expected.utf8)
    }
}
