import Foundation

let structureMariaDBHashResizeCapability = "tableStructureMariaDBHashResizeV1"
let structureMariaDBHashResizeOperation = "mariaDBHashResize"
let structureMariaDBHashCreateCapability = "tableStructureMariaDBHashCreateV1"
let structureMariaDBHashCreateOperation = "mariaDBHashCreate"
let mariaDBDefaultPartitionCounts = 2...8

extension StructurePhysicalObject {
    var admitsMariaDBHashCreateSource: Bool {
        guard let key = mariaDBHashCreateColumn, isOrdinaryMariaDBFiniteRangeObject else { return false }
        return hasMariaDBFiniteRangeKey(key)
    }

    func admitsMariaDBHashCreateDraft(_ draft: StructurePhysicalDraft) -> Bool {
        admitsMariaDBHashCreateSource && draft.valid(for: .mariadb) && draft.target == target &&
            draft.intent.kind == structureMariaDBHashCreateOperation
    }

    func matchesMariaDBPartitionCreateInspection(_ source: StructurePhysicalObject, kind: String) -> Bool {
        var expected = source
        if kind != structureMariaDBFiniteRangeCreateOperation && kind != structureMariaDBListCreateOperation {
            expected.mariaDBFiniteRangeColumn = nil
        }
        if kind != structureMariaDBHashCreateOperation { expected.mariaDBHashCreateColumn = nil }
        if kind != structureMariaDBKeyCreateOperation { expected.mariaDBKeyCreateColumn = nil }
        return self == expected
    }

    var admitsMariaDBHashResizeSource: Bool {
        guard kind == "table", storageEngine == "InnoDB", !target.create, target.reconcile != true,
              mariaDBRangeTailName(target.schema), mariaDBRangeTailName(target.table),
              StructureBaseline.digest(identity), definition?.isEmpty == false, mariaDBFiniteRangeColumn == nil, mariaDBHashCreateColumn == nil,
              partitionMethod == "hash", partitionKeyCount == 1, let keys = partitionColumns, keys.count == 1,
              hasMariaDBFiniteRangeKey(keys[0]), mariaDBDefaultPartitionCounts.contains(partitions.count) else { return false }
        return partitions.enumerated().allSatisfy { index, partition in
            partition.name == "p\(index)" && partition.description == String(index + 1) &&
                partition.method == "hash" && partition.target == nil && partition.detachPending == nil
        }
    }

    func admitsMariaDBHashResizeDraft(_ draft: StructurePhysicalDraft) -> Bool {
        admitsMariaDBHashResizeSource && draft.valid(for: .mariadb) && draft.target == target &&
            draft.intent.kind == structureMariaDBHashResizeOperation && draft.intent.count != partitions.count
    }

    func matchesMariaDBHashResult(_ current: StructurePhysicalObject, count: Int) -> Bool {
        let expectedKeys = mariaDBHashCreateColumn.map { [$0] } ?? partitionColumns
        return current.admitsMariaDBHashResizeSource && current.target == target &&
            current.partitions.count == count && count != partitions.count &&
            current.identity != identity && current.fingerprint != fingerprint &&
            current.definition.map { Data($0.utf8) } != definition.map { Data($0.utf8) } &&
            current.partitionColumns == expectedKeys && current.preservesMariaDBFiniteRangeColumnsAndIndexes(self)
    }
}

extension StructurePhysicalPlan {
    var matchesMariaDBHashCreate: Bool {
        guard engine == "mariadb", transactionMode == "implicitCommit", destructive, objects.count == 1,
              let source = objects.first, source.mariaDBFiniteRangeColumn == nil, source.admitsMariaDBHashCreateDraft(draft),
              let key = source.mariaDBHashCreateColumn, let count = draft.intent.count,
              locking == "Apply holds the original owner's exclusive WRITE lock through COPY and verification. Lock waits are bounded to five seconds.",
              sql.count == 1, consequences.count == 1, let effect = consequences.first, effect.kind == "partitionLayout",
              StructureTarget.sameIdentifier(effect.object, draft.target.table) else { return false }
        let qualified = quoteMariaDBStructureIdentifier(draft.target.schema) + "." + quoteMariaDBStructureIdentifier(draft.target.table)
        let expectedSQL = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(qualified) ALGORITHM=COPY, LOCK=EXCLUSIVE PARTITION BY HASH (\(quoteMariaDBStructureIdentifier(key))) PARTITIONS \(count);"
        let expectedEffect = "Copy the ordinary InnoDB table into exactly \(count) default HASH partitions on \(key)."
        return sql[0].utf8.elementsEqual(expectedSQL.utf8) && effect.message.utf8.elementsEqual(expectedEffect.utf8)
    }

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

    func admitsMariaDBHashOutcome(_ outcome: StructurePhysicalOutcome) -> Bool {
        guard let source = objects.first, let count = draft.intent.count, outcome.valid,
              outcome.planId.utf8.elementsEqual(id.utf8), outcome.steps.count == 1,
              outcome.consequences == consequences, outcome.reconciled == (outcome.observed?.count == 1) else { return false }
        let verifiedApply = outcome.state == "applied" && outcome.steps[0].message == nil
        guard let observed = outcome.observed else {
            return outcome.state != "applied" || (!verifiedApply && outcome.steps[0].message?.isEmpty == false && outcome.refreshError?.isEmpty == false)
        }
        guard observed.count == 1, let current = observed.first,
              current.mariaDBHashCreateColumn == nil, current.mariaDBFiniteRangeColumn == nil else { return false }
        if source.matchesMariaDBHashResult(current, count: count) { return true }
        return !verifiedApply && current.matchesMariaDBFiniteRangeRemoveSource(source)
    }
}
