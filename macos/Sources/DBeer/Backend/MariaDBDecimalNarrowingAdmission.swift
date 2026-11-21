import Foundation

let structureMariaDBDecimalNarrowingCapability = "tableStructureMariaDBDecimalNarrowingV1"
let mariaDBDecimalNarrowingCheckID = "mariadb-decimal-range"

extension StructureDataType {
    var mariaDBDecimalNativeType: String? {
        guard kind == "numeric", length == nil, valid, let precision else { return nil }
        return "decimal(\(precision),\(scale ?? 0))"
    }

    func narrowsMariaDBDecimal(_ source: StructureDataType) -> Bool {
        guard mariaDBDecimalNativeType != nil, source.mariaDBDecimalNativeType != nil, let precision, let oldPrecision = source.precision else { return false }
        let newScale = scale ?? 0
        let oldScale = source.scale ?? 0
        return precision < oldPrecision && newScale <= oldScale && precision - newScale <= oldPrecision - oldScale
    }
}

extension StructureObservedColumn {
    var mariaDBDecimalNarrowingType: StructureDataType? {
        guard mariaDBDecimalNarrowingAvailable == true, nullable, defaultExpression == nil || defaultExpression == "NULL",
              unsigned != true, charset == nil, collation == nil, let type = editableType,
              let precision = type.precision, precision > 1,
              type.mariaDBDecimalNativeType == nativeType else { return nil }
        return type
    }
}

extension StructureBaseline {
    var hasMariaDBDecimalNarrowingEvidence: Bool { columns.contains { $0.mariaDBDecimalNarrowingAvailable != nil } }

    var mariaDBDecimalNarrowingColumns: [StructureObservedColumn] {
        guard engine == "mariadb", !target.create, target.reconcile != true, advanced == nil, dependencyProof == true else { return [] }
        let candidates = columns.filter { $0.mariaDBDecimalNarrowingAvailable != nil }
        let indexed = (keys ?? []).flatMap(\.columns) + (indexes ?? []).flatMap(\.columns)
        guard candidates.allSatisfy({ column in
            column.mariaDBDecimalNarrowingType != nil &&
                !indexed.contains(where: { StructureTarget.sameIdentifier($0, column.name) }) &&
                columns.filter({ StructureTarget.sameIdentifier($0.name, column.name) }).count == 1
        }) else { return [] }
        return candidates
    }
}

extension StructureDraft {
    var mariaDBDecimalNarrowingChange: StructureColumnChange? {
        guard mariaDBDecimalNarrowing, authoringVersion == 4, mariaDBCreateEngine == nil,
              !mariaDBStoredAppend, !mariaDBTimestampHistory, !mariaDBTimestampHistoryAppend,
              !mariaDBVarcharWiden, !mariaDBVarcharNarrowing, !mariaDBMixedRebuild,
              let change = mariaDBStandaloneColumnChange, let type = change.type,
              type.mariaDBDecimalNativeType != nil, change == .init(name: change.name, type: type) else { return nil }
        return change
    }

    func mariaDBDecimalNarrowingColumn(in baseline: StructureBaseline) -> StructureObservedColumn? {
        guard let change = mariaDBDecimalNarrowingChange, let target = change.type else { return nil }
        return baseline.mariaDBDecimalNarrowingColumns.first {
            StructureTarget.sameIdentifier($0.name, change.name) &&
                $0.mariaDBDecimalNarrowingType.map { target.narrowsMariaDBDecimal($0) } == true
        }
    }
}

extension StructurePlan {
    func matchesMariaDBDecimalNarrowing(_ draft: StructureDraft, baseline: StructureBaseline) -> Bool {
        guard draft.allowDestructive == true, let column = draft.mariaDBDecimalNarrowingColumn(in: baseline),
              let type = draft.mariaDBDecimalNarrowingChange?.type, let precision = type.precision,
              let nativeType = type.mariaDBDecimalNativeType,
              target == baseline.target, baselineId.utf8.elementsEqual(baseline.id.utf8), destructive == true,
              !droppedTarget, resultTarget == nil, sql.count == 1, consequences.count == 1, let consequence = consequences.first,
              consequence.kind == "typeConversion", consequence.object.utf8.elementsEqual((target.table + "." + column.name).utf8),
              consequence.message == "Future writes use the narrower DECIMAL range or scale. MariaDB can round even in strict mode. Apply refuses existing values requiring truncation or rounding and verifies exact retained values.",
              validationChecks.count == 1, let check = validationChecks.first, check.id == mariaDBDecimalNarrowingCheckID,
              let checkSQL = check.sql, check.unavailableReason == nil else { return false }
        let scale = type.scale ?? 0
        let bound = "1" + String(repeating: "0", count: precision - scale)
        let qualified = quoteMariaDBStructureIdentifier(target.schema) + "." + quoteMariaDBStructureIdentifier(target.table)
        let name = quoteMariaDBStructureIdentifier(column.name)
        let native = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(qualified) MODIFY COLUMN \(name) \(nativeType) DEFAULT NULL, ALGORITHM=COPY, LOCK=EXCLUSIVE;"
        let validation = "SET STATEMENT lock_wait_timeout=5, max_statement_time=30 FOR\nSELECT CAST(COUNT(*) AS CHAR) FROM \(qualified) WHERE \(name) <= -\(bound) OR \(name) >= \(bound) OR \(name) <> TRUNCATE(\(name),\(scale));"
        return sql[0].utf8.elementsEqual(native.utf8) && checkSQL.utf8.elementsEqual(validation.utf8)
    }
}
