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
    private var queryID: String?
    private var stopRequested = false
    private var editingObjectID: String?
    private let connect: () async throws -> String
    private let send: (BackendCommand) async throws -> BackendMessage
    private let authorize: (StructureApply, StructureMigrationPlan, String) async throws -> String?
    private let bindingIsCurrent: () -> Bool
    private let operationsAllowed: () -> Bool
    private let helperIsClosed: () async -> Bool
    private let changed: (MigrationExecutionDocument) -> Void

    init(profile: SavedConnection, initialTarget: StructureTarget, history: [MigrationExecutionDocument] = [], connect: @escaping () async throws -> String,
         send: @escaping (BackendCommand) async throws -> BackendMessage,
         authorize: @escaping (StructureApply, StructureMigrationPlan, String) async throws -> String?,
         bindingIsCurrent: @escaping () -> Bool, operationsAllowed: @escaping () -> Bool = { true },
         helperIsClosed: @escaping () async -> Bool = { false }, allowsMariaDBSupportingIndex: Bool = false,
         allowsMariaDBOrdinaryMigration: Bool = false, allowsMariaDBMigrationCreate: Bool = false,
         changed: @escaping (MigrationExecutionDocument) -> Void = { _ in }) {
        self.profile = profile; self.initialTarget = initialTarget; self.history = history; self.connect = connect; self.send = send; self.authorize = authorize
        self.bindingIsCurrent = bindingIsCurrent; self.operationsAllowed = operationsAllowed; self.helperIsClosed = helperIsClosed; self.changed = changed
        self.allowsMariaDBSupportingIndex = allowsMariaDBSupportingIndex
        self.allowsMariaDBOrdinaryMigration = allowsMariaDBOrdinaryMigration
        self.allowsMariaDBMigrationCreate = allowsMariaDBMigrationCreate
    }
    var usesDuckDBAtomicCreate: Bool { profile.engine == .duckdb }
    var objectLimit: Int { usesDuckDBAtomicCreate ? 2 : 16 }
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
    var exportablePlan: StructureMigrationPlan? { usesDuckDBAtomicCreate ? nil : (preview ?? report?.plan) }

    private var draftFitsScope: Bool {
        if usesDuckDBAtomicCreate { return DuckDBAtomicCreateMigrationAdmission.admitsDraft(draft) }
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
    func permitsTarget(_ target: StructureTarget) -> Bool {
        if usesDuckDBAtomicCreate { return DuckDBStructureCreateAdmission.target(target) }
        guard usesMariaDBScope else { return true }
        guard StructureTarget.sameIdentifier(target.schema, initialTarget.schema) else { return false }
        return !target.create || (allowsMariaDBMigrationCreate && mariaDBRangeTailName(target.schema) && mariaDBRangeTailName(target.table))
    }

    func invalidate() { invalidated = true; preview = nil; objectEditor?.invalidate(); error = "The connection or catalog changed. Retained intent and reports are kept. Close and reopen with the current connection." }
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
        isBusy = true; error = nil; notice = nil; stopRequested = false; preview = nil
        defer { isBusy = false }
        do {
            _ = try await ensureSession()
            let reply = try await request("preview", .init(draft: frozen))
            try requireBinding()
            guard draft == frozen, let plan = reply.plan, plan.valid, plan.engine == profile.engine.rawValue,
                  (plan.duckDBAtomicCreate == true) == usesDuckDBAtomicCreate,
                  plan.draft == frozen, reply.draft == frozen else { throw BackendTransportError(.invalidMessage) }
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
            executionSessionID = owner; isApplying = true
            let reply = try await request("apply", .init(apply: invocation), authorization: grant)
            guard let outcome = reply.outcome, outcome.executionId == invocation.executionId,
                  MigrationTransportAdmission.matches(outcome, plan: plan),
                  !usesDuckDBAtomicCreate || outcome.duckDBAtomicCreate == true && reply.draft == frozen else {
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
            if usesDuckDBAtomicCreate { outcome.duckDBAtomicCreate = true }
            retain(.init(plan: plan, outcome: outcome))
        }
    }
    private func retain(_ value: MigrationExecutionDocument) {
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
                  MigrationTransportAdmission.matches(outcome, plan: old.plan), MigrationTransportAdmission.preserves(outcome, previous: old.outcome, plan: old.plan) else { throw BackendTransportError(.invalidMessage) }
            // Status never grants a new preview or replaces editable intent.
            retain(.init(plan: old.plan, outcome: outcome))
            notice = usesDuckDBAtomicCreate ? "Retained acknowledgement loaded. Refresh the Connections catalog to inspect the current tables."
                : "Retained acknowledgement loaded. Reconcile current structures explicitly before reviewing new intent."
        } catch { self.error = "Status could not be verified. The existing report is kept. " + error.localizedDescription }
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
        guard !usesDuckDBAtomicCreate, editable, objectID != prerequisiteID, let i = draft.objects.firstIndex(where: { $0.id == objectID }), draft.objects.contains(where: { $0.id == prerequisiteID }) else { return }
        var values = draft.objects[i].after.filter { $0 != prerequisiteID }
        if selected { values.append(prerequisiteID) }
        draft.objects[i].after = values
    }
    func editObject(_ object: StructureMigrationObject?, target: StructureTarget) async {
        guard editable, target.valid, objectEditor == nil, object != nil || draft.objects.count < objectLimit else { return }
        guard permitsTarget(target) else { error = "Choose an eligible table in this database."; return }
        if usesDuckDBAtomicCreate {
            if let object, !draft.objects.contains(where: { $0 == object && $0.target == target }) { return }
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
            let editor = TableStructureEditorModel(profile: profile, schema: target.schema, table: target.table, create: target.create,
                duckDBScope: usesDuckDBAtomicCreate ? .table : nil, connect: { owner }, send: send, authorize: { _, _, _ in nil }, bindingIsCurrent: bindingIsCurrent,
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
            guard permitsTarget(editor.target), DuckDBStructureCreateAdmission.validDraft(editor.draft), draft.repairs.isEmpty,
                  !hasDuckDBTargetAlias(editor.target, except: editingObjectID),
                  editingObjectID != nil || draft.objects.count < objectLimit else {
                error = "Choose distinct table and column names for a BIGINT primary key and a nullable BIGINT column."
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
        let value = StructureMigrationObject(id: editingObjectID ?? UUID().uuidString, target: editor.target, draft: editor.draft,
            after: draft.objects.first(where: { $0.id == editingObjectID })?.after ?? [])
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
            guard !usesDuckDBAtomicCreate || DuckDBAtomicCreateMigrationAdmission.admitsDraft(document.draft) else {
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
            if !history.contains(where: { $0.id == value.id }) { history.append(value) }
            notice = "Saved evidence opened for review. It cannot authorize, reconcile or replay an execution."
        } catch { self.error = error.localizedDescription }
    }
    func exportSQL(to url: URL, expected: StructureMigrationPlan, version: SQLFileVersion?) async {
        guard !usesDuckDBAtomicCreate, !isBusy, !closing, StructureTarget.intentBytes(exportablePlan) == StructureTarget.intentBytes(Optional(expected)) else { error = StructureDraftFileError.changedDraft.localizedDescription; return }
        isBusy = true; error = nil
        defer { isBusy = false }
        do {
            // Export binds to the exact immutable reviewed SQL, including historical plans.
            let text = MigrationReviewText.sql(expected)
            _ = try await Task.detached { try SQLFileBinding.write(text, to: url, expectedVersion: version, maximumBytes: 8 * 1_024 * 1_024) }.value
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
    static func sql(_ plan: StructureMigrationPlan) -> String {
        func comment(_ value: String) -> String { value.components(separatedBy: .newlines).map { "-- " + $0 }.joined(separator: "\n") }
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
        if plan.duckDBAtomicCreate == true {
            return "Create these two tables in one DuckDB transaction?\n\n" +
                plan.steps.flatMap(\.sql).joined(separator: "\n\n") + "\n\n" + plan.risks.joined(separator: "\n")
        }
        return "Apply every exact reviewed migration group and selected repair?\n\n" + sql(plan) + "\n" + plan.steps.map { step in
            "Expected before " + step.id + ": " + step.before.map { $0.target.schema + "." + $0.target.table + " at " + $0.initialFingerprint + " after [" + $0.afterSteps.joined(separator: ", ") + "]" }.joined(separator: "; ") +
            "\nExpected after: " + step.after.map { $0.target.schema + "." + $0.target.table + " after [" + $0.afterSteps.joined(separator: ", ") + "]" }.joined(separator: "; ") +
            "\n" + step.risks.joined(separator: "\n")
        }.joined(separator: "\n\n")
    }
}
