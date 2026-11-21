import Foundation

let structureMariaDBTimestampHistoryCapability = "tableStructureMariaDBTimestampHistoryCreateV1"
let structureMariaDBTimestampHistoryEffect = "MariaDB adds an implicit microsecond system period. Updates and deletes retain previous rows and can increase storage usage."

extension StructureDraft {
    var hasMariaDBTimestampHistoryShape: Bool {
        guard mariaDBTimestampHistory, authoringVersion == 3, mariaDBCreateEngine == nil,
              !dropTable, renameTable == nil, !requiresReconstructionAuthoring,
              !columns.isEmpty, (changes ?? []).isEmpty, (indexes ?? []).isEmpty,
              keys?.count == 1, let key = keys?.first,
              key.action == "add", key.kind == "primary", key.name == "PRIMARY", key.columns?.count == 1,
              let primary = key.columns?.first, key.reference == nil, (key.referenceColumns ?? []).isEmpty,
              key.onUpdate == nil, key.onDelete == nil else { return false }
        return columns.allSatisfy { column in
            column.valid && ["integer", "bigint"].contains(column.type.kind) &&
                ["none", "null"].contains(column.default.kind) && column.generated == nil && column.identity == nil &&
                column.name.lowercased() != "row_start" && column.name.lowercased() != "row_end"
        } && columns.contains { StructureTarget.sameIdentifier($0.name, primary) && !$0.nullable && $0.default.kind == "none" }
    }
}

extension StructureBaseline {
    func observesMariaDBTimestampHistory(target created: StructureTarget, draft: StructureDraft? = nil) -> Bool {
        guard mariaDBTimestampHistory == true, engine == "mariadb", !target.create, target == created,
              let advanced, advanced.valid(engine: engine), advanced.scope == "operation", !advanced.nontransactional,
              advanced.familyCount == 1, advanced.kinds == ["mariaDBSystemVersioned"],
              advanced.relations?.count == 1, let relation = advanced.relations?.first,
              relation.target == target, relation.kind == "table", relation.storageEngine == "InnoDB",
              advanced.operations.allSatisfy({ !$0.available }) else { return false }
        guard let draft else { return true }
        guard draft.hasMariaDBTimestampHistoryShape, columns.count == draft.columns.count,
              keys?.count == 1, let key = keys?.first, key.kind == "primary", key.name == "PRIMARY", key.supported,
              indexes?.count == 1, let index = indexes?.first, index.name == "PRIMARY", index.unique, index.supported, index.owner == "PRIMARY",
              let primary = draft.keys?.first?.columns?.first,
              key.columns.map({ Data($0.utf8) }) == [Data(primary.utf8), Data("row_end".utf8)],
              index.columns.map({ Data($0.utf8) }) == [Data(primary.utf8)] else { return false }
        return zip(columns, draft.columns).allSatisfy { column, wanted in
            StructureTarget.sameIdentifier(column.name, wanted.name) && column.nullable == wanted.nullable &&
                column.nativeType == (wanted.type.kind == "integer" ? "int(11)" : "bigint(20)") &&
                (wanted.nullable ? column.defaultExpression == nil || column.defaultExpression == "NULL" : column.defaultExpression == nil)
        }
    }
}

extension StructurePlan {
    func matchesMariaDBTimestampHistory(_ draft: StructureDraft, baseline: StructureBaseline) -> Bool {
        guard draft.valid(for: .mariadb), draft.hasMariaDBTimestampHistoryShape, target == baseline.target,
              baseline.engine == "mariadb", target.create, baseline.advanced == nil, baseline.columns.isEmpty,
              baselineId.utf8.elementsEqual(baseline.id.utf8), !droppedTarget, resultTarget == nil,
              destructive == true, sql.count == 1, validationChecks.isEmpty, consequences.count == 1,
              let effect = consequences.first, effect.kind == "timestampHistory",
              StructureTarget.sameIdentifier(effect.object, target.table), effect.message == structureMariaDBTimestampHistoryEffect,
              let primary = draft.keys?.first?.columns?.first else { return false }
        let quote = { (identifier: String) in "`" + identifier.replacingOccurrences(of: "`", with: "``", options: .literal) + "`" }
        let definitions = draft.columns.map { column in
            quote(column.name) + (column.type.kind == "integer" ? " INT" : " BIGINT") +
                (!column.nullable ? " NOT NULL" : column.default.kind == "null" ? " DEFAULT NULL" : "")
        } + ["PRIMARY KEY (\(quote(primary)))"]
        let expected = "SET STATEMENT lock_wait_timeout=5 FOR\nCREATE TABLE \(quote(target.schema)).\(quote(target.table)) (\(definitions.joined(separator: ", "))) ENGINE=InnoDB WITH SYSTEM VERSIONING;"
        return sql[0].utf8.elementsEqual(expected.utf8)
    }
}

struct MariaDBTimestampHistoryReceipt {
    let invocation: StructureApply
    let target: StructureTarget
    let draft: StructureDraft
    var outcome: StructureOutcome?

    func admits(_ value: StructureOutcome) -> Bool {
        guard value.valid, !value.droppedTarget, value.steps.count == 1,
              value.planId.utf8.elementsEqual(invocation.planId.utf8),
              value.executionId.utf8.elementsEqual(invocation.executionId.utf8) else { return false }
        if let previous = outcome, previous.state != "applying",
           previous.state != value.state || previous.steps.first?.state != value.steps.first?.state { return false }
        guard let observed = value.observed else { return true }
        let created = StructureTarget(schema: target.schema, table: target.table, create: false)
        return value.state == "applied" && value.steps.first?.message == nil &&
            observed.observesMariaDBTimestampHistory(target: created, draft: draft)
    }
}
