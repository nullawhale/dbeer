import Foundation

let structureMariaDBVarcharWidenCapability = "tableStructureMariaDBVarcharWidenV1"
let mariaDBVarcharWidenCollations = ["utf8mb4_bin", "utf8mb4_unicode_ci"]

extension StructureObservedColumn {
    var mariaDBVarcharWidenLengths: ClosedRange<Int>? {
        guard let collation = mariaDBVarcharWidenCollation, mariaDBVarcharWidenCollations.contains(collation),
              nullable, defaultExpression == nil || defaultExpression == "NULL",
              unsigned == nil, charset == nil, self.collation == nil,
              let type = editableType, let length = type.length, type == .init(kind: "varchar", length: length),
              nativeType == "varchar(\(length))" else { return nil }
        let maximum = length <= 63 ? 63 : 16383
        guard (1..<maximum).contains(length) else { return nil }
        return (length + 1)...maximum
    }
}

extension StructureBaseline {
    var hasMariaDBVarcharWidenEvidence: Bool { columns.contains { $0.mariaDBVarcharWidenCollation != nil } }

    var mariaDBVarcharWidenColumns: [StructureObservedColumn] {
        guard engine == "mariadb", !target.create, target.reconcile != true, advanced == nil, dependencyProof == true else { return [] }
        let candidates = columns.filter { $0.mariaDBVarcharWidenCollation != nil }
        let indexed = (keys ?? []).flatMap(\.columns) + (indexes ?? []).flatMap(\.columns)
        guard candidates.allSatisfy({ column in
            column.mariaDBVarcharWidenLengths != nil &&
                !indexed.contains(where: { StructureTarget.sameIdentifier($0, column.name) }) &&
                columns.filter({ StructureTarget.sameIdentifier($0.name, column.name) }).count == 1
        }) else { return [] }
        return candidates
    }
}

extension StructureDraft {
    var mariaDBVarcharWidenChange: StructureColumnChange? {
        guard mariaDBVarcharWiden, authoringVersion == 2, allowDestructive != true,
              mariaDBCreateEngine == nil, !mariaDBStoredAppend, !mariaDBTimestampHistory,
              backfills == nil, columnOrder == nil, reconstruct == nil,
              let change = mariaDBStandaloneColumnChange,
              let length = change.type?.length,
              change == .init(name: change.name, type: .init(kind: "varchar", length: length)),
              change.type?.valid == true else { return nil }
        return change
    }

    func mariaDBVarcharWidenColumn(in baseline: StructureBaseline) -> StructureObservedColumn? {
        guard let change = mariaDBVarcharWidenChange, let length = change.type?.length else { return nil }
        return baseline.mariaDBVarcharWidenColumns.first {
            StructureTarget.sameIdentifier($0.name, change.name) && $0.mariaDBVarcharWidenLengths?.contains(length) == true
        }
    }
}

extension StructurePlan {
    func matchesMariaDBVarcharWiden(_ draft: StructureDraft, baseline: StructureBaseline) -> Bool {
        guard let column = draft.mariaDBVarcharWidenColumn(in: baseline), let collation = column.mariaDBVarcharWidenCollation,
              let length = draft.mariaDBVarcharWidenChange?.type?.length, target == baseline.target,
              baselineId.utf8.elementsEqual(baseline.id.utf8), destructive != true, resultTarget == nil, !droppedTarget,
              consequences.isEmpty, validationChecks.isEmpty, sql.count == 1 else { return false }
        let qualified = quoteMariaDBStructureIdentifier(target.schema) + "." + quoteMariaDBStructureIdentifier(target.table)
        let definition = quoteMariaDBStructureIdentifier(column.name) + " varchar(\(length)) CHARACTER SET utf8mb4 COLLATE \(collation) DEFAULT NULL"
        let exact = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(qualified) MODIFY COLUMN \(definition), ALGORITHM=INSTANT, LOCK=NONE;"
        return sql[0].utf8.elementsEqual(exact.utf8)
    }
}

final class MariaDBVarcharWidenReceipt: Sendable {
    let invocation: StructureApply
    private let baseline: StructureBaseline
    private let change: StructureColumnChange

    init(invocation: StructureApply, baseline: StructureBaseline, change: StructureColumnChange) {
        self.invocation = invocation
        self.baseline = baseline
        self.change = change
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
              observed.advanced == nil, observed.dependencyProof == true, observed.fingerprint != baseline.fingerprint,
              observed.keys == baseline.keys, observed.indexes == baseline.indexes,
              observed.columns.count == baseline.columns.count else { return false }
        return zip(baseline.columns, observed.columns).allSatisfy { before, after in
            let selected = StructureTarget.sameIdentifier(before.name, change.name)
            return StructureTarget.sameIdentifier(before.name, after.name) && before.nullable == after.nullable &&
                before.defaultExpression == after.defaultExpression &&
                (selected ? after.editableType == change.type && after.nativeType == "varchar(\(change.type?.length ?? 0))"
                          : after.editableType == before.editableType && after.nativeType == before.nativeType)
        }
    }
}
