import Foundation
import Testing
@testable import DBeer

/// This framed helper fixture uses no databases or application windows.
struct MariaDBNumericRebuildTransportTests {
    private let target = StructureTarget(schema: "test_schema", table: "samples", create: false)
    private let draft = StructureDraft(columns: [], allowDestructive: true, authoringVersion: 5, reconstruct: true)

    @Test func sharedLoadContractAcceptsOnlyExplicitObservation() throws {
        struct Fixture: Decodable { let valid: [BackendCommand]; let invalid: [String] }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: root.appendingPathComponent("protocol/fixtures/mariadb-numeric-rebuild-v1.json")))
        for command in fixture.valid {
            #expect(command.structure?.valid(for: command.type) == true)
            if command.type == "structure.load" { #expect(command.structure?.observeMariaDBNumericRebuild == true) }
            if let draft = command.structure?.draft { #expect(draft.hasMariaDBNumericRebuildShape) }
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
        cap='tableStructureMariaDBNumericRebuildV1'
        reorder='tableStructureMariaDBNumericReorderV1'
        retained=None
        for line in sys.stdin:
            c=json.loads(line)
            kind=c['type']
            def send(name,**fields):
                print(json.dumps(dict(type=name,requestId=c['requestId'],**fields)),flush=True)
            if kind=='hello':
                send('hello.ack',protocolVersion=6,capabilities=[reorder,cap] if \(hello ? "True" : "False") else [reorder])
                continue
            if kind=='connect':
                send('connect.result',sessionId='owner',engine='mariadb',transactionStatus='idle',connected=True,capabilities=[reorder,cap] if \(owner ? "True" : "False") else [reorder])
                continue
            if kind=='disconnect':
                send('disconnect.ack',sessionId=c['sessionId']); continue
            if kind=='shutdown':
                send('shutdown.ack'); break
            wire=dict(sessionId=c['sessionId'],queryId=c['queryId'])
            send('query.started',**wire)
            connected=kind not in ('structure.apply','structure.status')
            target=dict(schema='test_schema',table='samples',create=False)
            columns=[dict(name='id',nativeType='bigint(20)',nullable=False,canModify=False),dict(name='amount',nativeType='decimal(38,20)',nullable=True,canModify=False)]
            if kind=='structure.load':
                opted=c['structure'].get('observeMariaDBNumericRebuild')
                assert bool(opted)==(\(hello ? "True" : "False") and \(owner ? "True" : "False"))
                baseline=dict(id='baseline',target=target,engine='mariadb',fingerprint='a'*64,columns=columns,limitations=[],dependencyProof=True,
                    keys=[dict(kind='primary',name='PRIMARY',columns=['id'],supported=True)])
                if (opted and \(sendsCandidate ? "True" : "False")) or \(unrequested ? "True" : "False"):
                    baseline['mariaDBNumericRebuildAvailable']=True
                body=dict(baseline=baseline)
            elif kind=='structure.preview':
                assert 'observeMariaDBNumericRebuild' not in c['structure']
                draft=c['structure']['draft']
                assert draft['reconstruct'] and draft['allowDestructive'] and draft['authoringVersion']==5 and 'columnOrder' not in draft
                table='replacement' if \(wrongPlan ? "True" : "False") else 'samples'
                sql='SET STATEMENT lock_wait_timeout=5 FOR\\nALTER TABLE `test_schema`.`'+table+'` FORCE, ALGORITHM=INPLACE, LOCK=NONE;'
                body=dict(plan=dict(id='plan',baselineId='baseline',digest='b'*64,target=target,sql=[sql],risks=[],destructive=True,
                    consequences=[dict(kind='locking',object='test_schema.samples',message='The table is rebuilt under a bounded table lock.')]))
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
    func onlyNegotiatedLoadCanOfferReviewedRebuild(hello: Bool, owner: Bool) async throws {
        let client = peer(hello: hello, owner: owner)
        let baseline = try await load(client)
        let request = command("preview", .init(baselineId: baseline.id, draft: draft))
        if hello && owner {
            #expect(baseline.admitsMariaDBNumericRebuild)
            #expect(try await client.request(request).structure?.plan?.destructive == true)
        } else {
            #expect(!baseline.admitsMariaDBNumericRebuild)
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
        #expect(!baseline.admitsMariaDBNumericRebuild)
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await plain.request(command("preview", .init(baselineId: baseline.id, draft: draft)))
        }
        _ = await plain.shutdown()
        let qualified = peer()
        let eligible = try await load(qualified)
        var mixed = draft
        mixed.columnOrder = ["amount", "id"]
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
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await client.request(command("apply", .init(apply: binding), authorization: "grant"))
        }
        #expect(applied.connected == false && !receipt.droppedTarget && receipt.observed == nil && receipt.refreshError != nil)
        if wrongReceipt {
            await #expect(throws: BackendTransportError.self) { try await client.request(command("status", .init())) }
        } else {
            #expect(try await client.request(command("status", .init())).structure?.outcome == receipt)
        }
        _ = await client.shutdown()
    }

    @Test func rebuildOnlyAdmitsProvedObservationOrExplicitReconciliation() async throws {
        let client = peer()
        var observed = try await load(client)
        observed.mariaDBNumericRebuildAvailable = nil
        let invocation = StructureApply(planId: "plan", digest: String(repeating: "a", count: 64), executionId: "execution")
        var outcome = StructureOutcome(executionId: invocation.executionId, planId: invocation.planId, state: "applied",
                                       steps: [.init(state: "applied", message: nil)], observed: observed)
        #expect(outcome.matchesMariaDBNumericRebuild(invocation, target: observed.target))
        outcome.steps[0].message = "Unverified native observation"
        #expect(!outcome.matchesMariaDBNumericRebuild(invocation, target: observed.target))
        outcome.observed = nil
        #expect(!outcome.matchesMariaDBNumericRebuild(invocation, target: observed.target))
        outcome.refreshError = "Reload the reviewed table explicitly."
        #expect(outcome.matchesMariaDBNumericRebuild(invocation, target: observed.target))
        _ = await client.shutdown()
    }
}
