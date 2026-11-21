import Foundation

enum DuckDBARTIndexAdmission {
    static let capability = "duckdbARTIndexCreateV1"
    static let limitation = "Create one nonunique ART index on the non-key BIGINT column. The original table and up to 1,000 rows are checked before and after creation."

    static func identifier(_ value: String) -> Bool {
        let bytes = value.utf8
        return (1...63).contains(bytes.count) && bytes.enumerated().allSatisfy { position, byte in
            (65...90).contains(byte) || (97...122).contains(byte) || byte == 95 || position > 0 && (48...57).contains(byte)
        }
    }

    static func target(_ target: StructureTarget) -> Bool {
        target.schema == "main" && !target.create && target.reconcile == nil && identifier(target.table)
    }

    static func valueColumn(_ baseline: StructureBaseline) -> String? {
        guard baseline.keys?.count == 1, let key = baseline.keys?.first, key.columns.count == 1 else { return nil }
        return baseline.columns.first { $0.name != key.columns[0] }?.name
    }

    static func validBaselineShape(_ baseline: StructureBaseline) -> Bool {
        guard baseline.engine == "duckdb", target(baseline.target), let catalog = baseline.duckDBCatalog,
              (1...256).contains(catalog.utf8.count), !catalog.utf8.contains(0),
              baseline.duckDBARTIndexTableIdentity.map(StructureBaseline.digest) == true,
              baseline.advanced == nil, baseline.dependencyProof == false, baseline.limitations == [limitation],
              baseline.mariaDBNumericRebuildAvailable == nil, baseline.mariaDBMixedRebuildAvailable == nil,
              baseline.mariaDBTimestampHistory == nil, baseline.mariaDBTimestampHistoryAppendAvailable == nil else { return false }
        let columns = baseline.columns
        guard columns.count == 2, columns[0].name.lowercased() != columns[1].name.lowercased(),
              columns.allSatisfy(isPlainBigIntColumn) else { return false }
        guard let key = baseline.keys?.first, key.name == "PRIMARY", key.kind == "primary", !key.supported,
              key.reference == nil, key.referenceColumns == nil, key.onUpdate == nil, key.onDelete == nil,
              let value = valueColumn(baseline), columns.contains(where: { $0.name == key.columns[0] }),
              let indexes = baseline.indexes, indexes.count <= 1 else { return false }
        guard let index = indexes.first else { return true }
        return identifier(index.name) && index == .init(name: index.name, columns: [value], unique: false, supported: false)
    }

    private static func isPlainBigIntColumn(_ column: StructureObservedColumn) -> Bool {
        identifier(column.name) &&
            column == StructureObservedColumn(name: column.name, nativeType: "BIGINT", nullable: false, canModify: false)
    }

    static func draft(name: String, column: String, unique: Bool? = nil) -> StructureDraft {
        .init(columns: [], indexes: [.init(action: "add", name: name, columns: [column], unique: unique)])
    }

    static func validDraft(_ draft: StructureDraft, for baseline: StructureBaseline) -> Bool {
        draft.valid && baseline.indexes == [] && validBaselineShape(baseline) && exactEdit(draft, for: baseline) != nil
    }

    private static func exactEdit(_ draft: StructureDraft, for baseline: StructureBaseline) -> StructureIndexEdit? {
        guard let value = valueColumn(baseline), let edit = draft.indexes?.first, identifier(edit.name), edit.unique != true,
              draft == self.draft(name: edit.name, column: value, unique: edit.unique) else { return nil }
        return edit
    }

    static func matchesPlan(_ plan: StructurePlan, _ draft: StructureDraft, _ baseline: StructureBaseline) -> Bool {
        guard validDraft(draft, for: baseline), let catalog = baseline.duckDBCatalog, let edit = exactEdit(draft, for: baseline),
              let value = valueColumn(baseline), plan.baselineId.utf8.elementsEqual(baseline.id.utf8), plan.target == baseline.target,
              plan.sql.count == 1, plan.risks == [limitation], plan.destructive != true,
              plan.resultTarget == nil, !plan.droppedTarget, plan.consequences.isEmpty, plan.validationChecks.isEmpty else { return false }
        func quote(_ identifier: String) -> String { "\"" + identifier.replacingOccurrences(of: "\"", with: "\"\"") + "\"" }
        let target = [catalog, plan.target.schema, plan.target.table].map(quote).joined(separator: ".")
        let sql = "CREATE INDEX \(quote(edit.name)) ON \(target) USING ART (\(quote(value)));"
        return plan.sql[0].utf8.elementsEqual(sql.utf8)
    }

    static func observes(_ observed: StructureBaseline, target: StructureTarget, draft: StructureDraft,
                         original: StructureBaseline? = nil) -> Bool {
        guard observed.valid, validBaselineShape(observed), observed.target == target,
              let selected = exactEdit(draft, for: observed), let index = observed.indexes?.first,
              index.name.utf8.elementsEqual(selected.name.utf8) else { return false }
        guard let original else { return true }
        return original.indexes == [] && original.columns == observed.columns && original.keys == observed.keys &&
            original.duckDBARTIndexTableIdentity == observed.duckDBARTIndexTableIdentity
    }
}

enum DuckDBStructureScope: String {
    case table = "structure"
    case artIndex = "duckdbARTIndex"

    var capability: String {
        self == .table ? DuckDBStructureCreateAdmission.capability : DuckDBARTIndexAdmission.capability
    }

    var dedicatedCapabilities: Set<String> {
        DuckDBStructureCreateAdmission.dedicatedCapabilities
            .subtracting([DuckDBStructureCreateAdmission.capability]).union([capability])
    }

    func target(_ target: StructureTarget) -> Bool {
        self == .table ? DuckDBStructureCreateAdmission.target(target) : DuckDBARTIndexAdmission.target(target)
    }

    func admitsLoad(_ baseline: StructureBaseline) -> Bool {
        target(baseline.target) && (self == .table ? DuckDBStructureCreateAdmission.validBaselineShape(baseline) :
            baseline.indexes == [] && DuckDBARTIndexAdmission.validBaselineShape(baseline))
    }

    func validDraft(_ draft: StructureDraft, for baseline: StructureBaseline) -> Bool {
        self == .table ? DuckDBStructureCreateAdmission.validDraft(draft) : DuckDBARTIndexAdmission.validDraft(draft, for: baseline)
    }

    func matchesPlan(_ plan: StructurePlan, _ draft: StructureDraft, _ baseline: StructureBaseline) -> Bool {
        self == .table ? DuckDBStructureCreateAdmission.matchesPlan(plan, draft, baseline) :
            DuckDBARTIndexAdmission.matchesPlan(plan, draft, baseline)
    }

    func observes(_ observed: StructureBaseline, target: StructureTarget, draft: StructureDraft,
                  original: StructureBaseline? = nil) -> Bool {
        self == .table ? DuckDBStructureCreateAdmission.observes(observed, target: target, draft: draft) :
            DuckDBARTIndexAdmission.observes(observed, target: target, draft: draft, original: original)
    }
}
