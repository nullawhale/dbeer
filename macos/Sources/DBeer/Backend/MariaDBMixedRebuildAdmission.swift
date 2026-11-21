import Foundation

let structureMariaDBMixedRebuildCapability = "tableStructureMariaDBMixedRebuildV1"

private extension StructureObservedColumn {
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
    var hasMariaDBMixedRebuildIntent: Bool {
        mariaDBMixedRebuild && reconstruct == true && authoringVersion == 5 && canStageMariaDBNumericRebuild &&
            backfills == nil && !mariaDBStoredAppend && !mariaDBTimestampHistory && !mariaDBVarcharWiden
    }

    var hasMariaDBMixedRebuildShape: Bool { hasMariaDBMixedRebuildIntent && allowDestructive == true }
}

extension StructurePlan {
    func matchesMariaDBMixedRebuild(_ draft: StructureDraft, baseline: StructureBaseline) -> Bool {
        draft.hasMariaDBMixedRebuildShape && baseline.admitsMariaDBMixedRebuild && matchesMariaDBNativeForce(baseline)
    }
}

final class MariaDBMixedRebuildReceipt: Sendable {
    let invocation: StructureApply
    private let baseline: StructureBaseline

    init(invocation: StructureApply, baseline: StructureBaseline) {
        self.invocation = invocation
        self.baseline = baseline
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
              observed.advanced == nil, observed.dependencyProof == true, observed.fingerprint == baseline.fingerprint,
              observed.keys == baseline.keys, observed.indexes == baseline.indexes,
              observed.columns.count == baseline.columns.count else { return false }
        return zip(baseline.columns, observed.columns).allSatisfy { before, after in
            StructureTarget.sameIdentifier(before.name, after.name) && before.nativeType == after.nativeType &&
                before.nullable == after.nullable && before.defaultExpression == after.defaultExpression &&
                before.editableType == after.editableType
        }
    }
}
