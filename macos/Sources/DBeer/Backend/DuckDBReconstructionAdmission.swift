import Foundation

enum DuckDBReconstructionAdmission {
    static let capability = "duckdbReconstructionV1"
    static let limitation = "Rebuild a plain table with up to 16 supported scalar columns and an ordered primary key. The proof is limited to 1,000 rows and 8 MiB."
    static let keylessLimitation = "Rebuild a plain table without a primary key. Verify every row including duplicates within 1,000 rows, 16 columns and 8 MiB."
    static let risk = "This rewrites the table in one transaction, changes its native identity, and requires extra disk space. Reload open grids after committing."

    static let conversionRisk = "Changing numeric type can round values permanently. An overflow cancels the entire rebuild."

    static func conversionDraft(name: String, type: StructureDataType) -> StructureDraft {
        .init(columns: [], changes: [.init(name: name, type: type)], allowDestructive: true, authoringVersion: 4)
    }

    static let basicNumericTypes: [DuckDBAppendColumnType] = [.integer, .bigint, .numeric]
    static let numericTypes = basicNumericTypes + [
        .duckdbTinyInt, .duckdbSmallInt, .duckdbUTinyInt, .duckdbUSmallInt,
        .duckdbUInteger, .duckdbUBigInt, .duckdbHugeInt, .duckdbUHugeInt
    ]

    static func requiresExtendedConversion(_ draft: StructureDraft, baseline: StructureBaseline) -> Bool {
        draft.changes?.contains { change in
            guard let type = change.type else { return false }
            return DuckDBAppendColumnType.extendedKind(type.kind) || baseline.columns.contains {
                $0.name.utf8.elementsEqual(change.name.utf8) && DuckDBAppendColumnType.extendedNative($0.nativeType)
            }
        } == true
    }

    static func convertibleColumns(_ baseline: StructureBaseline) -> [StructureObservedColumn] {
        guard let keys = baseline.keys else { return [] }
        let protected = (baseline.duckDBViews ?? []).filter { $0.table.utf8.elementsEqual(baseline.target.table.utf8) }
            .flatMap(\.columns)
        return baseline.columns.filter { column in
            guard column.duckDBGeneratedExpression == nil, !protected.contains(column.name),
                  let native = DuckDBColumnDefinition.type(column.nativeType),
                  let type = DuckDBAppendColumnType(rawValue: native.kind), numericTypes.contains(type) else { return false }
            return !keys.contains { $0.columns.contains { $0.utf8.elementsEqual(column.name.utf8) } }
        }
    }

    static func draft(columnOrder: [String]? = nil) -> StructureDraft {
        .init(columns: [], allowDestructive: true, authoringVersion: 5, columnOrder: columnOrder, reconstruct: true)
    }

    static func backfillDraft(name: String = "", type: StructureDataType = .init(kind: "bigint"),
                              value: String? = nil, source: String? = nil) -> StructureDraft {
        let expression = value.flatMap { input in
            DuckDBAppendColumnType.nativeType(type).flatMap { backfillExpression(input, nativeType: $0, source: source) }
        }
        return backfillDraft(name: name, type: type, expression: expression ?? "")
    }

    private static func backfillDraft(name: String, type: StructureDataType, expression: String) -> StructureDraft {
        .init(columns: [.init(name: name, type: type, nullable: false, default: .init(kind: "none"))],
              allowDestructive: true, authoringVersion: 5, backfills: [.init(column: name, expression: expression)],
              reconstruct: true)
    }

    private static func literalAffixes(nativeType: String) -> (prefix: String, suffix: String) {
        switch nativeType {
        case "VARCHAR": ("system.main.decode(system.main.from_hex('", "'))")
        case "BLOB": ("system.main.from_base64('", "')")
        default: ("CAST('", "' AS \(nativeType))")
        }
    }

    private static func backfillExpression(_ value: String, nativeType: String, source: String?) -> String? {
        guard value.utf8.count <= 4096, let canonical = DuckDBReviewedWriteAdmission.editorValue(
            .init(kind: nativeType == "BLOB" ? "binary" : "text", value: value),
            column: .init(index: 0, name: "", engine: .duckdb, nativeType: nativeType), nullable: false)?.value else { return nil }
        let affixes = literalAffixes(nativeType: nativeType)
        let payload = nativeType == "VARCHAR" ? canonical.utf8.map { String(format: "%02x", $0) }.joined() : canonical
        var expression = affixes.prefix + payload + affixes.suffix
        if let source {
            guard StructureTarget.identifier(source) else { return nil }
            let name = source.replacingOccurrences(of: "\"", with: "\"\"", options: .literal)
            expression = "COALESCE(\"\(name)\", \(expression))"
        }
        return expression.utf8.count <= 4096 ? expression : nil
    }

    static func backfillValue(_ draft: StructureDraft) -> String? {
        parsedBackfill(draft)?.value
    }

    static func parsedBackfill(_ draft: StructureDraft) -> (source: String?, value: String)? {
        guard let column = draft.columns.first, let nativeType = DuckDBAppendColumnType.nativeType(column.type),
              let original = draft.backfills?.first?.expression, original.utf8.count <= 4096 else { return nil }
        var expression = original
        var source: String?
        let prefix = "COALESCE(\""
        if expression.utf8.starts(with: prefix.utf8) {
            guard let end = expression.range(of: "\", ", options: [.literal, .backwards]),
                  expression.hasSuffix(")"), expression.utf8[..<end.lowerBound].count > prefix.utf8.count else { return nil }
            source = String(decoding: expression.utf8[..<end.lowerBound].dropFirst(prefix.utf8.count), as: UTF8.self)
                .replacingOccurrences(of: "\"\"", with: "\"", options: .literal)
            expression = String(expression[end.upperBound...].dropLast())
        }
        let affixes = literalAffixes(nativeType: nativeType)
        guard expression.hasPrefix(affixes.prefix), expression.hasSuffix(affixes.suffix),
              expression.utf8.count >= affixes.prefix.utf8.count + affixes.suffix.utf8.count else { return nil }
        var value = String(expression.dropFirst(affixes.prefix.count).dropLast(affixes.suffix.count))
        if nativeType == "VARCHAR" {
            let hex = Array(value.utf8)
            guard hex.count.isMultiple(of: 2) else { return nil }
            var bytes = Data()
            for offset in stride(from: 0, to: hex.count, by: 2) {
                guard let byte = UInt8(String(decoding: hex[offset...offset + 1], as: UTF8.self), radix: 16) else { return nil }
                bytes.append(byte)
            }
            guard let text = String(data: bytes, encoding: .utf8) else { return nil }
            value = text
        }
        guard backfillExpression(value, nativeType: nativeType, source: source)?.utf8.elementsEqual(original.utf8) == true else { return nil }
        return (source, value)
    }

    static func admitsBackfill(_ baseline: StructureBaseline) -> Bool {
        baseline.columns.count < DuckDBStructureCreateAdmission.maximumColumns
    }

    static func folded(_ name: String) -> [UInt8] {
        name.utf8.map { (65...90).contains($0) ? $0 + 32 : $0 }
    }

    private static func stage(for id: String) -> String? {
        guard id.utf8.count == 48, id.utf8.allSatisfy({ (48...57).contains($0) || (97...102).contains($0) }) else { return nil }
        return "__dbeer_rebuild_" + id
    }

    static func validBaselineShape(_ baseline: StructureBaseline) -> Bool {
        let columns = baseline.columns
        guard baseline.engine == "duckdb", DuckDBColumnAppendAdmission.target(baseline.target), stage(for: baseline.id) != nil,
              let catalog = baseline.duckDBCatalog, (1...256).contains(catalog.utf8.count), !catalog.utf8.contains(0),
              baseline.duckDBReconstructionTableIdentity.map(StructureBaseline.digest) == true,
              baseline.duckDBColumnRenameTableIdentity == nil, baseline.duckDBColumnAppendTableIdentity == nil,
              baseline.duckDBPayloadWidenTableIdentity == nil, baseline.duckDBARTIndexTableIdentity == nil,
              baseline.advanced == nil, baseline.dependencyProof == false,
              baseline.mariaDBNumericRebuildAvailable == nil, baseline.mariaDBMixedRebuildAvailable == nil,
              baseline.mariaDBTimestampHistory == nil, baseline.mariaDBTimestampHistoryAppendAvailable == nil,
              let indexes = baseline.indexes, validIndexes(indexes, columns: columns),
              validViews(baseline), baseline.duckDBComments?.valid(columnCount: columns.count) != false,
              (1...16).contains(columns.count) else { return false }
        guard let keys = baseline.keys, baseline.limitations == [keys.first?.kind == "primary" ? limitation : keylessLimitation] else { return false }
        return DuckDBColumnDefinition.validObservation(columns, keys: keys, table: baseline.target.table)
    }

    static func validTableDefinition(columns: [StructureObservedColumn], keys: [StructureKey], table: String) -> Bool {
        guard (1...16).contains(columns.count), Set(columns.map { folded($0.name) }).count == columns.count,
              validSecondaryKeys(keys, columns: columns, tableName: table), columns.allSatisfy({
                  StructureTarget.identifier($0.name) && DuckDBAppendColumnType.admitsNativeType($0.nativeType) &&
                      $0 == .init(name: $0.name, nativeType: $0.nativeType, nullable: $0.nullable, canModify: false)
              }) else { return false }
        guard let key = keys.first, key.kind == "primary" else { return true }
        let primaryNames = Set(key.columns.map { Data($0.utf8) })
        let requiredNames = Set(columns.filter { !$0.nullable }.map { Data($0.name.utf8) })
        return !key.columns.isEmpty &&
            key == .init(kind: "primary", name: "PRIMARY", columns: key.columns, supported: false) &&
            primaryNames.count == key.columns.count && primaryNames.isSubset(of: requiredNames)
    }

    static func validDraftShape(_ draft: StructureDraft) -> Bool {
        if draft.keys != nil { return keyEdit(draft) != nil }
        guard draft.valid else { return false }
        if draft.authoringVersion == 4 { return validColumnDraft(draft) }
        if let column = draft.columns.first, let expression = draft.backfills?.first?.expression {
            return draft == backfillDraft(name: column.name, type: column.type, expression: expression) && backfillValue(draft) != nil
        }
        return draft == self.draft(columnOrder: draft.columnOrder) &&
            (draft.columnOrder.map { (2...16).contains($0.count) } ?? true)
    }

    static func validDraft(_ draft: StructureDraft, for baseline: StructureBaseline) -> Bool {
        guard validBaselineShape(baseline), let keys = baseline.keys, validDraftShape(draft) else { return false }
        if draft.keys != nil { return resultingKeys(baseline, draft) != nil }
        if keys.contains(where: { $0.kind != "primary" }), draft.columnOrder == nil, draft.columns.isEmpty, draft.changes == nil { return false }
        if draft.authoringVersion == 4 { return projectedMetadata(baseline, draft: draft) != nil }
        if let column = draft.columns.first {
            if let source = parsedBackfill(draft)?.source {
                guard baseline.columns.contains(where: {
                    $0.name.utf8.elementsEqual(source.utf8) && $0.nativeType == DuckDBAppendColumnType.nativeType(column.type)
                }) else { return false }
            }
            return admitsBackfill(baseline) && !baseline.columns.contains { folded($0.name) == folded(column.name) }
        }
        guard let order = draft.columnOrder else { return true }
        let proposed = order.map { Data($0.utf8) }
        let current = baseline.columns.map { Data($0.name.utf8) }
        return proposed.count == current.count && proposed != current && Set(proposed) == Set(current)
    }

    private static func backfilledColumn(_ draft: StructureDraft) -> StructureObservedColumn? {
        guard draft.reconstruct == true, let column = draft.columns.first, let type = DuckDBAppendColumnType.nativeType(column.type) else { return nil }
        return .init(name: column.name, nativeType: type, nullable: false, canModify: false)
    }

    static func orderedColumns(_ baseline: StructureBaseline, draft: StructureDraft) -> [StructureObservedColumn] {
        if let column = backfilledColumn(draft) { return baseline.columns + [column] }
        if draft.authoringVersion == 4 { return columnProjection(baseline, draft)?.columns ?? [] }
        guard let order = draft.columnOrder else { return baseline.columns }
        // The caller already matched the draft as an exact permutation.
        let byName = Dictionary(uniqueKeysWithValues: baseline.columns.map { (Data($0.name.utf8), $0) })
        return order.compactMap { byName[Data($0.utf8)] }
    }

    static func matchesPlan(_ plan: StructurePlan, _ draft: StructureDraft, _ baseline: StructureBaseline) -> Bool {
        guard validDraft(draft, for: baseline), let catalog = baseline.duckDBCatalog, let stage = stage(for: baseline.id),
              let keys = resultingKeys(baseline, draft), plan.baselineId.utf8.elementsEqual(baseline.id.utf8),
              plan.target == baseline.target, plan.sql.count == 1, plan.risks == risks(draft), plan.destructive == true,
              plan.resultTarget == nil, !plan.droppedTarget, plan.consequences.isEmpty,
              matchesChecks(plan, draft, baseline) else { return false }
        func quote(_ name: String) -> String { "\"" + name.replacingOccurrences(of: "\"", with: "\"\"", options: .literal) + "\"" }
        let source = [catalog, plan.target.schema, plan.target.table].map(quote).joined(separator: ".")
        let staging = [catalog, plan.target.schema, stage].map(quote).joined(separator: ".")
        let columns = orderedColumns(baseline, draft: draft)
        let recipes = columns.compactMap(DuckDBColumnDefinition.storedColumn)
        var definitions = recipes.compactMap { DuckDBColumnDefinition.sql($0, in: recipes) }
        guard definitions.count == columns.count,
              let metadata = metadataStatements(baseline, draft: draft, target: source, columns: columns) else { return false }
        guard let constraints = DuckDBStructureCreateAdmission.definitions(keys, quote: quote) else { return false }
        definitions.append(contentsOf: constraints)
        let names = columns.filter { $0.duckDBGeneratedExpression == nil }.map { quote($0.name) }
        guard !names.isEmpty else { return false }
        let projection = names.joined(separator: ", ")
        var expressions = names
        if draft.authoringVersion == 4 {
            guard let edits = columnProjection(baseline, draft) else { return false }
            expressions = edits.expressions(quote: quote)
        } else if let fill = draft.backfills?.first {
            expressions[expressions.count - 1] = fill.expression
        }
        let selection = expressions.joined(separator: ", ")
        let sql = ([
            "CREATE TABLE \(staging) (\(definitions.joined(separator: ", ")));",
            "INSERT INTO \(staging) (\(projection)) SELECT \(selection) FROM \(source);",
            "DROP TABLE \(source) RESTRICT;",
            "ALTER TABLE \(staging) RENAME TO \(quote(plan.target.table));"
        ] + metadata).joined(separator: "\n")
        return plan.sql[0].utf8.elementsEqual(sql.utf8)
    }

    static func observes(_ observed: StructureBaseline, target: StructureTarget, draft: StructureDraft,
                         original: StructureBaseline?) -> Bool {
        guard observed.valid, validBaselineShape(observed), observed.target == target, validDraftShape(draft) else { return false }
        if let order = draft.columnOrder, order.map({ Data($0.utf8) }) != observed.columns.map({ Data($0.name.utf8) }) {
            return false
        }
        if draft.authoringVersion == 4 && !observesColumnEdits(draft, in: observed) { return false }
        if let appended = backfilledColumn(draft) {
            guard let final = observed.columns.last, observed.columns.count > 1,
                  StructureTarget.intentBytes(final) == StructureTarget.intentBytes(appended),
                  observed.keys?.contains(where: { key in key.columns.contains { StructureTarget.sameIdentifier($0, appended.name) } }) == false else {
                return false
            }
        }
        if let edit = keyEdit(draft), !observesEditedKey(edit, in: observed) { return false }
        // The workspace callback also receives an outcome already checked against the original baseline.
        guard let original else { return true }
        guard validDraft(draft, for: original), let metadata = projectedMetadata(original, draft: draft) else { return false }
        return original.target == observed.target &&
            StructureTarget.intentBytes(metadata.indexes) == StructureTarget.intentBytes(observed.indexes) &&
            StructureTarget.intentBytes(metadata.comments) == StructureTarget.intentBytes(observed.duckDBComments) &&
            original.duckDBViews == observed.duckDBViews &&
            original.duckDBReconstructionTableIdentity != observed.duckDBReconstructionTableIdentity &&
            original.duckDBCatalog?.utf8.elementsEqual(observed.duckDBCatalog?.utf8 ?? "".utf8) == true &&
            original.fingerprint != observed.fingerprint &&
            StructureTarget.intentBytes(orderedColumns(original, draft: draft)) == StructureTarget.intentBytes(observed.columns) &&
            StructureTarget.intentBytes(resultingKeys(original, draft)) == StructureTarget.intentBytes(observed.keys)
    }
}
