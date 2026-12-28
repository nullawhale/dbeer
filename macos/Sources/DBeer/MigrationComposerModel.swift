import Combine
import Foundation

@MainActor
final class MigrationComposerModel: ObservableObject, Identifiable {
    let id = UUID()
    let profile: SavedConnection
    let initialTarget: StructureTarget
    let allowsMariaDBMigrationCreate: Bool
    let allowsMariaDBOrdinaryMigration: Bool
    let allowsMariaDBSupportingIndex: Bool
    @Published var draft = StructureMigrationDraft(version: 1, objects: [], repairs: []) { didSet { preview = nil } }
    @Published private(set) var preview: StructureMigrationPlan?
    @Published private(set) var report: MigrationExecutionDocument?
    @Published private(set) var history: [MigrationExecutionDocument]
    @Published private(set) var observations: [StructureBaseline] = []
    @Published private(set) var repairBaseline: StructureBaseline?
    @Published private(set) var objectEditor: TableStructureEditorModel?
    @Published private(set) var isBusy = false
    @Published private(set) var isApplying = false
    @Published private(set) var closing = false
    @Published private(set) var invalidated = false
    @Published private(set) var error: String?
    @Published private(set) var notice: String?
    @Published private(set) var reconciliationRequired = false
    @Published private(set) var retainedIntentNeedsReview = false
    @Published private(set) var draftFileURL: URL?
    private(set) var draftFileVersion: SQLFileVersion?
    private var savedDocument: MigrationDraftDocument?
    private var sessionID: String?
    private var executionSessionID: String?
    private var sessionUnavailable = false
    private var previewOwner: DuckDBInspectionOwner?
    private var previewSessionID: String?
    private var previewRevision: String?
    private var unacknowledgedExecutionID: String?
    @Published private(set) var duckDBInspection: DuckDBInspectionResult?
    private var queryID: String?
    private var stopRequested = false
    private var editingObjectID: String?
    private let connect: () async throws -> String
    private let send: (BackendCommand) async throws -> BackendMessage
    private let authorize: (StructureApply, StructureMigrationPlan, String) async throws -> String?
    private let bindingIsCurrent: () -> Bool
    private let operationsAllowed: () -> Bool
    private let helperIsClosed: () async -> Bool
    private let supportsTypedDuckDBCreate: () -> Bool
    private let supportsDuckDBCreateGroup: () -> Bool
    private let supportsDuckDBCreateAppend: () -> Bool
    private let supportsDuckDBCreateAppendGroup: () -> Bool
    private let supportsDuckDBMigrationAfter: () -> Bool
    private let supportsDuckDBMigrationColumns: () -> Bool
    private let changed: (MigrationExecutionDocument) -> Void

    init(profile: SavedConnection, initialTarget: StructureTarget, history: [MigrationExecutionDocument] = [], connect: @escaping () async throws -> String,
         send: @escaping (BackendCommand) async throws -> BackendMessage,
         authorize: @escaping (StructureApply, StructureMigrationPlan, String) async throws -> String?,
         bindingIsCurrent: @escaping () -> Bool, operationsAllowed: @escaping () -> Bool = { true },
         helperIsClosed: @escaping () async -> Bool = { false }, allowsMariaDBSupportingIndex: Bool = false,
         allowsMariaDBOrdinaryMigration: Bool = false, allowsMariaDBMigrationCreate: Bool = false,
         supportsTypedDuckDBCreate: @escaping () -> Bool = { false },
         supportsDuckDBCreateGroup: @escaping () -> Bool = { false },
         supportsDuckDBCreateAppend: @escaping () -> Bool = { false },
         supportsDuckDBCreateAppendGroup: @escaping () -> Bool = { false },
         supportsDuckDBMigrationAfter: @escaping () -> Bool = { false },
         supportsDuckDBMigrationColumns: @escaping () -> Bool = { false },
         changed: @escaping (MigrationExecutionDocument) -> Void = { _ in }) {
        self.profile = profile; self.initialTarget = initialTarget; self.history = history; self.connect = connect; self.send = send; self.authorize = authorize
        self.bindingIsCurrent = bindingIsCurrent; self.operationsAllowed = operationsAllowed; self.helperIsClosed = helperIsClosed; self.changed = changed
        self.allowsMariaDBSupportingIndex = allowsMariaDBSupportingIndex
        self.allowsMariaDBOrdinaryMigration = allowsMariaDBOrdinaryMigration
        self.allowsMariaDBMigrationCreate = allowsMariaDBMigrationCreate
        self.supportsTypedDuckDBCreate = supportsTypedDuckDBCreate
        self.supportsDuckDBCreateGroup = supportsDuckDBCreateGroup
        self.supportsDuckDBCreateAppend = supportsDuckDBCreateAppend
        self.supportsDuckDBCreateAppendGroup = supportsDuckDBCreateAppendGroup
        self.supportsDuckDBMigrationAfter = supportsDuckDBMigrationAfter
        self.supportsDuckDBMigrationColumns = supportsDuckDBMigrationColumns
    }
    var usesDuckDBAtomicCreate: Bool { profile.engine == .duckdb }
    var duckDBCreateAppendAvailable: Bool { usesDuckDBAtomicCreate && supportsDuckDBCreateAppend() }
    var duckDBCreateAppendGroupAvailable: Bool {
        duckDBCreateAppendAvailable && supportsDuckDBCreateGroup() && supportsDuckDBCreateAppendGroup()
    }
    var duckDBMigrationAfterAvailable: Bool {
        usesDuckDBAtomicCreate && supportsDuckDBCreateGroup() && supportsDuckDBMigrationAfter()
    }
    var duckDBMigrationColumnsAvailable: Bool { duckDBCreateAppendGroupAvailable && supportsDuckDBMigrationColumns() }
    var canAddObject: Bool {
        draft.objects.count < objectLimit && (!usesDuckDBAtomicCreate ||
            draft.duckDBStatementCount < DuckDBAtomicCreateMigrationAdmission.maximumStatements)
    }
    var canAddDuckDBAppend: Bool {
        duckDBCreateAppendAvailable && canAddObject &&
            (duckDBCreateAppendGroupAvailable || draft.objects.count < 2 && draft.objects.allSatisfy(\.target.create))
    }
    var objectLimit: Int {
        guard usesDuckDBAtomicCreate else { return 16 }
        if !duckDBCreateAppendGroupAvailable, draft.objects.contains(where: { !$0.target.create }) { return 2 }
        return supportsDuckDBCreateGroup() ? DuckDBAtomicCreateMigrationAdmission.maximumTables : 2
    }
    var usesMariaDBScope: Bool { profile.engine == .mariadb }
    var hasMariaDBCreateIntent: Bool { usesMariaDBScope && draft.wantsMariaDBMigrationCreate }
    var editable: Bool { !isBusy && !closing && !invalidated && !reconciliationRequired && !retainedIntentNeedsReview && report == nil }
    var canPreview: Bool { editable && objectEditor == nil && operationsAllowed() && draft.valid && !sessionUnavailable && draftFitsScope }
    var canApply: Bool { editable && objectEditor == nil && operationsAllowed() && preview != nil && !profile.policy.readOnly && !sessionUnavailable }
    var canReconcile: Bool { !usesDuckDBAtomicCreate && !isBusy && !closing && !invalidated && report != nil && operationsAllowed() && !sessionUnavailable }
    var canCheckStatus: Bool { !isBusy && !closing && (!invalidated || usesDuckDBAtomicCreate) && executionSessionID != nil && executionSessionID == sessionID && operationsAllowed() }
    var hasIntent: Bool { !draft.objects.isEmpty || !draft.repairs.isEmpty }
    var portableDraft: MigrationDraftDocument { .init(draft: draft) }
    var draftFileLabel: String? { draftFileURL.map { $0.lastPathComponent + (savedDocument == portableDraft ? " · Saved" : " · Edited") } }
    var canSaveDraft: Bool { !isBusy && !closing && portableDraft.valid && (!usesDuckDBAtomicCreate || draftFitsScope) }
    var exportablePlan: StructureMigrationPlan? {
        guard usesDuckDBAtomicCreate else { return preview ?? report?.plan }
        guard canApply, draftFitsScope, bindingIsCurrent(), let preview, preview.isDuckDBAtomicMigration,
              let previewSessionID, previewSessionID == sessionID,
              let previewOwner, previewOwner == DuckDBInspectionOwner(profile),
              let previewRevision, previewRevision == DuckDBStructureDraftBinding.fileRevision(profile) else { return nil }
        return preview
    }

    private var draftFitsScope: Bool {
        if usesDuckDBAtomicCreate {
            return admitsDuckDBDraft(draft)
        }
        guard !draft.hasDuckDBAppendColumns else { return false }
        guard usesMariaDBScope else { return true }
        if hasMariaDBCreateIntent {
            guard let create = draft.mariaDBMigrationCreateObject else { return false }
            return permitsTarget(create.target)
        }
        return draft.objects.allSatisfy {
            permitsTarget($0.target) && $0.draft.isMariaDBMigrationUnit(schema: $0.target.schema, supportingIndexAllowed: allowsMariaDBSupportingIndex,
                ordinaryTarget: allowsMariaDBOrdinaryMigration ? $0.target : nil)
        } &&
            draft.repairs.allSatisfy { permitsTarget($0.target) && ($0.replacement?.reference.map(permitsTarget) ?? true) }
    }
    private func admitsDuckDBDraft(_ draft: StructureMigrationDraft) -> Bool {
        DuckDBAtomicCreateMigrationAdmission.admitsDraft(draft, supportsTypedCreate: supportsTypedDuckDBCreate(),
            supportsGroup: supportsDuckDBCreateGroup(), supportsCreateAppend: duckDBCreateAppendAvailable,
            supportsCreateAppendGroup: duckDBCreateAppendGroupAvailable, supportsAfter: duckDBMigrationAfterAvailable,
            supportsColumns: duckDBMigrationColumnsAvailable)
    }
    func permitsTarget(_ target: StructureTarget) -> Bool {
        if usesDuckDBAtomicCreate {
            return DuckDBStructureCreateAdmission.target(target) || duckDBCreateAppendAvailable && DuckDBColumnAppendAdmission.target(target)
        }
        guard usesMariaDBScope else { return true }
        guard StructureTarget.sameIdentifier(target.schema, initialTarget.schema) else { return false }
        return !target.create || (allowsMariaDBMigrationCreate && mariaDBRangeTailName(target.schema) && mariaDBRangeTailName(target.table))
    }

    func invalidate() { duckDBInspection = nil; invalidated = true; preview = nil; objectEditor?.invalidate(); error = "The connection or catalog changed. Retained intent and reports are kept. Close and reopen with the current connection." }
    private func requireBinding() throws {
        guard bindingIsCurrent(), !invalidated, !closing, !stopRequested, operationsAllowed() else {
            if !bindingIsCurrent() { invalidated = true; preview = nil }
            throw ExecutionPolicyError(message: "The migration was stopped or its connection changed. Retained evidence is kept.")
        }
    }
    private func ensureSession() async throws -> String {
        try requireBinding()
        guard !sessionUnavailable else { throw ExecutionPolicyError(message: "The original migration connection is unavailable. Check retained status, save the intent and report, then explicitly reopen on a fresh connection.") }
        if let sessionID { return sessionID }
        let fresh = try await connect()
        // Retain ownership even if the origin changes while connecting, so Close
        // still disconnects the newly created dedicated session.
        sessionID = fresh
        try requireBinding()
        return fresh
    }
    private func request(_ operation: String, _ payload: StructureMigrationRequest = .init(), authorization: String? = nil) async throws -> StructureMigrationReply {
        // Retained status belongs to this exact owner even if the origin profile has changed.
        if usesDuckDBAtomicCreate && operation == "status" {
            guard !closing, !stopRequested, operationsAllowed(), executionSessionID == sessionID else {
                throw BackendTransportError(.notReady)
            }
        } else {
            try requireBinding()
        }
        guard let sessionID else { throw BackendTransportError(.notReady) }
        if sessionUnavailable && operation != "status" && operation != "close" { throw BackendTransportError(.notReady) }
        let query = UUID().uuidString; queryID = query
        defer { queryID = nil }
        do {
            let command = BackendCommand(type: "structure.migration." + operation, requestId: UUID().uuidString,
                sessionId: sessionID, queryId: query, authorization: authorization, structure: .init(migration: payload))
            let reply = try await send(command)
            if reply.connected == false { sessionUnavailable = true }
            guard reply.type == command.terminalType, let value = reply.structure?.migration,
                  value.valid(for: reply.type) else { throw BackendTransportError(.invalidMessage) }
            return value
        } catch {
            if error is BackendTransportError || (error as? BackendRemoteError)?.reply.connected == false { sessionUnavailable = true }
            throw error
        }
    }
    func preparePreview() async {
        guard canPreview else { return }
        let frozen = draft
        let file = DuckDBInspectionOwner(profile)
        isBusy = true; error = nil; notice = nil; stopRequested = false; preview = nil
        duckDBInspection = nil
        defer { isBusy = false }
        do {
            let session = try await ensureSession()
            guard !usesDuckDBAtomicCreate || admitsDuckDBDraft(frozen) else {
                throw ExecutionPolicyError(message: "The connected helper does not support this migration draft.")
            }
            let revision = DuckDBStructureDraftBinding.fileRevision(profile)
            let reply = try await request("preview", .init(draft: frozen))
            try requireBinding()
            guard session == sessionID, draft == frozen, let plan = reply.plan, plan.valid, plan.engine == profile.engine.rawValue,
                  plan.isDuckDBAtomicMigration == usesDuckDBAtomicCreate,
                  plan.draft == frozen, reply.draft == frozen else { throw BackendTransportError(.invalidMessage) }
            guard file == DuckDBInspectionOwner(profile) else { throw DuckDBInspectionOwner.changedFile }
            previewOwner = file
            previewSessionID = session
            previewRevision = revision == DuckDBStructureDraftBinding.fileRevision(profile) ? revision : nil
            preview = plan
        } catch { self.error = error.localizedDescription }
    }
    func apply() async {
        guard canApply, let plan = preview, let owner = sessionID else { return }
        let frozen = draft
        let invocation = StructureApply(planId: plan.id, digest: plan.digest, executionId: UUID().uuidString)
        isBusy = true; error = nil; notice = nil; stopRequested = false
        defer { isBusy = false; isApplying = false }
        do {
            // Every migration requires exact whole-plan review, including every repair.
            guard let grant = try await authorize(invocation, plan, owner) else { return }
            try requireBinding()
            guard draft == frozen, StructureTarget.intentBytes(preview) == StructureTarget.intentBytes(Optional(plan)), sessionID == owner else { throw StructureDraftFileError.changedDraft }
            guard previewOwner == DuckDBInspectionOwner(profile) else {
                preview = nil
                throw DuckDBInspectionOwner.changedFile
            }
            executionSessionID = owner; isApplying = true
            let reply = try await request("apply", .init(apply: invocation), authorization: grant)
            guard let outcome = reply.outcome, outcome.executionId == invocation.executionId,
                  MigrationTransportAdmission.matches(outcome, plan: plan),
                  !usesDuckDBAtomicCreate || outcome.isDuckDBAtomicMigration && reply.draft == frozen else {
                throw BackendTransportError(.invalidMessage, outcomeUnknown: true)
            }
            retain(.init(plan: plan, outcome: outcome))
            if let retained = reply.draft { draft = retained }
            if !bindingIsCurrent() { invalidate() }
        } catch {
            self.error = error.localizedDescription
            guard isApplying else { return }
            let remote = (error as? BackendRemoteError)?.reply
            let unsentDuckDB = usesDuckDBAtomicCreate && error is BackendRequestError
            if unsentDuckDB { executionSessionID = nil }
            let unknown = !unsentDuckDB && ((error as? BackendTransportError)?.outcomeUnknown ??
                (remote.map { $0.outcomeUnknown == true || $0.sqlNotExecuted != true } ?? true))
            let state = unknown ? "outcomeUnknown" : (stopRequested ? "cancelled" : "failed")
            let outcomes = plan.steps.map { step in StructureMigrationStepOutcome(id: step.id, state: unknown ? "outcomeUnknown" : "notStarted",
                statements: step.sql.map { _ in .init(state: unknown ? "unknown" : "notStarted", message: unknown ? "Completion was lost. This statement may have run; reconciliation is required." : "No execution was acknowledged.") }) }
            var outcome = StructureMigrationOutcome(planId: plan.id, executionId: invocation.executionId,
                state: state, steps: outcomes, reconciliationRequired: true)
            outcome.duckDBAtomicCreate = plan.duckDBAtomicCreate
            outcome.duckDBAtomicCreateAppend = plan.duckDBAtomicCreateAppend
            if unknown && usesDuckDBAtomicCreate { unacknowledgedExecutionID = invocation.executionId }
            retain(.init(plan: plan, outcome: outcome))
        }
    }
    private func retain(_ evidence: MigrationExecutionDocument) {
        let value = MigrationExecutionDocument(plan: evidence.plan, outcome: evidence.outcome,
            duckDBOwner: usesDuckDBAtomicCreate ? previewOwner?.digest : nil)
        report = value; preview = nil; reconciliationRequired = true; retainedIntentNeedsReview = true
        changed(value)
    }
    func checkStatus() async {
        guard canCheckStatus, let old = report else { return }
        isBusy = true; error = nil; stopRequested = false
        defer { isBusy = false }
        do {
            guard !(await helperIsClosed()) else { throw BackendTransportError(.notReady) }
            let reply = try await request("status")
            guard let outcome = reply.outcome, outcome.executionId == old.id,
                  MigrationTransportAdmission.matches(outcome, plan: old.plan),
                  !usesDuckDBAtomicCreate || reply.draft == old.plan.draft,
                  (unacknowledgedExecutionID == old.id && old.outcome.state == "outcomeUnknown" && outcome.state != "applying") ||
                    MigrationTransportAdmission.preserves(outcome, previous: old.outcome, plan: old.plan) else {
                throw BackendTransportError(.invalidMessage)
            }
            unacknowledgedExecutionID = nil
            // Status never grants a new preview or replaces editable intent.
            retain(.init(plan: old.plan, outcome: outcome))
            notice = usesDuckDBAtomicCreate ? "Retained acknowledgement loaded. Inspect current structures separately."
                : "Retained acknowledgement loaded. Reconcile current structures explicitly before reviewing new intent."
        } catch { self.error = "Status could not be verified. The existing report is kept. " + error.localizedDescription }
    }
    func canInspect(_ document: MigrationExecutionDocument) -> Bool {
        usesDuckDBAtomicCreate && !isBusy && !closing && !invalidated && operationsAllowed() &&
            objectEditor == nil && preview == nil && document.duckDBOwner != nil && document.outcome.state != "applying" &&
            (report == document || history.contains(document))
    }

    /// Retire an unusable owner before opening a fresh one. An unavailable
    /// status or disconnected transport is not proof of process termination.
    private func prepareInspectionSession() async throws {
        if let original = sessionID {
            let closed = await helperIsClosed()
            try requireBinding()
            if sessionUnavailable || closed {
                if !closed {
                    do {
                        let reply = try await send(.disconnect(sessionId: original))
                        guard reply.type == "disconnect.ack", reply.sessionId == original else {
                            throw BackendTransportError(.invalidMessage)
                        }
                    } catch {
                        guard await helperIsClosed() else { throw error }
                    }
                }
                guard sessionID == original else { throw BackendTransportError(.invalidMessage) }
                sessionID = nil
                executionSessionID = nil
                sessionUnavailable = false
            }
        }
        _ = try await ensureSession()
    }

    func inspect(_ document: MigrationExecutionDocument) async {
        guard canInspect(document) else { return }
        isBusy = true; stopRequested = false; error = nil; notice = nil; duckDBInspection = nil
        defer { isBusy = false }
        do {
            try requireBinding()
            guard let owner = DuckDBInspectionOwner(profile), owner.digest == document.duckDBOwner,
                  let comparisons = document.comparisons else { throw DuckDBInspectionOwner.changedFile }
            let inspection = DuckDBInspection(planId: document.plan.id, executionId: document.id,
                device: owner.device, inode: owner.inode, tables: comparisons.map(\.table))
            try await prepareInspectionSession()
            try requireBinding()
            guard owner == DuckDBInspectionOwner(profile), inspection.valid else { throw DuckDBInspectionOwner.changedFile }
            let reply = try await request("reconcile", .init(duckDBInspection: inspection))
            try requireBinding()
            guard owner == DuckDBInspectionOwner(profile), let result = reply.duckDBInspection,
                  result.matches(inspection) else { throw BackendTransportError(.invalidMessage) }
            duckDBInspection = result
        } catch { self.error = "Unable to inspect current structures. " + error.localizedDescription }
    }

    func reconcile() async {
        guard canReconcile, let old = report else { return }
        isBusy = true; error = nil; stopRequested = false
        defer { isBusy = false }
        do {
            let reply = try await request("reconcile")
            try requireBinding()
            guard let retained = reply.draft, let observed = reply.observed, !observed.isEmpty,
                  observed.allSatisfy({ $0.engine == profile.engine.rawValue }), let outcome = reply.outcome,
                  outcome.executionId == old.id, MigrationTransportAdmission.matches(outcome, plan: old.plan),
                  MigrationTransportAdmission.preserves(outcome, previous: old.outcome, plan: old.plan), !outcome.reconciliationRequired else { throw BackendTransportError(.invalidMessage) }
            if let target = old.plan.mariaDBMigrationCreateTarget {
                guard retained == old.plan.draft, observed.count == 1, let current = observed.first,
                      StructureTarget.sameIdentifier(current.target.schema, target.schema),
                      StructureTarget.sameIdentifier(current.target.table, target.table) else {
                    throw BackendTransportError(.invalidMessage)
                }
            }
            let updated = MigrationExecutionDocument(plan: old.plan, outcome: outcome)
            report = updated; changed(updated); observations = observed; draft = retained; reconciliationRequired = false
            notice = "Current structures observed. Review the retained selection and remove completed or obsolete intent before preparing another plan. No SQL was replayed."
        } catch { self.error = error.localizedDescription }
    }
    func reviewRetainedIntent() {
        guard !usesDuckDBAtomicCreate, !isBusy, !closing, !invalidated, !reconciliationRequired, let old = report else { return }
        if !history.contains(where: { $0.id == old.id }) { history.append(old) }
        report = nil; retainedIntentNeedsReview = false; preview = nil
        // Require renewed destructive consent when building a new plan.
        for index in draft.objects.indices { draft.objects[index].draft.allowDestructive = nil }
        notice = "Retained intent is editable. Every selected entry will be included in the next fresh Preview; remove completed work explicitly."
    }
    func removeObject(_ id: String) {
        guard editable else { return }
        draft.objects.removeAll { $0.id == id }
        for index in draft.objects.indices { draft.objects[index].after.removeAll { $0 == id } }
    }
    func setPrerequisite(objectID: String, prerequisiteID: String, selected: Bool) {
        guard !usesDuckDBAtomicCreate || duckDBMigrationAfterAvailable, editable, objectID != prerequisiteID,
              let i = draft.objects.firstIndex(where: { $0.id == objectID }),
              draft.objects.contains(where: { $0.id == prerequisiteID }),
              draft.objects[i].after.contains(prerequisiteID) != selected else { return }
        var values = draft.objects[i].after.filter { $0 != prerequisiteID }
        if selected { values.append(prerequisiteID) }
        if usesDuckDBAtomicCreate {
            var candidate = draft.objects
            candidate[i].after = values
            guard DuckDBAtomicCreateMigrationAdmission.executionOrder(candidate) != nil else {
                error = "This prerequisite would create a cycle. Remove a conflicting prerequisite first."
                return
            }
            error = nil
        }
        draft.objects[i].after = values
    }
    func canAppendDuckDBColumn(to object: StructureMigrationObject) -> Bool {
        guard editable, objectEditor == nil, duckDBMigrationColumnsAvailable,
              draft.duckDBStatementCount < DuckDBAtomicCreateMigrationAdmission.maximumStatements else { return false }
        return !object.target.create || object.draft.columns.count + (object.duckDBAppendColumns?.count ?? 0) < DuckDBStructureCreateAdmission.maximumColumns
    }

    func addDuckDBColumn(to objectID: String) {
        guard let i = draft.objects.firstIndex(where: { $0.id == objectID }), canAppendDuckDBColumn(to: draft.objects[i]) else { return }
        var columns = draft.objects[i].duckDBAppendColumns ?? []
        columns.append(.init(name: "", type: .init(kind: "bigint"), nullable: true, default: .init(kind: "none")))
        draft.objects[i].duckDBAppendColumns = columns
    }

    func updateDuckDBColumn(_ objectID: String, at index: Int, name: String? = nil, type: StructureDataType? = nil) {
        guard editable, objectEditor == nil, duckDBMigrationColumnsAvailable,
              let i = draft.objects.firstIndex(where: { $0.id == objectID }),
              var columns = draft.objects[i].duckDBAppendColumns, columns.indices.contains(index) else { return }
        if let name { columns[index].name = name }
        if let type { columns[index].type = type }
        draft.objects[i].duckDBAppendColumns = columns
    }

    func removeDuckDBColumn(_ objectID: String, at index: Int) {
        guard editable, objectEditor == nil, duckDBMigrationColumnsAvailable,
              let i = draft.objects.firstIndex(where: { $0.id == objectID }),
              var columns = draft.objects[i].duckDBAppendColumns, columns.indices.contains(index) else { return }
        columns.remove(at: index)
        draft.objects[i].duckDBAppendColumns = columns.isEmpty ? nil : columns
    }

    func editObject(_ object: StructureMigrationObject?, target: StructureTarget) async {
        guard editable, target.valid, objectEditor == nil, object != nil || canAddObject else { return }
        guard permitsTarget(target) else { error = "Choose an eligible table in this database."; return }
        if usesDuckDBAtomicCreate {
            if let object, !draft.objects.contains(where: { $0 == object && $0.target == target }) { return }
            if object == nil && !target.create && !canAddDuckDBAppend {
                error = "A mixed DuckDB migration includes one new table and one column append."
                return
            }
            guard !hasDuckDBTargetAlias(target, except: object?.id) else {
                error = "Choose a different DuckDB table name."
                return
            }
        }
        if usesMariaDBScope {
            let otherObjects = draft.objects.contains { $0.id != object?.id }
            guard target.create ? (!otherObjects && draft.repairs.isEmpty) : !hasMariaDBCreateIntent else {
                error = "Create a MariaDB table in a separate migration."
                return
            }
        }
        isBusy = true; error = nil; stopRequested = false
        defer { isBusy = false }
        do {
            let owner = try await ensureSession()
            guard permitsTarget(target) else { throw ExecutionPolicyError(message: "The connected helper does not support this migration target.") }
            let duckDBScope: DuckDBStructureScope? = usesDuckDBAtomicCreate ? (target.create ? .table : .columnAppend) : nil
            let editor = TableStructureEditorModel(profile: profile, schema: target.schema, table: target.table, create: target.create,
                duckDBScope: duckDBScope, supportsTypedDuckDBCreate: supportsTypedDuckDBCreate,
                connect: { owner }, send: send, authorize: { _, _, _ in nil }, bindingIsCurrent: bindingIsCurrent,
                authoringSupported: { true }, indexAuthoringSupported: { self.profile.engine != .sqlite }, destructiveSupported: { true }, reconstructionSupported: { true }, changed: { _ in })
            editingObjectID = object?.id; objectEditor = editor
            // Ordinary structure loads retire the helper's migration preview.
            preview = nil
            await editor.load()
            try requireBinding()
            guard objectEditor === editor, editor.baseline != nil, !editor.invalidated else { throw ExecutionPolicyError(message: editor.error ?? "The table structure could not be loaded.") }
            if usesMariaDBScope, editor.baseline?.advanced != nil {
                throw ExecutionPolicyError(message: "MariaDB migrations require an ordinary InnoDB table.")
            }
            if let object { editor.draft = object.draft }
        } catch { objectEditor = nil; editingObjectID = nil; self.error = error.localizedDescription }
    }
    private func hasDuckDBTargetAlias(_ target: StructureTarget, except objectID: String?) -> Bool {
        func folded(_ name: String) -> [UInt8] { name.utf8.map { (65...90).contains($0) ? $0 + 32 : $0 } }
        return draft.objects.contains { $0.id != objectID && folded($0.target.table) == folded(target.table) }
    }

    func stageObject() {
        guard editable, let editor = objectEditor, editor.baseline != nil else { return }
        if usesDuckDBAtomicCreate {
            guard permitsTarget(editor.target), draft.repairs.isEmpty,
                  !hasDuckDBTargetAlias(editor.target, except: editingObjectID),
                  editingObjectID != nil || canAddObject else { return }
            if editor.target.create {
                guard DuckDBStructureCreateAdmission.validDraft(editor.draft, supportsTypedCreate: supportsTypedDuckDBCreate()) else {
                    error = supportsTypedDuckDBCreate()
                        ? "Choose distinct names and supported types. Check that the selected keys match the declared columns."
                        : "Choose distinct table and column names for a BIGINT primary key and a nullable BIGINT column."
                    return
                }
            } else if let baseline = editor.baseline,
                      !DuckDBColumnAppendAdmission.validDraft(editor.draft, for: baseline) || editingObjectID == nil && !canAddDuckDBAppend {
                error = "Choose a new nullable scalar column for the reviewed table."
                return
            }
        } else if !StructureDraftDocument(engine: profile.engine, target: editor.target, draft: editor.draft).valid {
            return
        }
        if usesMariaDBScope && editor.target.create {
            guard allowsMariaDBMigrationCreate, editor.draft.mariaDBMigrationCreateKey != nil,
                  draft.repairs.isEmpty, draft.objects.allSatisfy({ $0.id == editingObjectID }) else {
                error = "Create one empty InnoDB table with plain INT or BIGINT columns and one required primary key."
                return
            }
        } else if usesMariaDBScope && !editor.draft.isMariaDBMigrationUnit(schema: editor.target.schema, supportingIndexAllowed: allowsMariaDBSupportingIndex,
            ordinaryTarget: allowsMariaDBOrdinaryMigration ? editor.target : nil) {
            if allowsMariaDBOrdinaryMigration {
                error = "Stage one supported typed change per MariaDB table. Append one nullable INT or BIGINT or choose an eligible standalone table rename."
                return
            }
            error = allowsMariaDBSupportingIndex
                ? "Stage one column rename, plain index addition or foreign-key edit per MariaDB table."
                : "Stage one column rename or foreign-key edit per MariaDB table."
            return
        }
        let previous = draft.objects.first(where: { $0.id == editingObjectID })
        let value = StructureMigrationObject(id: editingObjectID ?? UUID().uuidString, target: editor.target, draft: editor.draft,
            after: previous?.after ?? [], duckDBAppendColumns: previous?.duckDBAppendColumns)
        guard !draft.objects.contains(where: { $0.id != value.id && $0.target == value.target }) else { error = "That table is already selected. Edit its existing intent."; return }
        if let i = draft.objects.firstIndex(where: { $0.id == value.id }) { draft.objects[i] = value }
        else if draft.objects.count < objectLimit { draft.objects.append(value) }
        objectEditor = nil; editingObjectID = nil
    }
    func cancelObjectEditor() { guard !isBusy else { return }; objectEditor = nil; editingObjectID = nil }
    func loadRepairTarget(_ target: StructureTarget) async {
        guard !usesDuckDBAtomicCreate, editable, target.valid, !target.create, !hasMariaDBCreateIntent else { return }
        guard permitsTarget(target) else { error = "MariaDB foreign-key repair requires an owner in the selected database."; return }
        isBusy = true; error = nil; stopRequested = false; repairBaseline = nil
        defer { isBusy = false }
        do {
            let owner = try await ensureSession(); let query = UUID().uuidString; queryID = query
            defer { queryID = nil }
            // Even an owner read without selected repairs retires that preview.
            preview = nil
            let reply = try await send(.init(type: "structure.load", requestId: UUID().uuidString, sessionId: owner, queryId: query, structure: .init(target: target)))
            try requireBinding()
            guard let baseline = reply.structure?.baseline, baseline.target == target, baseline.engine == profile.engine.rawValue else { throw BackendTransportError(.invalidMessage) }
            if usesMariaDBScope, baseline.advanced != nil {
                throw ExecutionPolicyError(message: "MariaDB foreign-key repair requires an ordinary InnoDB owner.")
            }
            repairBaseline = baseline
        } catch { self.error = error.localizedDescription }
    }
    func selectRepair(key: StructureKey) {
        guard !usesDuckDBAtomicCreate, editable, !hasMariaDBCreateIntent, let baseline = repairBaseline, key.supported, key.kind == "foreign", draft.repairs.count < 16,
              !(draft.repairs.contains { $0.target == baseline.target && StructureTarget.sameIdentifier($0.key, key.name) }) else { return }
        guard !usesMariaDBScope || key.reference.map(permitsTarget) == true else {
            error = "MariaDB foreign-key repair requires both tables in the selected database."
            return
        }
        // A user selects the exact owner and key; loading never selects repairs.
        let replacement = StructureKeyEdit(action: "add", kind: "foreign", name: key.name, columns: key.columns,
            reference: key.reference, referenceColumns: key.referenceColumns, onUpdate: key.onUpdate, onDelete: key.onDelete)
        draft.repairs.append(.init(id: UUID().uuidString, target: baseline.target, key: key.name, action: "replace", replacement: replacement))
    }
    func removeRepair(_ id: String) { guard editable else { return }; draft.repairs.removeAll { $0.id == id } }
    func setFileError(_ value: any Error) { error = value.localizedDescription }
    func saveDraft(to url: URL, expected: MigrationDraftDocument, version: SQLFileVersion?) async {
        guard canSaveDraft, portableDraft == expected else { error = StructureDraftFileError.changedDraft.localizedDescription; return }
        isBusy = true; error = nil
        defer { isBusy = false }
        do {
            let text = try expected.encoded()
            let saved = try await Task.detached { try SQLFileBinding.write(text, to: url, expectedVersion: version, maximumBytes: MigrationDraftDocument.maximumBytes) }.value
            draftFileURL = url; draftFileVersion = saved.version; savedDocument = expected
        } catch { self.error = error.localizedDescription }
    }
    func openDraft(from url: URL, expected: MigrationDraftDocument) async {
        guard editable, sessionID == nil, portableDraft == expected else { error = "Open portable intent in a new disconnected migration composer."; return }
        isBusy = true; error = nil
        defer { isBusy = false }
        do {
            let loaded = try await Task.detached { try SQLFileBinding.read(url, maximumBytes: MigrationDraftDocument.maximumBytes) }.value
            let document = try MigrationDraftDocument.decode(loaded.text)
            guard usesDuckDBAtomicCreate ? admitsDuckDBDraft(document.draft) : !document.draft.hasDuckDBAppendColumns else {
                throw StructureDraftFileError.incompatibleTarget
            }
            guard portableDraft == expected, sessionID == nil, !closing else { throw StructureDraftFileError.changedDraft }
            draft = document.draft; observations = []; preview = nil; repairBaseline = nil
            draftFileURL = url; draftFileVersion = loaded.version; savedDocument = document
            notice = "Portable intent opened disconnected. Review this destination, renew destructive opt-ins and request a fresh Preview."
        } catch { self.error = error.localizedDescription }
    }
    var canOpenDraft: Bool { editable && sessionID == nil }
    func saveReport(to url: URL, expected: MigrationExecutionDocument, version: SQLFileVersion?) async {
        guard !isBusy, !closing, report == expected || history.contains(expected) else { error = StructureDraftFileError.changedDraft.localizedDescription; return }
        isBusy = true; error = nil
        defer { isBusy = false }
        do {
            let text = try expected.encoded()
            _ = try await Task.detached { try SQLFileBinding.write(text, to: url, expectedVersion: version, maximumBytes: MigrationExecutionDocument.maximumBytes) }.value
            notice = "The immutable reviewed plan and execution report were saved independently of the editable draft."
        } catch { self.error = error.localizedDescription }
    }
    func openReport(from url: URL) async {
        guard !isBusy, !closing else { return }
        isBusy = true; error = nil
        defer { isBusy = false }
        do {
            let loaded = try await Task.detached { try SQLFileBinding.read(url, maximumBytes: MigrationExecutionDocument.maximumBytes) }.value
            let value = try MigrationExecutionDocument.decode(loaded.text)
            if let previous = report?.id == value.id ? report : history.first(where: { $0.id == value.id }) {
                guard StructureTarget.intentBytes(previous) == StructureTarget.intentBytes(value) else {
                    throw ExecutionPolicyError(message: "A different receipt already exists for this execution. The original evidence is unchanged.")
                }
            } else { history.append(value) }
            notice = "Saved evidence opened for review. It cannot authorize or replay an execution."
        } catch { self.error = error.localizedDescription }
    }
    func exportSQL(to url: URL, expected: StructureMigrationPlan, version: SQLFileVersion?) async {
        if usesDuckDBAtomicCreate, await helperIsClosed() {
            error = "The original migration connection is unavailable. Reopen the intent and preview it again."
            return
        }
        guard !isBusy, !closing, let plan = exportablePlan, let bytes = StructureTarget.intentBytes(plan),
              bytes == StructureTarget.intentBytes(expected) else {
            error = StructureDraftFileError.changedDraft.localizedDescription
            return
        }
        isBusy = true; error = nil; notice = nil
        defer { isBusy = false }
        do {
            let text = MigrationReviewText.sql(plan)
            guard !text.isEmpty else { throw StructureDraftFileError.changedDraft }
            let path = usesDuckDBAtomicCreate ? profile.duckdb?.path : nil
            let revision = previewRevision
            if let path {
                let source = URL(fileURLWithPath: path).resolvingSymlinksInPath()
                guard url.pathExtension.lowercased() == "sql", url.resolvingSymlinksInPath() != source,
                      version.map({ String($0.identity.inode) != previewOwner?.inode ||
                          String(UInt32(truncatingIfNeeded: $0.identity.device)) != previewOwner?.device }) ?? true else {
                    throw SQLFileBindingError.invalidTarget
                }
            }
            _ = try await Task.detached {
                try SQLFileBinding.write(text, to: url, expectedVersion: version, maximumBytes: 8 * 1_024 * 1_024) { stage, _ in
                    if let path, stage == .willDisplace || stage == .willPublish {
                        guard let revision, revision == DuckDBStructureDraftBinding.revision(of: path) else {
                            throw StructureDraftFileError.changedDraft
                        }
                    }
                }
            }.value
            notice = "Reviewed SQL exported for manual execution. The file carries no freshness checks or execution authority."
        } catch { self.error = error.localizedDescription }
    }
    func stop() async {
        stopRequested = true
        await objectEditor?.stop()
        guard let sessionID, let queryID else { return }
        _ = try? await send(.cancel(sessionId: sessionID, queryId: queryID))
    }
    func beginClosing() -> Bool { guard !closing else { return false }; closing = true; return true }
    func cancelClosing() { closing = false }
    func close() async -> Bool {
        guard !isBusy else { return false }
        closing = true
        guard let sessionID else { return true }
        do {
            let reply = try await send(.disconnect(sessionId: sessionID))
            guard reply.type == "disconnect.ack", reply.sessionId == sessionID else { throw BackendTransportError(.invalidMessage) }
        } catch {
            guard await helperIsClosed() else { closing = false; self.error = "The migration session could not be closed. Retained evidence is kept; wait for completion and try again."; return false }
        }
        self.sessionID = nil; executionSessionID = nil; objectEditor = nil
        return true
    }
}

enum MigrationReviewText {
    static func prerequisites(for step: StructureMigrationStep, in plan: StructureMigrationPlan) -> String? {
        guard plan.isDuckDBAtomicMigration,
              let after = plan.draft.objects.first(where: { $0.id == step.objectId })?.after, !after.isEmpty else { return nil }
        let numbers = plan.steps.indices.filter { after.contains(plan.steps[$0].objectId) }.map { String($0 + 1) }
        return (numbers.count == 1 ? "After step " : "After steps ") + numbers.joined(separator: ", ")
    }

    static func sql(_ plan: StructureMigrationPlan) -> String {
        func comment(_ value: String) -> String { value.components(separatedBy: .newlines).map { "-- " + $0 }.joined(separator: "\n") }
        if plan.engine == "duckdb" || plan.isDuckDBAtomicMigration {
            // Admission regenerates each statement from the typed draft and its observed catalog.
            guard plan.isDuckDBAtomicMigration, plan.valid else { return "" }
            var lines = [
                "-- DBeer reviewed DuckDB migration for manual execution.",
                "-- Verify the file, schema and data before running this transaction in a fresh session.",
                "-- This script carries no freshness checks, authorization or outcome tracking.",
                "-- Stop on the first error and roll back. If the commit outcome is unknown, inspect it before any retry.",
                "BEGIN TRANSACTION;"
            ]
            for (index, step) in plan.steps.enumerated() {
                let after = prerequisites(for: step, in: plan).map { " · " + $0 } ?? ""
                lines.append("-- Step \(index + 1)" + after)
                lines += step.risks.map(comment)
                lines += step.sql
            }
            lines.append("COMMIT;")
            return lines.joined(separator: "\n") + "\n"
        }
        let warnings = plan.risks.flatMap { $0.components(separatedBy: .newlines) }.map { "-- Warning: " + $0 }
        let header = ["-- DBeer reviewed migration: MANUAL execution.", comment("Plan: " + plan.id), comment("Digest: " + plan.digest),
            "-- The whole migration is non-atomic. Earlier committed groups survive later failure.",
            "-- Review this destination. This file carries no freshness checks, authorization or outcome tracking."] + warnings
        let steps = plan.steps.enumerated().map { i, step in
            let consequences = (step.consequences ?? []).flatMap { ($0.object + ": " + $0.message).components(separatedBy: .newlines) }.map { "-- Consequence: " + $0 }
            let risks = step.risks.map { comment("Warning: " + $0) }
            return ([comment("Step \(i + 1): " + step.id + " · " + step.phase), comment("Digest: " + step.digest)] + risks + consequences + step.sql).joined(separator: "\n")
        }
        return header.joined(separator: "\n") + "\n\n" + steps.joined(separator: "\n\n") + "\n"
    }
    static func confirmation(_ plan: StructureMigrationPlan) -> String {
        if plan.isDuckDBAtomicMigration, plan.draft.hasDuckDBAppendColumns || plan.draft.objects.contains(where: { !$0.after.isEmpty }) {
            let statements = plan.steps.enumerated().map { index, step in
                let detail = prerequisites(for: step, in: plan).map { " · " + $0 } ?? ""
                return "Step \(index + 1)" + detail + "\n" + step.sql.joined(separator: "\n")
            }
            return "Apply these changes in the following order in one DuckDB transaction?\n\n" +
                statements.joined(separator: "\n\n") + "\n\n" + plan.risks.joined(separator: "\n")
        }
        if plan.duckDBAtomicCreateAppend == true {
            if plan.steps.count != 2 || plan.steps.allSatisfy({ !$0.target.create }) {
                return "Apply these \(plan.steps.count) table changes in one DuckDB transaction?\n\n" +
                    plan.steps.flatMap(\.sql).joined(separator: "\n\n") + "\n\n" + plan.risks.joined(separator: "\n")
            }
            return "Create the table and append the column in one DuckDB transaction?\n\n" +
                plan.steps.flatMap(\.sql).joined(separator: "\n\n") + "\n\n" + plan.risks.joined(separator: "\n")
        }
        if plan.duckDBAtomicCreate == true {
            return "Create these \(plan.steps.count) tables in one DuckDB transaction?\n\n" +
                plan.steps.flatMap(\.sql).joined(separator: "\n\n") + "\n\n" + plan.risks.joined(separator: "\n")
        }
        return "Apply every exact reviewed migration group and selected repair?\n\n" + sql(plan) + "\n" + plan.steps.map { step in
            "Expected before " + step.id + ": " + step.before.map { $0.target.schema + "." + $0.target.table + " at " + $0.initialFingerprint + " after [" + $0.afterSteps.joined(separator: ", ") + "]" }.joined(separator: "; ") +
            "\nExpected after: " + step.after.map { $0.target.schema + "." + $0.target.table + " after [" + $0.afterSteps.joined(separator: ", ") + "]" }.joined(separator: "; ") +
            "\n" + step.risks.joined(separator: "\n")
        }.joined(separator: "\n\n")
    }
}
