import Foundation

enum DuckDBStructureCreateAdmission {
    static let capability = "duckdbStructureCreateV1"
    static let dedicatedCapabilities: Set<String> = [
        "cancel", "executionPolicy", "operationAssessment", "tableStructureEditorV1",
        DuckDBReviewedWriteAdmission.capability, capability
    ]
    static let limitation = "Create a persistent table in main with a BIGINT primary key and one nullable BIGINT value."

    static func target(_ target: StructureTarget) -> Bool {
        target.valid && target.schema == "main" && target.create && target.reconcile == nil
    }

    static func draft(primary: String = "", value: String = "") -> StructureDraft {
        .init(columns: [
            .init(name: primary, type: .init(kind: "bigint"), nullable: false, default: .init(kind: "none")),
            .init(name: value, type: .init(kind: "bigint"), nullable: true, default: .init(kind: "none"))
        ], keys: [.init(action: "add", kind: "primary", name: "PRIMARY", columns: [primary])])
    }

    static func validDraft(_ draft: StructureDraft) -> Bool {
        guard draft.valid, draft.columns.count == 2 else { return false }
        let names = draft.columns.map(\.name)
        func folded(_ name: String) -> [UInt8] { name.utf8.map { (65...90).contains($0) ? $0 + 32 : $0 } }
        return folded(names[0]) != folded(names[1]) && draft == self.draft(primary: names[0], value: names[1])
    }

    static func validBaselineShape(_ baseline: StructureBaseline) -> Bool {
        guard let catalog = baseline.duckDBCatalog, (1...256).contains(catalog.utf8.count), !catalog.contains("\0"),
              baseline.duckDBARTIndexTableIdentity == nil, baseline.duckDBPayloadWidenTableIdentity == nil, baseline.duckDBColumnAppendTableIdentity == nil,
              baseline.target.schema == "main", baseline.target.reconcile == nil, baseline.advanced == nil, baseline.indexes == [],
              baseline.dependencyProof == false, baseline.limitations == [limitation],
              baseline.mariaDBNumericRebuildAvailable == nil, baseline.mariaDBMixedRebuildAvailable == nil,
              baseline.mariaDBTimestampHistory == nil, baseline.mariaDBTimestampHistoryAppendAvailable == nil else { return false }
        if baseline.target.create { return baseline.columns.isEmpty && baseline.keys == [] }
        return baseline.columns.count == 2 && baseline.keys?.count == 1
    }

    static func matchesPlan(_ plan: StructurePlan, _ draft: StructureDraft, _ baseline: StructureBaseline) -> Bool {
        guard let catalog = baseline.duckDBCatalog, let sql = statement(draft, target: plan.target, catalog: catalog),
              plan.baselineId.utf8.elementsEqual(baseline.id.utf8), plan.target == baseline.target,
              plan.sql.count == 1, plan.risks == [limitation], plan.destructive != true,
              plan.resultTarget == nil, !plan.droppedTarget, plan.consequences.isEmpty, plan.validationChecks.isEmpty else { return false }
        return plan.sql[0].utf8.elementsEqual(sql.utf8)
    }

    static func statement(_ draft: StructureDraft, target: StructureTarget, catalog: String) -> String? {
        guard validDraft(draft), self.target(target) else { return nil }
        func quote(_ identifier: String) -> String { "\"" + identifier.replacingOccurrences(of: "\"", with: "\"\"") + "\"" }
        let name = [catalog, target.schema, target.table].map(quote).joined(separator: ".")
        let first = quote(draft.columns[0].name)
        let second = quote(draft.columns[1].name)
        return "CREATE TABLE \(name) (\(first) BIGINT NOT NULL, \(second) BIGINT, PRIMARY KEY (\(first)));"
    }

    static func observes(_ baseline: StructureBaseline, target: StructureTarget, draft: StructureDraft) -> Bool {
        guard baseline.engine == "duckdb", baseline.valid, !baseline.target.create,
              StructureTarget.sameIdentifier(baseline.target.schema, target.schema),
              StructureTarget.sameIdentifier(baseline.target.table, target.table),
              validDraft(draft), let key = baseline.keys?.only,
              key.name == "PRIMARY", key.kind == "primary", key.columns.count == 1, !key.supported,
              StructureTarget.sameIdentifier(key.columns[0], draft.columns[0].name),
              key.reference == nil, key.referenceColumns == nil, key.onUpdate == nil, key.onDelete == nil else { return false }
        return zip(baseline.columns, draft.columns).allSatisfy { observed, column in
            StructureTarget.sameIdentifier(observed.name, column.name) &&
                observed == StructureObservedColumn(name: column.name, nativeType: "BIGINT", nullable: column.nullable, canModify: false)
        }
    }
}

private extension Array {
    var only: Element? { count == 1 ? first : nil }
}

struct DuckDBStructureCreateOwner {
    let scope: DuckDBStructureScope
    private var baseline: StructureBaseline?
    private var draft: StructureDraft?
    private var plan: StructurePlan?
    private var invocation: StructureApply?
    private var grant: String?
    private var dispatched = false
    private var outcome: StructureOutcome?

    mutating func admit(_ command: BackendCommand, live: Bool) throws {
        guard let session = command.sessionId else { throw BackendRequestError.invalidCommand }
        if command.type == "disconnect" {
            guard command == BackendCommand(type: command.type, requestId: command.requestId, sessionId: session) else {
                throw BackendRequestError.invalidCommand
            }
            return
        }
        if command.type == "cancel", let query = command.queryId, BackendMessage.validID(query) {
            guard command == BackendCommand(type: command.type, requestId: command.requestId, sessionId: session, queryId: query) else {
                throw BackendRequestError.invalidCommand
            }
            if !dispatched { grant = nil; invocation = nil }
            return
        }
        guard let query = command.queryId, BackendMessage.validID(query) else { throw BackendRequestError.invalidCommand }
        var expected = BackendCommand(type: command.type, requestId: command.requestId, sessionId: session, queryId: query)
        if command.type == "operation.assess" {
            guard live, !dispatched, let operation = command.operations?.first, command.operations?.count == 1,
                  let apply = operation.structure, apply.valid, matches(apply),
                  operation == .init(type: "structure.apply", structure: apply) else { throw BackendRequestError.invalidCommand }
            expected.operations = [operation]
            guard command == expected else { throw BackendRequestError.invalidCommand }
            invocation = apply
            grant = nil
            return
        }
        guard let payload = command.structure, payload.valid(for: command.type) else { throw BackendRequestError.invalidCommand }
        switch command.type {
        case "structure.load":
            guard live, !dispatched, let target = payload.target, scope.target(target),
                  payload == .init(target: target) else { throw BackendRequestError.invalidCommand }
        case "structure.preview":
            guard live, !dispatched, let baseline, let draft = payload.draft,
                  payload.baselineId?.utf8.elementsEqual(baseline.id.utf8) == true, scope.validDraft(draft, for: baseline),
                  payload == .init(baselineId: baseline.id, draft: draft) else { throw BackendRequestError.invalidCommand }
        case "structure.apply":
            guard live, !dispatched, let invocation, let requestedApply = payload.apply, let grant,
                  StructureTarget.intentBytes(requestedApply) == StructureTarget.intentBytes(invocation),
                  command.authorization?.utf8.elementsEqual(grant.utf8) == true,
                  payload == .init(apply: invocation) else { throw BackendRequestError.invalidCommand }
            expected.authorization = grant
        case "structure.status", "structure.close":
            guard payload == .init() else { throw BackendRequestError.invalidCommand }
        default:
            throw BackendRequestError.invalidCommand
        }
        expected.structure = payload
        guard command == expected else { throw BackendRequestError.invalidCommand }
        switch command.type {
        case "structure.load":
            baseline = nil
            fallthrough
        case "structure.preview":
            plan = nil; draft = nil; invocation = nil; grant = nil
        case "structure.apply":
            dispatched = true; grant = nil
        default: break
        }
    }

    mutating func receive(_ reply: BackendMessage, command: BackendCommand, started: Bool) throws {
        guard reply.type != "error" else { return }
        switch command.type {
        case "operation.assess":
            guard let assessment = reply.assessment, assessment.operations.count == 1,
                  !assessment.policy.readOnly else { throw BackendTransportError(.invalidMessage) }
            if scope == .artIndexDrop {
                guard assessment.operations[0].kind == "destructive", assessment.decision == "confirm" else {
                    throw BackendTransportError(.invalidMessage)
                }
            } else if assessment.operations[0].kind != "write" { throw BackendTransportError(.invalidMessage) }
            grant = assessment.authorization
        case "structure.load":
            guard started, reply.connected == true, reply.transactionStatus == .idle, let value = reply.structure?.baseline,
                  value.engine == "duckdb", value.target == command.structure?.target, scope.admitsLoad(value) else { throw BackendTransportError(.invalidMessage) }
            baseline = value
        case "structure.preview":
            guard started, reply.connected == true, reply.transactionStatus == .idle, let baseline,
                  let draft = command.structure?.draft, let plan = reply.structure?.plan,
                  scope.matchesPlan(plan, draft, baseline) else { throw BackendTransportError(.invalidMessage) }
            self.draft = draft; self.plan = plan
        case "structure.apply", "structure.status":
            guard reply.structure?.validation == nil,
                  reply.connected == true ? reply.transactionStatus == .idle : reply.transactionStatus == nil else {
                throw BackendTransportError(.invalidMessage)
            }
            if command.type == "structure.apply" && (!started || reply.structure?.outcome?.state == "applying") {
                throw BackendTransportError(.invalidMessage)
            }
            guard let next = reply.structure?.outcome else {
                guard command.type == "structure.status", outcome == nil else { throw BackendTransportError(.invalidMessage) }
                return
            }
            guard dispatched, let invocation, let baseline, let draft, let plan,
                  next.executionId.utf8.elementsEqual(invocation.executionId.utf8),
                  next.planId.utf8.elementsEqual(plan.id.utf8), next.steps.count == 1, !next.droppedTarget,
                  (next.state == "applying" ? outcome?.state == nil || outcome?.state == "applying" : next.state != "partiallyApplied") else {
                throw BackendTransportError(.invalidMessage)
            }
            if let observed = next.observed {
                guard next.state == "applied", next.refreshError == nil, next.steps[0].message == nil,
                      observed.duckDBCatalog.map({ StructureTarget.sameIdentifier($0, baseline.duckDBCatalog ?? "") }) == true,
                      observed.fingerprint != baseline.fingerprint,
                      scope.observes(observed, target: plan.target, draft: draft, original: baseline) else {
                    throw BackendTransportError(.invalidMessage)
                }
            } else if next.state != "applying", next.refreshError?.isEmpty != false {
                throw BackendTransportError(.invalidMessage)
            }
            if let outcome, outcome.state != "applying", StructureTarget.intentBytes(outcome) != StructureTarget.intentBytes(next) {
                throw BackendTransportError(.invalidMessage)
            }
            outcome = next
        default: break
        }
    }

    private func matches(_ apply: StructureApply) -> Bool {
        plan.map { $0.id.utf8.elementsEqual(apply.planId.utf8) && $0.digest == apply.digest } == true
    }
}
