import Foundation

let structureMariaDBCharsetCapability = "tableStructureMariaDBCharsetConversionV1"
let mariaDBCharsetCheckID = "mariadb-charset-roundtrip"

enum MariaDBStructureCharset: String {
    case utf8mb4, latin1

    var alternate: Self { self == .utf8mb4 ? .latin1 : .utf8mb4 }
    var collation: String { rawValue + "_bin" }

    func change(column: String) -> StructureColumnChange {
        .init(name: column, charset: rawValue, collation: .init(schema: "", name: collation))
    }
}

extension StructureBaseline {
    var hasMariaDBCharsetEvidence: Bool { columns.contains { $0.mariaDBCharset != nil } }

    var mariaDBCharsetColumns: [StructureObservedColumn] {
        guard engine == "mariadb", !target.create, advanced == nil, dependencyProof == true else { return [] }
        let candidates = columns.filter { $0.mariaDBCharset != nil }
        let indexed = (keys ?? []).flatMap(\.columns) + (indexes ?? []).flatMap(\.columns)
        guard candidates.allSatisfy({ column in
            column.mariaDBCharset.flatMap(MariaDBStructureCharset.init(rawValue:)) != nil &&
                column.mariaDBCollationNativeType != nil &&
                (Int(column.nativeType.dropFirst("varchar(".count).dropLast()) ?? 256) <= 255 &&
                !indexed.contains(where: { StructureTarget.sameIdentifier($0, column.name) }) &&
                columns.filter({ StructureTarget.sameIdentifier($0.name, column.name) }).count == 1
        }) else { return [] }
        return candidates
    }
}

extension StructureDraft {
    var mariaDBCharsetChange: StructureColumnChange? {
        guard authoringVersion == 4, mariaDBCreateEngine == nil, let change = mariaDBStandaloneColumnChange,
              let charset = change.charset.flatMap(MariaDBStructureCharset.init(rawValue:)),
              change == charset.change(column: change.name) else { return nil }
        return change
    }

    func mariaDBCharsetColumn(in baseline: StructureBaseline) -> StructureObservedColumn? {
        guard let change = mariaDBCharsetChange, let candidate = baseline.mariaDBCharsetColumns.first(where: {
            StructureTarget.sameIdentifier($0.name, change.name)
        }), candidate.mariaDBCharset.flatMap(MariaDBStructureCharset.init(rawValue:))?.alternate.rawValue == change.charset else { return nil }
        return candidate
    }
}

extension StructurePlan {
    func matchesMariaDBCharset(_ draft: StructureDraft, baseline: StructureBaseline) -> Bool {
        guard draft.allowDestructive == true, let column = draft.mariaDBCharsetColumn(in: baseline),
              let source = column.mariaDBCharset.flatMap(MariaDBStructureCharset.init(rawValue:)),
              target == baseline.target, baselineId.utf8.elementsEqual(baseline.id.utf8), destructive == true,
              !droppedTarget, resultTarget == nil, consequences.count == 1, let consequence = consequences.first,
              consequence.kind == "typeConversion", consequence.object.utf8.elementsEqual((target.table + "." + column.name).utf8),
              consequence.message == "This column changes character set and binary collation. Apply requires exact round-trip representability and verifies the resulting encoded bytes. Future writes use the target character set and may have different comparison and sort order.",
              sql.count == 1, validationChecks.count == 1, let check = validationChecks.first, check.id == mariaDBCharsetCheckID,
              let checkSQL = check.sql, check.unavailableReason == nil else { return false }
        let q = quoteMariaDBStructureIdentifier(target.schema) + "." + quoteMariaDBStructureIdentifier(target.table)
        let name = quoteMariaDBStructureIdentifier(column.name)
        let charset = source.alternate.rawValue
        let native = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(q) MODIFY COLUMN \(name) \(column.nativeType) CHARACTER SET \(charset) COLLATE \(source.alternate.collation) DEFAULT NULL, ALGORITHM=COPY, LOCK=EXCLUSIVE;"
        let validation = "SET STATEMENT lock_wait_timeout=5, max_statement_time=30 FOR\nSELECT CAST(COUNT(*) AS CHAR) FROM \(q) WHERE NOT (BINARY HEX(\(name)) <=> BINARY HEX(CONVERT(CONVERT(\(name) USING \(charset)) USING \(source.rawValue))));"
        return sql[0].utf8.elementsEqual(native.utf8) && checkSQL.utf8.elementsEqual(validation.utf8)
    }
}

func isMariaDBColumnConversionCheck(_ id: String) -> Bool {
    id == mariaDBIntegerNarrowingCheckID || id == mariaDBCharsetCheckID || id == mariaDBVarcharNarrowingCheckID || id == mariaDBDecimalNarrowingCheckID
}
