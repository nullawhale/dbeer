import Foundation

let structureMariaDBMixedRebuildCapability = "tableStructureMariaDBMixedRebuildV1"
let structureMariaDBMixedReorderCapability = "tableStructureMariaDBMixedReorderV1"

private extension StructureObservedColumn {
    var isMariaDBMixedReorderColumn: Bool { nativeType.hasPrefix("varbinary(") && isMariaDBMixedRebuildPayload }

    var isMariaDBMixedRebuildPayload: Bool {
        guard nullable, defaultExpression == nil || defaultExpression == "NULL", charset == nil,
              collation == nil, unsigned == nil else { return false }
        if nativeType == "text" { return true }
        let bounded = #"\A(?:varchar|varbinary)\([1-9][0-9]{0,2}\)\z"#
        guard nativeType.range(of: bounded, options: .regularExpression) != nil,
              let start = nativeType.firstIndex(of: "("),
              let width = Int(nativeType[nativeType.index(after: start)..<nativeType.index(before: nativeType.endIndex)]) else { return false }
        return width <= 255
    }
}

extension StructureBaseline {
    var admitsMariaDBMixedReorder: Bool { admitsMariaDBMixedRebuild && columns.contains(where: \.isMariaDBMixedReorderColumn) }

    var admitsMariaDBMixedRebuild: Bool {
        let dictionaryName = #"\A[A-Za-z0-9_]{1,64}\z"#
        guard mariaDBMixedRebuildAvailable == true, mariaDBNumericRebuildAvailable == nil,
              engine == "mariadb", !target.create, target.reconcile != true, advanced == nil, dependencyProof == true,
              [target.schema, target.table].allSatisfy({ $0.range(of: dictionaryName, options: .regularExpression) != nil }),
              let keys, keys.allSatisfy({ $0.kind == "primary" || $0.kind == "unique" }) else { return false }
        let primary = keys.filter { $0.kind == "primary" }
        guard primary.count == 1, primary[0].columns.count == 1, let name = primary[0].columns.first,
              columns.contains(where: { StructureTarget.sameIdentifier($0.name, name) && $0.isMariaDBReorderNumeric }) else { return false }
        let payload = columns.filter { !$0.isMariaDBReorderNumeric }
        let indexed = keys.flatMap(\.columns) + (indexes ?? []).flatMap(\.columns)
        return !payload.isEmpty && payload.allSatisfy { column in
            column.isMariaDBMixedRebuildPayload && !indexed.contains(where: { StructureTarget.sameIdentifier($0, column.name) })
        }
    }
}

extension StructureDraft {
    var isMariaDBMixedReorder: Bool { mariaDBMixedRebuild && reconstruct != true && columnOrder != nil }

    var hasMariaDBMixedRebuildIntent: Bool {
        guard mariaDBMixedRebuild, authoringVersion == 5, backfills == nil,
              !mariaDBStoredAppend, !mariaDBTimestampHistory, !mariaDBVarcharWiden else { return false }
        if reconstruct == true { return canStageMariaDBNumericRebuild }
        return (columnOrder?.count ?? 0) >= 2 && !dropTable && renameTable == nil && mariaDBCreateEngine == nil &&
            columns.isEmpty && (changes ?? []).isEmpty && (keys ?? []).isEmpty && (indexes ?? []).isEmpty
    }

    var hasMariaDBMixedRebuildShape: Bool { hasMariaDBMixedRebuildIntent && allowDestructive == true }

    func mariaDBMixedReorderMoves(in baseline: StructureBaseline) -> [(column: StructureObservedColumn, anchor: String?)] {
        guard isMariaDBMixedReorder, hasMariaDBMixedRebuildShape, baseline.admitsMariaDBMixedReorder else { return [] }
        return mariaDBSingleColumnMoves(in: baseline).filter { $0.column.isMariaDBMixedReorderColumn }
    }
}

extension StructurePlan {
    func matchesMariaDBMixedRebuild(_ draft: StructureDraft, baseline: StructureBaseline) -> Bool {
        guard draft.hasMariaDBMixedRebuildShape, baseline.admitsMariaDBMixedRebuild else { return false }
        if !draft.isMariaDBMixedReorder { return matchesMariaDBNativeForce(baseline) }
        guard baselineId.utf8.elementsEqual(baseline.id.utf8), target == baseline.target, destructive == true,
              !droppedTarget, resultTarget == nil, validationChecks.isEmpty, sql.count == 1,
              consequences.count == 1, let consequence = consequences.first, consequence.kind == "locking",
              consequence.object.utf8.elementsEqual((target.schema + "." + target.table).utf8) else { return false }
        func quote(_ name: String) -> String { "`" + name.replacingOccurrences(of: "`", with: "``", options: .literal) + "`" }
        let qualified = quote(target.schema) + "." + quote(target.table)
        return draft.mariaDBMixedReorderMoves(in: baseline).contains { column, anchor in
            let definition = quote(column.name) + " " + column.nativeType + " DEFAULT NULL"
            let prefix = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(qualified) MODIFY COLUMN \(definition)"
            let suffix = (anchor.map { " AFTER " + quote($0) } ?? " FIRST") + ", FORCE, ALGORITHM=INPLACE, LOCK=NONE;"
            return mariaDBReorderSQL(sql[0].utf8, prefix: prefix, suffix: suffix)
        }
    }
}

final class MariaDBMixedRebuildReceipt: Sendable {
    let invocation: StructureApply
    private let baseline: StructureBaseline
    private let columnOrder: [String]?

    init(invocation: StructureApply, baseline: StructureBaseline, columnOrder: [String]? = nil) {
        self.invocation = invocation
        self.baseline = baseline
        self.columnOrder = columnOrder
    }

    func matches(_ outcome: StructureOutcome) -> Bool {
        guard outcome.planId.utf8.elementsEqual(invocation.planId.utf8),
              outcome.executionId.utf8.elementsEqual(invocation.executionId.utf8),
              outcome.steps.count == 1, !outcome.droppedTarget else { return false }
        guard let observed = outcome.observed else {
            return outcome.refreshError != nil || outcome.state == "cancelled" && outcome.steps[0].state == "notStarted"
        }
        guard outcome.state == "applied", outcome.steps[0].state == "applied", outcome.steps[0].message == nil,
              outcome.refreshError == nil, observed.target == baseline.target, observed.engine == "mariadb",
              observed.advanced == nil, observed.dependencyProof == true,
              observed.keys == baseline.keys, observed.indexes == baseline.indexes,
              observed.columns.count == baseline.columns.count else { return false }
        let expected: [StructureObservedColumn]
        if let columnOrder {
            guard observed.fingerprint != baseline.fingerprint else { return false }
            let byName = Dictionary(uniqueKeysWithValues: baseline.columns.map { (Data($0.name.utf8), $0) })
            expected = columnOrder.compactMap { byName[Data($0.utf8)] }
            guard expected.count == observed.columns.count else { return false }
        } else {
            guard observed.fingerprint == baseline.fingerprint else { return false }
            expected = baseline.columns
        }
        return zip(expected, observed.columns).allSatisfy { before, after in
            StructureTarget.sameIdentifier(before.name, after.name) && before.nativeType == after.nativeType &&
                before.nullable == after.nullable && before.defaultExpression == after.defaultExpression &&
                before.editableType == after.editableType
        }
    }
}
