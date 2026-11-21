import Foundation

let structureMariaDBDropTableCapability = "tableStructureMariaDBDropTableV1"

extension StructureDraft {
    var isMariaDBDropTable: Bool {
        dropTable && authoringVersion == 4 && renameTable == nil && mariaDBCreateEngine == nil &&
            !requiresReconstructionAuthoring && columns.isEmpty && (changes ?? []).isEmpty &&
            (indexes ?? []).isEmpty && (keys ?? []).isEmpty
    }
}

extension StructureBaseline {
    var admitsMariaDBDropTable: Bool {
        engine == "mariadb" && !target.create && advanced == nil && dependencyProof == true &&
            [target.schema, target.table].allSatisfy { name in
                !name.isEmpty && name.utf8.allSatisfy { (65...90).contains($0) || (97...122).contains($0) || (48...57).contains($0) || $0 == 95 }
            }
    }
}

extension StructurePlan {
    func matchesMariaDBDropTable(_ draft: StructureDraft, baseline: StructureBaseline) -> Bool {
        guard draft.isMariaDBDropTable, draft.allowDestructive == true, baseline.admitsMariaDBDropTable,
              baselineId.utf8.elementsEqual(baseline.id.utf8), target == baseline.target,
              destructive == true, droppedTarget, resultTarget == nil, validationChecks.isEmpty,
              consequences.count == 1, let consequence = consequences.first, consequence.kind == "dataLoss",
              consequence.object.utf8.elementsEqual(target.table.utf8), sql.count == 1 else { return false }
        let expected = "SET STATEMENT lock_wait_timeout=5 FOR\nDROP TABLE `\(target.schema)`.`\(target.table)`;"
        return sql[0].utf8.elementsEqual(expected.utf8)
    }
}

extension StructureOutcome {
    func matchesMariaDBDropTable(_ invocation: StructureApply) -> Bool {
        planId.utf8.elementsEqual(invocation.planId.utf8) && executionId.utf8.elementsEqual(invocation.executionId.utf8) &&
            steps.count == 1 && observed == nil && droppedTarget == (state == "applied")
    }
}
