import Foundation

let structureMariaDBHashResizeCapability = "tableStructureMariaDBHashResizeV1"
let structureMariaDBHashResizeOperation = "mariaDBHashResize"
let mariaDBHashResizeCounts = 2...8

extension StructurePhysicalObject {
    var admitsMariaDBHashResizeSource: Bool {
        guard kind == "table", storageEngine == "InnoDB", !target.create, target.reconcile != true,
              mariaDBRangeTailName(target.schema), mariaDBRangeTailName(target.table),
              StructureBaseline.digest(identity), definition?.isEmpty == false, mariaDBFiniteRangeColumn == nil,
              partitionMethod == "hash", partitionKeyCount == 1, let keys = partitionColumns, keys.count == 1,
              hasMariaDBFiniteRangeKey(keys[0]), mariaDBHashResizeCounts.contains(partitions.count) else { return false }
        return partitions.enumerated().allSatisfy { index, partition in
            partition.name == "p\(index)" && partition.description == String(index + 1) &&
                partition.method == "hash" && partition.target == nil && partition.detachPending == nil
        }
    }

    func admitsMariaDBHashResizeDraft(_ draft: StructurePhysicalDraft) -> Bool {
        admitsMariaDBHashResizeSource && draft.valid(for: .mariadb) && draft.target == target &&
            draft.intent.kind == structureMariaDBHashResizeOperation && draft.intent.count != partitions.count
    }

    func matchesMariaDBHashResizeResult(_ current: StructurePhysicalObject, count: Int) -> Bool {
        current.admitsMariaDBHashResizeSource && current.target == target &&
            current.partitions.count == count && count != partitions.count &&
            current.identity != identity && current.fingerprint != fingerprint &&
            current.definition.map { Data($0.utf8) } != definition.map { Data($0.utf8) } &&
            current.partitionColumns == partitionColumns && current.preservesMariaDBFiniteRangeColumnsAndIndexes(self)
    }
}

extension StructurePhysicalPlan {
    var matchesMariaDBHashResize: Bool {
        guard engine == "mariadb", transactionMode == "implicitCommit", destructive, objects.count == 1,
              let source = objects.first, source.admitsMariaDBHashResizeDraft(draft), let count = draft.intent.count,
              locking == "Apply holds an exclusive table WRITE lock during native resize and exact verification.",
              sql.count == 1, consequences.count == 1, let effect = consequences.first,
              effect.kind == "partitionLayout", StructureTarget.sameIdentifier(effect.object, draft.target.table) else { return false }
        let difference = count - source.partitions.count
        let clause = difference > 0 ? " ADD PARTITION PARTITIONS \(difference)" : " COALESCE PARTITION \(-difference)"
        let qualified = quoteMariaDBStructureIdentifier(draft.target.schema) + "." + quoteMariaDBStructureIdentifier(draft.target.table)
        let expectedSQL = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(qualified)\(clause);"
        let expectedEffect = "Redistribute the existing rows into exactly \(count) default HASH partitions."
        return sql[0].utf8.elementsEqual(expectedSQL.utf8) && effect.message.utf8.elementsEqual(expectedEffect.utf8)
    }

    func admitsMariaDBHashResizeOutcome(_ outcome: StructurePhysicalOutcome) -> Bool {
        guard let source = objects.first, let count = draft.intent.count, outcome.valid,
              outcome.planId.utf8.elementsEqual(id.utf8), outcome.steps.count == 1,
              outcome.consequences == consequences, outcome.reconciled == (outcome.observed?.count == 1) else { return false }
        let verifiedApply = outcome.state == "applied" && outcome.steps[0].message == nil
        guard let observed = outcome.observed else {
            return outcome.state != "applied" || (!verifiedApply && outcome.steps[0].message?.isEmpty == false && outcome.refreshError?.isEmpty == false)
        }
        guard observed.count == 1, let current = observed.first else { return false }
        if source.matchesMariaDBHashResizeResult(current, count: count) { return true }
        return !verifiedApply && current.matchesMariaDBFiniteRangeRemoveSource(source)
    }
}
