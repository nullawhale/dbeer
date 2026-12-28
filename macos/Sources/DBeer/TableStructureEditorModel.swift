import Combine
import Foundation

struct TableStructureExecutionReview: Identifiable, Sendable {
    var outcome: StructureOutcome
    let plan: StructurePlan
    let draft: StructureDraft
    var validation: StructureValidationOutcome? = nil
    var duckDBEvidence: DuckDBStructureEvidence? = nil
    var id: String { outcome.executionId }
}

struct TableStructureOutcomeRecord {
    let profileID: UUID
    let schema: String
    let table: String
    var review: TableStructureExecutionReview
    var outcome: StructureOutcome { review.outcome }
    func matchesTable(schema: String, table: String) -> Bool {
        guard StructureTarget.sameIdentifier(self.schema, schema) else { return false }
        return StructureTarget.sameIdentifier(self.table, table) ||
            ["applied", "outcomeUnknown"].contains(review.outcome.state) && review.plan.resultTarget.map { StructureTarget.sameIdentifier($0.table, table) } == true
    }
}

@MainActor
final class TableStructureEditorModel: ObservableObject, Identifiable {
    let id = UUID()
    let profile: SavedConnection
    let schema: String
    private let originalCreate: Bool
    let duckDBStructureScope: DuckDBStructureScope?
    private let supportsTypedDuckDBCreate: () -> Bool
    private let supportsDuckDBColumnDefinitions: () -> Bool
    private let supportsDuckDBRebuildMetadata: () -> Bool
    private let supportsDuckDBRebuildChecks: () -> Bool
    private let supportsDuckDBARTExpressions: () -> Bool
    @Published private(set) var closing = false
    @Published private(set) var create: Bool
    @Published var table: String { didSet { if !StructureTarget.sameIdentifier(table, oldValue) { baseline = nil; preview = nil; validation = nil } } }
    @Published var draft = StructureDraft(columns: [TableStructureEditorModel.emptyColumn]) {
        didSet {
            duckDBCreateKeyOrder = nil
            duckDBBackfillRawValue = nil
            duckDBBackfillRawSource = nil
            let needsVersionFour = (profile.engine == .mariadb && draft.isMariaDBNativeStorageAppend) ||
                (isDuckDBReconstruction && draft.authoringVersion == 4)
            let explicitCreate = isDuckDBCreate && draft.authoringVersion == 2
            let required = needsVersionFour ? 4 : (explicitCreate ? 2 : draft.minimumAuthoringVersion)
            if draft.authoringVersion != required {
                var normalized = draft; normalized.authoringVersion = required; draft = normalized
            }
            preview = nil
            validation = nil
        }
    }
    @Published private(set) var baseline: StructureBaseline?
    @Published private(set) var validation: StructureValidationOutcome?
    @Published private(set) var preview: StructurePlan?
    @Published private(set) var operationSupport: OperationSupport?
    @Published private(set) var outcome: StructureOutcome?
    @Published private(set) var history: [StructureOutcome]
    @Published private(set) var outcomeReview: TableStructureExecutionReview?
    @Published private(set) var historyReviews: [TableStructureExecutionReview]
    @Published private(set) var isBusy = false
    @Published private(set) var isApplying = false
    @Published private(set) var error: String?
    @Published private(set) var invalidated = false
    @Published private(set) var draftFileURL: URL?
    @Published private(set) var fileNotice: String?
    @Published private(set) var statusNotice: String?
    private(set) var draftFileVersion: SQLFileVersion?
    private var savedDraftDocument: StructureDraftDocument?
    private var restoredDraftDocument: StructureDraftDocument?
    private var duckDBDraftRevision: String?
    private var duckDBInspectionOwner: DuckDBInspectionOwner?
    @Published private(set) var comparedTable: DuckDBComparedTable?
    private var comparisonProfilesCurrent: (@MainActor () -> Bool)?
    private var unacknowledgedDuckDBExecutionID: String?
    @Published private(set) var duckDBInspection: DuckDBInspectionResult?
    @Published private(set) var importedDuckDBEvidence: DuckDBStructureEvidence?
    private var reboundDuckDBDraft = false
    private var sessionID: String?
    private var executionSessionID: String?
    private var columnEditExecutionBaseline: StructureBaseline?
    private var duckDBCreateKeyOrder: [Int]?
    private var duckDBBackfillRawValue: String?
    private var duckDBBackfillRawSource: String?
    private var sessionNeedsReplacement = false
    private var queryID: String?
    private var cancelRequested = false
    private let reconstructionSupported: () -> Bool
    private let destructiveSupported: () -> Bool
    private let confirmPlan: (StructurePlan, StructureDraft) async -> Bool
    private let authorizeValidation: (StructureApply, StructurePlan, String) async throws -> String?
    private let indexAuthoringSupported: () -> Bool
    private let mariaDBGeneratedColumnsSupported: () -> Bool
    private let mariaDBAutoIncrementCreateSupported: () -> Bool
    private let mariaDBDropColumnSupported: () -> Bool
    private let mariaDBDropTableSupported: () -> Bool
    private let mariaDBAutoIncrementRemovalSupported: () -> Bool
    private let mariaDBAutoIncrementEnableSupported: () -> Bool
    private let mariaDBSignednessSupported: () -> Bool
    private let mariaDBVirtualExpressionSupported: () -> Bool
    private let mariaDBCollationSupported: () -> Bool
    private let mariaDBIntegerNarrowingSupported: () -> Bool
    private var mariaDBIntegerNarrowingObserved = false
    private let mariaDBVarcharWidenSupported: () -> Bool
    private let mariaDBDecimalNarrowingSupported: () -> Bool
    private let mariaDBVarcharNarrowingSupported: () -> Bool
    private let mariaDBCharsetSupported: () -> Bool
    private var mariaDBCharsetObserved = false
    private let mariaDBRequiredBackfillSupported: () -> Bool
    private let mariaDBExplicitCreateSupported: () -> Bool
    private let mariaDBNumericReorderSupported: () -> Bool
    private let mariaDBNativeStorageAppendSupported: () -> Bool
    private let mariaDBStoredAppendSupported: () -> Bool
    private let mariaDBTimestampHistorySupported: () -> Bool
    private let mariaDBTimestampHistoryAppendSupported: () -> Bool
    private var mariaDBNativeStorageAppendObserved = false
    private let mariaDBNumericRebuildSupported: () -> Bool
    private let mariaDBMixedRebuildSupported: () -> Bool
    private let mariaDBMixedReorderSupported: () -> Bool
    private let authoringSupported: () -> Bool
    private let connect: () async throws -> String
    private let send: (BackendCommand) async throws -> BackendMessage
    private let authorize: (StructureApply, StructurePlan, String) async throws -> String?
    private let bindingIsCurrent: () -> Bool
    private let operationsAllowed: () -> Bool
    private let sessionIsKnownClosed: () async -> Bool
    private let changed: (TableStructureExecutionReview) -> Void

    init(profile: SavedConnection, schema: String, table: String, create: Bool, duckDBScope: DuckDBStructureScope? = nil,
         supportsTypedDuckDBCreate: @escaping () -> Bool = { false },
         supportsDuckDBColumnDefinitions: @escaping () -> Bool = { false },
         supportsDuckDBRebuildMetadata: @escaping () -> Bool = { false },
         supportsDuckDBRebuildChecks: @escaping () -> Bool = { false },
         supportsDuckDBARTExpressions: @escaping () -> Bool = { false },
         history: [StructureOutcome] = [], historyReviews: [TableStructureExecutionReview] = [],
         connect: @escaping () async throws -> String,
         send: @escaping (BackendCommand) async throws -> BackendMessage,
         authorize: @escaping (StructureApply, StructurePlan, String) async throws -> String?,
         bindingIsCurrent: @escaping () -> Bool, authoringSupported: @escaping () -> Bool = { false }, indexAuthoringSupported: @escaping () -> Bool = { false }, destructiveSupported: @escaping () -> Bool = { false }, reconstructionSupported: @escaping () -> Bool = { false }, mariaDBGeneratedColumnsSupported: @escaping () -> Bool = { false }, mariaDBAutoIncrementCreateSupported: @escaping () -> Bool = { false }, mariaDBDropColumnSupported: @escaping () -> Bool = { false }, mariaDBDropTableSupported: @escaping () -> Bool = { false }, mariaDBAutoIncrementRemovalSupported: @escaping () -> Bool = { false }, mariaDBAutoIncrementEnableSupported: @escaping () -> Bool = { false }, mariaDBSignednessSupported: @escaping () -> Bool = { false }, mariaDBRequiredBackfillSupported: @escaping () -> Bool = { false }, mariaDBExplicitCreateSupported: @escaping () -> Bool = { false }, mariaDBNumericReorderSupported: @escaping () -> Bool = { false }, mariaDBNumericRebuildSupported: @escaping () -> Bool = { false }, mariaDBMixedRebuildSupported: @escaping () -> Bool = { false }, mariaDBMixedReorderSupported: @escaping () -> Bool = { false }, mariaDBVirtualExpressionSupported: @escaping () -> Bool = { false }, mariaDBCollationSupported: @escaping () -> Bool = { false }, mariaDBNativeStorageAppendSupported: @escaping () -> Bool = { false }, mariaDBIntegerNarrowingSupported: @escaping () -> Bool = { false }, mariaDBCharsetSupported: @escaping () -> Bool = { false }, mariaDBVarcharWidenSupported: @escaping () -> Bool = { false }, mariaDBDecimalNarrowingSupported: @escaping () -> Bool = { false }, mariaDBVarcharNarrowingSupported: @escaping () -> Bool = { false }, mariaDBStoredAppendSupported: @escaping () -> Bool = { false }, mariaDBTimestampHistoryAppendSupported: @escaping () -> Bool = { false }, mariaDBTimestampHistorySupported: @escaping () -> Bool = { false }, confirmPlan: @escaping (StructurePlan, StructureDraft) async -> Bool = { _, _ in false }, authorizeValidation: @escaping (StructureApply, StructurePlan, String) async throws -> String? = { _, _, _ in nil }, operationsAllowed: @escaping () -> Bool = { true }, sessionIsKnownClosed: @escaping () async -> Bool = { false }, changed: @escaping (TableStructureExecutionReview) -> Void) {
        self.profile = profile; self.schema = schema; self.table = table; self.create = create; self.originalCreate = create; self.history = history + historyReviews.map(\.outcome); self.historyReviews = historyReviews
        self.duckDBStructureScope = profile.engine == .duckdb ? (duckDBScope ?? (create ? .table : .artIndex)) : nil
        self.supportsTypedDuckDBCreate = supportsTypedDuckDBCreate
        self.supportsDuckDBColumnDefinitions = supportsDuckDBColumnDefinitions
        self.supportsDuckDBRebuildMetadata = supportsDuckDBRebuildMetadata
        self.supportsDuckDBRebuildChecks = supportsDuckDBRebuildChecks
        self.supportsDuckDBARTExpressions = supportsDuckDBARTExpressions
        self.connect = connect; self.send = send; self.authorize = authorize; self.authoringSupported = authoringSupported; self.indexAuthoringSupported = indexAuthoringSupported
        self.reconstructionSupported = reconstructionSupported; self.destructiveSupported = destructiveSupported; self.confirmPlan = confirmPlan; self.authorizeValidation = authorizeValidation
        self.mariaDBGeneratedColumnsSupported = mariaDBGeneratedColumnsSupported
        self.mariaDBAutoIncrementCreateSupported = mariaDBAutoIncrementCreateSupported
        self.mariaDBDropColumnSupported = mariaDBDropColumnSupported
        self.mariaDBDropTableSupported = mariaDBDropTableSupported
        self.mariaDBAutoIncrementRemovalSupported = mariaDBAutoIncrementRemovalSupported
        self.mariaDBAutoIncrementEnableSupported = mariaDBAutoIncrementEnableSupported
        self.mariaDBSignednessSupported = mariaDBSignednessSupported
        self.mariaDBVirtualExpressionSupported = mariaDBVirtualExpressionSupported
        self.mariaDBCollationSupported = mariaDBCollationSupported
        self.mariaDBIntegerNarrowingSupported = mariaDBIntegerNarrowingSupported
        self.mariaDBCharsetSupported = mariaDBCharsetSupported
        self.mariaDBVarcharWidenSupported = mariaDBVarcharWidenSupported
        self.mariaDBDecimalNarrowingSupported = mariaDBDecimalNarrowingSupported
        self.mariaDBVarcharNarrowingSupported = mariaDBVarcharNarrowingSupported
        self.mariaDBRequiredBackfillSupported = mariaDBRequiredBackfillSupported
        self.mariaDBExplicitCreateSupported = mariaDBExplicitCreateSupported
        self.mariaDBNumericReorderSupported = mariaDBNumericReorderSupported
        self.mariaDBNativeStorageAppendSupported = mariaDBNativeStorageAppendSupported
        self.mariaDBStoredAppendSupported = mariaDBStoredAppendSupported
        self.mariaDBTimestampHistorySupported = mariaDBTimestampHistorySupported
        self.mariaDBTimestampHistoryAppendSupported = mariaDBTimestampHistoryAppendSupported
        self.mariaDBNumericRebuildSupported = mariaDBNumericRebuildSupported
        self.mariaDBMixedRebuildSupported = mariaDBMixedRebuildSupported
        self.mariaDBMixedReorderSupported = mariaDBMixedReorderSupported
        self.bindingIsCurrent = bindingIsCurrent; self.operationsAllowed = operationsAllowed; self.sessionIsKnownClosed = sessionIsKnownClosed; self.changed = changed
        if duckDBStructureScope != nil { draft = initialDraft }
    }
    var isDuckDBCreate: Bool { duckDBStructureScope == .table || duckDBStructureScope == .sequenceCreate || duckDBStructureScope == .enumCreate }
    var duckDBCreateColumnLimit: Int { DuckDBStructureCreateAdmission.maximumColumns - (duckDBStructureScope == .enumCreate ? 1 : 0) }
    var typedDuckDBCreateAvailable: Bool { isDuckDBCreate && supportsTypedDuckDBCreate() }
    var duckDBRebuildMetadataAvailable: Bool { isDuckDBReconstruction && supportsDuckDBRebuildMetadata() }
    var duckDBColumnDefinitionsAvailable: Bool { typedDuckDBCreateAvailable && supportsDuckDBColumnDefinitions() }
    var canEditDuckDBCreateDraft: Bool {
        isDuckDBCreate && baseline != nil && outcome == nil && !isBusy && !closing && !invalidated
    }

    var duckDBCreatePrimaryKeyColumns: [Int] {
        if let duckDBCreateKeyOrder { return duckDBCreateKeyOrder }
        var remaining = draft.columns.indices.filter { !draft.columns[$0].nullable }
        return (draft.keys?.first(where: { $0.kind == "primary" })?.columns ?? []).compactMap { name in
            guard let index = remaining.firstIndex(where: { StructureTarget.sameIdentifier(draft.columns[$0].name, name) })
            else { return nil }
            return remaining.remove(at: index)
        }
    }

    func updateDuckDBCreateDraft(_ edited: StructureDraft, keyOrder: [Int]) {
        var edited = edited
        let secondary = (edited.keys ?? []).filter { $0.kind != "primary" }
        var keys: [StructureKeyEdit] = []
        if !keyOrder.isEmpty {
            keys.append(.init(action: "add", kind: "primary", name: "PRIMARY",
                              columns: keyOrder.map { edited.columns[$0].name }))
        }
        var counts: [String: Int] = [:]
        for var key in secondary {
            counts[key.kind, default: 0] += 1
            let ordinal = counts[key.kind] ?? 1
            key.name = key.kind.uppercased() + (ordinal == 1 ? "" : " \(ordinal)")
            keys.append(key)
        }
        let required = edited.columns.indices.contains { !keyOrder.contains($0) && !edited.columns[$0].nullable }
        let extended = edited.duckDBEnum != nil || edited.duckDBSequence != nil || required || keyOrder.isEmpty || !secondary.isEmpty || DuckDBColumnDefinition.needed(edited)
        edited.authoringVersion = typedDuckDBCreateAvailable && extended ? 2 : nil
        edited.keys = keys.isEmpty ? nil : keys
        draft = edited
        // Preserve key positions while an in-progress rename leaves duplicate or empty names.
        duckDBCreateKeyOrder = keyOrder
    }

    func setDuckDBCreateColumnName(_ name: String, at index: Int) {
        guard canEditDuckDBCreateDraft, draft.columns.indices.contains(index) else { return }
        var edited = draft
        let old = edited.columns[index].name
        if !old.isEmpty, edited.columns.filter({ StructureTarget.sameIdentifier($0.name, old) }).count == 1 {
            if edited.duckDBSequence?.column.utf8.elementsEqual(old.utf8) == true {
                edited.duckDBSequence?.column = name
            }
            for i in edited.columns.indices where i != index {
                if var recipe = DuckDBVirtualColumn.parse(edited.columns[i], in: draft.columns),
                   StructureTarget.sameIdentifier(recipe.source, old) {
                    recipe.source = name
                    edited.columns[i].generated = .init(storage: "virtual", expression: recipe.expression)
                }
            }
            for i in (edited.keys ?? []).indices {
                let operands = edited.keys?[i].columns
                edited.keys?[i].columns = operands?.map { StructureTarget.sameIdentifier($0, old) ? name : $0 }
            }
        }
        edited.columns[index].name = name
        updateDuckDBCreateDraft(edited, keyOrder: duckDBCreatePrimaryKeyColumns)
    }

    func setDuckDBCreateColumnType(_ type: StructureDataType, at index: Int) {
        guard canEditDuckDBCreateDraft, typedDuckDBCreateAvailable, draft.columns.indices.contains(index) else { return }
        var edited = draft
        if edited.columns[index].type.kind != type.kind {
            edited.columns[index].generated = nil
            edited.columns[index].default = .init(kind: "none")
        }
        edited.columns[index].type = type
        updateDuckDBCreateDraft(edited, keyOrder: duckDBCreatePrimaryKeyColumns)
    }

    func addDuckDBCreateColumn() {
        guard canEditDuckDBCreateDraft, typedDuckDBCreateAvailable,
              draft.columns.count < duckDBCreateColumnLimit else { return }
        var edited = draft
        edited.columns.append(.init(name: "", type: .init(kind: "bigint"), nullable: true, default: .init(kind: "none")))
        updateDuckDBCreateDraft(edited, keyOrder: duckDBCreatePrimaryKeyColumns)
    }

    func removeDuckDBCreateColumn(at index: Int) {
        guard canEditDuckDBCreateDraft, typedDuckDBCreateAvailable, draft.columns.count > 1,
              draft.columns.indices.contains(index) else { return }
        let order = duckDBCreatePrimaryKeyColumns.filter { $0 != index }.map { $0 > index ? $0 - 1 : $0 }
        var edited = draft
        edited.columns.remove(at: index)
        updateDuckDBCreateDraft(edited, keyOrder: order)
    }

    func setDuckDBCreatePrimaryKey(_ selected: Bool, at index: Int) {
        guard canEditDuckDBCreateDraft, typedDuckDBCreateAvailable, draft.columns.indices.contains(index) else { return }
        var order = duckDBCreatePrimaryKeyColumns
        guard order.contains(index) != selected, !selected || draft.columns[index].generated == nil else { return }
        if selected { order.append(index) }
        else { order.removeAll { $0 == index } }
        var edited = draft
        edited.columns[index].nullable = !selected
        if selected && edited.columns[index].default.kind == "null" { edited.columns[index].default = .init(kind: "none") }
        updateDuckDBCreateDraft(edited, keyOrder: order)
    }

    func setDuckDBCreateNullable(_ nullable: Bool, at index: Int) {
        guard canEditDuckDBCreateDraft, typedDuckDBCreateAvailable, draft.columns.indices.contains(index),
              !duckDBCreatePrimaryKeyColumns.contains(index), draft.columns[index].generated == nil else { return }
        var edited = draft
        edited.columns[index].nullable = nullable
        if !nullable && edited.columns[index].default.kind == "null" { edited.columns[index].default = .init(kind: "none") }
        updateDuckDBCreateDraft(edited, keyOrder: duckDBCreatePrimaryKeyColumns)
    }

    var duckDBCreateSecondaryKeys: [StructureKeyEdit] {
        (draft.keys ?? []).filter { $0.kind != "primary" }
    }

    func addDuckDBCreateKey(_ kind: String) {
        guard canEditDuckDBCreateDraft, typedDuckDBCreateAvailable, ["unique", "foreign"].contains(kind),
              duckDBCreateSecondaryKeys.count < DuckDBReconstructionAdmission.maximumSecondaryKeys else { return }
        let key = kind == "foreign" ? DuckDBReconstructionAdmission.foreignDraft().keys?.first :
            StructureKeyEdit(action: "add", kind: "unique", name: "UNIQUE", columns: [])
        guard let key else { return }
        var edited = draft
        edited.keys = (edited.keys ?? []) + [key]
        updateDuckDBCreateDraft(edited, keyOrder: duckDBCreatePrimaryKeyColumns)
    }

    func editDuckDBCreateKey(_ name: String, edit: (inout StructureKeyEdit) -> Void) {
        guard canEditDuckDBCreateDraft, typedDuckDBCreateAvailable,
              let index = draft.keys?.firstIndex(where: { $0.name == name && $0.kind != "primary" }) else { return }
        var edited = draft
        if var key = edited.keys?[index] {
            edit(&key)
            edited.keys?[index] = key
            updateDuckDBCreateDraft(edited, keyOrder: duckDBCreatePrimaryKeyColumns)
        }
    }

    func removeDuckDBCreateKey(_ name: String) {
        guard canEditDuckDBCreateDraft, typedDuckDBCreateAvailable else { return }
        var edited = draft
        edited.keys?.removeAll { $0.name == name && $0.kind != "primary" }
        updateDuckDBCreateDraft(edited, keyOrder: duckDBCreatePrimaryKeyColumns)
    }

    func moveDuckDBCreatePrimaryKey(at index: Int, by offset: Int) {
        guard canEditDuckDBCreateDraft, typedDuckDBCreateAvailable, offset == -1 || offset == 1 else { return }
        var order = duckDBCreatePrimaryKeyColumns
        guard order.indices.contains(index), order.indices.contains(index + offset) else { return }
        order.swapAt(index, index + offset)
        updateDuckDBCreateDraft(draft, keyOrder: order)
    }

    func adoptDuckDBTuningProposal(_ proposal: DuckDBTuningProposal) -> Bool {
        guard bindingIsCurrent(), operationsAllowed(), isDuckDBARTIndex,
              !isBusy, !closing, !invalidated, preview == nil, outcome == nil, let baseline,
              profile.duckdb?.reviewedWrites == true, !profile.policy.readOnly else { return false }
        guard usesTypedDuckDBART, let candidate = proposal.draft(for: baseline) else {
            error = "The selected table does not match the tested columns, primary key, indexes or rows. No tuning draft was loaded."
            return false
        }
        draft = candidate
        statusNotice = "Loaded the tested ART column for this table on " + profile.name + ". Review a fresh Preview before applying."
        return true
    }

    var isDuckDBARTIndex: Bool { duckDBStructureScope == .artIndex }
    var isDuckDBARTIndexDrop: Bool { duckDBStructureScope == .artIndexDrop }
    var duckDBARTIndexToRemove: String? {
        guard isDuckDBARTIndexDrop, let baseline, DuckDBARTIndexAdmission.admitsDropLoad(baseline) else { return nil }
        if usesTypedDuckDBART { return draft.indexes?.first?.name }
        return baseline.indexes?.first?.name
    }
    func setDuckDBARTIndexRemoval(_ selected: Bool) {
        guard let name = duckDBARTIndexToRemove, !isBusy, !closing, !invalidated, outcome == nil else { return }
        draft = selected ? DuckDBARTIndexAdmission.dropDraft(name: name) : initialDraft
    }
    var isDuckDBColumnAppend: Bool { duckDBStructureScope == .columnAppend }
    func setDuckDBAppendedColumnName(_ name: String) {
        setDuckDBAppendedColumn(name: name, type: draft.columns.first?.type ?? DuckDBAppendColumnType.bigint.initialType)
    }

    func setDuckDBAppendedColumn(name: String, type: StructureDataType) {
        guard isDuckDBColumnAppend, baseline != nil, outcome == nil, !isBusy, !closing, !invalidated else { return }
        draft = name.isEmpty && type == DuckDBAppendColumnType.bigint.initialType ? initialDraft :
            DuckDBColumnAppendAdmission.draft(name: name, type: type)
    }
    var isDuckDBColumnRename: Bool { duckDBStructureScope == .columnRename }
    var duckDBRenameColumn: String? { baseline.flatMap(DuckDBColumnRenameAdmission.payload) }

    func setDuckDBRenamedColumnName(_ name: String) {
        guard isDuckDBColumnRename, let column = duckDBRenameColumn, outcome == nil, !isBusy, !closing, !invalidated else { return }
        draft = name.isEmpty ? initialDraft : DuckDBColumnRenameAdmission.draft(column: column, newName: name)
    }

    var isDuckDBReconstruction: Bool { duckDBStructureScope == .reconstruction }

    var duckDBReconstructionKeys: [StructureKey] {
        guard isDuckDBReconstruction else { return [] }
        return baseline?.keys ?? []
    }

    var duckDBSecondaryKeys: [StructureKey] {
        duckDBReconstructionKeys.filter { $0.kind != "primary" }
    }

    var duckDBPrimaryCandidates: [String] {
        guard isDuckDBReconstruction, let columns = baseline?.columns else { return [] }
        return columns.filter { !$0.nullable }.map(\.name)
    }

    var duckDBExistingForeignKey: StructureKey? {
        duckDBSecondaryKeys.first { $0.kind == "foreign" }
    }

    func setDuckDBForeignKeyChange(_ action: String) {
        guard let key = duckDBExistingForeignKey else { return }
        setDuckDBKeyChange(name: key.name, action: action)
    }

    func setDuckDBKeyChange(name: String, action: String) {
        guard let key = duckDBReconstructionKeys.first(where: { $0.name == name }),
              outcome == nil, !isBusy, !closing, !invalidated else { return }
        draft = ["replace", "drop"].contains(action) ? DuckDBReconstructionAdmission.keyChange(key, action: action) : initialDraft
    }

    func setDuckDBNewKey(_ kind: String?) {
        guard isDuckDBReconstruction, baseline != nil, outcome == nil, !isBusy, !closing, !invalidated else { return }
        guard let kind else { draft = initialDraft; return }
        if kind == "primary" {
            guard duckDBReconstructionKeys.first?.kind != "primary", !duckDBPrimaryCandidates.isEmpty else { return }
            draft = DuckDBReconstructionAdmission.keyDraft(.init(action: "add", kind: "primary", name: "PRIMARY", columns: []))
            return
        }
        guard duckDBSecondaryKeys.count < DuckDBReconstructionAdmission.maximumSecondaryKeys else { return }
        switch kind {
        case "foreign": draft = DuckDBReconstructionAdmission.foreignDraft()
        case "unique": draft = DuckDBReconstructionAdmission.keyDraft(.init(action: "add", kind: "unique", name: "UNIQUE", columns: []))
        default: break
        }
    }

    func setDuckDBForeignKey(_ selected: Bool) {
        setDuckDBNewKey(selected ? "foreign" : nil)
    }

    var duckDBConversionTypes: [DuckDBAppendColumnType] {
        supportsDuckDBRebuildChecks() ? DuckDBReconstructionAdmission.numericTypes : DuckDBReconstructionAdmission.basicNumericTypes
    }

    var duckDBConversionColumns: [StructureObservedColumn] {
        guard isDuckDBReconstruction, let baseline else { return [] }
        return DuckDBReconstructionAdmission.convertibleColumns(baseline).filter {
            supportsDuckDBRebuildChecks() || !DuckDBAppendColumnType.extendedNative($0.nativeType)
        }
    }

    func setDuckDBConversion(column: String?, type: StructureDataType? = nil) {
        guard isDuckDBReconstruction, baseline != nil, outcome == nil, !isBusy, !closing, !invalidated else { return }
        guard let column else { draft = initialDraft; return }
        guard let original = duckDBConversionColumns.first(where: { $0.name.utf8.elementsEqual(column.utf8) }) else { return }
        let selection = type ?? (original.nativeType == "INTEGER" ? DuckDBAppendColumnType.bigint : .numeric).initialType
        draft = DuckDBReconstructionAdmission.conversionDraft(name: column, type: selection)
    }

    func setDuckDBReconstruction(_ selected: Bool) {
        guard isDuckDBReconstruction, baseline != nil, outcome == nil, !isBusy, !closing, !invalidated,
              (draft.reconstruct == true) != selected else { return }
        draft = selected ? DuckDBReconstructionAdmission.draft() : initialDraft
    }

    func setDuckDBReconstructionColumnOrder(_ selected: Bool) {
        guard isDuckDBReconstruction, draft.reconstruct == true, draft.columns.isEmpty,
              let baseline, baseline.columns.count > 1,
              outcome == nil, !isBusy, !closing, !invalidated, (draft.columnOrder != nil) != selected else { return }
        draft = DuckDBReconstructionAdmission.draft(columnOrder: selected ? baseline.columns.map(\.name) : nil)
    }

    var duckDBBackfillAvailable: Bool {
        isDuckDBReconstruction && baseline.map(DuckDBReconstructionAdmission.admitsBackfill) == true
    }

    var duckDBBackfillValue: String? {
        duckDBBackfillRawValue ?? DuckDBReconstructionAdmission.backfillValue(draft)
    }

    var duckDBBackfillSources: [String] {
        guard let type = draft.columns.first?.type, let native = DuckDBAppendColumnType.nativeType(type) else { return [] }
        return baseline?.columns.filter { $0.nativeType == native }.map(\.name) ?? []
    }

    var duckDBBackfillSource: String? {
        duckDBBackfillRawSource ?? DuckDBReconstructionAdmission.parsedBackfill(draft)?.source
    }

    func setDuckDBBackfillSource(_ source: String?) {
        guard canEditDuckDBBackfill, let column = draft.columns.first else { return }
        if let source, !duckDBBackfillSources.contains(where: { $0.utf8.elementsEqual(source.utf8) }) { return }
        updateDuckDBBackfill(name: column.name, type: column.type, value: duckDBBackfillValue, source: source)
    }

    private var canEditDuckDBBackfill: Bool {
        duckDBBackfillAvailable && draft.reconstruct == true && draft.columnOrder == nil &&
            outcome == nil && !isBusy && !closing && !invalidated
    }

    func setDuckDBBackfill(_ selected: Bool) {
        guard canEditDuckDBBackfill, draft.columns.isEmpty == selected else { return }
        draft = selected ? DuckDBReconstructionAdmission.backfillDraft() : DuckDBReconstructionAdmission.draft()
    }

    func setDuckDBBackfill(name: String, type: StructureDataType, value: String?) {
        guard canEditDuckDBBackfill, !draft.columns.isEmpty else { return }
        updateDuckDBBackfill(name: name, type: type, value: value, source: draft.columns.first?.type == type ? duckDBBackfillSource : nil)
    }

    private func updateDuckDBBackfill(name: String, type: StructureDataType, value: String?, source: String?) {
        draft = DuckDBReconstructionAdmission.backfillDraft(name: name, type: type, value: value, source: source)
        duckDBBackfillRawValue = value
        duckDBBackfillRawSource = source
    }

    var isDuckDBPayloadWiden: Bool { duckDBStructureScope == .payloadWiden }
    var duckDBPayloadColumn: String? {
        guard isDuckDBPayloadWiden, let baseline, DuckDBPayloadWidenAdmission.admitsLoad(baseline) else { return nil }
        return DuckDBPayloadWidenAdmission.valueColumn(baseline)
    }

    func setDuckDBPayloadWiden(_ selected: Bool) {
        guard let column = duckDBPayloadColumn, !isBusy, !closing, !invalidated, outcome == nil else { return }
        draft = selected ? DuckDBPayloadWidenAdmission.draft(column: column) : initialDraft
    }
    var duckDBARTIndexColumn: String? {
        guard isDuckDBARTIndex, let baseline, !usesTypedDuckDBART else { return nil }
        return DuckDBARTIndexAdmission.valueColumn(baseline)
    }

    var duckDBARTExpressionsAvailable: Bool { usesTypedDuckDBART && isDuckDBARTIndex && supportsDuckDBARTExpressions() }

    var duckDBUniqueARTIndexAvailable: Bool {
        guard isDuckDBARTIndex, let baseline, DuckDBStructureScope.artIndex.admitsLoad(baseline) else { return false }
        return usesTypedDuckDBART || baseline.limitations == [DuckDBARTIndexAdmission.uniqueAvailable]
    }

    func setDuckDBARTIndexName(_ name: String) {
        setDuckDBARTIndex(name: name, unique: draft.indexes?.first?.unique == true)
    }

    func setDuckDBARTIndexUnique(_ unique: Bool) {
        guard duckDBUniqueARTIndexAvailable else { return }
        setDuckDBARTIndex(name: draft.indexes?.first?.name ?? "", unique: unique)
    }

    private func setDuckDBARTIndex(name: String, unique: Bool) {
        if usesTypedDuckDBART {
            updateTypedARTIndex(name: name, columns: typedARTColumns, unique: unique)
            return
        }
        guard let column = duckDBARTIndexColumn, !isBusy, !closing, !invalidated, outcome == nil else { return }
        draft = name.isEmpty && !unique ? initialDraft :
            DuckDBARTIndexAdmission.draft(name: name, column: column, unique: unique ? true : nil)
    }

    private var initialDraft: StructureDraft {
        if duckDBStructureScope == .enumCreate { return DuckDBEnumCreate.initialDraft }
        if duckDBStructureScope == .sequenceCreate { return DuckDBSequenceCreate.initialDraft }
        if isDuckDBCreate { return DuckDBStructureCreateAdmission.draft() }
        return .init(columns: create ? [Self.emptyColumn] : [])
    }

    static var emptyColumn: StructureColumn {
        .init(name: "", type: .init(kind: "integer"), nullable: true, default: .init(kind: "none"))
    }
    var hasDraft: Bool {
        guard outcome == nil else { return false }
        return preview != nil || draft != initialDraft
    }

    var destructiveAvailable: Bool { [.postgresql, .mysql, .mariadb, .sqlite].contains(profile.engine) && destructiveSupported() }
    var mariaDBDropColumnAvailable: Bool {
        profile.engine == .mariadb && !create && baseline?.advanced == nil && baseline?.dependencyProof == true && mariaDBDropColumnSupported()
    }
    var columnDropAvailable: Bool { destructiveAvailable || mariaDBDropColumnAvailable }
    var tableDropAvailable: Bool {
        if profile.engine == .mariadb { return !create && baseline?.admitsMariaDBDropTable == true && mariaDBDropTableSupported() }
        return destructiveAvailable
    }
    var mariaDBSignednessAvailable: Bool {
        profile.engine == .mariadb && !create && baseline?.admitsMariaDBSignedness == true && mariaDBSignednessSupported()
    }
    private var mariaDBSignednessDraftPermitted: Bool {
        guard mariaDBSignednessAvailable, let baseline else { return false }
        return draft.mariaDBSignednessColumn(in: baseline) != nil
    }
    var mariaDBAutoIncrementRemovalColumn: StructureObservedColumn? {
        guard profile.engine == .mariadb, !create, mariaDBAutoIncrementRemovalSupported() else { return nil }
        return baseline?.mariaDBAutoIncrementRemovalColumn
    }
    private var mariaDBAutoIncrementRemovalDraftPermitted: Bool {
        guard mariaDBAutoIncrementRemovalColumn != nil, let baseline else { return false }
        return draft.removesMariaDBAutoIncrement(in: baseline)
    }
    var mariaDBCollationColumns: [StructureObservedColumn] {
        guard profile.engine == .mariadb, !create, authoringAvailable, mariaDBCollationSupported() else { return [] }
        return baseline?.mariaDBCollationColumns ?? []
    }
    var mariaDBVarcharWidenColumns: [StructureObservedColumn] {
        guard profile.engine == .mariadb, !create, mariaDBVarcharWidenSupported() else { return [] }
        return baseline?.mariaDBVarcharWidenColumns ?? []
    }
    private var mariaDBVarcharWidenDraftPermitted: Bool {
        guard !mariaDBVarcharWidenColumns.isEmpty, let baseline else { return false }
        return draft.mariaDBVarcharWidenColumn(in: baseline) != nil
    }
    func selectMariaDBVarcharWidenColumn(_ name: String) {
        guard !hasDraft || draft.mariaDBVarcharWiden,
              let column = mariaDBVarcharWidenColumns.first(where: { StructureTarget.sameIdentifier($0.name, name) }),
              let firstLength = column.mariaDBVarcharWidenLengths?.lowerBound else { return }
        draft = StructureDraft(columns: [], changes: [.init(name: column.name, type: .init(kind: "varchar", length: firstLength))],
                               authoringVersion: 2, mariaDBVarcharWiden: true)
    }
    var mariaDBDecimalNarrowingColumns: [StructureObservedColumn] {
        guard profile.engine == .mariadb, !create, mariaDBDecimalNarrowingSupported() else { return [] }
        return baseline?.mariaDBDecimalNarrowingColumns ?? []
    }
    private var mariaDBDecimalNarrowingDraftPermitted: Bool {
        guard !mariaDBDecimalNarrowingColumns.isEmpty, let baseline else { return false }
        return draft.mariaDBDecimalNarrowingColumn(in: baseline) != nil
    }
    func selectMariaDBDecimalNarrowingColumn(_ name: String) {
        guard !hasDraft || draft.mariaDBDecimalNarrowing,
              let column = mariaDBDecimalNarrowingColumns.first(where: { StructureTarget.sameIdentifier($0.name, name) }),
              let source = column.mariaDBDecimalNarrowingType, let precision = source.precision else { return }
        let type = StructureDataType(kind: "numeric", precision: precision - 1, scale: max(0, (source.scale ?? 0) - 1))
        draft = StructureDraft(columns: [], changes: [.init(name: column.name, type: type)], allowDestructive: draft.allowDestructive,
                               authoringVersion: 4, mariaDBDecimalNarrowing: true)
    }
    var mariaDBVarcharNarrowingColumns: [StructureObservedColumn] {
        guard profile.engine == .mariadb, !create, mariaDBVarcharNarrowingSupported() else { return [] }
        return baseline?.mariaDBVarcharNarrowingColumns ?? []
    }
    private var mariaDBVarcharNarrowingDraftPermitted: Bool {
        guard !mariaDBVarcharNarrowingColumns.isEmpty, let baseline else { return false }
        return draft.mariaDBVarcharNarrowingColumn(in: baseline) != nil
    }
    func selectMariaDBVarcharNarrowingColumn(_ name: String) {
        guard !hasDraft || draft.mariaDBVarcharNarrowing,
              let column = mariaDBVarcharNarrowingColumns.first(where: { StructureTarget.sameIdentifier($0.name, name) }),
              let length = column.mariaDBVarcharNarrowingLengths?.upperBound else { return }
        draft = StructureDraft(columns: [], changes: [.init(name: column.name, type: .init(kind: "varchar", length: length))],
                               authoringVersion: 4, mariaDBVarcharNarrowing: true)
    }
    var mariaDBCharsetColumns: [StructureObservedColumn] {
        guard profile.engine == .mariadb, !create, mariaDBCharsetObserved, mariaDBCharsetSupported() else { return [] }
        return baseline?.mariaDBCharsetColumns ?? []
    }
    private var mariaDBCharsetDraftPermitted: Bool {
        guard !mariaDBCharsetColumns.isEmpty, let baseline else { return false }
        return draft.mariaDBCharsetColumn(in: baseline) != nil
    }
    var mariaDBIntegerNarrowingColumns: [StructureObservedColumn] {
        guard profile.engine == .mariadb, !create, mariaDBIntegerNarrowingObserved, mariaDBIntegerNarrowingSupported() else { return [] }
        return baseline?.mariaDBIntegerNarrowingColumns ?? []
    }
    private var mariaDBIntegerNarrowingDraftPermitted: Bool {
        guard !mariaDBIntegerNarrowingColumns.isEmpty, let baseline else { return false }
        return draft.mariaDBIntegerNarrowingColumn(in: baseline) != nil
    }
    private var mariaDBCollationDraftPermitted: Bool {
        guard !mariaDBCollationColumns.isEmpty, let baseline else { return false }
        return draft.mariaDBCollationColumn(in: baseline) != nil
    }
    var mariaDBAutoIncrementEnableColumn: StructureObservedColumn? {
        guard profile.engine == .mariadb, !create, mariaDBAutoIncrementEnableSupported() else { return nil }
        return baseline?.mariaDBAutoIncrementEnableColumn
    }
    private var mariaDBAutoIncrementEnableDraftPermitted: Bool {
        guard mariaDBAutoIncrementEnableColumn != nil, let baseline else { return false }
        return draft.enablesMariaDBAutoIncrement(in: baseline)
    }
    var destructiveDraftPermitted: Bool {
        if draft.hasMariaDBAutoIncrementEnableShape && profile.engine == .mariadb { return mariaDBAutoIncrementEnableDraftPermitted }
        if draft.hasMariaDBAutoIncrementRemovalShape && profile.engine == .mariadb { return mariaDBAutoIncrementRemovalDraftPermitted }
        if draft.dropTable && profile.engine == .mariadb { return tableDropAvailable && draft.isMariaDBDropTable }
        if draft.isMariaDBNativeStorageAppend && profile.engine == .mariadb { return mariaDBNativeStorageAppendAvailable }
        return !draft.requiresDestructiveAuthoring || destructiveAvailable || mariaDBDropColumnAvailable && draft.isMariaDBSingleColumnDrop || mariaDBSignednessDraftPermitted || mariaDBCollationDraftPermitted || mariaDBIntegerNarrowingDraftPermitted || mariaDBCharsetDraftPermitted || mariaDBVarcharNarrowingDraftPermitted || mariaDBDecimalNarrowingDraftPermitted
    }
    func permitsAdvanced(_ kind: String) -> Bool { baseline?.advanced?.permits(kind) ?? true }
    var mariaDBRangeAppendAvailable: Bool { profile.engine == .mariadb && !create && baseline?.admitsMariaDBRangeAppend == true }
    var mariaDBNativeStorageAppendAvailable: Bool {
        profile.engine == .mariadb && !create && mariaDBNativeStorageAppendObserved && baseline?.mariaDBNativeStorageAppendEngine != nil && mariaDBNativeStorageAppendSupported()
    }
    var mariaDBTimestampHistoryAppendAvailable: Bool {
        profile.engine == .mariadb && !create && mariaDBTimestampHistoryAppendSupported() &&
            baseline?.admitsMariaDBTimestampHistoryAppend == true
    }
    func beginMariaDBTimestampHistoryAppend() {
        guard mariaDBTimestampHistoryAppendAvailable, !hasDraft, (baseline?.columns.count ?? 128) < 128 else { return }
        let column = StructureColumn(name: "", type: .init(kind: "integer"), nullable: true, default: .init(kind: "null"))
        draft = .init(columns: [column], authoringVersion: 2, mariaDBTimestampHistoryAppend: true)
    }
    var advancedDraftPermitted: Bool {
        if mariaDBTimestampHistoryAppendAvailable, let baseline {
            return draft.mariaDBTimestampHistoryAppendColumn(in: baseline) != nil
        }
        if baseline?.mariaDBTimestampHistory == true { return false }
        if mariaDBNativeStorageAppendAvailable, let baseline { return draft.mariaDBNativeStorageAppendColumn(in: baseline) != nil }
        if mariaDBRangeAppendAvailable { return draft.isMariaDBRangeAppend }
        return baseline?.advanced?.permits(draft) ?? true
    }
    var reconstructionAvailable: Bool { permitsAdvanced("reconstruction") && [.postgresql, .mysql, .mariadb, .sqlite].contains(profile.engine) && reconstructionSupported() }
    var mariaDBTimestampHistoryAvailable: Bool {
        profile.engine == .mariadb && create && baseline?.target.create == true && baseline?.advanced == nil &&
            baseline?.columns.isEmpty == true && authoringAvailable && indexAuthoringAvailable && mariaDBTimestampHistorySupported()
    }
    var mariaDBExplicitCreateAvailable: Bool { profile.engine == .mariadb && create && baseline?.target.create == true && mariaDBExplicitCreateSupported() }
    var mariaDBNumericReorderAvailable: Bool {
        profile.engine == .mariadb && !create && baseline?.admitsMariaDBNumericReorder == true && mariaDBNumericReorderSupported()
    }
    var mariaDBNumericRebuildAvailable: Bool {
        profile.engine == .mariadb && !create && baseline?.admitsMariaDBNumericRebuild == true && mariaDBNumericRebuildSupported()
    }
    var mariaDBMixedRebuildAvailable: Bool {
        profile.engine == .mariadb && !create && baseline?.admitsMariaDBMixedRebuild == true && mariaDBMixedRebuildSupported()
    }
    var mariaDBMixedReorderAvailable: Bool {
        mariaDBMixedRebuildAvailable && baseline?.admitsMariaDBMixedReorder == true && mariaDBMixedReorderSupported()
    }
    func selectMariaDBMixedReorder(_ selected: Bool) {
        if selected {
            guard mariaDBMixedReorderAvailable, !hasDraft else { return }
            draft = .init(columns: [], authoringVersion: 5, columnOrder: reconstructionColumnNames, mariaDBMixedRebuild: true)
        } else if draft.isMariaDBMixedReorder {
            draft = .init(columns: [])
        }
    }
    func selectMariaDBMixedRebuild(_ selected: Bool) {
        if selected {
            guard mariaDBMixedRebuildAvailable, !hasDraft else { return }
            draft = .init(columns: [], authoringVersion: 5, reconstruct: true, mariaDBMixedRebuild: true)
        } else if draft.mariaDBMixedRebuild && draft.reconstruct == true {
            draft = .init(columns: [])
        }
    }
    private var mariaDBNumericReorderDraftPermitted: Bool {
        guard mariaDBNumericReorderAvailable, let baseline, draft.allowDestructive == true else { return false }
        return !draft.mariaDBNumericMoves(in: baseline).isEmpty
    }
    private var mariaDBMixedReconstructionDraftPermitted: Bool {
        guard mariaDBMixedRebuildAvailable, draft.hasMariaDBMixedRebuildShape, let baseline else { return false }
        if !draft.isMariaDBMixedReorder { return true }
        return mariaDBMixedReorderAvailable && !draft.mariaDBMixedReorderMoves(in: baseline).isEmpty
    }
    var mariaDBRequiredBackfillAvailable: Bool { profile.engine == .mariadb && !create && baseline?.advanced == nil && mariaDBRequiredBackfillSupported() }
    var conversionAvailable: Bool { baseline?.advanced == nil && [.postgresql, .mysql, .mariadb].contains(profile.engine) && destructiveAvailable }
    var targetWasDropped: Bool { outcomeReview?.plan.droppedTarget == true && outcome?.state == "applied" }
    var indexAuthoringAvailable: Bool { profile.engine != .sqlite && indexAuthoringSupported() }
    private var authoringPermitted: Bool {
        if let scope = duckDBStructureScope {
            if let comparedTable, scope != .table || target != comparedTable.object.target ||
                draft != comparedTable.object.draft || comparisonProfilesCurrent?() != true { return false }
            if scope == .artIndex && draft.requiresIndexAuthoring && !duckDBARTExpressionsAvailable { return false }
            if scope == .reconstruction, let baseline, !supportsDuckDBRebuildChecks(),
               DuckDBReconstructionAdmission.requiresExtendedConversion(draft, baseline: baseline) { return false }
            if scope == .reconstruction && DuckDBReconstructionAdmission.needsMetadata(draft) && !duckDBRebuildMetadataAvailable { return false }
            if scope == .table && DuckDBColumnDefinition.needed(draft) && !duckDBColumnDefinitionsAvailable { return false }
            return baseline.map { scope.validDraft(draft, for: $0, supportsTypedCreate: typedDuckDBCreateAvailable) } == true
        }
        return (!draft.mariaDBMixedRebuild || mariaDBMixedReconstructionDraftPermitted) &&
            (!draft.mariaDBVarcharWiden || mariaDBVarcharWidenDraftPermitted) &&
            (!draft.mariaDBVarcharNarrowing || mariaDBVarcharNarrowingDraftPermitted) &&
            (!draft.mariaDBDecimalNarrowing || mariaDBDecimalNarrowingDraftPermitted) &&
            (!draft.mariaDBTimestampHistory || mariaDBTimestampHistoryAvailable && draft.hasMariaDBTimestampHistoryShape) &&
            (!draft.mariaDBTimestampHistoryAppend || mariaDBTimestampHistoryAppendAvailable) &&
            (!needsAuthoring || authoringAvailable) && (!draft.requiresIndexAuthoring || indexAuthoringAvailable) &&
            destructiveDraftPermitted && (!draft.requiresReconstructionAuthoring || reconstructionAvailable ||
                mariaDBRequiredBackfillAvailable && draft.hasMariaDBRequiredBackfillShape ||
                mariaDBNumericReorderDraftPermitted || mariaDBNumericRebuildAvailable && draft.hasMariaDBNumericRebuildShape ||
                mariaDBMixedReconstructionDraftPermitted) &&
            mariaDBColumnAuthoringPermitted && (draft.mariaDBCreateEngine == nil || mariaDBExplicitCreateAvailable && draft.hasMariaDBExplicitCreateShape)
    }
    var authoringAvailable: Bool { authoringSupported() }
    var mariaDBGeneratedColumnsAvailable: Bool { profile.engine == .mariadb && mariaDBGeneratedColumnsSupported() }
    var mariaDBStoredAppendAvailable: Bool {
        profile.engine == .mariadb && !create && baseline?.advanced == nil && baseline?.dependencyProof == true &&
            authoringAvailable && mariaDBStoredAppendSupported()
    }
    private var mariaDBStoredAppendDraftPermitted: Bool {
        guard mariaDBStoredAppendAvailable, let baseline else { return false }
        return draft.mariaDBStoredAppendColumn(in: baseline) != nil
    }
    var mariaDBAutoIncrementCreateAvailable: Bool { profile.engine == .mariadb && create && mariaDBAutoIncrementCreateSupported() }
    var mariaDBVirtualExpressionColumn: StructureObservedColumn? {
        guard profile.engine == .mariadb, !create, authoringAvailable, mariaDBVirtualExpressionSupported() else { return nil }
        return baseline?.mariaDBVirtualExpressionColumn
    }
    private var mariaDBVirtualExpressionDraftPermitted: Bool {
        guard mariaDBVirtualExpressionColumn != nil, let baseline else { return false }
        return draft.mariaDBVirtualExpressionColumn(in: baseline) != nil
    }
    var mariaDBColumnAuthoringPermitted: Bool {
        profile.engine != .mariadb || mariaDBStoredAppendDraftPermitted || mariaDBVirtualExpressionDraftPermitted || mariaDBAutoIncrementRemovalDraftPermitted || mariaDBAutoIncrementEnableDraftPermitted || draft.mariaDBColumnAuthoringPermitted(generatedColumnsSupported: mariaDBGeneratedColumnsAvailable,
            allowStoredGeneration: create,
            autoIncrementCreateSupported: mariaDBAutoIncrementCreateAvailable)
    }
    private var needsAuthoring: Bool { draft.requiresAuthoringV2 || !create && draft.columns.count > 1 }
    var canReconcileRenamedTarget: Bool { !isDuckDBTableAction && outcomeReview?.plan.resultTarget != nil && outcome?.state == "outcomeUnknown" }
    var canPreview: Bool { !isBusy && !closing && operationsAllowed() && !invalidated && baseline != nil && advancedDraftPermitted &&
        draft.valid(for: profile.engine) && hasExactReconstructionOrder && authoringPermitted && outcome == nil && (operationSupport?.permits("structure.preview", legacyAllowed: true) ?? true) }
    var canApply: Bool { !isBusy && !closing && operationsAllowed() && !invalidated && preview != nil && authoringPermitted && outcome == nil && !profile.policy.readOnly && (operationSupport?.availability("structure.apply").map { $0.state == .available } ?? true) }
    var canValidateData: Bool {
        !isBusy && !closing && operationsAllowed() && !invalidated && (isDuckDBReconstruction || destructiveAvailable || mariaDBSignednessDraftPermitted || mariaDBIntegerNarrowingDraftPermitted || mariaDBCharsetDraftPermitted || mariaDBVarcharNarrowingDraftPermitted || mariaDBDecimalNarrowingDraftPermitted) &&
            preview?.validationChecks.isEmpty == false && authoringPermitted && outcome == nil &&
            (operationSupport?.permits("structure.validate", legacyAllowed: true) ?? true)
    }
    var reconstructionColumnNames: [String] { (baseline?.columns.map(\.name) ?? []) + draft.columns.map(\.name) }
    var hasExactReconstructionOrder: Bool {
        guard let order = draft.columnOrder else { return true }
        let expected = reconstructionColumnNames.map { Data($0.utf8) }
        let actual = order.map { Data($0.utf8) }
        return expected.count == actual.count && Set(expected).count == expected.count && Set(actual) == Set(expected)
    }
    func moveReconstructionColumn(at index: Int, by offset: Int) {
        guard !isBusy, !closing, !invalidated, outcome == nil,
              isDuckDBReconstruction && draft.reconstruct == true || reconstructionAvailable ||
                  mariaDBNumericReorderAvailable || mariaDBMixedReorderAvailable && draft.isMariaDBMixedReorder,
              var order = draft.columnOrder, order.indices.contains(index), order.indices.contains(index + offset) else { return }
        order.swapAt(index, index + offset)
        draft.columnOrder = order
        if !isDuckDBReconstruction { draft.allowDestructive = nil }
    }
    var target: StructureTarget { .init(schema: schema, table: table, create: create) }
    var canCheckExecutionStatus: Bool {
        guard !isBusy, !closing, !invalidated, operationsAllowed(),
              let executionSessionID, sessionID == executionSessionID, let review = outcomeReview else { return false }
        return StructureTarget.sameIdentifier(schema, review.plan.target.schema) &&
            StructureTarget.sameIdentifier(table, review.plan.target.table)
    }

    @discardableResult func validateBinding() -> Bool {
        guard bindingIsCurrent() else {
            invalidated = true; preview = nil; baseline = nil; validation = nil
            error = "The connection or catalog changed. Close this draft and reopen it with the current connection."
            return false
        }
        return !invalidated
    }
    func invalidate() { duckDBInspection = nil; invalidated = true; preview = nil; baseline = nil; validation = nil; error = "The catalog changed. Close and reopen this draft before applying any changes." }
    private func requireBinding() throws {
        guard validateBinding(), !cancelRequested, !closing, operationsAllowed() else { throw ExecutionPolicyError(message: "The structure operation was cancelled or its connection changed.") }
    }
    private func request(_ operation: String, _ payload: StructureRequest, authorization: String? = nil) async throws -> StructureReply {
        try requireBinding()
        guard let sessionID else { throw ExecutionPolicyError(message: "Open the dedicated structure session first.") }
        let query = UUID().uuidString; queryID = query
        defer { queryID = nil }
        let response: BackendMessage
        do {
            response = try await send(.init(type: "structure." + operation, requestId: UUID().uuidString,
                sessionId: sessionID, queryId: query, authorization: authorization, structure: payload))
        } catch {
            if error is BackendTransportError || (error as? BackendRemoteError)?.reply.connected == false {
                sessionNeedsReplacement = true
            }
            throw error
        }
        if response.connected == false { sessionNeedsReplacement = true }
        else if response.connected == true && response.transactionStatus == .idle { sessionNeedsReplacement = false }
        guard let reply = response.structure else { throw BackendTransportError(.invalidMessage) }
        if let support = response.operationSupport, support.engine != profile.engine || support.scope != .structure {
            throw BackendTransportError(.invalidMessage)
        }
        operationSupport = response.operationSupport
        return reply
    }
    func loadComparedTable(_ item: DuckDBComparedTable, profilesCurrent: @escaping @MainActor () -> Bool) async {
        guard duckDBStructureScope == .table, create, schema == "main", table.isEmpty, baseline == nil,
              preview == nil, outcome == nil, sessionID == nil, comparedTable == nil, !hasPendingDuckDBDraft,
              !isBusy, !closing, item.matchesManagedTarget(profile) else { return }
        comparedTable = item
        comparisonProfilesCurrent = profilesCurrent
        table = item.object.target.table
        draft = item.object.draft
        await load()
    }

    // Verify both original snapshots through the last approval. Once Apply
    // dispatches, the target can legitimately change and Status stays usable.
    private func requireCurrentComparison() async throws {
        guard let item = comparedTable else { return }
        let unchanged = await Task.detached { item.inputsUnchanged() }.value
        try requireBinding()
        guard unchanged, comparisonProfilesCurrent?() == true, item.matchesManagedTarget(profile),
              target == item.object.target, draft == item.object.draft else {
            preview = nil
            throw ExecutionPolicyError(message: "The comparison inputs or table draft changed. Compare the source and target again.")
        }
    }

    func load(useResultTarget: Bool = false) async {
        guard duckDBStructureScope == nil || outcome == nil else { return }
        guard !isBusy, !closing, !targetWasDropped, operationsAllowed(), target.valid, validateBinding() else { return }
        isBusy = true; cancelRequested = false; error = nil; preview = nil; validation = nil; statusNotice = nil
        let reconcilingExecution = outcomeReview != nil
        defer { isBusy = false }
        do {
            let file = DuckDBInspectionOwner(profile)
            let revision = duckDBStructureScope == nil ? nil : DuckDBStructureDraftBinding.fileRevision(profile)
            try await requireCurrentComparison()
            if duckDBStructureScope != nil, let pending = restoredDraftDocument {
                try await verifyDuckDBDraftFile(pending, baseline: nil)
                try requireBinding()
            }
            if sessionID != nil {
                let helperClosed = await sessionIsKnownClosed()
                try requireBinding()
                if sessionNeedsReplacement || helperClosed {
                    try await retireSessionForReload(helperClosed: helperClosed)
                }
            }
            if sessionID == nil {
                sessionID = try await connect()
                sessionNeedsReplacement = false
            }
            try requireBinding()
            let acknowledgedRename = outcome?.state == "applied"
            let renamedTarget = (useResultTarget || acknowledgedRename) ? outcomeReview?.plan.resultTarget : nil
            let requestedTarget = renamedTarget ?? (outcome != nil && (originalCreate || outcomeReview?.plan.droppedTarget == true) ? StructureTarget(schema: schema, table: table, create: true, reconcile: true) : target)
            let storage = requestedTarget.reconcile == true ? outcomeReview?.draft.mariaDBCreateEngine : nil
            let reconcileHistory = requestedTarget.reconcile == true && outcomeReview?.draft.mariaDBTimestampHistory == true
            if reconcileHistory && !mariaDBTimestampHistorySupported() { throw BackendTransportError(.invalidMessage) }
            let observeHistoryAppend = profile.engine == .mariadb && !requestedTarget.create && requestedTarget.reconcile != true && mariaDBTimestampHistoryAppendSupported()
            let observeStorageAppend = profile.engine == .mariadb && !requestedTarget.create && requestedTarget.reconcile != true && mariaDBNativeStorageAppendSupported()
            let observeMixedRebuild = profile.engine == .mariadb && !requestedTarget.create && requestedTarget.reconcile != true && mariaDBMixedRebuildSupported()
            let observeDecimalNarrowing = profile.engine == .mariadb && !requestedTarget.create && requestedTarget.reconcile != true && mariaDBDecimalNarrowingSupported()
            let observeVarcharNarrowing = profile.engine == .mariadb && !requestedTarget.create && requestedTarget.reconcile != true && mariaDBVarcharNarrowingSupported()
            let observeVarcharWiden = profile.engine == .mariadb && !requestedTarget.create && requestedTarget.reconcile != true && mariaDBVarcharWidenSupported()
            let observeCharset = profile.engine == .mariadb && !requestedTarget.create && requestedTarget.reconcile != true && mariaDBCharsetSupported()
            let observeNarrowing = profile.engine == .mariadb && !requestedTarget.create && requestedTarget.reconcile != true && mariaDBIntegerNarrowingSupported()
            mariaDBNativeStorageAppendObserved = false
            mariaDBIntegerNarrowingObserved = false
            mariaDBCharsetObserved = false
            let reply = try await request("load", .init(target: requestedTarget, mariaDBCreateEngine: storage,
                                                       observeMariaDBNativeStorageAppend: observeStorageAppend ? true : nil,
                                                       observeMariaDBIntegerNarrowing: observeNarrowing ? true : nil,
                                                       observeMariaDBCharset: observeCharset ? true : nil,
                                                       observeMariaDBVarcharWiden: observeVarcharWiden ? true : nil,
                                                       observeMariaDBDecimalNarrowing: observeDecimalNarrowing ? true : nil,
                                                       observeMariaDBVarcharNarrowing: observeVarcharNarrowing ? true : nil,
                                                       observeMariaDBMixedRebuild: observeMixedRebuild ? true : nil,
                                                       reconcileMariaDBTimestampHistory: reconcileHistory ? true : nil,
                                                       observeMariaDBTimestampHistoryAppend: observeHistoryAppend ? true : nil))
            try requireBinding()
            if restoredDraftDocument != nil {
                guard reply.baseline?.target == requestedTarget, target == requestedTarget else {
                    throw StructureDraftFileError.incompatibleTarget
                }
            }
            guard let freshBaseline = reply.baseline,
                  freshBaseline.engine == profile.engine.rawValue,
                  StructureTarget.sameIdentifier(freshBaseline.target.schema, requestedTarget.schema),
                  StructureTarget.sameIdentifier(freshBaseline.target.table, requestedTarget.table),
                  requestedTarget.reconcile == true || freshBaseline.target.create == requestedTarget.create else {
                throw BackendTransportError(.invalidMessage)
            }
            if reconcileHistory {
                let created = StructureTarget(schema: requestedTarget.schema, table: requestedTarget.table, create: false)
                guard freshBaseline.observesMariaDBTimestampHistory(target: created) else { throw BackendTransportError(.invalidMessage) }
            } else if freshBaseline.mariaDBTimestampHistoryAppendAvailable != nil {
                guard observeHistoryAppend, freshBaseline.admitsMariaDBTimestampHistoryAppend,
                      freshBaseline.target == requestedTarget else { throw BackendTransportError(.invalidMessage) }
            } else if freshBaseline.mariaDBTimestampHistory != nil {
                throw BackendTransportError(.invalidMessage)
            }
            if duckDBStructureScope != nil {
                if let pending = restoredDraftDocument {
                    try await verifyDuckDBDraftFile(pending, baseline: freshBaseline)
                    try requireBinding()
                    guard draft == pending.draft, target == pending.target else { throw StructureDraftFileError.changedDraft }
                }
                guard file == DuckDBInspectionOwner(profile) else { throw DuckDBInspectionOwner.changedFile }
                try await requireCurrentComparison()
                duckDBInspectionOwner = file
                duckDBInspection = nil
                let current = DuckDBStructureDraftBinding.fileRevision(profile)
                duckDBDraftRevision = revision == current ? current : nil
                reboundDuckDBDraft = restoredDraftDocument != nil
            }
            if let outcome { history.append(outcome) }
            if let outcomeReview, !historyReviews.contains(where: { $0.id == outcomeReview.id }) { historyReviews.append(outcomeReview) }
            if !StructureTarget.sameIdentifier(table, freshBaseline.target.table) { table = freshBaseline.target.table }
            baseline = freshBaseline; create = freshBaseline.target.create
            mariaDBNativeStorageAppendObserved = observeStorageAppend && freshBaseline.mariaDBNativeStorageAppendEngine != nil
            mariaDBCharsetObserved = observeCharset && !freshBaseline.mariaDBCharsetColumns.isEmpty
            mariaDBIntegerNarrowingObserved = observeNarrowing && !freshBaseline.mariaDBIntegerNarrowingColumns.isEmpty
            outcomeReview = nil
            outcome = nil
            executionSessionID = nil
            columnEditExecutionBaseline = nil
            draft = comparedTable?.object.draft ?? restoredDraftDocument?.draft ?? initialDraft
            restoredDraftDocument = nil
            fileNotice = nil
            if reconcilingExecution {
                statusNotice = "Current structure loaded. Review retained intent and step evidence in Execution History before preparing a new preview."
            }
        } catch { self.error = error.localizedDescription }
    }
    /// Explicit reconciliation may replace an unusable database connection only
    /// after its owned session has positively closed or its helper has exited.
    private func retireSessionForReload(helperClosed: Bool) async throws {
        guard let originalSession = sessionID else { return }
        if !helperClosed {
            try requireBinding()
            do {
                let reply = try await send(.disconnect(sessionId: originalSession))
                guard reply.type == "disconnect.ack", reply.sessionId == originalSession else {
                    throw BackendTransportError(.invalidMessage)
                }
            } catch {
                guard await sessionIsKnownClosed() else { throw error }
            }
        }
        guard sessionID == originalSession else { throw BackendTransportError(.invalidMessage) }
        sessionID = nil
        executionSessionID = nil
        columnEditExecutionBaseline = nil
        sessionNeedsReplacement = false
        operationSupport = nil
        try requireBinding()
    }

    func preparePreview() async {
        guard canPreview, let baseline else { return }
        isBusy = true; cancelRequested = false; error = nil; preview = nil; validation = nil
        let frozen = draft
        defer { isBusy = false }
        do {
            try await requireCurrentComparison()
            if reboundDuckDBDraft, let savedDraftDocument {
                try await verifyDuckDBDraftFile(savedDraftDocument, baseline: baseline)
                try requireBinding()
                guard draft == frozen else { throw StructureDraftFileError.changedDraft }
            }
            var scoped = frozen
            if mariaDBStoredAppendDraftPermitted { scoped.mariaDBStoredAppend = true }
            let reply = try await request("preview", .init(baselineId: baseline.id, draft: scoped))
            try requireBinding()
            try await requireCurrentComparison()
            let expectedResult = frozen.renameTable.map { StructureTarget(schema: schema, table: $0, create: false) }
            guard draft == frozen, reply.plan?.valid == true, reply.plan?.baselineId.utf8.elementsEqual(baseline.id.utf8) == true, reply.plan?.target == target, reply.plan?.resultTarget == expectedResult, reply.plan?.droppedTarget == frozen.dropTable else { throw BackendTransportError(.invalidMessage) }
            if comparedTable != nil || isDuckDBARTIndex || isDuckDBReconstruction || duckDBStructureScope == .tableActions || duckDBStructureScope == .sequenceCreate || duckDBStructureScope == .enumCreate {
                guard let plan = reply.plan, duckDBStructureScope?.matchesPlan(plan, frozen, baseline) == true else {
                    throw BackendTransportError(.invalidMessage)
                }
            }
            if scoped.mariaDBStoredAppend {
                guard reply.plan?.matchesMariaDBStoredAppend(scoped, baseline: baseline) == true else {
                    throw BackendTransportError(.invalidMessage)
                }
            }
            if frozen.mariaDBMixedRebuild {
                guard mariaDBMixedReconstructionDraftPermitted,
                      reply.plan?.matchesMariaDBMixedRebuild(frozen, baseline: baseline) == true else { throw BackendTransportError(.invalidMessage) }
            } else if profile.engine == .mariadb, frozen.reconstruct == true {
                guard mariaDBNumericRebuildAvailable,
                      reply.plan?.matchesMariaDBNumericRebuild(frozen, baseline: baseline) == true else { throw BackendTransportError(.invalidMessage) }
            }
            if profile.engine == .mariadb, frozen.hasMariaDBAutoIncrementEnableShape {
                guard mariaDBAutoIncrementEnableDraftPermitted,
                      reply.plan?.matchesMariaDBAutoIncrementEnable(frozen, baseline: baseline) == true else { throw BackendTransportError(.invalidMessage) }
            }
            if profile.engine == .mariadb, frozen.hasMariaDBAutoIncrementRemovalShape {
                guard mariaDBAutoIncrementRemovalDraftPermitted,
                      reply.plan?.matchesMariaDBAutoIncrementRemoval(frozen, baseline: baseline) == true else { throw BackendTransportError(.invalidMessage) }
            }
            if profile.engine == .mariadb, frozen.dropTable {
                guard tableDropAvailable, reply.plan?.matchesMariaDBDropTable(frozen, baseline: baseline) == true else { throw BackendTransportError(.invalidMessage) }
            }
            if frozen.mariaDBDecimalNarrowing {
                guard mariaDBDecimalNarrowingDraftPermitted, reply.plan?.matchesMariaDBDecimalNarrowing(frozen, baseline: baseline) == true else {
                    throw BackendTransportError(.invalidMessage)
                }
            }
            if frozen.mariaDBVarcharNarrowing {
                guard mariaDBVarcharNarrowingDraftPermitted, reply.plan?.matchesMariaDBVarcharNarrowing(frozen, baseline: baseline) == true else {
                    throw BackendTransportError(.invalidMessage)
                }
            }
            if frozen.mariaDBVarcharWiden {
                guard mariaDBVarcharWidenDraftPermitted, reply.plan?.matchesMariaDBVarcharWiden(frozen, baseline: baseline) == true else {
                    throw BackendTransportError(.invalidMessage)
                }
            }
            if profile.engine == .mariadb, frozen.mariaDBCharsetChange != nil {
                guard mariaDBCharsetDraftPermitted, reply.plan?.matchesMariaDBCharset(frozen, baseline: baseline) == true else {
                    throw BackendTransportError(.invalidMessage)
                }
            }
            if profile.engine == .mariadb, frozen.mariaDBIntegerNarrowingChange != nil {
                guard mariaDBIntegerNarrowingDraftPermitted, reply.plan?.matchesMariaDBIntegerNarrowing(frozen, baseline: baseline) == true else {
                    throw BackendTransportError(.invalidMessage)
                }
            }
            if profile.engine == .mariadb, frozen.isMariaDBNativeStorageAppend {
                guard mariaDBNativeStorageAppendAvailable, reply.plan?.matchesMariaDBNativeStorageAppend(frozen, baseline: baseline) == true else { throw BackendTransportError(.invalidMessage) }
            }
            if frozen.mariaDBTimestampHistoryAppend {
                guard mariaDBTimestampHistoryAppendAvailable,
                      reply.plan?.matchesMariaDBTimestampHistoryAppend(frozen, baseline: baseline) == true else { throw BackendTransportError(.invalidMessage) }
            }
            if frozen.mariaDBTimestampHistory {
                guard mariaDBTimestampHistoryAvailable, reply.plan?.matchesMariaDBTimestampHistory(frozen, baseline: baseline) == true else { throw BackendTransportError(.invalidMessage) }
            }
            preview = reply.plan
        } catch { self.error = error.localizedDescription }
    }
    /// Validation is an explicit authorized read of the reviewed checks. Preview never calls it.
    func validateData() async {
        guard canValidateData, let plan = preview, let sessionID, validateBinding() else { return }
        let frozen = draft
        let invocation = StructureApply(planId: plan.id, digest: plan.digest, executionId: UUID().uuidString)
        isBusy = true; cancelRequested = false; error = nil; validation = nil
        defer { isBusy = false }
        do {
            guard let authorization = try await authorizeValidation(invocation, plan, sessionID) else { return }
            try requireBinding()
            guard preview == plan, draft == frozen, isDuckDBReconstruction || destructiveAvailable || mariaDBSignednessDraftPermitted || mariaDBIntegerNarrowingDraftPermitted || mariaDBCharsetDraftPermitted || mariaDBVarcharNarrowingDraftPermitted || mariaDBDecimalNarrowingDraftPermitted else {
                throw ExecutionPolicyError(message: "The draft changed. Prepare a fresh preview before validation.")
            }
            let reply = try await request("validate", .init(validation: invocation), authorization: authorization)
            guard validateBinding(), !closing, operationsAllowed() else { return }
            guard preview == plan, draft == frozen, reply.valid(for: "structure.validate.result"),
                  let report = reply.validation, report.executionId.utf8.elementsEqual(invocation.executionId.utf8),
                  report.planId.utf8.elementsEqual(plan.id.utf8), report.digest == plan.digest,
                  report.checks.map({ Data($0.id.utf8) }) == plan.validationChecks.map({ Data($0.id.utf8) }) else { throw BackendTransportError(.invalidMessage) }
            validation = report
        } catch { self.error = error.localizedDescription }
    }
    func apply() async {
        guard canApply, let plan = preview, let sessionID, validateBinding() else { return }
        isBusy = true; cancelRequested = false; error = nil
        let reviewedDraft = draft
        let reviewedValidation = validation
        let reviewedBaseline = baseline
        let file = duckDBInspectionOwner
        func record(_ execution: StructureOutcome) {
            var review = TableStructureExecutionReview(outcome: execution, plan: plan, draft: reviewedDraft, validation: reviewedValidation)
            if let file, let scope = duckDBStructureScope, let reviewedBaseline,
               let comparison = DuckDBInspectionComparison(baseline: reviewedBaseline, draft: reviewedDraft, scope: scope) {
                review.duckDBEvidence = .init(owner: file.digest, operation: scope.rawValue, digest: plan.digest,
                                             comparison: comparison, outcome: execution)
            }
            outcomeReview = review
            changed(review)
        }
        let apply = StructureApply(planId: plan.id, digest: plan.digest, executionId: UUID().uuidString)
        defer { isBusy = false; isApplying = false }
        do {
            try await requireCurrentComparison()
            let confirmsOnAssessment = duckDBStructureScope?.confirmsOnAssessment == true ||
                (duckDBStructureScope != nil && plan.destructive == true)
            if !confirmsOnAssessment && (duckDBStructureScope != nil || plan.requiresDestructiveAuthoring ||
                reviewedDraft.requiresDestructiveAuthoring || reviewedDraft.hasReconstructionIntent) {
                guard await confirmPlan(plan, reviewedDraft) else { return }
                try requireBinding()
                guard preview == plan, draft == reviewedDraft, authoringPermitted else {
                    throw ExecutionPolicyError(message: "The draft changed. Prepare a fresh preview.")
                }
            }
            guard let authorization = try await authorize(apply, plan, sessionID) else { return }
            try await requireCurrentComparison()
            if reboundDuckDBDraft, let savedDraftDocument {
                do { try await verifyDuckDBDraftFile(savedDraftDocument, baseline: baseline) }
                catch { preview = nil; throw error }
            }
            try requireBinding()
            guard preview == plan, draft == reviewedDraft, authoringPermitted else { throw ExecutionPolicyError(message: "The draft changed. Prepare a fresh preview.") }
            guard duckDBStructureScope == nil || file == DuckDBInspectionOwner(profile) else {
                preview = nil
                throw DuckDBInspectionOwner.changedFile
            }
            duckDBInspection = nil
            isApplying = true
            executionSessionID = sessionID
            if isDuckDBColumnAppend || isDuckDBColumnRename || isDuckDBReconstruction || isDuckDBARTIndex || isDuckDBARTIndexDrop || isDuckDBTableAction {
                columnEditExecutionBaseline = baseline
            }
            let reply = try await request("apply", .init(apply: apply), authorization: authorization)
            guard reply.valid(for: "structure.apply.result"), let acknowledged = reply.outcome,
                  matchesExecution(acknowledged, plan: plan, executionID: apply.executionId) else {
                throw BackendTransportError(.invalidMessage, outcomeUnknown: true)
            }
            // Preserve authoritative execution evidence even if the profile changed in flight.
            outcome = reply.outcome; preview = nil; baseline = nil
            if let observed = outcome?.observed { create = observed.target.create }
            else if outcome?.state == "applied" { create = false }
            if let outcome { record(outcome) }
            _ = validateBinding()
        } catch {
            self.error = error.localizedDescription
            if isApplying {
                let transport = error as? BackendTransportError
                let remote = (error as? BackendRemoteError)?.reply
                let unknown: Bool
                if let transport { unknown = transport.outcomeUnknown }
                else if let remote { unknown = remote.outcomeUnknown == true || remote.sqlNotExecuted != true }
                else { unknown = false }
                let cancelled = cancelRequested || error is CancellationError || remote?.category == "cancelled"
                let evidence: [StructureStepOutcome] = unknown
                    ? [.init(state: "unknown", message: "Aggregate completion was lost; unreported steps may have run. Reconcile before another edit.")]
                    : plan.sql.map { _ in .init(state: "notStarted", message: "No DDL was executed.") }
                outcome = .init(executionId: apply.executionId, planId: plan.id,
                    state: unknown ? "outcomeUnknown" : (cancelled ? "cancelled" : "failed"),
                    steps: evidence,
                    refreshError: "Reconcile explicitly to load the current structure.")
                if unknown && duckDBStructureScope != nil { unacknowledgedDuckDBExecutionID = apply.executionId }
                preview = nil; baseline = nil
                if let outcome { record(outcome) }
            }
        }
    }
    /// Reads the retained report from the original helper session. It never starts
    /// another connection or executes a reviewed SQL step.
    func checkExecutionStatus() async {
        guard canCheckExecutionStatus, let review = outcomeReview, let originalSession = sessionID,
              validateBinding() else { return }
        let originalTarget = target
        let originalDraft = draft
        isBusy = true
        cancelRequested = false
        error = nil
        statusNotice = nil
        defer { isBusy = false }
        do {
            let helperClosed = await sessionIsKnownClosed()
            try requireBinding()
            guard !helperClosed else {
                statusNotice = "The original structure helper is unavailable. Retained execution evidence is kept. Inspect the database before preparing another preview."
                return
            }
            let reply = try await request("status", .init())
            try requireBinding()
            guard sessionID == originalSession, target == originalTarget, draft == originalDraft,
                  outcomeReview?.id == review.id, outcomeReview?.plan == review.plan,
                  reply.valid(for: "structure.status.result") else {
                throw BackendTransportError(.invalidMessage)
            }
            guard let retained = reply.outcome else {
                statusNotice = duckDBStructureScope != nil ? "The original helper has no retained report. Use the Connections catalog to inspect the current table." :
                    "The original helper has no retained report. Inspect and load the current structure to resolve the existing outcome."
                return
            }
            guard matchesExecution(retained, plan: review.plan, executionID: review.id),
                  preservesAcknowledgements(retained, from: review.outcome, plan: review.plan) else {
                throw BackendTransportError(.invalidMessage)
            }
            if let report = reply.validation {
                guard report.valid, report.planId.utf8.elementsEqual(review.plan.id.utf8), report.digest == review.plan.digest,
                      report.checks.map({ Data($0.id.utf8) }) == review.plan.validationChecks.map({ Data($0.id.utf8) }) else {
                    throw BackendTransportError(.invalidMessage)
                }
            }
            var updated = review
            updated.outcome = retained
            if retained.state != "applying" {
                updated.duckDBEvidence = review.duckDBEvidence?.replacingOutcome(retained)
                unacknowledgedDuckDBExecutionID = nil
            }
            if let report = reply.validation { updated.validation = report }
            outcomeReview = updated
            outcome = retained
            baseline = nil
            preview = nil
            validation = nil
            if let observed = retained.observed { create = observed.target.create }
            else if retained.state == "applied" { create = false }
            if StructureTarget.intentBytes(retained) != StructureTarget.intentBytes(review.outcome) ||
                StructureTarget.intentBytes(updated.validation) != StructureTarget.intentBytes(review.validation) {
                changed(updated)
            }
            switch retained.state {
            case "applying":
                statusNotice = "The original execution is still in progress. Check its status again after completion."
            case "outcomeUnknown":
                statusNotice = duckDBStructureScope != nil ? "The helper still reports an unknown outcome. Use the Connections catalog to inspect the current table." :
                    "The helper still reports an unknown outcome. Inspect and load the current structure before another preview."
            default:
                statusNotice = duckDBStructureScope != nil ? "Retained execution acknowledgement loaded. Use the Connections catalog to inspect the current table." :
                    "Retained execution acknowledgement loaded. Load the current structure before preparing another preview."
            }
        } catch {
            self.error = "Execution status could not be verified. Retained execution evidence is kept. " + error.localizedDescription
        }
    }

    private func matchesExecution(_ value: StructureOutcome, plan: StructurePlan, executionID: String) -> Bool {
        guard value.valid, value.executionId.utf8.elementsEqual(executionID.utf8),
              value.planId.utf8.elementsEqual(plan.id.utf8), value.steps.count == plan.sql.count,
              value.droppedTarget == (plan.droppedTarget && value.state == "applied") else { return false }
        if isDuckDBTableAction {
            guard let original = columnEditExecutionBaseline else { return false }
            return DuckDBTableActions.matchesReceipt(value, plan: plan, draft: outcomeReview?.draft ?? draft, original: original)
        }
        if plan.droppedTarget && profile.engine == .mariadb { return value.observed == nil }
        if let scope = duckDBStructureScope {
            guard let observed = value.observed else { return value.state == "applying" || value.refreshError?.isEmpty == false }
            if (scope == .columnAppend || scope == .columnRename || scope == .reconstruction ||
                scope == .artIndex || scope == .artIndexDrop) && columnEditExecutionBaseline == nil { return false }
            let original = columnEditExecutionBaseline ?? baseline
            return value.state == "applied" && scope.observes(observed, target: plan.target, draft: outcomeReview?.draft ?? draft, original: original)
        }
        guard let observed = value.observed else { return true }
        let reviewed = outcomeReview?.draft ?? draft
        if reviewed.mariaDBTimestampHistoryAppend {
            guard value.state == "applied", value.steps.first?.message == nil, let column = reviewed.mariaDBTimestampHistoryAppendColumn,
                  observed.admitsMariaDBTimestampHistoryAppend, observed.target == plan.target,
                  let last = observed.columns.last, StructureTarget.sameIdentifier(last.name, column.name) else { return false }
            if let baseline { return observed.matchesMariaDBTimestampHistoryAppendResult(baseline, column: column) }
            return outcomeReview?.outcome.observed.map { $0 == observed } ?? true
        }
        if reviewed.mariaDBTimestampHistory {
            let created = StructureTarget(schema: plan.target.schema, table: plan.target.table, create: false)
            return value.state == "applied" && observed.observesMariaDBTimestampHistory(target: created, draft: reviewed)
        }
        guard observed.mariaDBTimestampHistory == nil else { return false }
        if let storage = outcomeReview?.draft.mariaDBCreateEngine ?? draft.mariaDBCreateEngine {
            return observed.observesMariaDBExplicitCreate(engine: storage, target: .init(schema: plan.target.schema, table: plan.target.table, create: false))
        }
        let expected = value.state == "applied" ? plan.resultTarget ?? plan.target : plan.target
        return observed.engine == profile.engine.rawValue && (observed.target.create == (plan.droppedTarget && value.state == "applied")) &&
            StructureTarget.sameIdentifier(observed.target.schema, expected.schema) &&
            StructureTarget.sameIdentifier(observed.target.table, expected.table)
    }

    private func preservesAcknowledgements(_ value: StructureOutcome, from previous: StructureOutcome, plan: StructurePlan) -> Bool {
        if duckDBStructureScope != nil && previous.state != "applying" &&
            unacknowledgedDuckDBExecutionID != previous.executionId {
            return StructureTarget.intentBytes(previous) == StructureTarget.intentBytes(value)
        }
        guard previous.steps.count == plan.sql.count else { return true }
        return previous.steps.indices.allSatisfy { index in
            previous.steps[index].state != "applied" || value.steps[index].state == "applied"
        }
    }

    var duckDBReports: [DuckDBStructureEvidence] {
        var ids = Set<String>()
        return ([outcomeReview?.duckDBEvidence, importedDuckDBEvidence] + historyReviews.map(\.duckDBEvidence))
            .compactMap { $0 }.filter { ids.insert($0.id).inserted }
    }

    var canInspectDuckDB: Bool {
        duckDBStructureScope != nil && !isBusy && !closing && !invalidated && operationsAllowed() &&
            preview == nil && outcome?.state != "applying"
    }

    func inspectDuckDB(_ evidence: DuckDBStructureEvidence) async {
        guard canInspectDuckDB, duckDBReports.contains(evidence), evidence.valid else { return }
        isBusy = true; cancelRequested = false; error = nil; statusNotice = nil; duckDBInspection = nil
        defer { isBusy = false }
        do {
            try requireBinding()
            guard let owner = DuckDBInspectionOwner(profile), owner.digest == evidence.owner else {
                throw DuckDBInspectionOwner.changedFile
            }
            if evidence.comparison.renameTo != nil, duckDBStructureScope != .tableActions {
                throw ExecutionPolicyError(message: "Open the table actions editor to inspect both names in a rename report.")
            }
            if evidence.comparison.needsViews, duckDBStructureScope != .reconstruction {
                throw ExecutionPolicyError(message: "Open the reconstruction editor to inspect the table and its views together.")
            }
            if (evidence.comparison.planned?.duckDBEnum != nil) != (duckDBStructureScope == .enumCreate) {
                throw ExecutionPolicyError(message: "Open the matching structure editor to inspect the table and type together.")
            }
            if (evidence.comparison.planned?.sequence != nil) != (duckDBStructureScope == .sequenceCreate) {
                throw ExecutionPolicyError(message: "Open the matching structure editor to inspect the table and sequence together.")
            }
            if sessionID != nil {
                let closed = await sessionIsKnownClosed()
                try requireBinding()
                if sessionNeedsReplacement || closed {
                    try await retireSessionForReload(helperClosed: closed)
                    baseline = nil
                    validation = nil
                }
            }
            if sessionID == nil { sessionID = try await connect() }
            try requireBinding()
            guard owner == DuckDBInspectionOwner(profile) else { throw DuckDBInspectionOwner.changedFile }
            let inspection = DuckDBInspection(planId: evidence.outcome.planId, executionId: evidence.id,
                device: owner.device, inode: owner.inode, tables: evidence.comparisons.map(\.table),
                includeMetadata: evidence.comparison.needsMetadata ? true : nil, includeViews: evidence.comparison.needsViews ? true : nil,
                sequence: evidence.comparison.planned?.sequence, duckDBEnum: evidence.comparison.planned?.duckDBEnum)
            let reply = try await request("migration.reconcile", .init(migration: .init(duckDBInspection: inspection)))
            try requireBinding()
            guard owner == DuckDBInspectionOwner(profile), !sessionNeedsReplacement,
                  reply.valid(for: "structure.migration.reconcile.result"),
                  let result = reply.migration?.duckDBInspection, result.matches(inspection) else {
                throw BackendTransportError(.invalidMessage)
            }
            duckDBInspection = result
        } catch { self.error = "Unable to inspect the current structure. " + error.localizedDescription }
    }

    func openDuckDBReport(from url: URL) async {
        guard duckDBStructureScope != nil, !isBusy, !closing else { return }
        isBusy = true; error = nil; fileNotice = nil
        defer { isBusy = false }
        do {
            let evidence = try await Task.detached {
                let file = try SQLFileBinding.read(url, maximumBytes: DuckDBStructureEvidence.maximumBytes)
                return try DuckDBStructureEvidence.decode(file.text)
            }.value
            guard !closing else { return }
            if let previous = duckDBReports.first(where: { $0.id == evidence.id }) {
                guard previous == evidence else {
                    throw ExecutionPolicyError(message: "A different receipt already exists for this execution. The original evidence is unchanged.")
                }
            } else { importedDuckDBEvidence = evidence }
            fileNotice = "Opened saved evidence for review. No database connection or SQL was requested."
        } catch { self.error = error.localizedDescription }
    }

    func saveDuckDBReport(to url: URL, expected: DuckDBStructureEvidence, version: SQLFileVersion?) async {
        guard !isBusy, !closing, duckDBReports.contains(expected) else { return }
        isBusy = true; error = nil; fileNotice = nil
        defer { isBusy = false }
        do {
            let text = try expected.encoded()
            _ = try await Task.detached {
                try SQLFileBinding.write(text, to: url, expectedVersion: version, maximumBytes: DuckDBStructureEvidence.maximumBytes)
            }.value
            fileNotice = "Saved the structure report. It cannot authorize or replay an execution."
        } catch { self.error = error.localizedDescription }
    }

    var portableDraft: StructureDraftDocument {
        if duckDBStructureScope != nil {
            if let pending = restoredDraftDocument, pending.target == target, pending.draft == draft { return pending }
            if let document = duckDBDraftDocument(revision: duckDBDraftRevision) { return document }
        }
        if let review = outcomeReview {
            return .init(engine: profile.engine, target: review.plan.target, draft: review.draft)
        }
        return .init(engine: profile.engine, target: target, draft: draft)
    }
    var canSaveDraft: Bool {
        comparedTable == nil && !isBusy && !closing && (duckDBStructureScope == nil || !invalidated && outcome == nil && baseline != nil) && portableDraft.valid
    }
    var canOpenDraft: Bool { comparedTable == nil && !isBusy && !closing && !invalidated && outcome == nil }
    var hasPendingDuckDBDraft: Bool { duckDBStructureScope != nil && restoredDraftDocument != nil }
    var draftFileLabel: String? {
        guard let draftFileURL else { return nil }
        return draftFileURL.lastPathComponent + (savedDraftDocument == portableDraft ? " · Saved" : " · Edited")
    }
    var exportablePlan: StructurePlan? {
        guard let scope = duckDBStructureScope else { return preview ?? outcomeReview?.plan }
        guard canApply, bindingIsCurrent(), sessionID != nil, !sessionNeedsReplacement, !cancelRequested,
              let owner = duckDBInspectionOwner, let revision = duckDBDraftRevision, let baseline, let preview,
              baseline.target == target, preview.valid, scope.matchesPlan(preview, draft, baseline),
              owner == DuckDBInspectionOwner(profile), revision == DuckDBStructureDraftBinding.fileRevision(profile) else { return nil }
        return preview
    }

    func saveDraft(to url: URL, expectedDocument: StructureDraftDocument, expectedVersion: SQLFileVersion?) async {
        guard canSaveDraft else { return }
        guard portableDraft == expectedDocument else { error = StructureDraftFileError.changedDraft.localizedDescription; return }
        isBusy = true
        error = nil
        defer { isBusy = false }
        do {
            if let scope = duckDBStructureScope {
                guard validateBinding(), let binding = expectedDocument.duckDBBinding, let baseline,
                      let path = profile.duckdb?.path else { throw StructureDraftFileError.incompatibleTarget }
                let destination = url.resolvingSymlinksInPath().standardizedFileURL
                let database = URL(fileURLWithPath: path).resolvingSymlinksInPath().standardizedFileURL
                guard destination != database, destination.path != database.path + ".wal" else { throw SQLFileBindingError.invalidTarget }
                try binding.verify(scope, profile: profile, document: expectedDocument, baseline: baseline,
                                   supportsTypedCreate: typedDuckDBCreateAvailable)
            }
            let version = try await Task.detached {
                try StructureDraftStore.write(expectedDocument, to: url, expectedVersion: expectedVersion)
            }.value
            draftFileURL = url
            draftFileVersion = version
            savedDraftDocument = expectedDocument
        } catch { self.error = error.localizedDescription }
    }

    func openDraft(from url: URL, expectedDocument: StructureDraftDocument, replaceReviewed: Bool) async {
        guard canOpenDraft else { return }
        guard portableDraft == expectedDocument, !hasDraft || replaceReviewed else {
            error = StructureDraftFileError.changedDraft.localizedDescription
            return
        }
        isBusy = true
        error = nil
        defer { isBusy = false }
        do {
            let loaded = try await Task.detached { try StructureDraftStore.read(url) }.value
            let document = loaded.document
            guard document.engine == profile.engine, StructureTarget.sameIdentifier(document.target.schema, schema),
                  document.target.create == create,
                  StructureTarget.sameIdentifier(document.target.table, table) || create && table.isEmpty else {
                throw StructureDraftFileError.incompatibleTarget
            }
            guard portableDraft == expectedDocument, outcome == nil, validateBinding() else {
                throw StructureDraftFileError.changedDraft
            }
            if let scope = duckDBStructureScope {
                guard let binding = document.duckDBBinding else { throw StructureDraftFileError.incompatibleTarget }
                try binding.verify(scope, profile: profile, document: document, baseline: baseline,
                                   supportsTypedCreate: typedDuckDBCreateAvailable)
                duckDBDraftRevision = nil
                reboundDuckDBDraft = false
            }
            table = document.target.table
            baseline = nil
            preview = nil
            operationSupport = nil
            draft = document.draft
            restoredDraftDocument = document
            draftFileURL = url
            draftFileVersion = loaded.version
            savedDraftDocument = document
            fileNotice = "Draft opened. Load current structure and prepare a fresh Preview SQL before Apply."
        } catch { self.error = error.localizedDescription }
    }

    func exportSQL(to url: URL, expectedPlan: StructurePlan, expectedVersion: SQLFileVersion?,
                   duckDBDestination: DuckDBStructureSQLExport.Destination? = nil) async {
        guard !isBusy, !closing, exportablePlan == expectedPlan else {
            error = StructureDraftFileError.changedDraft.localizedDescription
            return
        }
        isBusy = true
        error = nil
        defer { isBusy = false }
        do {
            if let scope = duckDBStructureScope {
                guard expectedVersion == nil, let baseline, let path = profile.duckdb?.path,
                      let revision = duckDBDraftRevision, let owner = duckDBInspectionOwner,
                      let session = sessionID else { throw StructureDraftFileError.changedDraft }
                let destination = try duckDBDestination ?? DuckDBStructureSQLExport.Destination(url)
                guard destination.url.absoluteString.utf8.elementsEqual(url.absoluteString.utf8) else {
                    throw SQLFileBindingError.invalidTarget
                }
                if reboundDuckDBDraft, let savedDraftDocument {
                    try await verifyDuckDBDraftFile(savedDraftDocument, baseline: baseline)
                }
                guard !(await sessionIsKnownClosed()) else {
                    throw ExecutionPolicyError(message: "The original connection is unavailable. Reload the structure and preview again.")
                }
                try await requireCurrentComparison()
                try requireBinding()
                guard sessionID == session, !sessionNeedsReplacement, outcome == nil, preview == expectedPlan,
                      self.baseline == baseline, target == baseline.target, owner == DuckDBInspectionOwner(profile),
                      authoringPermitted else { throw StructureDraftFileError.changedDraft }
                let text = try DuckDBStructureSQLExport.text(expectedPlan, scope: scope, baseline: baseline, draft: draft)
                try await Task.detached {
                    try destination.write(text, database: path, revision: revision)
                }.value
                fileNotice = "Reviewed SQL saved for manual execution. The script omits DBeer’s data checks and approval."
                return
            }
            let text = try StructureDraftStore.sql(expectedPlan)
            _ = try await Task.detached {
                try SQLFileBinding.write(text, to: url, expectedVersion: expectedVersion)
            }.value
            fileNotice = "Reviewed SQL saved. Review the current destination before executing the file."
        } catch { self.error = error.localizedDescription }
    }

    func setFileError(_ value: any Error) { error = value.localizedDescription }

    func discard(forClosing: Bool = false) {
        guard !isBusy, forClosing || !closing else { return }
        restoredDraftDocument = nil
        reboundDuckDBDraft = false
        draft = initialDraft; preview = nil
    }
    func stop() async {
        cancelRequested = true
        guard let sessionID, let queryID else { return }
        _ = try? await send(.cancel(sessionId: sessionID, queryId: queryID))
    }
    func beginClosing() -> Bool {
        guard !closing else { return false }
        closing = true
        return true
    }
    func cancelClosing() { closing = false }
    func close() async -> Bool {
        if !closing { closing = true }
        guard !isBusy else { return false }
        if let sessionID {
            do {
                let reply = try await send(.disconnect(sessionId: sessionID))
                guard reply.type == "disconnect.ack", reply.sessionId == sessionID else { throw BackendTransportError(.invalidMessage) }
            } catch {
                if !isBusy, await sessionIsKnownClosed() { self.sessionID = nil; return true }
                self.error = "The structure session could not be closed. Wait for its terminal outcome and try again."
                closing = false
                return false
            }
        }
        sessionID = nil
        return true
    }
}
