import Foundation

let structureMariaDBNumericRebuildCapability = "tableStructureMariaDBNumericRebuildV1"

extension StructureBaseline {
    var admitsMariaDBNumericRebuild: Bool {
        mariaDBNumericRebuildAvailable == true && admitsMariaDBNumericReorder
    }
}

extension StructureDraft {
    var canStageMariaDBNumericRebuild: Bool {
        !dropTable && renameTable == nil && mariaDBCreateEngine == nil && columnOrder == nil && columns.isEmpty &&
            (backfills ?? []).isEmpty && (changes ?? []).isEmpty && (keys ?? []).isEmpty && (indexes ?? []).isEmpty
    }

    var hasMariaDBNumericRebuildShape: Bool {
        !mariaDBMixedRebuild && authoringVersion == 5 && reconstruct == true && allowDestructive == true && canStageMariaDBNumericRebuild
    }
}

extension StructurePlan {
    func matchesMariaDBNumericRebuild(_ draft: StructureDraft, baseline: StructureBaseline) -> Bool {
        draft.hasMariaDBNumericRebuildShape && baseline.admitsMariaDBNumericRebuild && matchesMariaDBNativeForce(baseline)
    }

    func matchesMariaDBNativeForce(_ baseline: StructureBaseline) -> Bool {
        guard baselineId.utf8.elementsEqual(baseline.id.utf8), target == baseline.target, destructive == true,
              !droppedTarget, resultTarget == nil, validationChecks.isEmpty, sql.count == 1,
              consequences.count == 1, let consequence = consequences.first, consequence.kind == "locking",
              consequence.object.utf8.elementsEqual((target.schema + "." + target.table).utf8) else { return false }
        let expected = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE `\(target.schema)`.`\(target.table)` FORCE, ALGORITHM=INPLACE, LOCK=NONE;"
        return sql[0].utf8.elementsEqual(expected.utf8)
    }
}

extension StructureOutcome {
    func matchesMariaDBNumericRebuild(_ invocation: StructureApply, target: StructureTarget) -> Bool {
        guard planId.utf8.elementsEqual(invocation.planId.utf8), executionId.utf8.elementsEqual(invocation.executionId.utf8),
              steps.count == 1, !droppedTarget else { return false }
        guard let observed else { return refreshError != nil }
        return state == "applied" && steps[0].state == "applied" && steps[0].message == nil && refreshError == nil &&
            observed.target == target && observed.admitsMariaDBNumericReorder
    }
}
