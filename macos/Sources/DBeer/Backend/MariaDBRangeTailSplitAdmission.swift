import Foundation

let structureMariaDBRangeTailSplitCapability = "tableStructureMariaDBRangeTailSplitV1"
let structureMariaDBRangeTailSplitOperation = "mariaDBRangeTailSplit"

extension StructurePhysicalObject {
    var mariaDBSplittableRangeTail: StructurePhysicalPartition? {
        guard let upper = mariaDBRangeTailUpperBound, let tail = mariaDBDroppableRangeTail,
              let lower = Int64(partitions[partitions.count - 2].description), lower < upper - 1 else { return nil }
        return tail
    }

    func acceptsMariaDBRangeTailSplit(_ draft: StructurePhysicalDraft) -> Bool {
        guard draft.target == target, draft.intent.kind == structureMariaDBRangeTailSplitOperation, draft.valid(for: .mariadb),
              let tail = mariaDBSplittableRangeTail, let lower = Int64(partitions[partitions.count - 2].description),
              let upper = Int64(tail.description), let source = draft.intent.partitions?.first,
              StructureTarget.sameIdentifier(source, tail.name), let definitions = draft.intent.definitions,
              let boundary = definitions[0].bound.to?.first?.value.flatMap(Int64.init), lower < boundary, boundary < upper,
              definitions[1].bound.to?.first?.value == tail.description,
              !StructureTarget.sameIdentifier(definitions[0].name.lowercased(), definitions[1].name.lowercased()) else { return false }
        let existing = Set(partitions.map { $0.name.lowercased() })
        return definitions.allSatisfy { !existing.contains($0.name.lowercased()) }
    }
}

extension StructurePhysicalPlan {
    var matchesMariaDBRangeTailSplit: Bool {
        guard engine == "mariadb", transactionMode == "implicitCommit", destructive, objects.count == 1,
              let object = objects.first, object.acceptsMariaDBRangeTailSplit(draft), let source = object.mariaDBSplittableRangeTail,
              let children = draft.intent.definitions, let boundary = children[0].bound.to?.first?.value,
              sql.count == 1, consequences.count == 1, let effect = consequences.first, effect.kind == "partitionLayout",
              StructureTarget.sameIdentifier(effect.object, source.name) else { return false }
        let expectedEffect = "Splits \(source.name) at exclusive boundary \(boundary). Native reorganization can move existing rows between the new partitions. The exclusive table cutoff stays at \(source.description)."
        let target = draft.target
        let expected = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE `\(target.schema)`.`\(target.table)` REORGANIZE PARTITION `\(source.name)` INTO (PARTITION `\(children[0].name)` VALUES LESS THAN (\(boundary)), PARTITION `\(children[1].name)` VALUES LESS THAN (\(source.description)));"
        return effect.message.utf8.elementsEqual(expectedEffect.utf8) && sql[0].utf8.elementsEqual(expected.utf8)
    }
}
