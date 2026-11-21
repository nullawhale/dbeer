import Foundation

let structureMariaDBTimestampHistoryAppendCapability = "tableStructureMariaDBTimestampHistoryAppendV1"
let mariaDBTimestampHistoryAppendEffect = "The new column is NULL in every existing current and historical row. Queries for past versions expose the new column while retaining the existing values and period timestamps."
let mariaDBTimestampHistoryAppendRisk = "The original dedicated MariaDB owner must already have system_versioning_alter_history=KEEP. Apply holds an exclusive table write lock and verifies up to 8,192 current and historical rows, 2 MiB of retained values and exact microsecond periods. MariaDB renders the new schema when querying past versions."

extension StructureDraft {
    var hasMariaDBTimestampHistoryAppendIntent: Bool {
        mariaDBTimestampHistoryAppend && authoringVersion == 2 && allowDestructive != true &&
            !dropTable && renameTable == nil && mariaDBCreateEngine == nil && !mariaDBTimestampHistory &&
            !mariaDBStoredAppend && !mariaDBVarcharWiden && !mariaDBVarcharNarrowing && !mariaDBMixedRebuild &&
            backfills == nil && columnOrder == nil && reconstruct == nil &&
            (changes ?? []).isEmpty && (keys ?? []).isEmpty && (indexes ?? []).isEmpty && columns.count == 1 &&
            columns[0].type == .init(kind: "integer") && columns[0].nullable &&
            columns[0].default == .init(kind: "null") && columns[0].generated == nil && columns[0].identity == nil
    }

    var mariaDBTimestampHistoryAppendColumn: StructureColumn? {
        guard hasMariaDBTimestampHistoryAppendIntent, let column = columns.first, column.valid,
              mariaDBRangeTailName(column.name), !["row_start", "row_end"].contains(column.name.lowercased()) else { return nil }
        return column
    }

    func mariaDBTimestampHistoryAppendColumn(in baseline: StructureBaseline) -> StructureColumn? {
        guard baseline.admitsMariaDBTimestampHistoryAppend, baseline.columns.count < 128,
              let column = mariaDBTimestampHistoryAppendColumn,
              !baseline.columns.contains(where: { $0.name.lowercased() == column.name.lowercased() }) else { return nil }
        return column
    }
}

extension StructureBaseline {
    var admitsMariaDBTimestampHistoryAppend: Bool {
        mariaDBTimestampHistoryAppendAvailable == true && dependencyProof == true &&
            mariaDBRangeTailName(target.schema) && mariaDBRangeTailName(target.table) && observesMariaDBTimestampHistory(target: target)
    }

    func matchesMariaDBTimestampHistoryAppendResult(_ source: StructureBaseline, column: StructureColumn) -> Bool {
        guard admitsMariaDBTimestampHistoryAppend, target == source.target,
              fingerprint != source.fingerprint, advanced == source.advanced,
              columns.count == source.columns.count + 1, keys == source.keys, indexes == source.indexes,
              let appended = columns.last, StructureTarget.sameIdentifier(appended.name, column.name),
              appended.editableType == column.type, ["int(11)", "int"].contains(appended.nativeType), appended.nullable,
              appended.defaultExpression == "NULL" || appended.defaultExpression == nil else { return false }
        return zip(source.columns, columns).allSatisfy { before, after in
            StructureTarget.sameIdentifier(before.name, after.name) && before.editableType == after.editableType &&
                before.nativeType.utf8.elementsEqual(after.nativeType.utf8) && before.nullable == after.nullable &&
                before.defaultExpression.map { Data($0.utf8) } == after.defaultExpression.map { Data($0.utf8) }
        }
    }
}

extension StructurePlan {
    func matchesMariaDBTimestampHistoryAppend(_ draft: StructureDraft, baseline: StructureBaseline) -> Bool {
        guard let column = draft.mariaDBTimestampHistoryAppendColumn(in: baseline), target == baseline.target,
              baselineId.utf8.elementsEqual(baseline.id.utf8), destructive == true, resultTarget == nil, !droppedTarget,
              validationChecks.isEmpty, sql.count == 1, consequences.count == 1,
              let effect = consequences.first, effect.kind == "timestampHistory",
              StructureTarget.sameIdentifier(effect.object, target.table),
              effect.message.utf8.elementsEqual(mariaDBTimestampHistoryAppendEffect.utf8),
              risks.contains(mariaDBTimestampHistoryAppendRisk) else { return false }
        let qualified = quoteMariaDBStructureIdentifier(target.schema) + "." + quoteMariaDBStructureIdentifier(target.table)
        let exact = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(qualified) ADD COLUMN \(quoteMariaDBStructureIdentifier(column.name)) INT DEFAULT NULL, ALGORITHM=INSTANT, LOCK=NONE;"
        return sql[0].utf8.elementsEqual(exact.utf8)
    }
}

struct MariaDBTimestampHistoryAppendReceipt: Sendable {
    let invocation: StructureApply
    let baseline: StructureBaseline
    let column: StructureColumn
    var outcome: StructureOutcome?

    func admits(_ value: StructureOutcome) -> Bool {
        guard value.valid, !value.droppedTarget, value.steps.count == 1,
              value.planId.utf8.elementsEqual(invocation.planId.utf8),
              value.executionId.utf8.elementsEqual(invocation.executionId.utf8) else { return false }
        if let outcome, outcome.state != "applying" { return outcome == value }
        guard let observed = value.observed else {
            return value.refreshError != nil || ["applying", "cancelled"].contains(value.state) && value.steps[0].state == "notStarted"
        }
        return value.state == "applied" && value.steps[0].message == nil && value.refreshError == nil &&
            observed.matchesMariaDBTimestampHistoryAppendResult(baseline, column: column)
    }
}
