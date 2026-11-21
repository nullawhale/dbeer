import Foundation

let structureMariaDBAutoIncrementRemovalCapability = "tableStructureMariaDBAutoIncrementRemovalV1"
let structureMariaDBAutoIncrementEnableCapability = "tableStructureMariaDBAutoIncrementEnableV1"
private let mariaDBAutoIncrementEnableEffect = "MariaDB enables automatic ID allocation. The initial counter must equal one plus the greater of zero and the largest existing key at Apply. Existing keys and owner LAST_INSERT_ID remain exact. The reviewed owner and server defaults require unit allocation. Future sessions can use different settings."
private let mariaDBAutoIncrementEnableRisk = "ALGORITHM=COPY with LOCK=EXCLUSIVE rebuilds the table and its indexes and can block readers and writers. Apply holds a bounded write lock through exact native metadata and row verification (up to 100,000 rows and 32 MiB). A zero key requires NO_AUTO_VALUE_ON_ZERO already active, and an exhausted signed integer range prevents dispatch."

func quoteMariaDBStructureIdentifier(_ name: String) -> String {
    "`" + name.replacingOccurrences(of: "`", with: "``", options: .literal) + "`"
}

extension StructureObservedColumn {
    fileprivate func validMariaDBAutoIncrementDefinition(enabling: Bool) -> Bool {
        let candidate = enabling ? mariaDBAutoIncrementEnableDefinition : mariaDBAutoIncrementRemovalDefinition
        guard let definition = candidate, definition.utf8.count <= 8192,
              !definition.contains("\0"), !nullable, unsigned != true, charset == nil, collation == nil, defaultExpression == nil,
              nativeType.range(of: #"\A(?:int|bigint)\([1-9][0-9]{0,2}\)\z"#, options: .regularExpression) != nil else { return false }
        let prefix = quoteMariaDBStructureIdentifier(name) + " " + nativeType + " NOT NULL" + (enabling ? " AUTO_INCREMENT" : "")
        guard definition.utf8.starts(with: prefix.utf8) else { return false }
        let rest = String(decoding: definition.utf8.dropFirst(prefix.utf8.count), as: UTF8.self)
        return rest.isEmpty ||
            rest.range(of: #"\A COMMENT '(?:[^'\\]|\\[\s\S]|'')*'\z"#, options: .regularExpression) != nil ||
            rest.range(of: #"\A COMMENT '(?:[^']|'')*'\z"#, options: .regularExpression) != nil
    }
}

extension StructureBaseline {
    var hasMariaDBAutoIncrementRemovalEvidence: Bool {
        columns.contains { $0.mariaDBAutoIncrementRemovalDefinition != nil }
    }

    var hasMariaDBAutoIncrementEnableEvidence: Bool {
        columns.contains { $0.mariaDBAutoIncrementEnableDefinition != nil }
    }

    var mariaDBAutoIncrementRemovalColumn: StructureObservedColumn? { mariaDBAutoIncrementColumn(enabling: false) }
    var mariaDBAutoIncrementEnableColumn: StructureObservedColumn? { mariaDBAutoIncrementColumn(enabling: true) }

    private func mariaDBAutoIncrementColumn(enabling: Bool) -> StructureObservedColumn? {
        let candidates = columns.filter { $0.mariaDBAutoIncrementRemovalDefinition != nil || $0.mariaDBAutoIncrementEnableDefinition != nil }
        guard admitsMariaDBDropTable, target.schema.utf8.count <= 64, target.table.utf8.count <= 64, candidates.count == 1, let column = candidates.first,
              (enabling ? column.mariaDBAutoIncrementRemovalDefinition : column.mariaDBAutoIncrementEnableDefinition) == nil,
              column.validMariaDBAutoIncrementDefinition(enabling: enabling), let keys,
              let primary = keys.first(where: { $0.kind == "primary" }), primary.supported, primary.columns.count == 1,
              primary.columns.first?.utf8.elementsEqual(column.name.utf8) == true,
              keys.filter({ $0.kind == "primary" }).count == 1, !keys.contains(where: { $0.kind == "foreign" }) else { return nil }
        return column
    }
}

extension StructureColumnChange {
    var isMariaDBAutoIncrementRemovalOnly: Bool { self == .init(name: name, identity: .init(kind: "none")) }
    var isMariaDBAutoIncrementEnableOnly: Bool { self == .init(name: name, identity: .init(kind: "autoIncrement")) }
}

extension StructureDraft {
    var hasMariaDBAutoIncrementRemovalShape: Bool {
        authoringVersion == 4 && mariaDBCreateEngine == nil && mariaDBStandaloneColumnChange?.isMariaDBAutoIncrementRemovalOnly == true
    }

    var hasMariaDBAutoIncrementEnableShape: Bool {
        authoringVersion == 4 && mariaDBCreateEngine == nil && mariaDBStandaloneColumnChange?.isMariaDBAutoIncrementEnableOnly == true
    }

    func enablesMariaDBAutoIncrement(in baseline: StructureBaseline) -> Bool {
        guard hasMariaDBAutoIncrementEnableShape, let change = mariaDBStandaloneColumnChange,
              let column = baseline.mariaDBAutoIncrementEnableColumn else { return false }
        return change.name.utf8.elementsEqual(column.name.utf8)
    }

    func removesMariaDBAutoIncrement(in baseline: StructureBaseline) -> Bool {
        guard hasMariaDBAutoIncrementRemovalShape, let change = mariaDBStandaloneColumnChange,
              let column = baseline.mariaDBAutoIncrementRemovalColumn else { return false }
        return change.name.utf8.elementsEqual(column.name.utf8)
    }
}

extension StructurePlan {
    func matchesMariaDBAutoIncrementRemoval(_ draft: StructureDraft, baseline: StructureBaseline) -> Bool {
        matchesMariaDBAutoIncrement(draft, baseline: baseline, enabling: false)
    }

    func matchesMariaDBAutoIncrementEnable(_ draft: StructureDraft, baseline: StructureBaseline) -> Bool {
        matchesMariaDBAutoIncrement(draft, baseline: baseline, enabling: true)
    }

    private func matchesMariaDBAutoIncrement(_ draft: StructureDraft, baseline: StructureBaseline, enabling: Bool) -> Bool {
        guard draft.allowDestructive == true,
              enabling ? draft.enablesMariaDBAutoIncrement(in: baseline) : draft.removesMariaDBAutoIncrement(in: baseline),
              let column = enabling ? baseline.mariaDBAutoIncrementEnableColumn : baseline.mariaDBAutoIncrementRemovalColumn,
              let definition = enabling ? column.mariaDBAutoIncrementEnableDefinition : column.mariaDBAutoIncrementRemovalDefinition,
              baselineId.utf8.elementsEqual(baseline.id.utf8), target == baseline.target, destructive == true, !droppedTarget,
              resultTarget == nil, validationChecks.isEmpty, consequences.count == 1, let consequence = consequences.first,
              consequence.kind == "valueGeneration", consequence.object.utf8.elementsEqual((target.table + "." + column.name).utf8),
              sql.count == 1 else { return false }
        if enabling {
            guard consequence.message == mariaDBAutoIncrementEnableEffect, risks.contains(mariaDBAutoIncrementEnableRisk) else { return false }
        }
        let qualified = quoteMariaDBStructureIdentifier(target.schema) + "." + quoteMariaDBStructureIdentifier(target.table)
        let algorithm = enabling ? "ALGORITHM=COPY, LOCK=EXCLUSIVE" : "ALGORITHM=INSTANT, LOCK=NONE"
        let expected = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(qualified) MODIFY COLUMN \(definition), \(algorithm);"
        return sql[0].utf8.elementsEqual(expected.utf8)
    }
}

extension StructureOutcome {
    func matchesMariaDBAutoIncrementEnable(_ invocation: StructureApply, target: StructureTarget) -> Bool {
        guard matchesMariaDBAutoIncrementRemoval(invocation, target: target) else { return false }
        if observed != nil { return state == "applied" && refreshError == nil && steps[0].message?.isEmpty != false }
        return state != "applied" || refreshError?.isEmpty == false
    }

    func matchesMariaDBAutoIncrementRemoval(_ invocation: StructureApply, target: StructureTarget) -> Bool {
        planId.utf8.elementsEqual(invocation.planId.utf8) && executionId.utf8.elementsEqual(invocation.executionId.utf8) &&
            steps.count == 1 && !droppedTarget && (observed == nil || observed?.engine == "mariadb" && observed?.target == target)
    }
}
