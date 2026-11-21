import Foundation

let structureMariaDBVarcharNarrowingCapability = "tableStructureMariaDBVarcharNarrowingV1"
let mariaDBVarcharNarrowingCheckID = "mariadb-varchar-length"

extension StructureObservedColumn {
    var mariaDBVarcharNarrowingLengths: ClosedRange<Int>? {
        guard mariaDBVarcharNarrowingAvailable == true, nullable, defaultExpression == nil || defaultExpression == "NULL",
              unsigned == nil, charset == nil, collation == nil,
              let type = editableType, let length = type.length, (2...63).contains(length),
              type == .init(kind: "varchar", length: length), nativeType == "varchar(\(length))" else { return nil }
        return 1...(length - 1)
    }
}

extension StructureBaseline {
    var hasMariaDBVarcharNarrowingEvidence: Bool { columns.contains { $0.mariaDBVarcharNarrowingAvailable != nil } }

    var mariaDBVarcharNarrowingColumns: [StructureObservedColumn] {
        guard engine == "mariadb", !target.create, target.reconcile != true, advanced == nil, dependencyProof == true else { return [] }
        let candidates = columns.filter { $0.mariaDBVarcharNarrowingAvailable != nil }
        let indexed = (keys ?? []).flatMap(\.columns) + (indexes ?? []).flatMap(\.columns)
        guard candidates.allSatisfy({ column in
            column.mariaDBVarcharNarrowingLengths != nil &&
                !indexed.contains(where: { StructureTarget.sameIdentifier($0, column.name) }) &&
                columns.filter({ StructureTarget.sameIdentifier($0.name, column.name) }).count == 1
        }) else { return [] }
        return candidates
    }
}

extension StructureDraft {
    var mariaDBVarcharNarrowingChange: StructureColumnChange? {
        guard mariaDBVarcharNarrowing, authoringVersion == 4, mariaDBCreateEngine == nil,
              !mariaDBStoredAppend, !mariaDBTimestampHistory, !mariaDBVarcharWiden, !mariaDBDecimalNarrowing, !mariaDBMixedRebuild,
              let change = mariaDBStandaloneColumnChange, let length = change.type?.length,
              change == .init(name: change.name, type: .init(kind: "varchar", length: length)),
              (1...62).contains(length) else { return nil }
        return change
    }

    func mariaDBVarcharNarrowingColumn(in baseline: StructureBaseline) -> StructureObservedColumn? {
        guard let change = mariaDBVarcharNarrowingChange, let length = change.type?.length else { return nil }
        return baseline.mariaDBVarcharNarrowingColumns.first {
            StructureTarget.sameIdentifier($0.name, change.name) && $0.mariaDBVarcharNarrowingLengths?.contains(length) == true
        }
    }
}

extension StructurePlan {
    func matchesMariaDBVarcharNarrowing(_ draft: StructureDraft, baseline: StructureBaseline) -> Bool {
        guard draft.allowDestructive == true, let column = draft.mariaDBVarcharNarrowingColumn(in: baseline),
              let length = draft.mariaDBVarcharNarrowingChange?.type?.length,
              target == baseline.target, baselineId.utf8.elementsEqual(baseline.id.utf8), destructive == true,
              !droppedTarget, resultTarget == nil, sql.count == 1, consequences.count == 1, let consequence = consequences.first,
              consequence.kind == "typeConversion", consequence.object.utf8.elementsEqual((target.table + "." + column.name).utf8),
              consequence.message == "Future writes have a shorter character limit. Apply rejects all existing values above that limit, including trailing spaces, and verifies every retained byte.",
              validationChecks.count == 1, let check = validationChecks.first, check.id == mariaDBVarcharNarrowingCheckID,
              let checkSQL = check.sql, check.unavailableReason == nil else { return false }
        let qualified = quoteMariaDBStructureIdentifier(target.schema) + "." + quoteMariaDBStructureIdentifier(target.table)
        let name = quoteMariaDBStructureIdentifier(column.name)
        let definition = "\(name) varchar(\(length)) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT NULL"
        let native = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(qualified) MODIFY COLUMN \(definition), ALGORITHM=COPY, LOCK=EXCLUSIVE;"
        let validation = "SET STATEMENT lock_wait_timeout=5, max_statement_time=30 FOR\nSELECT CAST(COUNT(*) AS CHAR) FROM \(qualified) WHERE CHAR_LENGTH(\(name)) > \(length);"
        return sql[0].utf8.elementsEqual(native.utf8) && checkSQL.utf8.elementsEqual(validation.utf8)
    }
}
