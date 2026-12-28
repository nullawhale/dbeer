import Foundation

enum DuckDBAppendColumnType: String, CaseIterable {
    case bigint, integer, boolean, text, blob, numeric

    case duckdbTinyInt, duckdbSmallInt, duckdbUTinyInt, duckdbUSmallInt, duckdbUInteger, duckdbUBigInt
    case duckdbHugeInt, duckdbUHugeInt, duckdbUUID, duckdbDate, duckdbTime, duckdbTimeNS
    case duckdbTimestampS, duckdbTimestampMS, duckdbTimestamp, duckdbTimestampNS

    static func extendedKind(_ kind: String) -> Bool {
        kind.hasPrefix("duckdb") && Self(rawValue: kind) != nil
    }

    static func extendedNative(_ type: String) -> Bool {
        extendedNames.contains(type)
    }

    private static let extendedNames = Set(allCases.filter { extendedKind($0.rawValue) }.map(\.label))

    var label: String {
        switch self {
        case .text: "VARCHAR"
        case .numeric: "DECIMAL"
        case .duckdbTinyInt: "TINYINT"
        case .duckdbSmallInt: "SMALLINT"
        case .duckdbUTinyInt: "UTINYINT"
        case .duckdbUSmallInt: "USMALLINT"
        case .duckdbUInteger: "UINTEGER"
        case .duckdbUBigInt: "UBIGINT"
        case .duckdbHugeInt: "HUGEINT"
        case .duckdbUHugeInt: "UHUGEINT"
        case .duckdbUUID: "UUID"
        case .duckdbDate: "DATE"
        case .duckdbTime: "TIME"
        case .duckdbTimeNS: "TIME_NS"
        case .duckdbTimestampS: "TIMESTAMP_S"
        case .duckdbTimestampMS: "TIMESTAMP_MS"
        case .duckdbTimestamp: "TIMESTAMP"
        case .duckdbTimestampNS: "TIMESTAMP_NS"
        default: rawValue.uppercased()
        }
    }

    var initialType: StructureDataType {
        self == .numeric ? .init(kind: rawValue, precision: 18, scale: 3) : .init(kind: rawValue)
    }

    static func nativeType(_ type: StructureDataType) -> String? {
        guard type.valid, let kind = Self(rawValue: type.kind) else { return nil }
        guard kind == .numeric else { return kind.label }
        guard let precision = type.precision, precision <= 38 else { return nil }
        return "DECIMAL(\(precision),\(type.scale ?? 0))"
    }

    static func admitsNativeType(_ nativeType: String) -> Bool {
        if allCases.contains(where: { $0 != .numeric && $0.label == nativeType }) { return true }
        guard nativeType.hasPrefix("DECIMAL("), nativeType.hasSuffix(")") else { return false }
        let parts = nativeType.dropFirst("DECIMAL(".count).dropLast().split(separator: ",")
        guard parts.count == 2, let precision = Int(parts[0]), let scale = Int(parts[1]) else { return false }
        return self.nativeType(.init(kind: "numeric", precision: precision, scale: scale)) == nativeType
    }
}

enum DuckDBColumnAppendAdmission {
    static let capability = "duckdbColumnAppendV1"
    static let limitation = "Append one nullable scalar column with no default to a plain two-column BIGINT table."
    private static let originalLimitation = "Append one nullable BIGINT column with no default to a plain two-column table."
    static let risk = "Existing rows receive NULL in the new column. Apply verifies the original table and exact values."
    private static let originalRisk = risk + " BIGINT Grid editing is unavailable after the append."

    static func target(_ target: StructureTarget) -> Bool {
        target.schema == "main" && StructureTarget.identifier(target.table) && !target.create && target.reconcile == nil
    }

    private static func folded(_ name: String) -> [UInt8] {
        name.utf8.map { (65...90).contains($0) ? $0 + 32 : $0 }
    }

    static func validBaselineShape(_ baseline: StructureBaseline) -> Bool {
        let columns = baseline.columns
        guard baseline.engine == "duckdb", target(baseline.target),
              let catalog = baseline.duckDBCatalog, (1...256).contains(catalog.utf8.count), !catalog.utf8.contains(0),
              baseline.duckDBColumnAppendTableIdentity.map(StructureBaseline.digest) == true,
              baseline.duckDBPayloadWidenTableIdentity == nil, baseline.duckDBARTIndexTableIdentity == nil,
              baseline.advanced == nil, baseline.dependencyProof == false,
              baseline.mariaDBNumericRebuildAvailable == nil, baseline.mariaDBMixedRebuildAvailable == nil,
              baseline.mariaDBTimestampHistory == nil, baseline.mariaDBTimestampHistoryAppendAvailable == nil,
              (baseline.limitations == [limitation] || baseline.limitations == [originalLimitation]),
              baseline.indexes == [], (2...3).contains(columns.count),
              Set(columns.map { folded($0.name) }).count == columns.count,
              let keys = baseline.keys, keys.count == 1, let key = keys.first, key.columns.count == 1, let primary = key.columns.first,
              key == .init(kind: "primary", name: "PRIMARY", columns: [primary], supported: false),
              columns.prefix(2).contains(where: { StructureTarget.sameIdentifier($0.name, primary) }) else { return false }
        return columns.enumerated().allSatisfy { index, column in
            StructureTarget.identifier(column.name) && (column.nativeType == "BIGINT" ||
                index == 2 && baseline.limitations == [limitation] && DuckDBAppendColumnType.admitsNativeType(column.nativeType)) &&
                column == .init(name: column.name, nativeType: column.nativeType,
                    nullable: !StructureTarget.sameIdentifier(column.name, primary), canModify: false)
        }
    }

    static func draft(name: String, type: StructureDataType = .init(kind: "bigint")) -> StructureDraft {
        .init(columns: [.init(name: name, type: type, nullable: true, default: .init(kind: "none"))])
    }

    static func admitsLoad(_ baseline: StructureBaseline) -> Bool {
        baseline.columns.count == 2 && validBaselineShape(baseline)
    }

    static func validDraft(_ draft: StructureDraft, for baseline: StructureBaseline) -> Bool {
        guard admitsLoad(baseline), validIntent(draft), let column = draft.columns.first,
              let nativeType = DuckDBAppendColumnType.nativeType(column.type),
              (nativeType == "BIGINT" || baseline.limitations == [limitation]) else { return false }
        return !baseline.columns.contains { folded($0.name) == folded(column.name) }
    }

    static func validIntent(_ draft: StructureDraft) -> Bool {
        guard let column = draft.columns.first, draft.valid, DuckDBAppendColumnType.nativeType(column.type) != nil else { return false }
        return draft == self.draft(name: column.name, type: column.type)
    }

    static func statement(_ draft: StructureDraft, baseline: StructureBaseline) -> String? {
        guard validDraft(draft, for: baseline), let catalog = baseline.duckDBCatalog, let column = draft.columns.first,
              let nativeType = DuckDBAppendColumnType.nativeType(column.type) else { return nil }
        func quote(_ name: String) -> String { "\"" + name.replacingOccurrences(of: "\"", with: "\"\"") + "\"" }
        let qualified = [catalog, baseline.target.schema, baseline.target.table].map(quote).joined(separator: ".")
        return "ALTER TABLE \(qualified) ADD COLUMN \(quote(column.name)) \(nativeType);"
    }

    static func matchesPlan(_ plan: StructurePlan, _ draft: StructureDraft, _ baseline: StructureBaseline) -> Bool {
        guard let expected = statement(draft, baseline: baseline),
              plan.baselineId.utf8.elementsEqual(baseline.id.utf8), plan.target == baseline.target,
              plan.sql.count == 1, plan.risks == [risk] || plan.risks == [originalRisk], plan.destructive != true, plan.resultTarget == nil,
              !plan.droppedTarget, plan.consequences.isEmpty, plan.validationChecks.isEmpty else { return false }
        return plan.sql[0].utf8.elementsEqual(expected.utf8)
    }

    static func observes(_ observed: StructureBaseline, target: StructureTarget, draft: StructureDraft,
                         original: StructureBaseline?) -> Bool {
        guard observed.valid, validBaselineShape(observed), observed.target == target, observed.columns.count == 3,
              let column = draft.columns.first, DuckDBAppendColumnType.nativeType(column.type) == observed.columns[2].nativeType,
              StructureTarget.sameIdentifier(column.name, observed.columns[2].name) else { return false }
        guard let original else {
            // The workspace callback receives an outcome already matched against the original baseline.
            var prefix = observed
            prefix.columns.removeLast()
            return validDraft(draft, for: prefix)
        }
        guard validDraft(draft, for: original), original.target == observed.target, original.fingerprint != observed.fingerprint,
              original.duckDBColumnAppendTableIdentity == observed.duckDBColumnAppendTableIdentity,
              original.duckDBCatalog?.utf8.elementsEqual(observed.duckDBCatalog?.utf8 ?? "".utf8) == true else { return false }
        return StructureTarget.intentBytes(original.columns) == StructureTarget.intentBytes(Array(observed.columns.prefix(2))) &&
            StructureTarget.intentBytes(original.keys) == StructureTarget.intentBytes(observed.keys)
    }
}
