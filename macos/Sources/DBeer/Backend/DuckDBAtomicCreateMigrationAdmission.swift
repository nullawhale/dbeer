import Foundation

enum DuckDBAtomicCreateMigrationAdmission {
    static let purpose = "duckdbAtomicCreateMigration"
    static let capability = "duckdbAtomicCreateMigrationV1"
    static let groupCapability = "duckdbAtomicCreateGroupV1"
    static let createAppendCapability = "duckdbAtomicCreateAppendV1"
    static let createAppendGroupCapability = "duckdbAtomicCreateAppendGroupV1"
    static let afterCapability = "duckdbAtomicMigrationAfterV1"
    static let columnsCapability = "duckdbAtomicMigrationColumnsV1"
    static let maximumTables = 8
    static let maximumStatements = 8
    static let columnsRisk = "Each additional nullable column is added in order and checked before COMMIT."
    static let risk = "Both tables are created in one DuckDB transaction. A failed CREATE rolls back the group before COMMIT."
    static let groupRisk = "All tables are created in one DuckDB transaction. A failed CREATE rolls back the group before COMMIT."
    static let createAppendRisk = "The table creation and column append run in one DuckDB transaction. A failed change rolls both back before COMMIT."
    static let createAppendGroupRisk = "All table changes run in one DuckDB transaction. A failed change rolls back the group before COMMIT."
    static let ownerCapabilities = DuckDBStructureCreateAdmission.dedicatedCapabilities
        .subtracting([DuckDBStructureCreateAdmission.capability]).union([capability])

    // Match the helper's stable order. Pick the first ready object from the
    // original draft on every pass, including when a prerequisite just ran.
    static func executionOrder(_ objects: [StructureMigrationObject]) -> [StructureMigrationObject]? {
        guard objects.count <= maximumTables else { return nil }
        var done = Set<String>()
        var order: [StructureMigrationObject] = []
        while order.count < objects.count {
            guard let next = objects.first(where: { !done.contains($0.id) && $0.after.allSatisfy(done.contains) }) else {
                return nil
            }
            done.insert(next.id)
            order.append(next)
        }
        return order
    }

    static func validAdditionalColumns(_ object: StructureMigrationObject) -> Bool {
        guard let extra = object.duckDBAppendColumns, (1..<maximumStatements).contains(extra.count),
              object.target.schema == "main", extra.allSatisfy({ DuckDBColumnAppendAdmission.validIntent(.init(columns: [$0])) }) else {
            return false
        }
        if object.target.create {
            guard DuckDBStructureCreateAdmission.validDraft(object.draft, supportsTypedCreate: true),
                  object.draft.columns.count + extra.count <= DuckDBStructureCreateAdmission.maximumColumns else { return false }
        } else if !DuckDBColumnAppendAdmission.validIntent(object.draft) { return false }
        let names = (object.draft.columns + extra).map { column in
            column.name.utf8.map { (65...90).contains($0) ? $0 + 32 : $0 }
        }
        return Set(names).count == names.count
    }

    static func admitsDraft(_ draft: StructureMigrationDraft, supportsTypedCreate: Bool = false, supportsGroup: Bool = false,
                            supportsCreateAppend: Bool = false, supportsCreateAppendGroup: Bool = false, supportsAfter: Bool = false,
                            supportsColumns: Bool = false) -> Bool {
        admittedObjects(draft, supportsTypedCreate: supportsTypedCreate, supportsGroup: supportsGroup,
            supportsCreateAppend: supportsCreateAppend, supportsCreateAppendGroup: supportsCreateAppendGroup,
            supportsAfter: supportsAfter, supportsColumns: supportsColumns) != nil
    }

    static func referenceIssue(_ objects: [StructureMigrationObject]) -> String? {
        for child in objects {
            for key in child.draft.keys ?? [] where key.kind == "foreign" {
                guard let table = key.reference?.table, let local = key.columns, let remote = key.referenceColumns,
                      local.count == remote.count else { return "Choose both sides of the foreign key." }
                guard let parent = objects.first(where: {
                    DuckDBReconstructionAdmission.folded($0.target.table) == DuckDBReconstructionAdmission.folded(table)
                }) else { continue }
                guard child.id != parent.id, parent.target.create, parent.target.table.utf8.elementsEqual(table.utf8) else {
                    return "Use the exact name of a different CREATE target for the referenced table."
                }
                guard child.after.contains(parent.id) else {
                    return "Select the referenced table under Prerequisites before previewing this foreign key."
                }
                guard parent.draft.keys?.contains(where: { key in
                    ["primary", "unique"].contains(key.kind) && key.columns?.map { Data($0.utf8) } == remote.map { Data($0.utf8) }
                }) == true else { return "Match the complete primary or unique key in the referenced table’s declared order." }
                for (left, right) in zip(local, remote) {
                    guard let source = child.draft.columns.first(where: { $0.name.utf8.elementsEqual(left.utf8) }),
                          let target = parent.draft.columns.first(where: { $0.name.utf8.elementsEqual(right.utf8) }),
                          let native = DuckDBAppendColumnType.nativeType(source.type),
                          native == DuckDBAppendColumnType.nativeType(target.type) else {
                        return "Each foreign key column must have the same type as its referenced column."
                    }
                }
            }
        }
        return nil
    }

    private static func admittedObjects(_ draft: StructureMigrationDraft, supportsTypedCreate: Bool, supportsGroup: Bool,
                                        supportsCreateAppend: Bool, supportsCreateAppendGroup: Bool, supportsAfter: Bool,
                                        supportsColumns: Bool) -> [StructureMigrationObject]? {
        guard draft.version == 1, (1...(supportsGroup ? maximumTables : 2)).contains(draft.objects.count),
              (2...maximumStatements).contains(draft.duckDBStatementCount),
              !draft.hasDuckDBAppendColumns || supportsColumns && supportsGroup && supportsCreateAppend && supportsCreateAppendGroup,
              draft.repairs.isEmpty, draft.valid else { return nil }
        let targets = draft.objects.map { object in
            object.target.table.utf8.map { (65...90).contains($0) ? $0 + 32 : $0 }
        }
        let appends = draft.objects.filter { !$0.target.create }
        guard appends.isEmpty || supportsCreateAppend &&
            (appends.count == 1 && draft.objects.count == 2 || supportsGroup && supportsCreateAppendGroup) else { return nil }
        guard Set(targets).count == targets.count, referenceIssue(draft.objects) == nil, draft.objects.allSatisfy({ object in
            guard object.after.isEmpty || supportsAfter else { return false }
            if object.target.create {
                return DuckDBStructureCreateAdmission.target(object.target) &&
                    DuckDBStructureCreateAdmission.validDraft(object.draft, supportsTypedCreate: supportsTypedCreate)
            }
            return DuckDBColumnAppendAdmission.target(object.target) && DuckDBColumnAppendAdmission.validIntent(object.draft)
        }) else { return nil }
        return executionOrder(draft.objects)
    }

    static func admitsPlan(_ plan: StructureMigrationPlan, supportsTypedCreate: Bool = true, supportsGroup: Bool = true,
                           supportsCreateAppend: Bool = true, supportsCreateAppendGroup: Bool = true, supportsAfter: Bool = true,
                           supportsColumns: Bool = true) -> Bool {
        let count = plan.draft.objects.count
        let appendCount = plan.draft.objects.filter { !$0.target.create }.count
        let mixed = appendCount > 0 || plan.draft.hasDuckDBAppendColumns
        let targets = plan.baselines.map(\.target)
        let expectedRisk = mixed ? (count == 2 && appendCount == 1 && !plan.draft.hasDuckDBAppendColumns ? createAppendRisk : createAppendGroupRisk)
                                 : (count == 2 ? risk : groupRisk)
        guard plan.engine == "duckdb",
              mixed ? (plan.duckDBAtomicCreateAppend == true && plan.duckDBAtomicCreate == nil) :
                      (plan.duckDBAtomicCreate == true && plan.duckDBAtomicCreateAppend == nil),
              let objects = admittedObjects(plan.draft, supportsTypedCreate: supportsTypedCreate, supportsGroup: supportsGroup,
                  supportsCreateAppend: supportsCreateAppend, supportsCreateAppendGroup: supportsCreateAppendGroup,
                  supportsAfter: supportsAfter, supportsColumns: supportsColumns),
              !plan.destructive, plan.risks == [expectedRisk], plan.steps.count == count,
              targets == objects.map(\.target),
              let initial = plan.steps.first?.before, initial.count == count,
              let catalog = plan.baselines.first?.duckDBCatalog,
              plan.baselines.allSatisfy({
                  $0.duckDBCatalog?.utf8.elementsEqual(catalog.utf8) == true &&
                  ($0.target.create ? DuckDBStructureCreateAdmission.validBaselineShape($0) : DuckDBColumnAppendAdmission.admitsLoad($0))
              }) else { return false }
        // Every checkpoint retains the original ordered targets, including the
        // create flag, and one distinct identity per target for the entire plan.
        let identities = initial.map(\.identityDigest)
        guard Set(identities).count == count else { return false }
        return plan.steps.indices.allSatisfy { index in
            let step = plan.steps[index], object = objects[index], baseline = plan.baselines[index]
            let extra = object.duckDBAppendColumns ?? []
            var combined = object.draft
            combined.columns += extra
            guard step.objectId == object.id, step.target == object.target, step.draft == combined,
                  step.before.map(\.target) == targets, step.after.map(\.target) == targets,
                  step.before.map(\.identityDigest) == identities, step.after.map(\.identityDigest) == identities,
                  step.phase == "object", step.atomic, step.sql.count == 1 + extra.count, (step.consequences ?? []).isEmpty else { return false }
            for (offset, column) in extra.enumerated() {
                guard let sql = appendStatement(column, baseline: baseline, catalog: catalog),
                      step.sql[offset + 1].utf8.elementsEqual(sql.utf8) else { return false }
            }
            let additionalRisks = extra.isEmpty ? [] : [columnsRisk]
            if !object.target.create {
                guard let sql = DuckDBColumnAppendAdmission.statement(object.draft, baseline: baseline),
                      identities[index] == baseline.duckDBColumnAppendTableIdentity,
                      step.risks == [DuckDBColumnAppendAdmission.risk] + additionalRisks else { return false }
                return step.sql[0].utf8.elementsEqual(sql.utf8)
            }
            let risk = DuckDBStructureCreateAdmission.risk(object.draft)
            guard step.risks == [risk] + additionalRisks,
                  let sql = DuckDBStructureCreateAdmission.statement(object.draft, target: object.target, catalog: catalog,
                      supportsTypedCreate: supportsTypedCreate) else { return false }
            return step.sql[0].utf8.elementsEqual(sql.utf8)
        }
    }

    private static func appendStatement(_ column: StructureColumn, baseline: StructureBaseline, catalog: String) -> String? {
        if !baseline.target.create {
            return DuckDBColumnAppendAdmission.statement(.init(columns: [column]), baseline: baseline)
        }
        guard let native = DuckDBAppendColumnType.nativeType(column.type) else { return nil }
        func quote(_ name: String) -> String { "\"" + name.replacingOccurrences(of: "\"", with: "\"\"") + "\"" }
        let qualified = [catalog, baseline.target.schema, baseline.target.table].map(quote).joined(separator: ".")
        return "ALTER TABLE \(qualified) ADD COLUMN \(quote(column.name)) \(native);"
    }

    static func admitsOutcome(_ outcome: StructureMigrationOutcome) -> Bool {
        let mixed = outcome.duckDBAtomicCreateAppend == true && outcome.duckDBAtomicCreate == nil
        let createOnly = outcome.duckDBAtomicCreate == true && outcome.duckDBAtomicCreateAppend == nil
        guard mixed || createOnly, (1...maximumTables).contains(outcome.steps.count),
              outcome.steps.allSatisfy({ (1...(mixed ? maximumStatements : 1)).contains($0.statements.count) }) else {
            return false
        }
        let states = outcome.steps.map(\.state)
        let statements = outcome.steps.flatMap { $0.statements.map(\.state) }
        guard (2...maximumStatements).contains(statements.count) else { return false }
        let observations = outcome.steps.map { $0.observed ?? [] }
        switch outcome.state {
        case "applying":
            return states.allSatisfy { $0 == "notStarted" } && statements.allSatisfy { $0 == "notStarted" } && observations.allSatisfy(\.isEmpty)
        case "applied":
            guard outcome.reconciliationRequired, states.allSatisfy({ $0 == "applied" }), statements.allSatisfy({ $0 == "applied" }) else { return false }
            if observations.allSatisfy(\.isEmpty) { return true }
            guard observations.allSatisfy({ $0.count == 1 }) else { return false }
            let verified = observations.compactMap(\.first)
            let targets = verified.map { $0.target.table.utf8.map { (65...90).contains($0) ? $0 + 32 : $0 } }
            return verified.allSatisfy { !$0.target.create && $0.target.schema == "main" } &&
                Set(targets).count == verified.count && Set(verified.map(\.identityDigest)).count == verified.count
        case "outcomeUnknown":
            let remaining = statements.drop(while: { $0 == "unknown" })
            return outcome.reconciliationRequired && observations.allSatisfy(\.isEmpty) &&
                remaining.count < statements.count && remaining.allSatisfy { $0 == "notStarted" } &&
                states == outcome.steps.map { $0.statements.first?.state == "unknown" ? "outcomeUnknown" : "notStarted" }
        case "failed", "cancelled":
            guard outcome.reconciliationRequired, observations.allSatisfy(\.isEmpty) else { return false }
            let afterRollback = statements.drop(while: { $0 == "rolledBack" })
            let remaining = afterRollback.first == "failed" ? afterRollback.dropFirst() : afterRollback
            return remaining.allSatisfy { $0 == "notStarted" } &&
                states == outcome.steps.map { $0.statements.first?.state == "notStarted" ? "notStarted" : "failed" }
        default:
            return false
        }
    }

    static func matches(_ outcome: StructureMigrationOutcome, plan: StructureMigrationPlan) -> Bool {
        guard plan.duckDBAtomicCreate == outcome.duckDBAtomicCreate, plan.duckDBAtomicCreateAppend == outcome.duckDBAtomicCreateAppend,
              plan.steps.count == outcome.steps.count, plan.baselines.count == plan.steps.count, admitsOutcome(outcome) else { return false }
        return plan.steps.indices.allSatisfy { index in
            let outcomeStep = outcome.steps[index], planStep = plan.steps[index]
            guard let observation = outcomeStep.observed?.first else { return true }
            let expected = StructureTarget(schema: planStep.target.schema, table: planStep.target.table, create: false)
            guard observation.target == expected else { return false }
            let baseline = plan.baselines[index]
            return planStep.target.create || (observation.identityDigest == baseline.duckDBColumnAppendTableIdentity &&
                observation.fingerprint != baseline.fingerprint)
        }
    }
}

struct DuckDBAtomicCreateMigrationOwner {
    private let supportsTypedCreate: Bool
    private let supportsGroup: Bool
    private let supportsCreateAppend: Bool
    private let supportsCreateAppendGroup: Bool
    private let supportsAfter: Bool
    private let supportsColumns: Bool
    private var plan: StructureMigrationPlan?
    private var invocation: StructureApply?
    private var grant: String?
    private var dispatched = false
    private var outcome: StructureMigrationOutcome?

    init(supportsTypedCreate: Bool = false, supportsGroup: Bool = false, supportsCreateAppend: Bool = false,
         supportsCreateAppendGroup: Bool = false, supportsAfter: Bool = false, supportsColumns: Bool = false) {
        self.supportsTypedCreate = supportsTypedCreate
        self.supportsGroup = supportsGroup
        self.supportsCreateAppend = supportsCreateAppend
        self.supportsCreateAppendGroup = supportsCreateAppendGroup
        self.supportsAfter = supportsAfter
        self.supportsColumns = supportsColumns
    }

    mutating func admit(_ command: BackendCommand, live: Bool) throws {
        guard let session = command.sessionId else { throw BackendRequestError.invalidCommand }
        var expected = BackendCommand(type: command.type, requestId: command.requestId, sessionId: session)
        if command.type == "disconnect" {
            guard expected == command else { throw BackendRequestError.invalidCommand }
            return
        }
        guard let query = command.queryId, BackendMessage.validID(query) else { throw BackendRequestError.invalidCommand }
        expected.queryId = query
        if command.type == "cancel" {
            guard expected == command else { throw BackendRequestError.invalidCommand }
            if !dispatched { invocation = nil; grant = nil }
            return
        }
        if command.type == "operation.assess" {
            guard live, !dispatched, let operation = command.operations?.first, command.operations?.count == 1,
                  let apply = operation.structure, matches(apply),
                  operation == .init(type: "structure.migration.apply", structure: apply) else { throw BackendRequestError.invalidCommand }
            expected.operations = [operation]
            guard expected == command else { throw BackendRequestError.invalidCommand }
            invocation = apply
            grant = nil
            return
        }
        guard let payload = command.structure, payload.valid(for: command.type) else { throw BackendRequestError.invalidCommand }
        switch command.type {
        case "structure.load":
            guard live, !dispatched, let target = payload.target,
                  DuckDBStructureCreateAdmission.target(target) || supportsCreateAppend && DuckDBColumnAppendAdmission.target(target),
                  payload == .init(target: target) else { throw BackendRequestError.invalidCommand }
        case "structure.migration.preview":
            guard live, !dispatched, let draft = payload.migration?.draft,
                  DuckDBAtomicCreateMigrationAdmission.admitsDraft(draft, supportsTypedCreate: supportsTypedCreate,
                      supportsGroup: supportsGroup, supportsCreateAppend: supportsCreateAppend,
                      supportsCreateAppendGroup: supportsCreateAppendGroup, supportsAfter: supportsAfter, supportsColumns: supportsColumns),
                  payload == .init(migration: .init(draft: draft)) else { throw BackendRequestError.invalidCommand }
        case "structure.migration.apply":
            guard live, !dispatched, let invocation, let grant, command.authorization?.utf8.elementsEqual(grant.utf8) == true,
                  StructureTarget.intentBytes(payload.migration?.apply) == StructureTarget.intentBytes(Optional(invocation)),
                  payload == .init(migration: .init(apply: invocation)) else { throw BackendRequestError.invalidCommand }
            expected.authorization = grant
        case "structure.migration.status", "structure.migration.close":
            guard payload == .init(migration: .init()) else { throw BackendRequestError.invalidCommand }
        default:
            throw BackendRequestError.invalidCommand
        }
        expected.structure = payload
        guard expected == command else { throw BackendRequestError.invalidCommand }
        switch command.type {
        case "structure.load", "structure.migration.preview":
            plan = nil; invocation = nil; grant = nil
        case "structure.migration.apply":
            dispatched = true; grant = nil
        default: break
        }
    }

    mutating func receive(_ reply: BackendMessage, command: BackendCommand, started: Bool) throws {
        guard reply.type != "error" else { return }
        switch command.type {
        case "operation.assess":
            guard let assessment = reply.assessment, ["allow", "confirm"].contains(assessment.decision),
                  !assessment.policy.readOnly, assessment.operations.count == 1, assessment.operations[0].kind == "write",
                  let authorization = assessment.authorization, BackendMessage.validID(authorization) else {
                throw BackendTransportError(.invalidMessage)
            }
            grant = authorization
        case "structure.load":
            guard started, reply.connected == true, reply.transactionStatus == .idle, let baseline = reply.structure?.baseline,
                  baseline.engine == "duckdb", baseline.target == command.structure?.target,
                  (baseline.target.create ? DuckDBStructureCreateAdmission.validBaselineShape(baseline) :
                      supportsCreateAppend && DuckDBColumnAppendAdmission.admitsLoad(baseline)) else { throw BackendTransportError(.invalidMessage) }
        case "structure.migration.preview":
            guard started, reply.connected == true, reply.transactionStatus == .idle, let plan = reply.structure?.migration?.plan,
                  plan.valid, DuckDBAtomicCreateMigrationAdmission.admitsPlan(plan, supportsTypedCreate: supportsTypedCreate,
                      supportsGroup: supportsGroup, supportsCreateAppend: supportsCreateAppend,
                      supportsCreateAppendGroup: supportsCreateAppendGroup, supportsAfter: supportsAfter, supportsColumns: supportsColumns),
                  plan.draft == command.structure?.migration?.draft,
                  reply.structure?.migration?.draft == plan.draft else { throw BackendTransportError(.invalidMessage) }
            self.plan = plan
        case "structure.migration.apply", "structure.migration.status", "structure.migration.close":
            guard started, let migration = reply.structure?.migration,
                  reply.connected == true ? reply.transactionStatus == .idle : reply.transactionStatus == nil else {
                throw BackendTransportError(.invalidMessage)
            }
            guard let next = migration.outcome else {
                guard command.type != "structure.migration.apply", outcome == nil || command.type == "structure.migration.close" else {
                    throw BackendTransportError(.invalidMessage)
                }
                return
            }
            guard let plan, let invocation, dispatched, next.executionId.utf8.elementsEqual(invocation.executionId.utf8),
                  MigrationTransportAdmission.matches(next, plan: plan), migration.draft == plan.draft,
                  command.type != "structure.migration.apply" || next.state != "applying",
                  next.state != "outcomeUnknown" || reply.connected == false else { throw BackendTransportError(.invalidMessage) }
            if let outcome, outcome.state != "applying", outcome != next { throw BackendTransportError(.invalidMessage) }
            outcome = next
        default: break
        }
    }

    private func matches(_ apply: StructureApply) -> Bool {
        guard let plan else { return false }
        return apply.valid && apply.planId.utf8.elementsEqual(plan.id.utf8) && apply.digest == plan.digest
    }
}
