import Foundation
import Testing
@testable import DBeer

/// A framed helper fixture that uses no database or app windows.
struct MariaDBFiniteRangeTransportTests {
    private struct Fixture: Decodable {
        struct Entry: Decodable {
            let type: String
            let structure: StructureReply
        }
        let validReplies: [Entry]
    }

    private func replies(operation: String) throws -> (inspect: StructurePhysicalReply, plan: StructurePhysicalReply, apply: StructurePhysicalReply) {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let data = try Data(contentsOf: root.appendingPathComponent("protocol/fixtures/table-structure-physical-v1.json"))
        let items = try JSONDecoder().decode(Fixture.self, from: data).validReplies.compactMap(\.structure.physical)
        return (
            try #require(items.first { $0.inspection?.operations.contains(operation) == true }),
            try #require(items.first { $0.plan?.draft.intent.kind == operation }),
            try #require(items.first { $0.outcome != nil && $0.draft?.intent.kind == operation })
        )
    }

    private func peer(hello: Bool = true, owner: Bool = true, unsolicited: Bool = false, replacedPlan: Bool = false,
                      changedResult: Bool = false, lost: Bool = false, operation: String = structureMariaDBFiniteRangeCreateOperation,
                      alternateScope: Bool = false, detached: Bool = false) throws -> (BackendClient, StructurePhysicalDraft) {
        let capability = switch operation {
        case structureMariaDBFiniteRangeRemoveOperation: structureMariaDBFiniteRangeRemoveCapability
        case structureMariaDBRangeTruncateOperation: structureMariaDBRangeTruncateCapability
        case structureMariaDBRangeExchangeOperation: structureMariaDBRangeExchangeCapability
        case structureMariaDBRangeInteriorDropOperation: structureMariaDBRangeInteriorDropCapability
        case structureMariaDBHashResizeOperation: structureMariaDBHashResizeCapability
        case structureMariaDBHashCreateOperation: structureMariaDBHashCreateCapability
        case structureMariaDBKeyCreateOperation: structureMariaDBKeyCreateCapability
        case structureMariaDBKeyResizeOperation: structureMariaDBKeyResizeCapability
        default: structureMariaDBFiniteRangeCreateCapability
        }
        let fixture = try replies(operation: operation)
        let draft = try #require(fixture.plan.draft)
        let fixtureBodies = try [fixture.inspect, fixture.plan, fixture.apply].map { String(decoding: try JSONEncoder().encode($0), as: UTF8.self) }
        let script = """
        import copy,json,sys
        op='\(operation)'
        cap='\(capability)'
        alternate=\(alternateScope ? "True" : "False")
        detached=\(detached ? "True" : "False")
        extra=['tableStructureMariaDBFiniteRangeRemoveV1'] if alternate else []
        physical='tableStructurePhysicalV1'
        inspect,plan,result=map(json.loads,sys.argv[1:4])
        route='structure.physical.'
        retained=None
        for line in sys.stdin:
            c=json.loads(line)
            kind=c['type']
            def send(type,**body):
                print(json.dumps(dict(type=type,requestId=c['requestId'],**body)),flush=True)
            if kind=='hello':
                send('hello.ack',protocolVersion=6,capabilities=[physical]+([cap] if \(hello ? "True" : "False") else [])+extra)
                continue
            if kind=='connect':
                send('connect.result',sessionId='finite-owner',engine=c['connection']['engine'],transactionStatus='idle',connected=True,
                    capabilities=[physical]+([cap] if \(owner ? "True" : "False") else [])+extra)
                continue
            if kind=='shutdown':
                send('shutdown.ack'); break
            wire=dict(sessionId=c['sessionId'],queryId=c['queryId'])
            if kind!=route+'status': send('query.started',**wire)
            payload=c['structure']['physical']
            if kind==route+'inspect':
                body=copy.deepcopy(inspect)
                if alternate and payload.get('mariaDBFiniteRangeRemove'):
                    body['inspection']['operations']=['mariaDBFiniteRangeRemove']
                elif not payload.get(op) and not \(unsolicited ? "True" : "False"):
                    body['inspection']['operations']=['onlineIndex'] if op.endswith('Create') else []
                    body['inspection']['objects'][0].pop('mariaDBFiniteRangeColumn',None)
                    body['inspection']['objects'][0].pop('mariaDBHashCreateColumn',None)
                    body['inspection']['objects'][0].pop('mariaDBKeyCreateColumn',None)
                    if op=='mariaDBKeyResize':
                        obj=body['inspection']['objects'][0]
                        for key in ('partitionMethod','partitionColumns','partitionKeyCount'):
                            obj.pop(key,None)
                        obj['partitions']=[]
            elif kind==route+'preview':
                body=copy.deepcopy(plan)
                if \(replacedPlan ? "True" : "False"): body['plan']['objects'][0]['identity']='f'*64
            elif kind==route+'apply':
                retained=copy.deepcopy(result)
                a=payload['apply']
                receipt=retained['outcome']
                receipt['planId'],receipt['executionId']=a['planId'],a['executionId']
                if \(lost ? "True" : "False"):
                    receipt['state']='outcomeUnknown';receipt['steps']=[dict(state='unknown')];receipt['reconciled']=False
                    receipt.pop('observed');receipt['refreshError']='Original acknowledgement is unknown.'
                body=retained
            elif kind==route+'reconcile':
                body=copy.deepcopy(retained)
                body['outcome']['observed']=result['outcome']['observed']
                body['outcome']['reconciled']=True
                body['outcome'].pop('refreshError',None)
                retained=body
            elif kind==route+'status':
                body=copy.deepcopy(retained)
                if \(changedResult ? "True" : "False"):
                    if \(lost ? "True" : "False"):
                        body['outcome']['state']='applied'
                        body['outcome']['steps']=[dict(state='applied')]
                    else:
                        body['outcome']['observed'][0]['identity']='f'*64
            else:
                raise RuntimeError('Unexpected finite RANGE fixture command')
            disconnected=detached and kind in (route+'apply',route+'status')
            session={} if disconnected else dict(transactionStatus='idle')
            send(kind+'.result',**wire,**session,structure=dict(physical=body),connected=not disconnected)
        """
        let client = BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"),
                                   arguments: ["-u", "-c", script] + fixtureBodies)
        return (client, draft)
    }

    private func open(_ client: BackendClient, engine: DatabaseEngine = .mariadb, dedicated: Bool = true) async throws {
        try await client.start()
        var settings = ConnectionSettings(host: "fixture.invalid", port: 3306, database: "fixture", user: "fixture",
            password: "", sslMode: "disable", engine: engine)
        settings.sessionPurpose = dedicated ? "structure" : nil
        _ = try await client.request(.connect(settings))
    }

    private func request(_ kind: String, _ payload: StructurePhysicalRequest = .init(), authorization: String? = nil) -> BackendCommand {
        .init(type: "structure.physical." + kind, requestId: UUID().uuidString, sessionId: "finite-owner", queryId: UUID().uuidString,
              authorization: authorization, structure: .init(physical: payload))
    }

    private func optIn(_ draft: StructurePhysicalDraft) -> StructurePhysicalRequest {
        let operation = draft.intent.kind
        return .init(mariaDBFiniteRangeCreate: operation == structureMariaDBFiniteRangeCreateOperation ? true : nil,
                     mariaDBFiniteRangeRemove: operation == structureMariaDBFiniteRangeRemoveOperation ? true : nil,
                     mariaDBRangeTruncate: operation == structureMariaDBRangeTruncateOperation ? true : nil,
                     mariaDBRangeExchange: operation == structureMariaDBRangeExchangeOperation ? true : nil,
                     mariaDBRangeInteriorDrop: operation == structureMariaDBRangeInteriorDropOperation ? true : nil,
                     mariaDBHashResize: operation == structureMariaDBHashResizeOperation ? true : nil,
                     mariaDBHashCreate: operation == structureMariaDBHashCreateOperation ? true : nil,
                     mariaDBKeyCreate: operation == structureMariaDBKeyCreateOperation ? true : nil,
                     mariaDBKeyResize: operation == structureMariaDBKeyResizeOperation ? true : nil, target: draft.target)
    }

    @Test(arguments: [0, 1, 2], [structureMariaDBFiniteRangeCreateOperation, structureMariaDBFiniteRangeRemoveOperation, structureMariaDBRangeTruncateOperation, structureMariaDBRangeExchangeOperation, structureMariaDBRangeInteriorDropOperation, structureMariaDBHashResizeOperation, structureMariaDBHashCreateOperation, structureMariaDBKeyCreateOperation, structureMariaDBKeyResizeOperation])
    func legacyCapabilityAndOtherEngineCannotOptIn(missing: Int, operation: String) async throws {
        let (client, draft) = try peer(hello: missing != 0, owner: missing != 1, operation: operation)
        try await open(client, engine: missing == 2 ? .mysql : .mariadb)
        let plain = try await client.request(request("inspect", .init(target: draft.target)))
        #expect(plain.structure?.physical?.inspection?.operations == (operation.hasSuffix("Create") ? ["onlineIndex"] : []))
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await client.request(request("inspect", optIn(draft)))
        }
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(request("preview", .init(draft: draft))) }
        _ = await client.shutdown()
    }

    @Test(arguments: [structureMariaDBFiniteRangeCreateOperation, structureMariaDBFiniteRangeRemoveOperation, structureMariaDBRangeTruncateOperation, structureMariaDBRangeExchangeOperation, structureMariaDBRangeInteriorDropOperation, structureMariaDBHashResizeOperation, structureMariaDBHashCreateOperation, structureMariaDBKeyCreateOperation, structureMariaDBKeyResizeOperation])
    func markerMustBeRequestedAndPreviewMustPreserveTheInspectedIdentity(operation: String) async throws {
        let (unsolicited, draft) = try peer(unsolicited: true, operation: operation)
        try await open(unsolicited)
        await #expect(throws: BackendTransportError.self) { try await unsolicited.request(request("inspect", .init(target: draft.target))) }
        _ = await unsolicited.shutdown()
        let (replaced, finite) = try peer(replacedPlan: true, operation: operation)
        try await open(replaced)
        await #expect(throws: BackendRequestError.invalidCommand) { try await replaced.request(request("preview", .init(draft: finite))) }
        _ = try await replaced.request(request("inspect", optIn(finite)))
        await #expect(throws: BackendTransportError.self) { try await replaced.request(request("preview", .init(draft: finite))) }
        _ = await replaced.shutdown()
    }

    @Test(arguments: [false, true], [false, true])
    func statusPreservesTheOriginalReceipt(lost: Bool, changed: Bool) async throws {
        try await verifyReceipt(lost: lost, changed: changed, operation: structureMariaDBFiniteRangeCreateOperation)
    }

    @Test(arguments: [false, true], [false, true])
    func removalRetainsItsReceiptAcrossStatusAndExplicitReconciliation(lost: Bool, changed: Bool) async throws {
        try await verifyReceipt(lost: lost, changed: changed, operation: structureMariaDBFiniteRangeRemoveOperation)
    }

    @Test(arguments: [false, true], [false, true])
    func truncationRetainsItsReceiptAcrossStatusAndExplicitReconciliation(lost: Bool, changed: Bool) async throws {
        try await verifyReceipt(lost: lost, changed: changed, operation: structureMariaDBRangeTruncateOperation)
    }

    @Test(arguments: [false, true], [false, true])
    func exchangeRetainsItsOriginalPairAcrossStatusAndExplicitReconciliation(lost: Bool, changed: Bool) async throws {
        try await verifyReceipt(lost: lost, changed: changed, operation: structureMariaDBRangeExchangeOperation)
    }

    @Test(arguments: [false, true], [false, true])
    func interiorDropRetainsItsReceiptAcrossStatusAndExplicitReconciliation(lost: Bool, changed: Bool) async throws {
        try await verifyReceipt(lost: lost, changed: changed, operation: structureMariaDBRangeInteriorDropOperation)
    }

    @Test(arguments: [false, true], [false, true])
    func hashResizeRetainsOriginalReceiptAcrossStatusAndExplicitReconciliation(lost: Bool, changed: Bool) async throws {
        try await verifyReceipt(lost: lost, changed: changed, operation: structureMariaDBHashResizeOperation)
    }

    @Test(arguments: [false, true], [false, true])
    func initialHashRetainsOriginalReceiptAcrossStatusAndExplicitReconciliation(lost: Bool, changed: Bool) async throws {
        try await verifyReceipt(lost: lost, changed: changed, operation: structureMariaDBHashCreateOperation)
    }

    @Test(arguments: [false, true], [false, true])
    func keyCreateRetainsOriginalReceiptAcrossStatusAndExplicitReconciliation(lost: Bool, changed: Bool) async throws {
        try await verifyReceipt(lost: lost, changed: changed, operation: structureMariaDBKeyCreateOperation)
    }

    @Test(arguments: [false, true], [false, true])
    func keyResizeRetainsOriginalReceiptAcrossStatusAndExplicitReconciliation(lost: Bool, changed: Bool) async throws {
        try await verifyReceipt(lost: lost, changed: changed, operation: structureMariaDBKeyResizeOperation)
    }

    @Test(arguments: [structureMariaDBKeyCreateOperation, structureMariaDBKeyResizeOperation])
    func genericMariaDBOwnerCannotAcquireKeyInspection(operation: String) async throws {
        let (client, draft) = try peer(operation: operation)
        try await open(client, dedicated: false)
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(request("inspect", optIn(draft))) }
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(request("preview", .init(draft: draft))) }
        _ = await client.shutdown()
    }

    @Test func disconnectedInteriorDropRetainsUnknownAcknowledgementThroughStatus() async throws {
        try await verifyDisconnectedReceipt(structureMariaDBRangeInteriorDropOperation)
    }

    @Test(arguments: [structureMariaDBKeyCreateOperation, structureMariaDBKeyResizeOperation])
    func disconnectedKeyOwnerRetainsUnknownAcknowledgementThroughStatus(operation: String) async throws {
        try await verifyDisconnectedReceipt(operation)
    }

    private func verifyDisconnectedReceipt(_ operation: String) async throws {
        let (client, draft) = try peer(lost: true, operation: operation, detached: true)
        try await open(client)
        _ = try await client.request(request("inspect", optIn(draft)))
        let reviewed = try await client.request(request("preview", .init(draft: draft)))
        let plan = try #require(reviewed.structure?.physical?.plan)
        let binding = StructureApply(planId: plan.id, digest: plan.digest, executionId: "physical-detached")
        let write = request("apply", .init(apply: binding), authorization: "fixture-grant")
        let terminal = try await client.request(write)
        let receipt = try #require(terminal.structure?.physical?.outcome)
        #expect(terminal.connected == false && receipt.state == "outcomeUnknown" && receipt.observed == nil)
        let status = try await client.request(request("status"))
        #expect(status.connected == false && status.structure?.physical?.outcome == receipt)
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(write) }
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(request("reconcile")) }
        _ = await client.shutdown()
    }

    @Test(arguments: [structureMariaDBRangeTruncateOperation, structureMariaDBRangeExchangeOperation, structureMariaDBRangeInteriorDropOperation])
    func removalInspectionCannotAuthorizeAnotherRangeOperation(operation: String) async throws {
        let (client, draft) = try peer(operation: operation, alternateScope: true)
        try await open(client)
        let inspected = try await client.request(request("inspect", .init(mariaDBFiniteRangeRemove: true, target: draft.target)))
        #expect(inspected.structure?.physical?.inspection?.operations == [structureMariaDBFiniteRangeRemoveOperation])
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(request("preview", .init(draft: draft))) }
        _ = try await client.request(request("inspect", optIn(draft)))
        let reviewed = try await client.request(request("preview", .init(draft: draft)))
        #expect(reviewed.structure?.physical?.plan?.draft == draft)
        _ = await client.shutdown()
    }

    private func verifyReceipt(lost: Bool, changed: Bool, operation: String) async throws {
        let (client, draft) = try peer(changedResult: changed, lost: lost, operation: operation)
        try await open(client)
        _ = try await client.request(request("inspect", optIn(draft)))
        let reviewed = try await client.request(request("preview", .init(draft: draft)))
        let plan = try #require(reviewed.structure?.physical?.plan)
        let binding = StructureApply(planId: plan.id, digest: plan.digest, executionId: "finite-original")
        var foreign = binding
        foreign.digest = String(repeating: "f", count: 64)
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await client.request(.assess(sessionId: "finite-owner", operations: [.init(type: "structure.physical.apply", structure: foreign)]))
        }
        let write = request("apply", .init(apply: binding), authorization: "fixture-grant")
        let applied = try await client.request(write)
        var expected = try #require(applied.structure?.physical?.outcome)
        #expect(expected.state == (lost ? "outcomeUnknown" : "applied"))
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(write) }
        if lost {
            let reconciled = try await client.request(request("reconcile"))
            expected = try #require(reconciled.structure?.physical?.outcome)
            let count = operation == structureMariaDBRangeExchangeOperation ? 2 : 1
            #expect(expected.state == "outcomeUnknown" && expected.reconciled && expected.observed?.count == count)
        }
        if changed {
            await #expect(throws: BackendTransportError.self) { try await client.request(request("status")) }
        } else {
            #expect(try await client.request(request("status")).structure?.physical?.outcome == expected)
        }
        _ = await client.shutdown()
    }
}
