import Foundation
import Testing
@testable import DBeer

/// This framed helper fixture uses no databases or application windows.
struct MariaDBAutoIncrementRemovalTransportTests {
    private let target = StructureTarget(schema: "test_schema", table: "samples", create: false)
    private let draft = StructureDraft(columns: [], changes: [.init(name: "id", identity: .init(kind: "none"))],
                                      allowDestructive: true, authoringVersion: 4)

    @Test func sharedLoadContractAcceptsOnlyExplicitObservation() throws {
        struct Fixture: Decodable { let valid: [BackendCommand]; let invalid: [String] }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: root.appendingPathComponent("protocol/fixtures/mariadb-auto-increment-removal-v1.json")))
        for command in fixture.valid {
            #expect(command.structure?.valid(for: command.type) == true)
            #expect(command.structure?.observeMariaDBAutoIncrementRemoval == true)
            #expect(try JSONDecoder().decode(BackendCommand.self, from: JSONEncoder().encode(command)) == command)
        }
        for raw in fixture.invalid {
            let bytes = Data(raw.utf8)
            var accepted = false
            do {
                _ = try GPUIProductBuildIdentity.optionalFromFrame(bytes, maximumFrameBytes: BackendProtocol.maxFrameBytes)
                let command = try JSONDecoder().decode(BackendCommand.self, from: bytes)
                accepted = command.structure?.valid(for: command.type) == true
            } catch {}
            #expect(!accepted)
        }
    }

    private func peer(hello: Bool = true, owner: Bool = true, sendsCandidate: Bool = true, unrequested: Bool = false,
                      wrongPlan: Bool = false, wrongReceipt: Bool = false) -> BackendClient {
        BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        cap='tableStructureMariaDBAutoIncrementRemovalV1'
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
            target=dict(schema='test_schema',table='samples',create=False)
            definition="`id` bigint(20) NOT NULL COMMENT 'retained AUTO_INCREMENT'"
            column=dict(name='id',nativeType='bigint(20)',nullable=False,canModify=False)
            if kind=='structure.load':
                opted=c['structure'].get('observeMariaDBAutoIncrementRemoval')
                assert bool(opted)==(\(hello ? "True" : "False") and \(owner ? "True" : "False"))
                if (opted and \(sendsCandidate ? "True" : "False")) or \(unrequested ? "True" : "False"):
                    column['mariaDBAutoIncrementRemovalDefinition']=definition
                body=dict(baseline=dict(id='baseline',target=target,engine='mariadb',fingerprint='a'*64,columns=[column],limitations=[],
                    dependencyProof=True,keys=[dict(kind='primary',name='PRIMARY',columns=['id'],supported=True)]))
            elif kind=='structure.preview':
                assert 'observeMariaDBAutoIncrementRemoval' not in c['structure']
                changes=c['structure']['draft']['changes']
                assert len(changes)==1
                change=changes[0]
                assert change['name']=='id' and change['identity']==dict(kind='none')
                assert set(change).issubset({'name','identity','drop'}) and not change.get('drop',False)
                rendered=definition.replace('retained AUTO_INCREMENT','wrong comment') if \(wrongPlan ? "True" : "False") else definition
                sql='SET STATEMENT lock_wait_timeout=5 FOR\\nALTER TABLE `test_schema`.`samples` MODIFY COLUMN '+rendered+', ALGORITHM=INSTANT, LOCK=NONE;'
                body=dict(plan=dict(id='plan',baselineId='baseline',digest='b'*64,target=target,sql=[sql],risks=[],destructive=True,
                    consequences=[dict(kind='valueGeneration',object='samples.id',message='Future inserts must supply an ID.')]))
            elif kind=='structure.apply':
                a=c['structure']['apply']
                retained=dict(executionId=a['executionId'],planId=a['planId'],state='applied',steps=[dict(state='applied')],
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

    private func load(_ client: BackendClient) async throws -> StructureBaseline {
        try await client.start()
        _ = try await client.request(.connect(.init(host: "synthetic.invalid", port: 3306, database: "test_schema", user: "synthetic", password: "", sslMode: "disable", engine: .mariadb)))
        let reply = try await client.request(command("load", .init(target: target)))
        return try #require(reply.structure?.baseline)
    }

    @Test(arguments: [false, true], [false, true])
    func onlyNegotiatedLoadCanOfferReviewedRemoval(hello: Bool, owner: Bool) async throws {
        let client = peer(hello: hello, owner: owner)
        let baseline = try await load(client)
        let request = command("preview", .init(baselineId: baseline.id, draft: draft))
        if hello && owner {
            #expect(baseline.mariaDBAutoIncrementRemovalColumn?.name == "id")
            #expect(try await client.request(request).structure?.plan?.destructive == true)
        } else {
            #expect(baseline.mariaDBAutoIncrementRemovalColumn == nil)
            await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(request) }
        }
        _ = await client.shutdown()
    }

    @Test func unrequestedPrivateDefinitionAndModifiedPlanAreRejected() async throws {
        let unrequested = peer(hello: false, unrequested: true)
        await #expect(throws: BackendTransportError.self) { try await load(unrequested) }
        _ = await unrequested.shutdown()
        let modified = peer(wrongPlan: true)
        let baseline = try await load(modified)
        await #expect(throws: BackendTransportError.self) {
            try await modified.request(command("preview", .init(baselineId: baseline.id, draft: draft)))
        }
        _ = await modified.shutdown()
    }

    @Test func noObservationOrMixedIntentHasNoPreviewAuthority() async throws {
        let plain = peer(sendsCandidate: false)
        let baseline = try await load(plain)
        #expect(baseline.mariaDBAutoIncrementRemovalColumn == nil)
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await plain.request(command("preview", .init(baselineId: baseline.id, draft: draft)))
        }
        _ = await plain.shutdown()
        let qualified = peer()
        let eligible = try await load(qualified)
        var mixed = draft
        mixed.changes?[0].nullable = false
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await qualified.request(command("preview", .init(baselineId: eligible.id, draft: mixed)))
        }
        _ = await qualified.shutdown()
    }

    @Test(arguments: [false, true])
    func disconnectedReceiptRemainsBoundToOwnedPlanAndExecution(wrongReceipt: Bool) async throws {
        let client = peer(wrongReceipt: wrongReceipt)
        let baseline = try await load(client)
        let preview = try await client.request(command("preview", .init(baselineId: baseline.id, draft: draft)))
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
        #expect(applied.connected == false && !receipt.droppedTarget && receipt.observed == nil && receipt.refreshError != nil)
        if wrongReceipt {
            await #expect(throws: BackendTransportError.self) { try await client.request(command("status", .init())) }
        } else {
            #expect(try await client.request(command("status", .init())).structure?.outcome == receipt)
        }
        _ = await client.shutdown()
    }
}
