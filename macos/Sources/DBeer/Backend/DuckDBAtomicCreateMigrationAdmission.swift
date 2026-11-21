import Foundation

enum DuckDBAtomicCreateMigrationAdmission {
    static let purpose = "duckdbAtomicCreateMigration"
    static let capability = "duckdbAtomicCreateMigrationV1"
    static let risk = "Both tables are created in one DuckDB transaction. A failed CREATE rolls back the group before COMMIT."
    static let ownerCapabilities = DuckDBStructureCreateAdmission.dedicatedCapabilities
        .subtracting([DuckDBStructureCreateAdmission.capability]).union([capability])

    static func admitsDraft(_ draft: StructureMigrationDraft) -> Bool {
        guard draft.version == 1, draft.objects.count == 2, draft.repairs.isEmpty, draft.valid else { return false }
        let targets = draft.objects.map { object in
            object.target.table.utf8.map { (65...90).contains($0) ? $0 + 32 : $0 }
        }
        return targets[0] != targets[1] && draft.objects.allSatisfy {
            DuckDBStructureCreateAdmission.target($0.target) && $0.after.isEmpty && DuckDBStructureCreateAdmission.validDraft($0.draft)
        }
    }

    static func admitsPlan(_ plan: StructureMigrationPlan) -> Bool {
        guard plan.engine == "duckdb", plan.duckDBAtomicCreate == true, admitsDraft(plan.draft),
              !plan.destructive, plan.risks == [risk], plan.steps.count == 2, plan.baselines.count == 2,
              let catalog = plan.baselines.first?.duckDBCatalog,
              plan.baselines.allSatisfy({
                  $0.duckDBCatalog?.utf8.elementsEqual(catalog.utf8) == true &&
                  DuckDBStructureCreateAdmission.target($0.target) && DuckDBStructureCreateAdmission.validBaselineShape($0)
              }) else { return false }
        return zip(plan.draft.objects, plan.steps).allSatisfy { object, step in
            guard step.objectId == object.id, step.target == object.target, step.draft == object.draft,
                  step.phase == "object", step.atomic, step.sql.count == 1, step.risks == [DuckDBStructureCreateAdmission.limitation],
                  (step.consequences ?? []).isEmpty,
                  plan.baselines.contains(where: { $0.target == object.target }),
                  let sql = DuckDBStructureCreateAdmission.statement(object.draft, target: object.target, catalog: catalog) else { return false }
            return step.sql[0].utf8.elementsEqual(sql.utf8)
        }
    }

    static func admitsOutcome(_ outcome: StructureMigrationOutcome) -> Bool {
        guard outcome.duckDBAtomicCreate == true, outcome.steps.count == 2, outcome.steps.allSatisfy({ $0.statements.count == 1 }) else {
            return false
        }
        let states = outcome.steps.map(\.state)
        let statements = outcome.steps.compactMap { $0.statements.first?.state }
        let observations = outcome.steps.map { $0.observed ?? [] }
        switch outcome.state {
        case "applying":
            return states == ["notStarted", "notStarted"] && statements == states && observations.allSatisfy(\.isEmpty)
        case "applied":
            guard outcome.reconciliationRequired, states == ["applied", "applied"], statements == states else { return false }
            if observations.allSatisfy(\.isEmpty) { return true }
            guard observations.allSatisfy({ $0.count == 1 }), let first = observations[0].first, let second = observations[1].first else {
                return false
            }
            return !first.target.create && !second.target.create && first.target.schema == "main" && second.target.schema == "main" &&
                first.target != second.target && first.identityDigest != second.identityDigest
        case "outcomeUnknown":
            return outcome.reconciliationRequired && observations.allSatisfy(\.isEmpty) &&
                (states == ["outcomeUnknown", "outcomeUnknown"] && statements == ["unknown", "unknown"] ||
                    states == ["outcomeUnknown", "notStarted"] && statements == ["unknown", "notStarted"])
        case "failed", "cancelled":
            guard outcome.reconciliationRequired, observations.allSatisfy(\.isEmpty) else { return false }
            let known = [["notStarted", "notStarted"], ["failed", "notStarted"], ["rolledBack", "notStarted"],
                         ["rolledBack", "failed"], ["rolledBack", "rolledBack"]]
            return known.contains(statements) && states == statements.map { $0 == "notStarted" ? "notStarted" : "failed" }
        default:
            return false
        }
    }

    static func matches(_ outcome: StructureMigrationOutcome, plan: StructureMigrationPlan) -> Bool {
        guard plan.duckDBAtomicCreate == true, admitsOutcome(outcome) else { return false }
        return zip(outcome.steps, plan.steps).allSatisfy { outcomeStep, planStep in
            guard let observation = outcomeStep.observed?.first else { return true }
            let expected = StructureTarget(schema: planStep.target.schema, table: planStep.target.table, create: false)
            return observation.target == expected
        }
    }
}

struct DuckDBAtomicCreateMigrationOwner {
    private var plan: StructureMigrationPlan?
    private var invocation: StructureApply?
    private var grant: String?
    private var dispatched = false
    private var outcome: StructureMigrationOutcome?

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
            guard live, !dispatched, let target = payload.target, DuckDBStructureCreateAdmission.target(target),
                  payload == .init(target: target) else { throw BackendRequestError.invalidCommand }
        case "structure.migration.preview":
            guard live, !dispatched, let draft = payload.migration?.draft, DuckDBAtomicCreateMigrationAdmission.admitsDraft(draft),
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
                  DuckDBStructureCreateAdmission.validBaselineShape(baseline) else { throw BackendTransportError(.invalidMessage) }
        case "structure.migration.preview":
            guard started, reply.connected == true, reply.transactionStatus == .idle, let plan = reply.structure?.migration?.plan,
                  plan.valid, plan.duckDBAtomicCreate == true, plan.draft == command.structure?.migration?.draft,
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
