import Foundation

enum DuckDBStructureCreateAdmission {
    static let capability = "duckdbStructureCreateV1"
    static let typedCapability = "duckdbTypedStructureCreateV1"
    static let dedicatedCapabilities: Set<String> = [
        "cancel", "executionPolicy", "operationAssessment", "tableStructureEditorV1",
        DuckDBReviewedWriteAdmission.capability, capability
    ]
    static let limitation = "Create a persistent table in main with a BIGINT primary key and one nullable BIGINT value."
    static let typedLimitation = "Create a persistent table in main with an ordered scalar primary key and nullable scalar columns without defaults."
    static let maximumColumns = 16

    static func target(_ target: StructureTarget) -> Bool {
        target.valid && target.schema == "main" && target.create && target.reconcile == nil
    }

    static func draft(primary: String = "", value: String = "") -> StructureDraft {
        .init(columns: [
            .init(name: primary, type: .init(kind: "bigint"), nullable: false, default: .init(kind: "none")),
            .init(name: value, type: .init(kind: "bigint"), nullable: true, default: .init(kind: "none"))
        ], keys: [.init(action: "add", kind: "primary", name: "PRIMARY", columns: [primary])])
    }

    private static func folded(_ name: String) -> [UInt8] {
        name.utf8.map { (65...90).contains($0) ? $0 + 32 : $0 }
    }

    static func validDraft(_ draft: StructureDraft, supportsTypedCreate: Bool = false) -> Bool {
        if draft.authoringVersion == 2 { return supportsTypedCreate && validConstraints(draft) }
        guard draft.valid, (1...maximumColumns).contains(draft.columns.count),
              let key = draft.keys?.only, let primary = key.columns,
              StructureTarget.columns(primary),
              key == .init(action: "add", kind: "primary", name: "PRIMARY", columns: primary),
              draft == .init(columns: draft.columns, keys: [key]),
              Set(draft.columns.map { folded($0.name) }).count == draft.columns.count else { return false }
        let members = Set(primary.map { Data($0.utf8) })
        guard members.isSubset(of: Set(draft.columns.map { Data($0.name.utf8) })),
              supportsTypedCreate || (draft.columns.count == 2 && members.count == 1 &&
                  draft.columns.allSatisfy({ $0.type == .init(kind: "bigint") })) else { return false }
        return draft.columns.allSatisfy { column in
            DuckDBAppendColumnType.nativeType(column.type) != nil &&
                column == .init(name: column.name, type: column.type, nullable: !members.contains(Data(column.name.utf8)),
                                default: .init(kind: "none"))
        }
    }

    static func validBaselineShape(_ baseline: StructureBaseline) -> Bool {
        guard let catalog = baseline.duckDBCatalog, (1...256).contains(catalog.utf8.count), !catalog.contains("\0"),
              baseline.duckDBARTIndexTableIdentity == nil, baseline.duckDBPayloadWidenTableIdentity == nil,
              baseline.duckDBColumnAppendTableIdentity == nil, baseline.duckDBColumnRenameTableIdentity == nil,
              baseline.duckDBReconstructionTableIdentity == nil,
              baseline.target.schema == "main", baseline.target.reconcile == nil, baseline.advanced == nil, baseline.indexes == [],
              baseline.dependencyProof == false,
              baseline.mariaDBNumericRebuildAvailable == nil, baseline.mariaDBMixedRebuildAvailable == nil,
              baseline.mariaDBTimestampHistory == nil, baseline.mariaDBTimestampHistoryAppendAvailable == nil else { return false }
        if baseline.limitations == [constraintsRisk] {
            guard !baseline.target.create, let keys = baseline.keys else { return false }
            return DuckDBColumnDefinition.validObservation(baseline.columns, keys: keys, table: baseline.target.table)
        }
        guard baseline.limitations == [limitation] else { return false }
        if baseline.target.create { return baseline.columns.isEmpty && baseline.keys == [] }
        let columns = baseline.columns
        guard (1...maximumColumns).contains(columns.count),
              Set(columns.map { folded($0.name) }).count == columns.count,
              let key = baseline.keys?.only, StructureTarget.columns(key.columns),
              key == .init(kind: "primary", name: "PRIMARY", columns: key.columns, supported: false) else { return false }
        let members = Set(key.columns.map { Data($0.utf8) })
        guard members.isSubset(of: Set(columns.map { Data($0.name.utf8) })) else { return false }
        return columns.allSatisfy { column in
            DuckDBAppendColumnType.admitsNativeType(column.nativeType) &&
                column == .init(name: column.name, nativeType: column.nativeType, nullable: !members.contains(Data(column.name.utf8)),
                                canModify: false)
        }
    }

    static func matchesPlan(_ plan: StructurePlan, _ draft: StructureDraft, _ baseline: StructureBaseline) -> Bool {
        guard let catalog = baseline.duckDBCatalog,
              let sql = statement(draft, target: plan.target, catalog: catalog, supportsTypedCreate: true),
              plan.baselineId.utf8.elementsEqual(baseline.id.utf8), plan.target == baseline.target,
              plan.sql.count == 1, plan.risks == [risk(draft)],
              (plan.destructive == true) == DuckDBColumnDefinition.requiresConfirmation(draft),
              plan.resultTarget == nil, !plan.droppedTarget, plan.consequences.isEmpty, plan.validationChecks.isEmpty else { return false }
        return plan.sql[0].utf8.elementsEqual(sql.utf8)
    }

    static func statement(_ draft: StructureDraft, target: StructureTarget, catalog: String?,
                          supportsTypedCreate: Bool = false) -> String? {
        guard validDraft(draft, supportsTypedCreate: supportsTypedCreate), self.target(target),
              draft.authoringVersion != 2 || validConstraints(draft, table: target.table) else { return nil }
        func quote(_ identifier: String) -> String { "\"" + identifier.replacingOccurrences(of: "\"", with: "\"\"", options: .literal) + "\"" }
        let name = [catalog, target.schema, target.table].compactMap { $0 }.map(quote).joined(separator: ".")
        let columns = draft.columns.compactMap { DuckDBColumnDefinition.sql($0, in: draft.columns) }
        guard columns.count == draft.columns.count, let keys = definitions(observedKeys(draft), quote: quote) else { return nil }
        return "CREATE TABLE \(name) (\((columns + keys).joined(separator: ", ")));"
    }

    static func observes(_ baseline: StructureBaseline, target: StructureTarget, draft: StructureDraft) -> Bool {
        guard baseline.engine == "duckdb", baseline.valid, validBaselineShape(baseline), !baseline.target.create,
              StructureTarget.sameIdentifier(baseline.target.schema, target.schema),
              StructureTarget.sameIdentifier(baseline.target.table, target.table),
              validDraft(draft, supportsTypedCreate: true), baseline.columns.count == draft.columns.count,
              baseline.limitations == [draft.authoringVersion == 2 ? constraintsRisk : limitation],
              StructureTarget.intentBytes(baseline.keys) == StructureTarget.intentBytes(observedKeys(draft)) else { return false }
        let expected = draft.columns.compactMap(DuckDBColumnDefinition.observation)
        return expected.count == draft.columns.count &&
            StructureTarget.intentBytes(expected) == StructureTarget.intentBytes(baseline.columns)
    }
}

private extension Array {
    var only: Element? { count == 1 ? first : nil }
}

struct DuckDBStructureCreateOwner {
    let scope: DuckDBStructureScope
    private let supportsTypedCreate: Bool
    private var baseline: StructureBaseline?
    private var draft: StructureDraft?
    private var plan: StructurePlan?
    private var invocation: StructureApply?
    private var grant: String?
    private var validating = false
    private var lastValidation: StructureValidationOutcome?
    private var dispatched = false
    private var outcome: StructureOutcome?

    init(scope: DuckDBStructureScope, supportsTypedCreate: Bool = false) {
        self.scope = scope
        self.supportsTypedCreate = supportsTypedCreate
    }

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
                  operation.type == "structure.apply" ||
                    (operation.type == "structure.validate" && scope == .reconstruction && plan?.validationChecks.isEmpty == false),
                  operation == .init(type: operation.type, structure: apply) else { throw BackendRequestError.invalidCommand }
            expected.operations = [operation]
            guard command == expected else { throw BackendRequestError.invalidCommand }
            invocation = apply
            validating = operation.type == "structure.validate"
            grant = nil
            return
        }
        guard let payload = command.structure, payload.valid(for: command.type) else { throw BackendRequestError.invalidCommand }
        switch command.type {
        case "structure.load":
            guard live, !dispatched, let target = payload.target, scope.target(target),
                  payload.observeDuckDBViews == nil || scope == .reconstruction,
                  payload.observeDuckDBARTContent == nil || scope == .artIndex,
                  payload == .init(target: target, observeDuckDBViews: payload.observeDuckDBViews,
                                  observeDuckDBARTContent: payload.observeDuckDBARTContent) else { throw BackendRequestError.invalidCommand }
        case "structure.preview":
            guard live, !dispatched, let baseline, let draft = payload.draft,
                  payload.baselineId?.utf8.elementsEqual(baseline.id.utf8) == true,
                  scope.validDraft(draft, for: baseline, supportsTypedCreate: supportsTypedCreate),
                  payload.duckDBReconstructionChecks == nil || scope == .reconstruction,
                  scope != .reconstruction || payload.duckDBReconstructionChecks == true ||
                    !DuckDBReconstructionAdmission.requiresExtendedConversion(draft, baseline: baseline),
                  payload == .init(baselineId: baseline.id, draft: draft, duckDBReconstructionChecks: payload.duckDBReconstructionChecks)
            else { throw BackendRequestError.invalidCommand }
        case "structure.validate":
            guard live, scope == .reconstruction, !dispatched, validating, let invocation, let grant,
                  let validation = payload.validation, plan?.validationChecks.isEmpty == false,
                  StructureTarget.intentBytes(validation) == StructureTarget.intentBytes(invocation),
                  command.authorization?.utf8.elementsEqual(grant.utf8) == true, payload == .init(validation: invocation)
            else { throw BackendRequestError.invalidCommand }
            expected.authorization = grant
        case "structure.apply":
            guard live, !dispatched, !validating, let invocation, let requestedApply = payload.apply, let grant,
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
            lastValidation = nil
            validating = false
        case "structure.validate":
            grant = nil
            invocation = nil
            validating = false
            lastValidation = nil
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
            if command.operations?.first?.type == "structure.validate" {
                guard scope == .reconstruction, validating, assessment.operations[0].kind == "read",
                      assessment.decision == "allow", plan?.validationChecks.isEmpty == false else {
                    throw BackendTransportError(.invalidMessage)
                }
            } else if scope.confirmsOnAssessment || plan?.destructive == true {
                guard assessment.operations[0].kind == "destructive", assessment.decision == "confirm" else {
                    throw BackendTransportError(.invalidMessage)
                }
            } else if assessment.operations[0].kind != "write" { throw BackendTransportError(.invalidMessage) }
            grant = assessment.authorization
        case "structure.load":
            guard started, reply.connected == true, reply.transactionStatus == .idle, let value = reply.structure?.baseline,
                  value.engine == "duckdb", value.target == command.structure?.target, scope.admitsLoad(value),
                  value.duckDBViews == nil || (scope == .reconstruction && command.structure?.observeDuckDBViews == true),
                  (value.duckDBARTContentDigest != nil) == (command.structure?.observeDuckDBARTContent == true && value.columns.count > 2) else { throw BackendTransportError(.invalidMessage) }
            baseline = value
        case "structure.preview":
            guard started, reply.connected == true, reply.transactionStatus == .idle, let baseline,
                  let draft = command.structure?.draft, let plan = reply.structure?.plan,
                  scope != .reconstruction || (!plan.validationChecks.isEmpty == (command.structure?.duckDBReconstructionChecks == true)),
                  scope.matchesPlan(plan, draft, baseline) else { throw BackendTransportError(.invalidMessage) }
            self.draft = draft; self.plan = plan
        case "structure.validate":
            guard started, scope == .reconstruction, reply.connected == true, reply.transactionStatus == .idle,
                  let action = command.structure?.validation, let plan, matches(action),
                  let report = reply.structure?.validation, report.valid, reply.structure?.outcome == nil,
                  report.planId.utf8.elementsEqual(plan.id.utf8), report.digest == plan.digest,
                  report.executionId.utf8.elementsEqual(action.executionId.utf8),
                  report.checks.map({ Data($0.id.utf8) }) == plan.validationChecks.map({ Data($0.id.utf8) }),
                  report.checks.allSatisfy({ check in
                      if let count = check.invalidRows { return UInt64(count).map { $0 <= 1_000 } == true }
                      return report.state != "completed"
                  }) else { throw BackendTransportError(.invalidMessage) }
            lastValidation = report
        case "structure.apply", "structure.status":
            if let report = reply.structure?.validation {
                guard command.type == "structure.status", let lastValidation, scope == .reconstruction,
                      StructureTarget.intentBytes(report) == StructureTarget.intentBytes(lastValidation) else {
                    throw BackendTransportError(.invalidMessage)
                }
            }
            guard reply.connected == true ? reply.transactionStatus == .idle : reply.transactionStatus == nil else {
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
                  next.planId.utf8.elementsEqual(plan.id.utf8), next.steps.count == 1, scope == .tableActions || !next.droppedTarget,
                  (next.state == "applying" ? outcome?.state == nil || outcome?.state == "applying" : next.state != "partiallyApplied") else {
                throw BackendTransportError(.invalidMessage)
            }
            if scope == .tableActions {
                guard DuckDBTableActions.matchesReceipt(next, plan: plan, draft: draft, original: baseline) else {
                    throw BackendTransportError(.invalidMessage)
                }
            } else if let observed = next.observed {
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
