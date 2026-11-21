import Foundation
import Testing
@testable import DBeer

/// A framed Python fixture only. No server or application windows are used.
struct MariaDBDropTableTransportTests {
    private let target = StructureTarget(schema: "test_schema", table: "samples", create: false)
    private let draft = StructureDraft(columns: [], allowDestructive: true, authoringVersion: 4, dropTable: true)

    private func peer(hello: Bool = true, owner: Bool = true, wrongPlan: Bool = false, wrongReceipt: Bool = false) -> BackendClient {
        BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        cap='tableStructureMariaDBDropTableV1'
        target=dict(schema='test_schema',table='samples',create=False)
        retained=None
        for line in sys.stdin:
            c=json.loads(line)
            kind=c['type']
            def send(name,**fields):
                print(json.dumps(dict(type=name,requestId=c['requestId'],**fields)),flush=True)
            if kind=='hello':
                send('hello.ack',protocolVersion=6,capabilities=[cap] if \(hello ? "True" : "False") else [])
                continue
            if kind=='connect':
                send('connect.result',sessionId='owner',engine='mariadb',transactionStatus='idle',connected=True,capabilities=[cap] if \(owner ? "True" : "False") else [])
                continue
            if kind=='disconnect':
                send('disconnect.ack',sessionId=c['sessionId']); continue
            if kind=='shutdown':
                send('shutdown.ack'); break
            wire=dict(sessionId=c['sessionId'],queryId=c['queryId'])
            send('query.started',**wire)
            connected=kind not in ('structure.apply','structure.status')
            if kind=='structure.load':
                body=dict(baseline=dict(id='baseline',target=target,engine='mariadb',fingerprint='a'*64,columns=[],limitations=[],dependencyProof=True))
            elif kind=='structure.preview':
                name='replacement' if \(wrongPlan ? "True" : "False") else 'samples'
                sql='SET STATEMENT lock_wait_timeout=5 FOR\\nDROP TABLE `test_schema`.`'+name+'`;'
                body=dict(plan=dict(id='plan',baselineId='baseline',digest='b'*64,target=target,sql=[sql],risks=[],destructive=True,droppedTarget=True,
                    consequences=[dict(kind='dataLoss',object='samples',message='The reviewed table is removed.')]))
            elif kind=='structure.apply':
                a=c['structure']['apply']
                retained=dict(executionId=a['executionId'],planId=a['planId'],state='applied',droppedTarget=True,steps=[dict(state='applied')],
                    refreshError='The current name could not be verified after acknowledgement.')
                body=dict(outcome=retained)
            elif kind=='structure.status':
                body=dict(outcome=dict(retained,executionId='different') if \(wrongReceipt ? "True" : "False") else retained)
            else:
                raise RuntimeError('unexpected fixture request')
            if connected:
                wire['transactionStatus']='idle'
            send(kind+'.result',**wire,connected=connected,structure=body)
        """])
    }

    private func command(_ operation: String, _ request: StructureRequest, authorization: String? = nil) -> BackendCommand {
        .init(type: "structure." + operation, requestId: UUID().uuidString, sessionId: "owner", queryId: UUID().uuidString,
              authorization: authorization, structure: request)
    }

    private func load(_ client: BackendClient) async throws {
        try await client.start()
        _ = try await client.request(.connect(.init(host: "synthetic.invalid", port: 3306, database: "test_schema", user: "synthetic", password: "", sslMode: "disable", engine: .mariadb)))
        _ = try await client.request(command("load", .init(target: target)))
    }

    @Test(arguments: [false, true], [false, true])
    func previewRequiresBothScopedCapabilities(hello: Bool, owner: Bool) async throws {
        let client = peer(hello: hello, owner: owner)
        try await load(client)
        let preview = command("preview", .init(baselineId: "baseline", draft: draft))
        if hello && owner {
            #expect(try await client.request(preview).structure?.plan?.droppedTarget == true)
        } else {
            await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(preview) }
        }
        _ = await client.shutdown()
    }

    @Test func previewRejectsDifferentSQLTarget() async throws {
        let client = peer(wrongPlan: true)
        try await load(client)
        await #expect(throws: BackendTransportError.self) { try await client.request(command("preview", .init(baselineId: "baseline", draft: draft))) }
        _ = await client.shutdown()
    }

    @Test(arguments: [false, true])
    func disconnectedReceiptStaysBoundToTheExactOriginalExecution(wrongReceipt: Bool) async throws {
        let client = peer(wrongReceipt: wrongReceipt)
        try await load(client)
        let preview = try await client.request(command("preview", .init(baselineId: "baseline", draft: draft)))
        let plan = try #require(preview.structure?.plan)
        let binding = StructureApply(planId: plan.id, digest: plan.digest, executionId: "execution")
        var mismatch = binding
        mismatch.digest = String(repeating: "c", count: 64)
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await client.request(.assess(sessionId: "owner", operations: [.init(type: "structure.apply", structure: mismatch)]))
        }
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await client.request(command("apply", .init(apply: mismatch), authorization: "grant"))
        }
        let applied = try await client.request(command("apply", .init(apply: binding), authorization: "grant"))
        let receipt = try #require(applied.structure?.outcome)
        #expect(applied.connected == false && receipt.droppedTarget && receipt.observed == nil && receipt.refreshError != nil)
        if wrongReceipt {
            await #expect(throws: BackendTransportError.self) { try await client.request(command("status", .init())) }
        } else {
            let status = try await client.request(command("status", .init()))
            #expect(status.structure?.outcome == receipt)
            _ = try await client.request(.disconnect(sessionId: "owner"))
            await #expect(throws: BackendTransportError.self) { try await client.request(command("status", .init())) }
        }
        _ = await client.shutdown()
    }
}
