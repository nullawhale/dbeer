import Foundation

let structureMariaDBListCapability = "tableStructureMariaDBListV1"
let structureMariaDBListCreateOperation = "mariaDBListCreate"
let structureMariaDBListAppendOperation = "mariaDBListAppend"

struct MariaDBListLiteralGroup: Equatable {
    let name: String
    let values: [String]

    var description: String { values.joined(separator: ",") }
    var clause: String { "PARTITION \(quoteMariaDBStructureIdentifier(name)) VALUES IN (\(description))" }

    var valid: Bool {
        guard mariaDBRangeTailName(name), (1...8).contains(values.count) else { return false }
        var previous: Int64?
        for value in values {
            guard let integer = Int64(value), String(integer) == value, previous.map({ integer > $0 }) ?? true else { return false }
            previous = integer
        }
        return true
    }

    static func disjoint(_ groups: [Self]) -> Bool {
        let values = groups.flatMap(\.values)
        return groups.allSatisfy(\.valid) && Set(values).count == values.count &&
            Set(groups.map { $0.name.lowercased() }).count == groups.count
    }
}

extension StructurePhysicalIntent {
    var usesMariaDBListReceipt: Bool { kind == structureMariaDBListCreateOperation || kind == structureMariaDBListAppendOperation }

    var mariaDBListGroups: [MariaDBListLiteralGroup]? {
        guard usesMariaDBListReceipt, let definitions else { return nil }
        if kind == structureMariaDBListCreateOperation {
            guard let columns, columns.count == 1, mariaDBRangeTailName(columns[0]), (2...4).contains(definitions.count) else { return nil }
        } else if definitions.count != 1 || columns != nil { return nil }
        var groups: [MariaDBListLiteralGroup] = []
        for definition in definitions {
            guard definition.bound.valid, definition.bound.kind == "list", let tuples = definition.bound.values else { return nil }
            let values = tuples.compactMap { tuple in tuple.count == 1 && tuple[0].kind == "integer" ? tuple[0].value : nil }
            guard values.count == tuples.count else { return nil }
            groups.append(.init(name: definition.name, values: values))
        }
        return MariaDBListLiteralGroup.disjoint(groups) ? groups : nil
    }
}

extension StructurePhysicalObject {
    var mariaDBListGroups: [MariaDBListLiteralGroup]? {
        guard kind == "table", storageEngine == "InnoDB", !target.create, target.reconcile != true,
              mariaDBRangeTailName(target.schema), mariaDBRangeTailName(target.table),
              StructureBaseline.digest(identity), definition?.contains("\n PARTITION BY LIST") == true, mariaDBFiniteRangeColumn == nil,
              partitionMethod == "list", partitionKeyCount == 1, let keys = partitionColumns, keys.count == 1,
              hasMariaDBFiniteRangeKey(keys[0]), (2...4).contains(partitions.count) else { return nil }
        var groups: [MariaDBListLiteralGroup] = []
        for partition in partitions {
            guard partition.method == "list", partition.target == nil, partition.detachPending == nil else { return nil }
            groups.append(.init(name: partition.name, values: partition.description.split(separator: ",", omittingEmptySubsequences: false).map(String.init)))
        }
        return MariaDBListLiteralGroup.disjoint(groups) ? groups : nil
    }

    func admitsMariaDBListDraft(_ draft: StructurePhysicalDraft) -> Bool {
        guard draft.valid(for: .mariadb), draft.target == target, let proposed = draft.intent.mariaDBListGroups else { return false }
        let key: String
        if draft.intent.kind == structureMariaDBListCreateOperation {
            guard admitsMariaDBFiniteRangeSource, let column = mariaDBFiniteRangeColumn,
                  draft.intent.columns == [column] else { return false }
            key = column
        } else {
            guard let groups = mariaDBListGroups, groups.count < 4, let column = partitionColumns?.first,
                  MariaDBListLiteralGroup.disjoint(groups + proposed) else { return false }
            key = column
        }
        guard let column = columns.first(where: { StructureTarget.sameIdentifier($0.name, key) }) else { return false }
        return column.nativeType.hasPrefix("bigint") || proposed.allSatisfy { $0.values.allSatisfy { Int32($0) != nil } }
    }

    private var unpartitionedMariaDBListDefinition: String? {
        guard let definition else { return nil }
        return definition.components(separatedBy: "\n PARTITION BY LIST").first
    }

    func hasSameMariaDBListDefinition(as source: Self) -> Bool {
        target == source.target && unpartitionedMariaDBListDefinition.map { Data($0.utf8) } ==
            source.unpartitionedMariaDBListDefinition.map { Data($0.utf8) } && preservesMariaDBFiniteRangeColumnsAndIndexes(source)
    }
}

extension StructurePhysicalPlan {
    var matchesMariaDBList: Bool {
        guard engine == "mariadb", transactionMode == "implicitCommit", destructive, objects.count == 1,
              let source = objects.first, source.admitsMariaDBListDraft(draft), let groups = draft.intent.mariaDBListGroups,
              locking == "Apply holds the original owner's WRITE lock until exact row and dictionary verification finishes. Lock waits are bounded to five seconds.",
              sql.count == 1, consequences.count == 1, let effect = consequences.first,
              effect.kind == "partitionLayout", StructureTarget.sameIdentifier(effect.object, draft.target.table) else { return false }
        let qualified = quoteMariaDBStructureIdentifier(draft.target.schema) + "." + quoteMariaDBStructureIdentifier(draft.target.table)
        let prefix = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(qualified)"
        if draft.intent.kind == structureMariaDBListCreateOperation, let column = source.mariaDBFiniteRangeColumn {
            let declaration = groups.map(\.clause).joined(separator: ", ")
            let expected = prefix + " ALGORITHM=COPY, LOCK=EXCLUSIVE PARTITION BY LIST (\(quoteMariaDBStructureIdentifier(column))) (\(declaration));"
            return sql[0].utf8.elementsEqual(expected.utf8) &&
                effect.message == "Rebuilds the table into the reviewed LIST groups. Every existing and future key must belong to one reviewed group."
        }
        let expected = prefix + " ADD PARTITION (\(groups[0].clause));"
        return sql[0].utf8.elementsEqual(expected.utf8) &&
            effect.message == "Adds the reviewed empty LIST group for its new keys and retains every original partition and row."
    }

    func admitsMariaDBListOutcome(_ outcome: StructurePhysicalOutcome) -> Bool {
        guard let source = objects.first, let proposed = draft.intent.mariaDBListGroups, outcome.valid,
              outcome.planId.utf8.elementsEqual(id.utf8), outcome.steps.count == 1,
              outcome.consequences == consequences, outcome.reconciled == (outcome.observed?.count == 1) else { return false }
        let verified = outcome.state == "applied" && outcome.steps[0].message == nil
        guard let observed = outcome.observed else {
            return outcome.state != "applied" || (!verified && outcome.steps[0].message?.isEmpty == false && outcome.refreshError?.isEmpty == false)
        }
        guard observed.count == 1, let current = observed.first, current.hasSameMariaDBListDefinition(as: source) else { return false }
        let existing = source.mariaDBListGroups ?? []
        let key = source.mariaDBFiniteRangeColumn ?? source.partitionColumns?.first
        if current.mariaDBListGroups == existing + proposed && current.partitionColumns == key.map({ [$0] }) {
            return current.identity != source.identity && current.fingerprint != source.fingerprint
        }
        guard !verified, current.identity == source.identity, current.fingerprint == source.fingerprint,
              current.definition.map({ Data($0.utf8) }) == source.definition.map({ Data($0.utf8) }) else { return false }
        return existing.isEmpty ? current.isOrdinaryMariaDBFiniteRangeObject : current.mariaDBListGroups == existing
    }
}
