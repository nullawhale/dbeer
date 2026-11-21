import Foundation

let structureMariaDBNativeStorageAppendCapability = "tableStructureMariaDBNativeStorageAppendV1"

extension StructureDraft {
    var isMariaDBNativeStorageAppend: Bool {
        guard authoringVersion == 4, !dropTable, renameTable == nil, mariaDBCreateEngine == nil, !requiresReconstructionAuthoring,
              (changes ?? []).isEmpty, (keys ?? []).isEmpty, (indexes ?? []).isEmpty, columns.count == 1, let column = columns.first else { return false }
        return column.type == StructureDataType(kind: "integer") && column.nullable && column.default == StructureDefault(kind: "null") &&
            column.generated == nil && column.identity == nil
    }

    func mariaDBNativeStorageAppendColumn(in baseline: StructureBaseline) -> StructureColumn? {
        guard isMariaDBNativeStorageAppend, baseline.mariaDBNativeStorageAppendEngine != nil, baseline.columns.count < 128,
              let column = columns.first, StructureTarget.identifier(column.name),
              !baseline.columns.contains(where: { $0.name.caseInsensitiveCompare(column.name) == .orderedSame }) else { return nil }
        return column
    }
}

extension StructureBaseline {
    var mariaDBNativeStorageAppendEngine: String? {
        guard let relation = advanced?.relations?.first, !relation.partitionMember, relation.parents.isEmpty,
              let engine = relation.storageEngine, ["Aria", "MyISAM"].contains(engine),
              observesMariaDBExplicitCreate(engine: engine, target: target), dependencyProof == true,
              (keys ?? []).isEmpty, (indexes ?? []).isEmpty, !columns.isEmpty, columns.allSatisfy({ column in
                  ["int(11)", "bigint(20)"].contains(column.nativeType) &&
                      (column.defaultExpression == nil || (column.nullable && column.defaultExpression == "NULL")) &&
                      column.unsigned == nil && column.charset == nil && column.collation == nil
              }) else { return nil }
        return engine
    }
}

extension StructurePlan {
    func matchesMariaDBNativeStorageAppend(_ draft: StructureDraft, baseline: StructureBaseline) -> Bool {
        guard draft.allowDestructive == true, let column = draft.mariaDBNativeStorageAppendColumn(in: baseline),
              baselineId.utf8.elementsEqual(baseline.id.utf8), target == baseline.target, destructive == true, !droppedTarget, resultTarget == nil,
              validationChecks.isEmpty, consequences.count == 1, let consequence = consequences.first, consequence.kind == "storageRebuild",
              consequence.object.utf8.elementsEqual(target.table.utf8), sql.count == 1 else { return false }
        let quote = { (identifier: String) in "`" + identifier.replacingOccurrences(of: "`", with: "``", options: .literal) + "`" }
        let expected = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(quote(target.schema)).\(quote(target.table)) ADD COLUMN \(quote(column.name)) INT NULL DEFAULT NULL, ALGORITHM=COPY, LOCK=EXCLUSIVE;"
        return sql[0].utf8.elementsEqual(expected.utf8)
    }
}

struct MariaDBNativeStorageAppendReceipt {
    let invocation: StructureApply
    let target: StructureTarget
    let engine: String
    let columns: [StructureObservedColumn]
    let addedColumn: String

    func matches(_ outcome: StructureOutcome) -> Bool {
        guard outcome.planId.utf8.elementsEqual(invocation.planId.utf8), outcome.executionId.utf8.elementsEqual(invocation.executionId.utf8),
              outcome.steps.count == 1, !outcome.droppedTarget else { return false }
        guard let observed = outcome.observed else { return true }
        guard outcome.state == "applied", observed.target == target, observed.mariaDBNativeStorageAppendEngine == engine,
              observed.columns.count == columns.count + 1, let last = observed.columns.last,
              last.name.utf8.elementsEqual(addedColumn.utf8), last.nativeType == "int(11)", last.nullable else { return false }
        return zip(observed.columns, columns).allSatisfy { $0 == $1 && $0.name.utf8.elementsEqual($1.name.utf8) }
    }
}
