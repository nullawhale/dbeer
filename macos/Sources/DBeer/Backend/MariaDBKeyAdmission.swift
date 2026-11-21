import Foundation

let structureMariaDBKeyCreateCapability = "tableStructureMariaDBKeyCreateV1"
let structureMariaDBKeyResizeCapability = "tableStructureMariaDBKeyResizeV1"
let structureMariaDBKeyCreateOperation = "mariaDBKeyCreate"
let structureMariaDBKeyResizeOperation = "mariaDBKeyResize"
let mariaDBKeyPlacementRisk = "MariaDB determines KEY partition placement. Apply verifies the exact row multiset across all resulting partitions under the original write lock."

extension StructurePhysicalIntent {
    var usesMariaDBKeyReceipt: Bool {
        kind == structureMariaDBKeyCreateOperation || kind == structureMariaDBKeyResizeOperation
    }

    var usesMariaDBDefaultPartitionCount: Bool {
        usesMariaDBKeyReceipt || kind == structureMariaDBHashCreateOperation || kind == structureMariaDBHashResizeOperation
    }
}

extension StructurePhysicalObject {
    var admitsMariaDBKeyCreateSource: Bool {
        guard let key = mariaDBKeyCreateColumn, isOrdinaryMariaDBFiniteRangeObject else { return false }
        return hasMariaDBFiniteRangeKey(key)
    }

    var admitsMariaDBKeyResizeSource: Bool {
        guard kind == "table", storageEngine == "InnoDB", !target.create, target.reconcile != true,
              mariaDBRangeTailName(target.schema), mariaDBRangeTailName(target.table),
              StructureBaseline.digest(identity), definition?.isEmpty == false,
              mariaDBFiniteRangeColumn == nil, mariaDBHashCreateColumn == nil, mariaDBKeyCreateColumn == nil,
              partitionMethod == "key", partitionKeyCount == 1, let keys = partitionColumns, keys.count == 1,
              hasMariaDBFiniteRangeKey(keys[0]), mariaDBDefaultPartitionCounts.contains(partitions.count) else { return false }
        return partitions.enumerated().allSatisfy { index, partition in
            partition.name == "p\(index)" && partition.description == String(index + 1) &&
                partition.method == "key" && partition.target == nil && partition.detachPending == nil
        }
    }

    func admitsMariaDBKeyDraft(_ draft: StructurePhysicalDraft) -> Bool {
        guard draft.intent.usesMariaDBKeyReceipt, draft.valid(for: .mariadb), draft.target == target else { return false }
        if draft.intent.kind == structureMariaDBKeyCreateOperation { return admitsMariaDBKeyCreateSource }
        return admitsMariaDBKeyResizeSource && draft.intent.count != partitions.count
    }

    func matchesMariaDBKeyResult(_ current: StructurePhysicalObject, count: Int) -> Bool {
        let expectedKeys = mariaDBKeyCreateColumn.map { [$0] } ?? partitionColumns
        return current.admitsMariaDBKeyResizeSource && current.target == target &&
            current.partitions.count == count && count != partitions.count &&
            current.identity != identity && current.fingerprint != fingerprint &&
            current.definition.map { Data($0.utf8) } != definition.map { Data($0.utf8) } &&
            current.partitionColumns == expectedKeys && current.preservesMariaDBFiniteRangeColumnsAndIndexes(self)
    }
}

extension StructurePhysicalPlan {
    var matchesMariaDBKey: Bool {
        guard engine == "mariadb", transactionMode == "implicitCommit", destructive, objects.count == 1,
              let source = objects.first, source.admitsMariaDBKeyDraft(draft), let count = draft.intent.count,
              source.mariaDBFiniteRangeColumn == nil, source.mariaDBHashCreateColumn == nil,
              sql.count == 1, risks.contains(mariaDBKeyPlacementRisk),
              consequences.count == 1, let effect = consequences.first, effect.kind == "partitionLayout",
              StructureTarget.sameIdentifier(effect.object, draft.target.table) else { return false }
        let qualified = quoteMariaDBStructureIdentifier(draft.target.schema) + "." + quoteMariaDBStructureIdentifier(draft.target.table)
        let prefix = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(qualified)"
        if draft.intent.kind == structureMariaDBKeyCreateOperation, let key = source.mariaDBKeyCreateColumn {
            let expectedSQL = prefix + " ALGORITHM=COPY, LOCK=EXCLUSIVE PARTITION BY KEY (\(quoteMariaDBStructureIdentifier(key))) PARTITIONS \(count);"
            let expectedEffect = "Copy the ordinary InnoDB table into exactly \(count) default KEY partitions on \(key)."
            return sql[0].utf8.elementsEqual(expectedSQL.utf8) && effect.message.utf8.elementsEqual(expectedEffect.utf8) &&
                locking == "Apply holds the original owner's exclusive WRITE lock through COPY and verification. Lock waits are bounded to five seconds."
        }
        let difference = count - source.partitions.count
        let clause = difference > 0 ? " ADD PARTITION PARTITIONS \(difference);" : " COALESCE PARTITION \(-difference);"
        let expectedEffect = "Redistribute the existing rows into exactly \(count) default KEY partitions."
        return sql[0].utf8.elementsEqual((prefix + clause).utf8) && effect.message.utf8.elementsEqual(expectedEffect.utf8) &&
            locking == "Apply holds an exclusive table WRITE lock during native resize and exact verification."
    }

    func admitsMariaDBKeyOutcome(_ outcome: StructurePhysicalOutcome) -> Bool {
        guard let source = objects.first, let count = draft.intent.count, outcome.valid,
              outcome.planId.utf8.elementsEqual(id.utf8), outcome.steps.count == 1,
              outcome.consequences == consequences, outcome.reconciled == (outcome.observed?.count == 1) else { return false }
        let verified = outcome.state == "applied" && outcome.steps[0].message == nil
        guard let observed = outcome.observed else {
            return outcome.state != "applied" || (!verified && outcome.steps[0].message?.isEmpty == false && outcome.refreshError?.isEmpty == false)
        }
        guard observed.count == 1, let current = observed.first,
              current.mariaDBKeyCreateColumn == nil, current.mariaDBFiniteRangeColumn == nil, current.mariaDBHashCreateColumn == nil else { return false }
        if source.matchesMariaDBKeyResult(current, count: count) { return true }
        return !verified && current.matchesMariaDBFiniteRangeRemoveSource(source)
    }
}
