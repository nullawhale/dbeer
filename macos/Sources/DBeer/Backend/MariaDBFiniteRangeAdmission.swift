import Foundation

let structureMariaDBFiniteRangeCreateCapability = "tableStructureMariaDBFiniteRangeCreateV1"
let structureMariaDBFiniteRangeCreateOperation = "mariaDBFiniteRangeCreate"
let structureMariaDBFiniteRangeRemoveCapability = "tableStructureMariaDBFiniteRangeRemoveV1"
let structureMariaDBFiniteRangeRemoveOperation = "mariaDBFiniteRangeRemove"
let structureMariaDBRangeTruncateCapability = "tableStructureMariaDBRangeTruncateV1"
let structureMariaDBRangeTruncateOperation = "mariaDBRangeTruncate"
let structureMariaDBRangeExchangeCapability = "tableStructureMariaDBRangeExchangeV1"
let structureMariaDBRangeExchangeOperation = "mariaDBRangeExchange"
let structureMariaDBRangeInteriorDropCapability = "tableStructureMariaDBRangeInteriorDropV1"
let structureMariaDBRangeInteriorDropOperation = "mariaDBRangeInteriorDrop"

extension StructurePhysicalIntent {
    var usesMariaDBFiniteRangeReceipt: Bool {
        kind == structureMariaDBFiniteRangeCreateOperation || kind == structureMariaDBFiniteRangeRemoveOperation ||
            kind == structureMariaDBRangeTruncateOperation || kind == structureMariaDBRangeExchangeOperation ||
            kind == structureMariaDBRangeInteriorDropOperation || kind == structureMariaDBHashResizeOperation || kind == structureMariaDBHashCreateOperation || usesMariaDBListReceipt || usesMariaDBKeyReceipt
    }

    var hasMariaDBFiniteRangeDefinition: Bool {
        guard let columns, columns.count == 1, mariaDBRangeTailName(columns[0]),
              let definitions, (2...4).contains(definitions.count),
              Set(definitions.map { $0.name.lowercased() }).count == definitions.count else { return false }
        var previous = Int64.min
        for definition in definitions {
            guard mariaDBRangeTailName(definition.name), definition.bound.kind == "range",
                  definition.bound.from == nil, definition.bound.to?.count == 1, let upper = definition.bound.to?.first,
                  upper.kind == "integer", let value = upper.value, let bound = Int64(value),
                  String(bound) == value, bound > previous, bound < Int64.max else { return false }
            previous = bound
        }
        return true
    }
}

extension StructurePhysicalObject {
    var isOrdinaryMariaDBFiniteRangeObject: Bool {
        kind == "table" && storageEngine == "InnoDB" && !target.create && target.reconcile != true &&
            mariaDBRangeTailName(target.schema) && mariaDBRangeTailName(target.table) &&
            StructureBaseline.digest(identity) && definition?.isEmpty == false &&
            partitions.isEmpty && partitionMethod == nil && partitionColumns == nil && partitionKeyCount == nil
    }

    var admitsMariaDBFiniteRangeSource: Bool {
        guard let key = mariaDBFiniteRangeColumn, isOrdinaryMariaDBFiniteRangeObject else { return false }
        return hasMariaDBFiniteRangeKey(key)
    }

    func hasMariaDBFiniteRangeKey(_ key: String) -> Bool {
        guard mariaDBRangeTailName(key), indexes.contains(where: { $0.name == "PRIMARY" && $0.valid && $0.ready && $0.live }),
              let column = columns.first(where: { StructureTarget.sameIdentifier($0.name, key) }), !column.nullable else { return false }
        return Self.isSignedNativeInteger(column.nativeType, allowed: ["int", "bigint"])
    }

    private static func isSignedNativeInteger(_ native: String, allowed: [String]) -> Bool {
        if allowed.contains(native) { return true }
        let parts = native.split(separator: "(", maxSplits: 1)
        guard parts.count == 2, allowed.contains(String(parts[0])),
              parts[1].last == ")", !parts[1].dropLast().isEmpty else { return false }
        return parts[1].dropLast().utf8.allSatisfy { (48...57).contains($0) }
    }

    func admitsMariaDBFiniteRangeDraft(_ draft: StructurePhysicalDraft) -> Bool {
        draft.valid(for: .mariadb) && draft.intent.kind == structureMariaDBFiniteRangeCreateOperation && draft.target == target &&
            admitsMariaDBFiniteRangeSource && draft.intent.columns?.first == mariaDBFiniteRangeColumn
    }

    var admitsMariaDBFiniteRangeRemoveSource: Bool {
        guard kind == "table", storageEngine == "InnoDB", !target.create, target.reconcile != true,
              mariaDBRangeTailName(target.schema), mariaDBRangeTailName(target.table), StructureBaseline.digest(identity),
              definition?.isEmpty == false, mariaDBFiniteRangeColumn == nil, partitionMethod == "range", partitionKeyCount == 1,
              let keys = partitionColumns, keys.count == 1, hasMariaDBFiniteRangeKey(keys[0]),
              (2...4).contains(partitions.count), Set(partitions.map { $0.name.lowercased() }).count == partitions.count else { return false }
        var previous = Int64.min
        for partition in partitions {
            guard mariaDBRangeTailName(partition.name), partition.method == "range", partition.target == nil, partition.detachPending != true,
                  let upper = Int64(partition.description), String(upper) == partition.description,
                  upper > previous, upper < Int64.max else { return false }
            previous = upper
        }
        return true
    }

    func admitsMariaDBFiniteRangeRemoveDraft(_ draft: StructurePhysicalDraft) -> Bool {
        draft.valid(for: .mariadb) && draft.intent.kind == structureMariaDBFiniteRangeRemoveOperation &&
            target == draft.target && admitsMariaDBFiniteRangeRemoveSource
    }

    func matchesMariaDBFiniteRangeRemoveSource(_ other: StructurePhysicalObject) -> Bool {
        identity == other.identity && matchesMariaDBFiniteRangeLayout(other)
    }

    func matchesMariaDBFiniteRangeLayout(_ other: StructurePhysicalObject) -> Bool {
        target == other.target && fingerprint == other.fingerprint && kind == other.kind &&
            storageEngine == other.storageEngine && partitionMethod == other.partitionMethod && partitionKeyCount == other.partitionKeyCount &&
            partitionColumns == other.partitionColumns && partitions == other.partitions &&
            definition.map { Data($0.utf8) } == other.definition.map { Data($0.utf8) } && preservesMariaDBFiniteRangeColumnsAndIndexes(other)
    }

    var admitsMariaDBRangeTruncateSource: Bool {
        guard !target.create, target.reconcile != true, definition?.isEmpty == false, mariaDBFiniteRangeColumn == nil,
              StructureBaseline.digest(identity), mariaDBDroppableRangeTail != nil,
              let key = partitionColumns?.first, let column = columns.first(where: { StructureTarget.sameIdentifier($0.name, key) })
        else { return false }
        return Self.isSignedNativeInteger(column.nativeType, allowed: ["tinyint", "smallint", "mediumint", "int", "bigint"])
    }

    func admitsMariaDBRangeTruncateDraft(_ draft: StructurePhysicalDraft) -> Bool {
        guard admitsMariaDBRangeTruncateSource, draft.valid(for: .mariadb), draft.target == target,
              draft.intent.kind == structureMariaDBRangeTruncateOperation, let partition = draft.intent.partitions?.first else { return false }
        return partitions.contains { StructureTarget.sameIdentifier($0.name, partition) }
    }

    func admitsMariaDBRangeExchangeDraft(_ draft: StructurePhysicalDraft) -> Bool {
        guard admitsMariaDBFiniteRangeRemoveSource, draft.valid(for: .mariadb), draft.target == target,
              draft.intent.kind == structureMariaDBRangeExchangeOperation, let partition = draft.intent.partitions?.first else { return false }
        return partitions.contains { StructureTarget.sameIdentifier($0.name, partition) }
    }

    func admitsMariaDBRangeExchangeStage(_ stage: StructurePhysicalObject) -> Bool {
        guard stage.isOrdinaryMariaDBFiniteRangeObject, stage.mariaDBFiniteRangeColumn == nil,
              let key = partitionColumns?.first else { return false }
        return stage.hasMariaDBFiniteRangeKey(key) && stage.preservesMariaDBFiniteRangeColumnsAndIndexes(self)
    }

    var admitsMariaDBRangeInteriorDropSource: Bool {
        admitsMariaDBRangeTruncateSource && partitions.count >= 3
    }

    var mariaDBRangeInteriorDropNames: [String] {
        admitsMariaDBRangeInteriorDropSource ? partitions.dropFirst().dropLast().map(\.name) : []
    }

    private func mariaDBRangeInteriorDropIndex(_ partition: String) -> Int? {
        guard admitsMariaDBRangeInteriorDropSource,
              let index = partitions.firstIndex(where: { StructureTarget.sameIdentifier($0.name, partition) }),
              index > 0, index < partitions.count - 1 else { return nil }
        return index
    }

    func mariaDBRangeInteriorDropEffect(_ partition: String) -> String? {
        guard let index = mariaDBRangeInteriorDropIndex(partition), let last = partitions.last else { return nil }
        return "Permanently discards every row in \(partition) and removes its boundary. Future values from " +
            "\(partitions[index - 1].description) inclusive to \(partitions[index].description) exclusive route to " +
            "\(partitions[index + 1].name). The exclusive table cutoff remains \(last.description)."
    }

    func admitsMariaDBRangeInteriorDropDraft(_ draft: StructurePhysicalDraft) -> Bool {
        guard draft.valid(for: .mariadb), draft.target == target, draft.intent.kind == structureMariaDBRangeInteriorDropOperation,
              let partition = draft.intent.partitions?.first else { return false }
        return mariaDBRangeInteriorDropIndex(partition) != nil
    }

    func matchesMariaDBRangeInteriorDropResult(_ current: StructurePhysicalObject, partition: String) -> Bool {
        guard let index = mariaDBRangeInteriorDropIndex(partition), current.admitsMariaDBRangeTruncateSource,
              current.target == target, current.identity != identity, current.fingerprint != fingerprint,
              current.definition != definition, current.partitionColumns == partitionColumns,
              current.preservesMariaDBFiniteRangeColumnsAndIndexes(self) else { return false }
        var expected = partitions
        expected.remove(at: index)
        return current.partitions == expected
    }

    func preservesMariaDBFiniteRangeColumnsAndIndexes(_ other: StructurePhysicalObject) -> Bool {
        guard indexes.count == other.indexes.count, columns.count == other.columns.count else { return false }
        let sameIndexes = zip(indexes, other.indexes).allSatisfy { actual, expected in
            StructureTarget.sameIdentifier(actual.name, expected.name) && actual.valid == expected.valid &&
                actual.ready == expected.ready && actual.live == expected.live
        }
        return sameIndexes && zip(columns, other.columns).allSatisfy { actual, expected in
            StructureTarget.sameIdentifier(actual.name, expected.name) &&
                actual.nativeType.utf8.elementsEqual(expected.nativeType.utf8) && actual.nullable == expected.nullable &&
                actual.defaultExpression.map { Data($0.utf8) } == expected.defaultExpression.map { Data($0.utf8) }
        }
    }
}

extension StructurePhysicalPlan {
    var matchesMariaDBFiniteRangeCreate: Bool {
        guard engine == "mariadb", transactionMode == "implicitCommit", destructive,
              objects.count == 1, let source = objects.first, source.admitsMariaDBFiniteRangeDraft(draft),
              sql.count == 1, consequences.count == 1, let effect = consequences.first,
              effect.kind == "partitionLayout", StructureTarget.sameIdentifier(effect.object, draft.target.table),
              let key = draft.intent.columns?.first, let definitions = draft.intent.definitions,
              let cutoff = definitions.last?.bound.to?.first?.value else { return false }
        let expectedEffect = "Rebuilds the table into the reviewed finite RANGE partitions. Existing and future keys must be below the final exclusive cutoff of " + cutoff + "."
        guard effect.message.utf8.elementsEqual(expectedEffect.utf8) else { return false }
        let clauses = definitions.compactMap { definition -> String? in
            guard let bound = definition.bound.to?.first?.value else { return nil }
            return "PARTITION `\(definition.name)` VALUES LESS THAN (\(bound))"
        }
        let qualified = "`\(draft.target.schema)`.`\(draft.target.table)`"
        let expectedSQL = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(qualified) ALGORITHM=COPY, LOCK=EXCLUSIVE PARTITION BY RANGE (`\(key)`) (\(clauses.joined(separator: ", ")));"
        return sql[0].utf8.elementsEqual(expectedSQL.utf8)
    }

    func matchesMariaDBFiniteRangeResult(_ result: StructurePhysicalObject, compareSource: Bool) -> Bool {
        guard let source = objects.first, let definitions = draft.intent.definitions, let key = draft.intent.columns?.first,
              result.target == source.target, result.kind == "table", result.storageEngine == "InnoDB",
              result.mariaDBFiniteRangeColumn == nil, StructureBaseline.digest(result.identity), result.identity != source.identity,
              result.definition?.isEmpty == false, result.partitionMethod == "range", result.partitionKeyCount == 1,
              result.partitionColumns == [key], result.partitions.count == definitions.count else { return false }
        let matchesPartitions = zip(result.partitions, definitions).allSatisfy { actual, expected in
            StructureTarget.sameIdentifier(actual.name, expected.name) && actual.method == "range" &&
                actual.target == nil && actual.detachPending != true && actual.description == expected.bound.to?.first?.value
        }
        guard matchesPartitions else { return false }
        if !compareSource { return true }
        guard result.indexes == source.indexes, result.columns.count == source.columns.count else { return false }
        return zip(result.columns, source.columns).allSatisfy { actual, expected in
            StructureTarget.sameIdentifier(actual.name, expected.name) &&
                actual.nativeType.utf8.elementsEqual(expected.nativeType.utf8) && actual.nullable == expected.nullable &&
                actual.defaultExpression.map { Data($0.utf8) } == expected.defaultExpression.map { Data($0.utf8) }
        }
    }

    func admitsMariaDBFiniteRangeOutcome(_ outcome: StructurePhysicalOutcome) -> Bool {
        guard matchesMariaDBFiniteRangeCreate, outcome.valid, outcome.planId.utf8.elementsEqual(id.utf8),
              outcome.steps.count == 1, outcome.consequences == consequences,
              (outcome.reconciled == (outcome.observed?.count == 1)) else { return false }
        guard let observed = outcome.observed else {
            return outcome.state != "applied" || (outcome.steps.first?.message?.isEmpty == false && outcome.refreshError?.isEmpty == false)
        }
        guard observed.count == 1, let object = observed.first else { return false }
        if outcome.state == "applied" && outcome.steps.first?.message == nil {
            return matchesMariaDBFiniteRangeResult(object, compareSource: true)
        }
        return matchesMariaDBFiniteRangeResult(object, compareSource: false) || (
            object.target == draft.target && object.mariaDBFiniteRangeColumn == nil && object.isOrdinaryMariaDBFiniteRangeObject
        )
    }

    var matchesMariaDBFiniteRangeRemove: Bool {
        guard engine == "mariadb", transactionMode == "implicitCommit", destructive,
              objects.count == 1, let source = objects.first, source.admitsMariaDBFiniteRangeRemoveDraft(draft),
              sql.count == 1, consequences.count == 1, let effect = consequences.first,
              effect.kind == "partitionLayout", StructureTarget.sameIdentifier(effect.object, draft.target.table) else { return false }
        let expectedEffect = "Rebuilds all reviewed partitions as one unpartitioned table, preserves their rows and indexes, and removes the final exclusive key cutoff."
        let table = "`\(draft.target.schema)`.`\(draft.target.table)`"
        let expectedSQL = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(table) ALGORITHM=COPY, LOCK=EXCLUSIVE REMOVE PARTITIONING;"
        return effect.message.utf8.elementsEqual(expectedEffect.utf8) && sql[0].utf8.elementsEqual(expectedSQL.utf8)
    }

    // The complete plan was checked before entering the native receipt cache.
    func admitsMariaDBFiniteRangeRemoveOutcome(_ outcome: StructurePhysicalOutcome) -> Bool {
        guard let source = objects.first, outcome.planId.utf8.elementsEqual(id.utf8), outcome.steps.count == 1,
              outcome.consequences == consequences, outcome.reconciled == (outcome.observed?.count == 1) else { return false }
        let verifiedApply = outcome.state == "applied" && outcome.steps[0].message == nil
        guard let observed = outcome.observed else {
            return outcome.state != "applied" || (!verifiedApply && outcome.steps[0].message?.isEmpty == false && outcome.refreshError?.isEmpty == false)
        }
        guard observed.count == 1, let current = observed.first, current.mariaDBFiniteRangeColumn == nil else { return false }
        if current.target == draft.target && current.isOrdinaryMariaDBFiniteRangeObject && current.identity != source.identity &&
           current.preservesMariaDBFiniteRangeColumnsAndIndexes(source) { return true }
        return !verifiedApply && current.matchesMariaDBFiniteRangeRemoveSource(source)
    }

    var matchesMariaDBRangeTruncate: Bool {
        guard engine == "mariadb", transactionMode == "implicitCommit", destructive,
              objects.count == 1, objects.first?.admitsMariaDBRangeTruncateDraft(draft) == true,
              sql.count == 1, consequences.count == 1, let effect = consequences.first,
              let partition = draft.intent.partitions?.first, effect.kind == "dataLoss",
              StructureTarget.sameIdentifier(effect.object, partition) else { return false }
        let expectedEffect = "Permanently removes all rows from \(partition). The existing ranges and every other partition are retained."
        let qualified = "`\(draft.target.schema)`.`\(draft.target.table)`"
        let expectedSQL = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(qualified) TRUNCATE PARTITION `\(partition)`;"
        return effect.message.utf8.elementsEqual(expectedEffect.utf8) && sql[0].utf8.elementsEqual(expectedSQL.utf8)
    }

    var matchesMariaDBRangeInteriorDrop: Bool {
        guard engine == "mariadb", transactionMode == "implicitCommit", destructive, objects.count == 1,
              let source = objects.first, source.admitsMariaDBRangeInteriorDropDraft(draft), sql.count == 1,
              consequences.count == 1, let effect = consequences.first, let partition = draft.intent.partitions?.first,
              effect.kind == "dataLoss", StructureTarget.sameIdentifier(effect.object, partition),
              let expectedEffect = source.mariaDBRangeInteriorDropEffect(partition) else { return false }
        let qualified = quoteMariaDBStructureIdentifier(draft.target.schema) + "." + quoteMariaDBStructureIdentifier(draft.target.table)
        let expectedSQL = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(qualified) DROP PARTITION \(quoteMariaDBStructureIdentifier(partition));"
        return effect.message.utf8.elementsEqual(expectedEffect.utf8) && sql[0].utf8.elementsEqual(expectedSQL.utf8)
    }

    func admitsMariaDBRangeInteriorDropOutcome(_ outcome: StructurePhysicalOutcome) -> Bool {
        guard let source = objects.first, let partition = draft.intent.partitions?.first, outcome.valid,
              outcome.planId.utf8.elementsEqual(id.utf8), outcome.steps.count == 1,
              outcome.consequences == consequences, outcome.reconciled == (outcome.observed?.count == 1) else { return false }
        let verifiedApply = outcome.state == "applied" && outcome.steps[0].message == nil
        guard let observed = outcome.observed else {
            return outcome.state != "applied" || (!verifiedApply && outcome.steps[0].message?.isEmpty == false && outcome.refreshError?.isEmpty == false)
        }
        guard observed.count == 1, let current = observed.first else { return false }
        if source.matchesMariaDBRangeInteriorDropResult(current, partition: partition) { return true }
        return !verifiedApply && current.matchesMariaDBFiniteRangeRemoveSource(source)
    }

    func admitsMariaDBRangeTruncateOutcome(_ outcome: StructurePhysicalOutcome) -> Bool {
        guard let source = objects.first, outcome.planId.utf8.elementsEqual(id.utf8), outcome.steps.count == 1,
              outcome.consequences == consequences, outcome.reconciled == (outcome.observed?.count == 1) else { return false }
        let verifiedApply = outcome.state == "applied" && outcome.steps[0].message == nil
        guard let observed = outcome.observed else {
            return outcome.state != "applied" || (!verifiedApply && outcome.steps[0].message?.isEmpty == false && outcome.refreshError?.isEmpty == false)
        }
        guard observed.count == 1, let current = observed.first, current.admitsMariaDBRangeTruncateSource,
              current.matchesMariaDBFiniteRangeLayout(source) else { return false }
        return !verifiedApply || current.identity != source.identity
    }

    var matchesMariaDBRangeExchange: Bool {
        guard engine == "mariadb", transactionMode == "implicitCommit", destructive,
              objects.count == 2, let child = draft.intent.child, objects[1].target == child,
              objects[0].admitsMariaDBRangeExchangeDraft(draft), objects[0].admitsMariaDBRangeExchangeStage(objects[1]),
              sql.count == 1, consequences.count == 1, let effect = consequences.first,
              let partition = draft.intent.partitions?.first, effect.kind == "partitionLayout",
              StructureTarget.sameIdentifier(effect.object, partition) else { return false }
        let source = "`\(draft.target.schema)`.`\(draft.target.table)`"
        let stage = "`\(child.schema)`.`\(child.table)`"
        let expectedSQL = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(source) EXCHANGE PARTITION `\(partition)` WITH TABLE \(stage);"
        let expectedEffect = "Swap the exact rows of the selected partition and the separate table. Keep the existing partitions and both definitions."
        return effect.message.utf8.elementsEqual(expectedEffect.utf8) && sql[0].utf8.elementsEqual(expectedSQL.utf8)
    }

    func admitsMariaDBRangeExchangeOutcome(_ outcome: StructurePhysicalOutcome) -> Bool {
        guard objects.count == 2, outcome.planId.utf8.elementsEqual(id.utf8), outcome.steps.count == 1,
              outcome.consequences == consequences, outcome.reconciled == (outcome.observed?.count == 2) else { return false }
        let verified = outcome.state == "applied" && outcome.steps[0].message == nil
        guard let observed = outcome.observed else {
            return outcome.state != "applied" || (!verified && outcome.steps[0].message?.isEmpty == false && outcome.refreshError?.isEmpty == false)
        }
        guard observed.count == 2, observed[0].admitsMariaDBFiniteRangeRemoveSource,
              observed[0].admitsMariaDBRangeExchangeStage(observed[1]),
              observed[0].matchesMariaDBFiniteRangeLayout(objects[0]), observed[1].matchesMariaDBFiniteRangeLayout(objects[1]) else { return false }
        let sourceChanged = observed[0].identity != objects[0].identity
        let stageChanged = observed[1].identity != objects[1].identity
        return sourceChanged == stageChanged && (!verified || sourceChanged)
    }
}

struct MariaDBFiniteRangeReceipt {
    let binding: StructureApply
    let plan: StructurePhysicalPlan
    var acknowledged: StructurePhysicalOutcome?

    func accepts(_ reply: StructurePhysicalReply, explicitObservation: Bool) -> Bool {
        guard reply.draft == plan.draft, let outcome = reply.outcome,
              outcome.executionId.utf8.elementsEqual(binding.executionId.utf8) else { return false }
        if plan.draft.intent.usesMariaDBListReceipt {
            guard plan.admitsMariaDBListOutcome(outcome) else { return false }
        } else if plan.draft.intent.usesMariaDBKeyReceipt {
            guard plan.admitsMariaDBKeyOutcome(outcome) else { return false }
        } else if plan.draft.intent.kind == structureMariaDBRangeExchangeOperation {
            guard plan.admitsMariaDBRangeExchangeOutcome(outcome) else { return false }
        } else if plan.draft.intent.kind == structureMariaDBRangeTruncateOperation {
            guard plan.admitsMariaDBRangeTruncateOutcome(outcome) else { return false }
        } else if plan.draft.intent.kind == structureMariaDBRangeInteriorDropOperation {
            guard plan.admitsMariaDBRangeInteriorDropOutcome(outcome) else { return false }
        } else if [structureMariaDBHashResizeOperation, structureMariaDBHashCreateOperation].contains(plan.draft.intent.kind) {
            guard plan.admitsMariaDBHashOutcome(outcome) else { return false }
        } else if plan.draft.intent.kind == structureMariaDBFiniteRangeRemoveOperation {
            guard plan.admitsMariaDBFiniteRangeRemoveOutcome(outcome) else { return false }
        } else if !plan.admitsMariaDBFiniteRangeOutcome(outcome) { return false }
        if let acknowledged {
            guard PhysicalTransportAdmission.preserves(outcome, previous: acknowledged) else { return false }
            if acknowledged.state != "applying" {
                guard acknowledged.state == outcome.state, acknowledged.steps == outcome.steps else { return false }
                if acknowledged.reconciled || !explicitObservation {
                    return acknowledged.reconciled == outcome.reconciled && acknowledged.observed == outcome.observed
                }
            }
        }
        return explicitObservation || outcome.state == "applied" || outcome.observed == nil || acknowledged?.observed == outcome.observed
    }
}

struct MariaDBFiniteRangeLease {
    var source: StructurePhysicalObject?
    var operations: Set<String> = []
    var plan: StructurePhysicalPlan?
    var receipt: MariaDBFiniteRangeReceipt?

    func invocation(_ binding: StructureApply?) -> MariaDBFiniteRangeReceipt? {
        guard let plan, let binding, binding.valid, binding.planId.utf8.elementsEqual(plan.id.utf8),
              binding.digest == plan.digest else { return nil }
        return .init(binding: binding, plan: plan)
    }
}
