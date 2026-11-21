import Foundation

let structureMariaDBSignednessCapability = "tableStructureMariaDBSignednessV1"

extension StructureObservedColumn {
    var mariaDBSignednessNativeType: String? {
        guard let unsigned, charset == nil, collation == nil,
              nativeType.hasSuffix(" unsigned") == unsigned else { return nil }
        let type = unsigned ? String(nativeType.dropLast(" unsigned".count)) : nativeType
        let pattern = #"\A(?:int|bigint)\([1-9][0-9]{0,2}\)\z"#
        guard type.range(of: pattern, options: .regularExpression) != nil,
              let width = type.split(separator: "(").last?.dropLast(), UInt8(width) != nil else { return nil }
        return type
    }
}

extension StructureBaseline {
    var admitsMariaDBSignedness: Bool {
        engine == "mariadb" && !target.create && advanced == nil && dependencyProof == true &&
            columns.allSatisfy { $0.charset == nil && $0.collation == nil && ($0.unsigned == nil || $0.mariaDBSignednessNativeType != nil) }
    }
}

extension StructureColumnChange {
    var isMariaDBSignednessOnly: Bool { self == .init(name: name, unsigned: unsigned) }
}

extension StructureDraft {
    var mariaDBStandaloneColumnChange: StructureColumnChange? {
        guard !dropTable, renameTable == nil, !requiresReconstructionAuthoring, columns.isEmpty,
              (keys ?? []).isEmpty, (indexes ?? []).isEmpty, changes?.count == 1 else { return nil }
        return changes?.first
    }

    func mariaDBSignednessColumn(in baseline: StructureBaseline) -> StructureObservedColumn? {
        guard authoringVersion == 4, let change = mariaDBStandaloneColumnChange, change.isMariaDBSignednessOnly,
              let unsigned = change.unsigned, baseline.admitsMariaDBSignedness,
              let column = baseline.columns.first(where: { StructureTarget.sameIdentifier($0.name, change.name) }),
              let source = column.unsigned, source != unsigned else { return nil }
        return column
    }
}

extension StructurePlan {
    func matchesMariaDBSignedness(_ draft: StructureDraft, baseline: StructureBaseline) -> Bool {
        guard draft.allowDestructive == true, let column = draft.mariaDBSignednessColumn(in: baseline),
              let unsigned = draft.mariaDBStandaloneColumnChange?.unsigned, let type = column.mariaDBSignednessNativeType,
              target == baseline.target, destructive == true, !droppedTarget, resultTarget == nil,
              sql.count == 1, consequences.count == 1, let consequence = consequences.first,
              consequence.kind == "typeConversion", consequence.object.utf8.elementsEqual((target.table + "." + column.name).utf8),
              validationChecks.count == 1, let check = validationChecks.first, check.id == "mariadb-signedness-range" else { return false }
        let quote = { (identifier: String) in "`" + identifier.replacingOccurrences(of: "`", with: "``", options: .literal) + "`" }
        let qualified = quote(target.schema) + "." + quote(target.table)
        let name = quote(column.name)
        let bound = unsigned ? " < 0" : type.hasPrefix("bigint") ? " > 9223372036854775807" : " > 2147483647"
        let count = "SET STATEMENT lock_wait_timeout=5, max_statement_time=30 FOR\nSELECT CAST(COUNT(*) AS CHAR) FROM \(qualified) WHERE CAST(\(name) AS DECIMAL(20,0))\(bound);"
        guard check.sql?.utf8.elementsEqual(count.utf8) == true else { return false }
        let prefix = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(qualified) MODIFY COLUMN \(name) \(type)\(unsigned ? " UNSIGNED" : "")"
        let suffix = ", ALGORITHM=COPY, LOCK=EXCLUSIVE;"
        let bytes = sql[0].utf8
        guard bytes.count >= prefix.utf8.count + suffix.utf8.count, bytes.starts(with: prefix.utf8),
              bytes.suffix(suffix.utf8.count).elementsEqual(suffix.utf8) else { return false }
        let options = String(decoding: bytes.dropFirst(prefix.utf8.count).dropLast(suffix.utf8.count), as: UTF8.self)
        let nullability = column.nullable ? " DEFAULT NULL" : " NOT NULL"
        guard options.hasPrefix(nullability) else { return false }
        let comment = String(options.dropFirst(nullability.count))
        if comment.isEmpty { return true }
        guard comment.utf8.count <= 8192 else { return false }
        // SHOW CREATE uses single-quoted comments with the owner's SQL-mode escaping.
        let quotedComment = #"\A COMMENT '(?:[^'\\]|\\[\s\S]|'')*'\z"#
        let literalBackslashes = #"\A COMMENT '(?:[^']|'')*'\z"#
        return comment.range(of: quotedComment, options: .regularExpression) != nil ||
            comment.range(of: literalBackslashes, options: .regularExpression) != nil
    }
}
