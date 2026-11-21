import Foundation

let structureMariaDBVirtualExpressionCapability = "tableStructureMariaDBVirtualExpressionV1"

extension StructureObservedColumn {
    var mariaDBVirtualIntegerType: String? {
        let pattern = #"\A(?:int|bigint)\([1-9][0-9]{0,2}\)\z"#
        guard nativeType.range(of: pattern, options: .regularExpression) != nil,
              let width = nativeType.split(separator: "(").last?.dropLast(), UInt8(width) != nil else { return nil }
        return nativeType
    }
}

extension StructureBaseline {
    var hasMariaDBVirtualExpressionEvidence: Bool { columns.contains { $0.mariaDBVirtualExpression != nil } }

    var mariaDBVirtualExpressionColumn: StructureObservedColumn? {
        let columnsWithEvidence = columns.filter { $0.mariaDBVirtualExpression != nil }
        guard engine == "mariadb", !target.create, advanced == nil, dependencyProof == true,
              (keys ?? []).isEmpty, (indexes ?? []).isEmpty, columnsWithEvidence.count == 1,
              let column = columnsWithEvidence.first, column.nullable, column.mariaDBVirtualIntegerType != nil,
              let expression = column.mariaDBVirtualExpression,
              permitsMariaDBVirtualExpression(expression, target: column.name) else { return nil }
        return column
    }

    func permitsMariaDBVirtualExpression(_ expression: String, target: String) -> Bool {
        guard !expression.isEmpty, expression.utf8.count <= 4096, !expression.contains("\0") else { return false }
        let pattern = #"[ \t\r\n]+|[0-9]+|`(?:[^`\\]|``)+`|[+*()]|-(?!-)"#
        guard let lexer = try? NSRegularExpression(pattern: pattern) else { return false }
        let input = expression as NSString
        let tokens = lexer.matches(in: expression, range: NSRange(location: 0, length: input.length))
        var offset = 0
        var depth = 0
        var count = 0
        var wantsValue = true
        for token in tokens {
            guard token.range.location == offset else { return false }
            offset = NSMaxRange(token.range)
            let text = input.substring(with: token.range)
            if text.utf8.allSatisfy({ [9, 10, 13, 32].contains($0) }) { continue }
            count += 1
            switch text {
            case "(" where wantsValue: depth += 1
            case ")" where !wantsValue && depth > 0: depth -= 1
            case "+", "-": wantsValue = true
            case "*" where !wantsValue: wantsValue = true
            default:
                guard wantsValue else { return false }
                if text.utf8.first == 96 {
                    let name = String(decoding: text.utf8.dropFirst().dropLast(), as: UTF8.self)
                        .replacingOccurrences(of: "``", with: "`", options: .literal)
                    guard !StructureTarget.sameIdentifier(name, target),
                          columns.contains(where: { StructureTarget.sameIdentifier(name, $0.name) }) else { return false }
                } else {
                    guard UInt64(text) != nil else { return false }
                }
                wantsValue = false
            }
        }
        return offset == input.length && (1...128).contains(count) && !wantsValue && depth == 0
    }
}

extension StructureDraft {
    var mariaDBVirtualExpressionChange: StructureColumnChange? {
        guard authoringVersion == 2, mariaDBCreateEngine == nil, let change = mariaDBStandaloneColumnChange,
              let generated = change.generated, generated.storage == "virtual",
              change == .init(name: change.name, generated: generated) else { return nil }
        return change
    }

    func mariaDBVirtualExpressionColumn(in baseline: StructureBaseline) -> StructureObservedColumn? {
        guard let change = mariaDBVirtualExpressionChange, let expression = change.generated?.expression,
              let column = baseline.mariaDBVirtualExpressionColumn, StructureTarget.sameIdentifier(change.name, column.name),
              column.mariaDBVirtualExpression?.utf8.elementsEqual(expression.utf8) == false,
              baseline.permitsMariaDBVirtualExpression(expression, target: column.name) else { return nil }
        return column
    }
}

extension StructurePlan {
    func matchesMariaDBVirtualExpression(_ draft: StructureDraft, baseline: StructureBaseline) -> Bool {
        guard let column = draft.mariaDBVirtualExpressionColumn(in: baseline), let type = column.mariaDBVirtualIntegerType,
              let expression = draft.mariaDBVirtualExpressionChange?.generated?.expression,
              target == baseline.target, baselineId.utf8.elementsEqual(baseline.id.utf8),
              destructive == true, !droppedTarget, resultTarget == nil, validationChecks.isEmpty,
              sql.count == 1, consequences.count == 1, let consequence = consequences.first,
              consequence.kind == "valueGeneration",
              consequence.object.utf8.elementsEqual((target.table + "." + column.name).utf8) else { return false }
        let quote = { (identifier: String) in "`" + identifier.replacingOccurrences(of: "`", with: "``", options: .literal) + "`" }
        let qualified = quote(target.schema) + "." + quote(target.table)
        let expected = "SET STATEMENT lock_wait_timeout=5 FOR\nALTER TABLE \(qualified) MODIFY COLUMN \(quote(column.name)) \(type.uppercased()) GENERATED ALWAYS AS ((\(expression))) VIRTUAL, ALGORITHM=INSTANT, LOCK=NONE;"
        return sql[0].utf8.elementsEqual(expected.utf8)
    }
}
