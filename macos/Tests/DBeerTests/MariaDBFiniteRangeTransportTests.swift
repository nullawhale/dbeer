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

    private func replies() throws -> (inspect: StructurePhysicalReply, plan: StructurePhysicalReply, apply: StructurePhysicalReply) {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let data = try Data(contentsOf: root.appendingPathComponent("protocol/fixtures/table-structure-physical-v1.json"))
        let items = try JSONDecoder().decode(Fixture.self, from: data).validReplies.compactMap(\.structure.physical)
        return (
            try #require(items.first { $0.inspection?.operations.contains(structureMariaDBFiniteRangeCreateOperation) == true }),
            try #require(items.first { $0.plan?.draft.intent.kind == structureMariaDBFiniteRangeCreateOperation }),
            try #require(items.first { $0.outcome != nil && $0.draft?.intent.kind == structureMariaDBFiniteRangeCreateOperation })
        )
    }

    private func peer(hello: Bool = true, owner: Bool = true, unsolicited: Bool = false, replacedPlan: Bool = false,
                      changedResult: Bool = false, lost: Bool = false) throws -> (BackendClient, StructurePhysicalDraft) {
        let fixture = try replies()
        let draft = try #require(fixture.plan.draft)
        let fixtureBodies = try [fixture.inspect, fixture.plan, fixture.apply].map { String(decoding: try JSONEncoder().encode($0), as: UTF8.self) }
        let script = """
        import copy,json,sys
        op='mariaDBFiniteRangeCreate'
        cap='tableStructureMariaDBFiniteRangeCreateV1'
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
                send('hello.ack',protocolVersion=6,capabilities=[physical]+([cap] if \(hello ? "True" : "False") else []))
                continue
            if kind=='connect':
                send('connect.result',sessionId='finite-owner',engine=c['connection']['engine'],transactionStatus='idle',connected=True,
                    capabilities=[physical]+([cap] if \(owner ? "True" : "False") else []))
                continue
            if kind=='shutdown':
                send('shutdown.ack'); break
            wire=dict(sessionId=c['sessionId'],queryId=c['queryId'])
            if kind!=route+'status': send('query.started',**wire)
            payload=c['structure']['physical']
            if kind==route+'inspect':
                body=copy.deepcopy(inspect)
                if not payload.get(op) and not \(unsolicited ? "True" : "False"):
                    body['inspection']['operations']=['onlineIndex']
                    body['inspection']['objects'][0].pop('mariaDBFiniteRangeColumn')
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
            send(kind+'.result',**wire,structure=dict(physical=body),connected=True,transactionStatus='idle')
        """
        let client = BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"),
                                   arguments: ["-u", "-c", script] + fixtureBodies)
        return (client, draft)
    }

    private func open(_ client: BackendClient, engine: DatabaseEngine = .mariadb) async throws {
        try await client.start()
        var settings = ConnectionSettings(host: "fixture.invalid", port: 3306, database: "fixture", user: "fixture",
            password: "", sslMode: "disable", engine: engine)
        settings.sessionPurpose = "structure"
        _ = try await client.request(.connect(settings))
    }

    private func request(_ kind: String, _ payload: StructurePhysicalRequest = .init(), authorization: String? = nil) -> BackendCommand {
        .init(type: "structure.physical." + kind, requestId: UUID().uuidString, sessionId: "finite-owner", queryId: UUID().uuidString,
              authorization: authorization, structure: .init(physical: payload))
    }

    @Test(arguments: [0, 1, 2])
    func legacyCapabilityAndOtherEngineCannotOptIn(missing: Int) async throws {
        let (client, draft) = try peer(hello: missing != 0, owner: missing != 1)
        try await open(client, engine: missing == 2 ? .mysql : .mariadb)
        let plain = try await client.request(request("inspect", .init(target: draft.target)))
        #expect(plain.structure?.physical?.inspection?.operations == ["onlineIndex"])
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await client.request(request("inspect", .init(mariaDBFiniteRangeCreate: true, target: draft.target)))
        }
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(request("preview", .init(draft: draft))) }
        _ = await client.shutdown()
    }

    @Test func markerMustBeRequestedAndPreviewMustPreserveTheInspectedIdentity() async throws {
        let (unsolicited, draft) = try peer(unsolicited: true)
        try await open(unsolicited)
        await #expect(throws: BackendTransportError.self) { try await unsolicited.request(request("inspect", .init(target: draft.target))) }
        _ = await unsolicited.shutdown()
        let (replaced, finite) = try peer(replacedPlan: true)
        try await open(replaced)
        await #expect(throws: BackendRequestError.invalidCommand) { try await replaced.request(request("preview", .init(draft: finite))) }
        _ = try await replaced.request(request("inspect", .init(mariaDBFiniteRangeCreate: true, target: finite.target)))
        await #expect(throws: BackendTransportError.self) { try await replaced.request(request("preview", .init(draft: finite))) }
        _ = await replaced.shutdown()
    }

    @Test(arguments: [false, true], [false, true])
    func statusPreservesTheOriginalReceipt(lost: Bool, changed: Bool) async throws {
        let (client, draft) = try peer(changedResult: changed, lost: lost)
        try await open(client)
        _ = try await client.request(request("inspect", .init(mariaDBFiniteRangeCreate: true, target: draft.target)))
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
            #expect(expected.state == "outcomeUnknown" && expected.reconciled && expected.observed?.count == 1)
        }
        if changed {
            await #expect(throws: BackendTransportError.self) { try await client.request(request("status")) }
        } else {
            #expect(try await client.request(request("status")).structure?.physical?.outcome == expected)
        }
        _ = await client.shutdown()
    }
}
