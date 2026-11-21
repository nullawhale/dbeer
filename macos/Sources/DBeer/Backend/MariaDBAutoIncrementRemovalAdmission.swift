import Foundation

let structureMariaDBAutoIncrementRemovalCapability = "tableStructureMariaDBAutoIncrementRemovalV1"

private func quoteMariaDBStructureIdentifier(_ name: String) -> String {
    "`" + name.replacingOccurrences(of: "`", with: "``", options: .literal) + "`"
}

extension StructureObservedColumn {
    var validMariaDBAutoIncrementRemovalDefinition: Bool {
        guard let definition = mariaDBAutoIncrementRemovalDefinition, definition.utf8.count <= 8192,
              !definition.contains("\0"), !nullable, unsigned != true, charset == nil, collation == nil, defaultExpression == nil,
              nativeType.range(of: #"\A(?:int|bigint)\([1-9][0-9]{0,2}\)\z"#, options: .regularExpression) != nil else { return false }
        let prefix = quoteMariaDBStructureIdentifier(name) + " " + nativeType + " NOT NULL"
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

    var mariaDBAutoIncrementRemovalColumn: StructureObservedColumn? {
        let candidates = columns.filter { $0.mariaDBAutoIncrementRemovalDefinition != nil }
        guard admitsMariaDBDropTable, target.schema.utf8.count <= 64, target.table.utf8.count <= 64, candidates.count == 1, let column = candidates.first,
              column.validMariaDBAutoIncrementRemovalDefinition, let keys,
              let primary = keys.first(where: { $0.kind == "primary" }), primary.supported, primary.columns.count == 1,
              primary.columns.first?.utf8.elementsEqual(column.name.utf8) == true,
              keys.filter({ $0.kind == "primary" }).count == 1, !keys.contains(where: { $0.kind == "foreign" }) else { return nil }
        return column
    }
}

extension StructureColumnChange {
    var isMariaDBAutoIncrementRemovalOnly: Bool { self == .init(name: name, identity: .init(kind: "none")) }
}

extension StructureDraft {
    var hasMariaDBAutoIncrementRemovalShape: Bool {
        authoringVersion == 4 && mariaDBCreateEngine == nil && mariaDBStandaloneColumnChange?.isMariaDBAutoIncrementRemovalOnly == true
    }

    func removesMariaDBAutoIncrement(in baseline: StructureBaseline) -> Bool {
        guard hasMariaDBAutoIncrementRemovalShape, let change = mariaDBStandaloneColumnChange,
              let column = baseline.mariaDBAutoIncrementRemovalColumn else { return false }
        return change.name.utf8.elementsEqual(column.name.utf8)
    }
}

extension StructurePlan {
    func matchesMariaDBAutoIncrementRemoval(_ draft: StructureDraft, baseline: StructureBaseline) -> Bool {
        guard draft.allowDestructive == true, draft.removesMariaDBAutoIncrement(in: baseline),
              let column = baseline.mariaDBAutoIncrementRemovalColumn, let definition = column.mariaDBAutoIncrementRemovalDefinition,
              baselineId.utf8.elementsEqual(baseline.id.utf8), target == baseline.target, destructive == true, !droppedTarget,
              resultTarget == nil, validationChecks.isEmpty, consequences.count == 1, let consequence = consequences.first,
              consequence.kind == "valueGeneration", consequence.object.utf8.elementsEqual((target.table + "." + column.name).utf8),
              sql.count == 1 else { return false }
        let qualified = quoteMariaDBStructureIdentifier(target.schema) + "." + quoteMariaDBStructureIdentifier(target.table)
        let expected = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(qualified) MODIFY COLUMN \(definition), ALGORITHM=INSTANT, LOCK=NONE;"
        return sql[0].utf8.elementsEqual(expected.utf8)
    }
}

extension StructureOutcome {
    func matchesMariaDBAutoIncrementRemoval(_ invocation: StructureApply, target: StructureTarget) -> Bool {
        planId.utf8.elementsEqual(invocation.planId.utf8) && executionId.utf8.elementsEqual(invocation.executionId.utf8) &&
            steps.count == 1 && !droppedTarget && (observed == nil || observed?.engine == "mariadb" && observed?.target == target)
    }
}
