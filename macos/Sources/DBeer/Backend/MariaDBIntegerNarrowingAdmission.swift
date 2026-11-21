import Foundation

let structureMariaDBIntegerNarrowingCapability = "tableStructureMariaDBIntegerNarrowingV1"
let mariaDBIntegerNarrowingCheckID = "mariadb-bigint-int-range"

extension StructureObservedColumn {
    var validMariaDBIntegerNarrowingDefinition: Bool {
        guard let definition = mariaDBIntegerNarrowingDefinition, definition.utf8.count <= 8192,
              !definition.contains("\0"), nativeType == "bigint(20)", unsigned != true, charset == nil, collation == nil,
              defaultExpression == nil || nullable && defaultExpression == "NULL" else { return false }
        let prefix = quoteMariaDBStructureIdentifier(name) + " INT " + (nullable ? "DEFAULT NULL" : "NOT NULL")
        guard definition.utf8.starts(with: prefix.utf8) else { return false }
        let rest = String(decoding: definition.utf8.dropFirst(prefix.utf8.count), as: UTF8.self)
        return rest.isEmpty ||
            rest.range(of: #"\A COMMENT '(?:[^'\\]|\\[\s\S]|'')*'\z"#, options: .regularExpression) != nil ||
            rest.range(of: #"\A COMMENT '(?:[^']|'')*'\z"#, options: .regularExpression) != nil
    }
}

extension StructureBaseline {
    var hasMariaDBIntegerNarrowingEvidence: Bool { columns.contains { $0.mariaDBIntegerNarrowingDefinition != nil } }

    var mariaDBIntegerNarrowingColumns: [StructureObservedColumn] {
        guard engine == "mariadb", !target.create, advanced == nil, dependencyProof == true else { return [] }
        let candidates = columns.filter { $0.mariaDBIntegerNarrowingDefinition != nil }
        let indexed = (keys ?? []).flatMap(\.columns) + (indexes ?? []).flatMap(\.columns)
        guard candidates.allSatisfy({ column in
            column.validMariaDBIntegerNarrowingDefinition &&
                !indexed.contains(where: { StructureTarget.sameIdentifier($0, column.name) }) &&
                columns.filter({ StructureTarget.sameIdentifier($0.name, column.name) }).count == 1
        }) else { return [] }
        return candidates
    }
}

extension StructureDraft {
    var mariaDBIntegerNarrowingChange: StructureColumnChange? {
        guard authoringVersion == 4, mariaDBCreateEngine == nil, let change = mariaDBStandaloneColumnChange,
              change == .init(name: change.name, type: .init(kind: "integer")) else { return nil }
        return change
    }

    func mariaDBIntegerNarrowingColumn(in baseline: StructureBaseline) -> StructureObservedColumn? {
        guard let change = mariaDBIntegerNarrowingChange else { return nil }
        return baseline.mariaDBIntegerNarrowingColumns.first { $0.name.utf8.elementsEqual(change.name.utf8) }
    }
}

extension StructurePlan {
    func matchesMariaDBIntegerNarrowing(_ draft: StructureDraft, baseline: StructureBaseline) -> Bool {
        guard draft.allowDestructive == true, let column = draft.mariaDBIntegerNarrowingColumn(in: baseline),
              let definition = column.mariaDBIntegerNarrowingDefinition, target == baseline.target,
              baselineId.utf8.elementsEqual(baseline.id.utf8), destructive == true, !droppedTarget, resultTarget == nil,
              consequences.count == 1, let consequence = consequences.first, consequence.kind == "typeConversion",
              consequence.object.utf8.elementsEqual((target.table + "." + column.name).utf8), sql.count == 1,
              validationChecks.count == 1, let check = validationChecks.first, check.id == mariaDBIntegerNarrowingCheckID,
              let checkSQL = check.sql, check.unavailableReason == nil else { return false }
        let qualified = quoteMariaDBStructureIdentifier(target.schema) + "." + quoteMariaDBStructureIdentifier(target.table)
        let native = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(qualified) MODIFY COLUMN \(definition), ALGORITHM=COPY, LOCK=EXCLUSIVE;"
        let range = "SET STATEMENT lock_wait_timeout=5, max_statement_time=30 FOR\nSELECT CAST(COUNT(*) AS CHAR) FROM \(qualified) WHERE CAST(\(quoteMariaDBStructureIdentifier(column.name)) AS DECIMAL(20,0)) NOT BETWEEN -2147483648 AND 2147483647;"
        return sql[0].utf8.elementsEqual(native.utf8) && checkSQL.utf8.elementsEqual(range.utf8)
    }
}

final class MariaDBColumnConversionReceipt: Sendable {
    let invocation: StructureApply
    let checkID: String
    private let baseline: StructureBaseline
    private let column: String
    private let targetType: StructureDataType?

    init(invocation: StructureApply, baseline: StructureBaseline, column: String, checkID: String, targetType: StructureDataType? = nil) {
        self.invocation = invocation
        self.baseline = baseline
        self.column = column
        self.checkID = checkID
        self.targetType = targetType
    }

    func matches(_ outcome: StructureOutcome) -> Bool {
        guard outcome.planId.utf8.elementsEqual(invocation.planId.utf8), outcome.executionId.utf8.elementsEqual(invocation.executionId.utf8),
              outcome.steps.count == 1, !outcome.droppedTarget else { return false }
        guard let observed = outcome.observed else { return outcome.state != "applied" || outcome.refreshError != nil }
        guard outcome.state == "applied", outcome.steps[0].state == "applied", outcome.steps[0].message == nil,
              outcome.refreshError == nil, observed.target == baseline.target, observed.engine == "mariadb", observed.advanced == nil,
              observed.columns.count == baseline.columns.count, observed.keys == baseline.keys, observed.indexes == baseline.indexes else { return false }
        if checkID == mariaDBCharsetCheckID && observed.fingerprint == baseline.fingerprint { return false }
        if targetType != nil, observed.dependencyProof != true || observed.fingerprint == baseline.fingerprint { return false }
        return zip(baseline.columns, observed.columns).allSatisfy { original, current in
            let selected = original.name.utf8.elementsEqual(column.utf8)
            var expectedType = original.nativeType
            if selected, let targetType, let decimal = targetType.mariaDBDecimalNativeType {
                expectedType = decimal
                guard current.editableType?.mariaDBDecimalNativeType == decimal,
                      current.unsigned != true, current.charset == nil, current.collation == nil else { return false }
            } else if selected, let newVarcharLength = targetType?.length {
                expectedType = "varchar(\(newVarcharLength))"
                guard current.editableType == .init(kind: "varchar", length: newVarcharLength),
                      current.unsigned == nil, current.charset == nil, current.collation == nil else { return false }
            } else if selected && checkID == mariaDBIntegerNarrowingCheckID {
                expectedType = "int(11)"
            }
            return original.name.utf8.elementsEqual(current.name.utf8) && original.nullable == current.nullable &&
                original.defaultExpression == current.defaultExpression && current.nativeType == expectedType && (!selected || current.unsigned != true)
        }
    }
}
