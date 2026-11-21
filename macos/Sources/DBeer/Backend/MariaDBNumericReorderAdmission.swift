import Foundation

let structureMariaDBNumericReorderCapability = "tableStructureMariaDBNumericReorderV1"

extension StructureObservedColumn {
    var isMariaDBReorderNumeric: Bool {
        let type = #"\A(?:(?:tinyint|smallint|mediumint|int|bigint)\([0-9]{1,3}\)|decimal\([0-9]{1,2},[0-9]{1,2}\))(?: unsigned)?(?: zerofill)?\z"#
        return charset == nil && collation == nil && nativeType.range(of: type, options: .regularExpression) != nil
    }
}

extension StructureBaseline {
    var admitsMariaDBNumericReorder: Bool {
        let dictionaryName = #"\A[A-Za-z0-9_]{1,64}\z"#
        return engine == "mariadb" && !target.create && advanced == nil && dependencyProof == true && columns.count > 1 &&
            [target.schema, target.table].allSatisfy { $0.range(of: dictionaryName, options: .regularExpression) != nil } &&
            columns.allSatisfy(\.isMariaDBReorderNumeric) && keys?.filter { $0.kind == "primary" }.count == 1 &&
            keys?.first(where: { $0.kind == "primary" })?.columns.count == 1 && keys?.contains { $0.kind == "foreign" } == false
    }
}

extension StructureDraft {
    func mariaDBNumericMoves(in baseline: StructureBaseline) -> [(column: StructureObservedColumn, anchor: String?)] {
        guard baseline.admitsMariaDBNumericReorder else { return [] }
        return mariaDBSingleColumnMoves(in: baseline)
    }

    func mariaDBSingleColumnMoves(in baseline: StructureBaseline) -> [(column: StructureObservedColumn, anchor: String?)] {
        guard authoringVersion == 5, !dropTable, renameTable == nil, reconstruct != true,
              columns.isEmpty, (backfills ?? []).isEmpty, (changes ?? []).isEmpty, (keys ?? []).isEmpty, (indexes ?? []).isEmpty,
              let columnOrder, columnOrder.count == baseline.columns.count else { return [] }
        let original = baseline.columns.map { Data($0.name.utf8) }
        let requested = columnOrder.map { Data($0.utf8) }
        guard original != requested, Set(original).count == original.count, Set(requested) == Set(original) else { return [] }
        let primary = baseline.keys?.first(where: { $0.kind == "primary" })?.columns.first.map { Data($0.utf8) }
        return requested.indices.compactMap { index in
            let name = requested[index]
            guard name != primary, name != original[index], let prior = original.firstIndex(of: name),
                  original.filter({ $0 != name }) == requested.filter({ $0 != name }) else { return nil }
            return (baseline.columns[prior], index == 0 ? nil : columnOrder[index - 1])
        }
    }
}

extension StructurePlan {
    func matchesMariaDBNumericReorder(_ draft: StructureDraft, baseline: StructureBaseline) -> Bool {
        guard draft.allowDestructive == true, target == baseline.target, destructive == true, !droppedTarget, resultTarget == nil,
              sql.count == 1, validationChecks.isEmpty, consequences.count == 1, consequences.first?.kind == "locking" else { return false }
        func quote(_ name: String) -> String { "`" + name.replacingOccurrences(of: "`", with: "``", options: .literal) + "`" }
        let qualified = quote(target.schema) + "." + quote(target.table)
        let statement = sql[0].utf8
        return draft.mariaDBNumericMoves(in: baseline).contains { column, anchor in
            var definition = quote(column.name) + " " + column.nativeType
            if !column.nullable { definition += " NOT NULL" }
            if let value = column.defaultExpression, value != "NULL" {
                let numeric = #"\A-?[0-9]+(?:\.[0-9]+)?\z"#
                guard value.utf8.count <= 128, value.range(of: numeric, options: .regularExpression) != nil else { return false }
                definition += " DEFAULT " + value
            } else if column.nullable { definition += " DEFAULT NULL" }
            let prefix = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(qualified) MODIFY COLUMN \(definition)"
            let suffix = (anchor.map { " AFTER " + quote($0) } ?? " FIRST") + ", FORCE, ALGORITHM=INPLACE, LOCK=NONE;"
            return mariaDBReorderSQL(statement, prefix: prefix, suffix: suffix)
        }
    }
}

func mariaDBReorderSQL(_ statement: String.UTF8View, prefix: String, suffix: String) -> Bool {
    guard statement.count >= prefix.utf8.count + suffix.utf8.count, statement.starts(with: prefix.utf8),
          statement.suffix(suffix.utf8.count).elementsEqual(suffix.utf8) else { return false }
    let options = String(decoding: statement.dropFirst(prefix.utf8.count).dropLast(suffix.utf8.count), as: UTF8.self)
    if options.isEmpty { return true }
    let comment = #"\A COMMENT '(?:[^'\\]|\\[\s\S]|'')*'\z"#
    let literalBackslashes = #"\A COMMENT '(?:[^']|'')*'\z"#
    return options.utf8.count <= 8192 && (options.range(of: comment, options: .regularExpression) != nil ||
        options.range(of: literalBackslashes, options: .regularExpression) != nil)
}
