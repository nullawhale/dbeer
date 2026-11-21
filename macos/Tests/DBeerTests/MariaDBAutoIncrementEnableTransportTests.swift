import Foundation
import Testing
@testable import DBeer

/// This framed helper fixture uses no databases or application windows.
struct MariaDBAutoIncrementEnableTransportTests {
    private let target = StructureTarget(schema: "test_schema", table: "samples", create: false)
    private let draft = StructureDraft(columns: [], changes: [.init(name: "id", identity: .init(kind: "autoIncrement"))],
                                      allowDestructive: true, authoringVersion: 4)

    @Test func sharedLoadContractAcceptsOnlyExplicitObservation() throws {
        struct Fixture: Decodable { let valid: [BackendCommand]; let invalid: [String] }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: root.appendingPathComponent("protocol/fixtures/mariadb-auto-increment-enable-v1.json")))
        for command in fixture.valid {
            #expect(command.structure?.valid(for: command.type) == true)
            #expect(command.structure?.observeMariaDBAutoIncrementEnable == true)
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
                      wrongPlan: Bool = false, wrongEffect: Bool = false, wrongReceipt: Bool = false, unprovenObservation: Bool = false) -> BackendClient {
        BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        removal='tableStructureMariaDBAutoIncrementRemovalV1'
        cap='tableStructureMariaDBAutoIncrementEnableV1'
        retained=None
        for line in sys.stdin:
            c=json.loads(line)
            kind=c['type']
            def send(name,**fields):
                print(json.dumps(dict(type=name,requestId=c['requestId'],**fields)),flush=True)
            if kind=='hello':
                send('hello.ack',protocolVersion=6,capabilities=[removal,cap] if \(hello ? "True" : "False") else [removal])
                continue
            if kind=='connect':
                structure_owner=c['connection'].get('sessionPurpose')=='structure'
                send('connect.result',sessionId='owner',engine='mariadb',transactionStatus='idle',connected=True,capabilities=[removal,cap] if \(owner ? "True" : "False") else [removal])
                continue
            if kind=='disconnect':
                send('disconnect.ack',sessionId=c['sessionId']); continue
            if kind=='shutdown':
                send('shutdown.ack'); break
            wire=dict(sessionId=c['sessionId'],queryId=c['queryId'])
            send('query.started',**wire)
            connected=kind not in ('structure.apply','structure.status')
            target=dict(schema='test_schema',table='samples',create=False)
            definition="`id` bigint(20) NOT NULL AUTO_INCREMENT COMMENT 'retained AUTO_INCREMENT'"
            column=dict(name='id',nativeType='bigint(20)',nullable=False,canModify=False)
            if kind=='structure.load':
                opted=c['structure'].get('observeMariaDBAutoIncrementEnable')
                assert bool(opted)==(structure_owner and \(hello ? "True" : "False") and \(owner ? "True" : "False"))
                if (opted and \(sendsCandidate ? "True" : "False")) or \(unrequested ? "True" : "False"):
                    column['mariaDBAutoIncrementEnableDefinition']=definition
                body=dict(baseline=dict(id='baseline',target=target,engine='mariadb',fingerprint='a'*64,columns=[column],limitations=[],
                    dependencyProof=True,keys=[dict(kind='primary',name='PRIMARY',columns=['id'],supported=True)]))
            elif kind=='structure.preview':
                assert 'observeMariaDBAutoIncrementEnable' not in c['structure']
                changes=c['structure']['draft']['changes']
                assert len(changes)==1
                change=changes[0]
                assert change['name']=='id' and change['identity']==dict(kind='autoIncrement')
                assert set(change).issubset({'name','identity','drop'}) and not change.get('drop',False)
                rendered=definition.replace('retained AUTO_INCREMENT','wrong comment') if \(wrongPlan ? "True" : "False") else definition
                sql='SET STATEMENT lock_wait_timeout=5 FOR\\nALTER TABLE `test_schema`.`samples` MODIFY COLUMN '+rendered+', ALGORITHM=COPY, LOCK=EXCLUSIVE;'
                effect="MariaDB enables automatic ID allocation. The initial counter must equal one plus the greater of zero and the largest existing key at Apply. Existing keys and owner LAST_INSERT_ID remain exact. The reviewed owner and server defaults require unit allocation. Future sessions can use different settings."
                risks=["ALGORITHM=COPY with LOCK=EXCLUSIVE rebuilds the table and its indexes and can block readers and writers. Apply holds a bounded write lock through exact native metadata and row verification (up to 100,000 rows and 32 MiB). A zero key requires NO_AUTO_VALUE_ON_ZERO already active, and an exhausted signed integer range prevents dispatch."]
                if \(wrongEffect ? "True" : "False"):
                    effect='The next generated ID is always one.'
                body=dict(plan=dict(id='plan',baselineId='baseline',digest='b'*64,target=target,sql=[sql],risks=risks,destructive=True,
                    consequences=[dict(kind='valueGeneration',object='samples.id',message=effect)]))
            elif kind=='structure.apply':
                a=c['structure']['apply']
                retained=dict(executionId=a['executionId'],planId=a['planId'],state='applied',steps=[dict(state='applied')],
                    refreshError='The current name could not be verified after acknowledgement.')
                if \(unprovenObservation ? "True" : "False"):
                    retained.update(state='outcomeUnknown',steps=[dict(state='unknown')],observed=dict(
                        id='imposter',target=target,engine='mariadb',fingerprint='c'*64,columns=[column],limitations=[]))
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

    private func load(_ client: BackendClient, structureOwner: Bool = true) async throws -> StructureBaseline {
        try await client.start()
        var settings = ConnectionSettings(host: "synthetic.invalid", port: 3306, database: "test_schema", user: "synthetic", password: "", sslMode: "disable", engine: .mariadb)
        if structureOwner { settings.sessionPurpose = "structure" }
        _ = try await client.request(.connect(settings))
        let reply = try await client.request(command("load", .init(target: target)))
        return try #require(reply.structure?.baseline)
    }

    @Test(arguments: [false, true], [false, true])
    func onlyNegotiatedLoadCanOfferReviewedEnable(hello: Bool, owner: Bool) async throws {
        let client = peer(hello: hello, owner: owner)
        let baseline = try await load(client)
        let request = command("preview", .init(baselineId: baseline.id, draft: draft))
        if hello && owner {
            #expect(baseline.mariaDBAutoIncrementEnableColumn?.name == "id")
            #expect(try await client.request(request).structure?.plan?.destructive == true)
        } else {
            #expect(baseline.mariaDBAutoIncrementEnableColumn == nil)
            await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(request) }
        }
        _ = await client.shutdown()
    }

    @Test func queryOwnerCannotUseTheScopedCapability() async throws {
        let client = peer()
        let baseline = try await load(client, structureOwner: false)
        #expect(baseline.mariaDBAutoIncrementEnableColumn == nil)
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await client.request(command("preview", .init(baselineId: baseline.id, draft: draft)))
        }
        _ = await client.shutdown()
    }

    @Test(arguments: [false, true])
    func unrequestedPrivateDefinitionAndModifiedPlanAreRejected(changeEffect: Bool) async throws {
        let unrequested = peer(hello: false, unrequested: true)
        await #expect(throws: BackendTransportError.self) { try await load(unrequested) }
        _ = await unrequested.shutdown()
        let modified = peer(wrongPlan: !changeEffect, wrongEffect: changeEffect)
        let baseline = try await load(modified)
        await #expect(throws: BackendTransportError.self) {
            try await modified.request(command("preview", .init(baselineId: baseline.id, draft: draft)))
        }
        _ = await modified.shutdown()
    }

    @Test func noObservationOrMixedIntentHasNoPreviewAuthority() async throws {
        let plain = peer(sendsCandidate: false)
        let baseline = try await load(plain)
        #expect(baseline.mariaDBAutoIncrementEnableColumn == nil)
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
            var replay = binding
            replay.executionId = "replay"
            await #expect(throws: BackendRequestError.invalidCommand) {
                try await client.request(command("apply", .init(apply: replay), authorization: "grant"))
            }
        }
        _ = await client.shutdown()
    }

    @Test func unknownCopyCannotAttachANameOnlyBaseline() async throws {
        let client = peer(unprovenObservation: true)
        let baseline = try await load(client)
        let preview = try await client.request(command("preview", .init(baselineId: baseline.id, draft: draft)))
        let plan = try #require(preview.structure?.plan)
        let binding = StructureApply(planId: plan.id, digest: plan.digest, executionId: "execution")
        await #expect(throws: BackendTransportError.self) {
            try await client.request(command("apply", .init(apply: binding), authorization: "grant"))
        }
        _ = await client.shutdown()
    }
}
