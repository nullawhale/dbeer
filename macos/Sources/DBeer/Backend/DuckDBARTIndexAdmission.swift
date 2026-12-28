import Foundation

enum DuckDBARTIndexAdmission {
    static let capability = "duckdbARTIndexCreateV1"
    static let limitation = "Create one nonunique ART index on the non-key BIGINT column. The original table and up to 1,000 rows are checked before and after creation."
    static let uniqueAvailable = "Create one ART index on the non-key BIGINT column. All values are distinct, so you can choose UNIQUE. The original table and up to 1,000 rows are checked before and after creation."
    static let uniqueRisk = "The UNIQUE ART index will reject future duplicate values in the non-key BIGINT column."
    static let dropCapability = "duckdbARTIndexDropV1"
    static let dropLimitation = "Remove one nonunique ART index from the non-key BIGINT column. The original table and up to 1,000 rows are checked before and after removal."
    static let uniqueDropLimitation = "Removing this UNIQUE ART index allows duplicate values in the non-key BIGINT column. The original table and up to 1,000 rows are checked before and after removal."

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

    static func validBaselineShape(_ baseline: StructureBaseline, removing: Bool = false) -> Bool {
        guard baseline.engine == "duckdb", target(baseline.target), let catalog = baseline.duckDBCatalog,
              (1...256).contains(catalog.utf8.count), !catalog.utf8.contains(0),
              baseline.duckDBARTIndexTableIdentity.map(StructureBaseline.digest) == true, baseline.duckDBPayloadWidenTableIdentity == nil, baseline.duckDBColumnAppendTableIdentity == nil,
              baseline.duckDBColumnRenameTableIdentity == nil, baseline.duckDBReconstructionTableIdentity == nil,
              baseline.advanced == nil, baseline.dependencyProof == false,
              baseline.mariaDBNumericRebuildAvailable == nil, baseline.mariaDBMixedRebuildAvailable == nil,
              baseline.mariaDBTimestampHistory == nil, baseline.mariaDBTimestampHistoryAppendAvailable == nil else { return false }
        let columns = baseline.columns
        if columns.count > 2 { return validTypedInventory(baseline, removing: removing) }
        guard baseline.limitations == [removing ? dropLimitation : limitation] ||
                baseline.limitations == [removing ? uniqueDropLimitation : uniqueAvailable],
              columns.count == 2, columns[0].name.lowercased() != columns[1].name.lowercased(),
              columns.allSatisfy(isPlainBigIntColumn) else { return false }
        guard let key = baseline.keys?.first, key.name == "PRIMARY", key.kind == "primary", !key.supported,
              key.reference == nil, key.referenceColumns == nil, key.onUpdate == nil, key.onDelete == nil,
              let value = valueColumn(baseline), columns.contains(where: { $0.name == key.columns[0] }),
              let indexes = baseline.indexes, indexes.count <= 1 else { return false }
        guard let index = indexes.first else { return true }
        if removing {
            guard baseline.limitations == [index.unique ? uniqueDropLimitation : dropLimitation] else { return false }
        } else if index.unique && baseline.limitations != [uniqueAvailable] { return false }
        return identifier(index.name) && index == .init(name: index.name, columns: [value], unique: index.unique, supported: false)
    }

    private static func isPlainBigIntColumn(_ column: StructureObservedColumn) -> Bool {
        identifier(column.name) &&
            column == StructureObservedColumn(name: column.name, nativeType: "BIGINT", nullable: false, canModify: false)
    }

    static func draft(name: String, column: String, unique: Bool? = nil) -> StructureDraft {
        .init(columns: [], indexes: [.init(action: "add", name: name, columns: [column], unique: unique)])
    }

    static func validDraft(_ draft: StructureDraft, for baseline: StructureBaseline) -> Bool {
        if baseline.columns.count > 2 { return validTypedDraft(draft, for: baseline) }
        return draft.valid && baseline.indexes == [] && validBaselineShape(baseline) && exactEdit(draft, for: baseline) != nil
    }

    private static func exactEdit(_ draft: StructureDraft, for baseline: StructureBaseline) -> StructureIndexEdit? {
        guard let value = valueColumn(baseline), let edit = draft.indexes?.first, identifier(edit.name),
              edit.unique != true || baseline.limitations == [uniqueAvailable],
              draft == self.draft(name: edit.name, column: value, unique: edit.unique) else { return nil }
        return edit
    }

    static func matchesPlan(_ plan: StructurePlan, _ draft: StructureDraft, _ baseline: StructureBaseline) -> Bool {
        if baseline.columns.count > 2 { return matchesTypedPlan(plan, draft, baseline, removing: false) }
        guard validDraft(draft, for: baseline), let catalog = baseline.duckDBCatalog, let edit = exactEdit(draft, for: baseline),
              let value = valueColumn(baseline), plan.baselineId.utf8.elementsEqual(baseline.id.utf8), plan.target == baseline.target,
              plan.sql.count == 1, plan.risks == [edit.unique == true ? uniqueRisk : limitation], plan.destructive != true,
              plan.resultTarget == nil, !plan.droppedTarget, plan.consequences.isEmpty, plan.validationChecks.isEmpty else { return false }
        func quote(_ identifier: String) -> String { "\"" + identifier.replacingOccurrences(of: "\"", with: "\"\"") + "\"" }
        let target = [catalog, plan.target.schema, plan.target.table].map(quote).joined(separator: ".")
        let prefix = edit.unique == true ? "CREATE UNIQUE INDEX" : "CREATE INDEX"
        let sql = "\(prefix) \(quote(edit.name)) ON \(target) USING ART (\(quote(value)));"
        return plan.sql[0].utf8.elementsEqual(sql.utf8)
    }

    static func observes(_ observed: StructureBaseline, target: StructureTarget, draft: StructureDraft,
                         original: StructureBaseline? = nil) -> Bool {
        if observed.columns.count > 2 { return observesTyped(observed, target, draft, original, removing: false) }
        guard observed.valid, validBaselineShape(observed), observed.target == target,
              let selected = exactEdit(draft, for: observed), let index = observed.indexes?.first,
              index.name.utf8.elementsEqual(selected.name.utf8), index.unique == (selected.unique == true) else { return false }
        guard let original else { return true }
        return validDraft(draft, for: original) && sameTable(original, observed)
    }

    private static func sameTable(_ original: StructureBaseline, _ observed: StructureBaseline) -> Bool {
        original.target == observed.target && original.fingerprint != observed.fingerprint &&
            original.duckDBCatalog?.utf8.elementsEqual(observed.duckDBCatalog?.utf8 ?? "".utf8) == true &&
            original.duckDBARTIndexTableIdentity == observed.duckDBARTIndexTableIdentity &&
            original.columns == observed.columns && original.keys == observed.keys && original.limitations == observed.limitations
    }

    static func dropDraft(name: String) -> StructureDraft {
        .init(columns: [], indexes: [.init(action: "drop", name: name)], allowDestructive: true)
    }

    static func admitsDropLoad(_ baseline: StructureBaseline) -> Bool {
        validBaselineShape(baseline, removing: true) && baseline.indexes?.isEmpty == false
    }

    static func validDropDraft(_ draft: StructureDraft, for baseline: StructureBaseline) -> Bool {
        if baseline.columns.count > 2 { return validTypedDraft(draft, for: baseline, removing: true) }
        guard admitsDropLoad(baseline), let index = baseline.indexes?.first else { return false }
        return draft.valid && draft == dropDraft(name: index.name)
    }

    static func matchesDropPlan(_ plan: StructurePlan, _ draft: StructureDraft, _ baseline: StructureBaseline) -> Bool {
        if baseline.columns.count > 2 { return matchesTypedPlan(plan, draft, baseline, removing: true) }
        guard validDropDraft(draft, for: baseline), let catalog = baseline.duckDBCatalog, let index = baseline.indexes?.first,
              plan.baselineId.utf8.elementsEqual(baseline.id.utf8), plan.target == baseline.target,
              plan.sql.count == 1, plan.risks == [index.unique ? uniqueDropLimitation : dropLimitation], plan.destructive == true,
              plan.resultTarget == nil, !plan.droppedTarget, plan.consequences.isEmpty, plan.validationChecks.isEmpty else { return false }
        func quote(_ identifier: String) -> String { "\"" + identifier.replacingOccurrences(of: "\"", with: "\"\"") + "\"" }
        let qualified = [catalog, plan.target.schema, index.name].map(quote).joined(separator: ".")
        return plan.sql[0].utf8.elementsEqual("DROP INDEX \(qualified);".utf8)
    }

    static func observesDrop(_ observed: StructureBaseline, target: StructureTarget, draft: StructureDraft,
                             original: StructureBaseline?) -> Bool {
        if observed.columns.count > 2 { return observesTyped(observed, target, draft, original, removing: true) }
        guard observed.valid, validBaselineShape(observed, removing: true), observed.target == target,
              observed.indexes == [], let name = draft.indexes?.first?.name, identifier(name),
              draft.valid, draft == dropDraft(name: name) else { return false }
        guard let original else { return true }
        return validDropDraft(draft, for: original) && sameTable(original, observed)
    }
}

enum DuckDBStructureScope: String {
    case table = "structure"
    case artIndex = "duckdbARTIndex"
    case artIndexDrop = "duckdbARTIndexDrop"
    case payloadWiden = "duckdbPayloadWiden"
    case columnAppend = "duckdbColumnAppend"
    case columnRename = "duckdbColumnRename"
    case tableActions = "duckdbTableActions"
    case sequenceCreate = "duckdbSequenceCreate"
    case enumCreate = "duckdbEnumCreate"
    case reconstruction = "duckdbReconstruction"

    var capability: String {
        switch self {
        case .table: DuckDBStructureCreateAdmission.capability
        case .sequenceCreate: DuckDBSequenceCreate.capability
        case .enumCreate: DuckDBEnumCreate.capability
        case .artIndex: DuckDBARTIndexAdmission.capability
        case .artIndexDrop: DuckDBARTIndexAdmission.dropCapability
        case .payloadWiden: DuckDBPayloadWidenAdmission.capability
        case .columnAppend: DuckDBColumnAppendAdmission.capability
        case .columnRename: DuckDBColumnRenameAdmission.capability
        case .tableActions: DuckDBTableActions.capability
        case .reconstruction: DuckDBReconstructionAdmission.capability
        }
    }

    var confirmsOnAssessment: Bool { self == .artIndexDrop || self == .reconstruction || self == .tableActions }

    var dedicatedCapabilities: Set<String> {
        DuckDBStructureCreateAdmission.dedicatedCapabilities
            .subtracting([DuckDBStructureCreateAdmission.capability]).union([capability])
    }

    func target(_ target: StructureTarget) -> Bool {
        switch self {
        case .table, .sequenceCreate, .enumCreate: DuckDBStructureCreateAdmission.target(target)
        case .columnAppend, .columnRename, .reconstruction, .tableActions: DuckDBColumnAppendAdmission.target(target)
        default: DuckDBARTIndexAdmission.target(target)
        }
    }

    func admitsLoad(_ baseline: StructureBaseline) -> Bool {
        guard target(baseline.target), (self == .columnRename) == (baseline.duckDBColumnRenameTableIdentity != nil),
              (self == .reconstruction || self == .tableActions) == (baseline.duckDBReconstructionTableIdentity != nil) else { return false }
        switch self {
        case .table: return DuckDBStructureCreateAdmission.validBaselineShape(baseline)
        case .sequenceCreate: return DuckDBSequenceCreate.validBaseline(baseline)
        case .enumCreate: return DuckDBEnumCreate.validBaseline(baseline)
        case .artIndex:
            return DuckDBARTIndexAdmission.validBaselineShape(baseline) &&
                (baseline.columns.count > 2 ? (baseline.indexes?.count ?? 16) < 16 : baseline.indexes == [])
        case .artIndexDrop: return DuckDBARTIndexAdmission.admitsDropLoad(baseline)
        case .payloadWiden: return DuckDBPayloadWidenAdmission.admitsLoad(baseline)
        case .columnAppend: return DuckDBColumnAppendAdmission.admitsLoad(baseline)
        case .columnRename: return DuckDBColumnRenameAdmission.validBaselineShape(baseline)
        case .tableActions: return DuckDBTableActions.validBaseline(baseline)
        case .reconstruction: return DuckDBReconstructionAdmission.validBaselineShape(baseline)
        }
    }

    func validDraft(_ draft: StructureDraft, for baseline: StructureBaseline, supportsTypedCreate: Bool = false) -> Bool {
        switch self {
        case .table: DuckDBStructureCreateAdmission.validDraft(draft, supportsTypedCreate: supportsTypedCreate)
        case .sequenceCreate: DuckDBSequenceCreate.validBaseline(baseline) && DuckDBSequenceCreate.validIntent(draft, table: baseline.target.table)
        case .enumCreate: DuckDBEnumCreate.validBaseline(baseline) && DuckDBEnumCreate.validIntent(draft, table: baseline.target.table)
        case .artIndex: DuckDBARTIndexAdmission.validDraft(draft, for: baseline)
        case .artIndexDrop: DuckDBARTIndexAdmission.validDropDraft(draft, for: baseline)
        case .payloadWiden: DuckDBPayloadWidenAdmission.validDraft(draft, for: baseline)
        case .columnAppend: DuckDBColumnAppendAdmission.validDraft(draft, for: baseline)
        case .columnRename: DuckDBColumnRenameAdmission.validDraft(draft, for: baseline)
        case .tableActions: DuckDBTableActions.validDraft(draft, for: baseline)
        case .reconstruction: DuckDBReconstructionAdmission.validDraft(draft, for: baseline)
        }
    }

    func matchesPlan(_ plan: StructurePlan, _ draft: StructureDraft, _ baseline: StructureBaseline) -> Bool {
        switch self {
        case .table: DuckDBStructureCreateAdmission.matchesPlan(plan, draft, baseline)
        case .sequenceCreate: DuckDBSequenceCreate.matchesPlan(plan, draft, baseline)
        case .enumCreate: DuckDBEnumCreate.matchesPlan(plan, draft, baseline)
        case .artIndex: DuckDBARTIndexAdmission.matchesPlan(plan, draft, baseline)
        case .artIndexDrop: DuckDBARTIndexAdmission.matchesDropPlan(plan, draft, baseline)
        case .payloadWiden: DuckDBPayloadWidenAdmission.matchesPlan(plan, draft, baseline)
        case .columnAppend: DuckDBColumnAppendAdmission.matchesPlan(plan, draft, baseline)
        case .columnRename: DuckDBColumnRenameAdmission.matchesPlan(plan, draft, baseline)
        case .tableActions: DuckDBTableActions.matchesPlan(plan, draft, baseline)
        case .reconstruction: DuckDBReconstructionAdmission.matchesPlan(plan, draft, baseline)
        }
    }

    func observes(_ observed: StructureBaseline, target: StructureTarget, draft: StructureDraft,
                  original: StructureBaseline? = nil) -> Bool {
        guard (self == .reconstruction || self == .tableActions) == (observed.duckDBReconstructionTableIdentity != nil) else { return false }
        return switch self {
        case .table: DuckDBStructureCreateAdmission.observes(observed, target: target, draft: draft)
        case .sequenceCreate: DuckDBSequenceCreate.observes(observed, target: target, draft: draft)
        case .enumCreate: DuckDBEnumCreate.observes(observed, target: target, draft: draft)
        case .artIndex: DuckDBARTIndexAdmission.observes(observed, target: target, draft: draft, original: original)
        case .artIndexDrop: DuckDBARTIndexAdmission.observesDrop(observed, target: target, draft: draft, original: original)
        case .payloadWiden: DuckDBPayloadWidenAdmission.observes(observed, target: target, draft: draft, original: original)
        case .columnAppend: DuckDBColumnAppendAdmission.observes(observed, target: target, draft: draft, original: original)
        case .columnRename: DuckDBColumnRenameAdmission.observes(observed, target: target, draft: draft, original: original)
        case .tableActions: DuckDBTableActions.observes(observed, target: target, draft: draft, original: original)
        case .reconstruction: DuckDBReconstructionAdmission.observes(observed, target: target, draft: draft, original: original)
        }
    }
}
