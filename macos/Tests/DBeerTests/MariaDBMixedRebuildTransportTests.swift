import Foundation
import Testing
@testable import DBeer

@MainActor
struct MariaDBMixedRebuildTransportTests {
    private let target = StructureTarget(schema: "fixture", table: "samples", create: false)
    private let draft = StructureDraft(columns: [], allowDestructive: true, authoringVersion: 5, reconstruct: true, mariaDBMixedRebuild: true)

    private func peer(hello: Bool = true, owner: Bool = true, reorderCaps: [Bool] = [false, false], bad: String = "") -> BackendClient {
        BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        cap='tableStructureMariaDBMixedRebuildV1'
        reorder='tableStructureMariaDBMixedReorderV1'
        defect='\(bad)'
        target=dict(schema='fixture',table='samples',create=False)
        columns=[dict(name='id',nativeType='int(11)',nullable=False,editableType=dict(kind='integer')),
                 dict(name='label',nativeType='varchar(40)',nullable=True,defaultExpression='NULL',editableType=dict(kind='varchar',length=40)),
                 dict(name='notes',nativeType='text',nullable=True,defaultExpression='NULL'),
                 dict(name='b',nativeType='varbinary(16)',nullable=True),
                 dict(name='amount',nativeType='decimal(50,20)',nullable=True)]
        keys=[dict(kind='primary',name='PRIMARY',columns=['id'],supported=True)]
        baseline=dict(id='baseline',engine='mariadb',target=target,fingerprint='a'*64,limitations=[],keys=keys,indexes=[],columns=columns,dependencyProof=True)
        applied=None
        for line in sys.stdin:
            command=json.loads(line); kind=command['type']
            def send(name,**fields):
                print(json.dumps(dict(type=name,requestId=command['requestId'],**fields)),flush=True)
            if kind=='hello':
                send('hello.ack',protocolVersion=6,capabilities=([cap] if \(hello ? "True" : "False") else [])+([reorder] if \(reorderCaps[0] ? "True" : "False") else [])); continue
            if kind=='connect':
                send('connect.result',sessionId='owner',engine='mariadb',connected=True,transactionStatus='idle',capabilities=([cap] if \(owner ? "True" : "False") else [])+([reorder] if \(reorderCaps[1] ? "True" : "False") else [])); continue
            if kind=='shutdown':
                send('shutdown.ack'); break
            wire=dict(sessionId=command['sessionId'],queryId=command['queryId'])
            send('query.started',**wire)
            request=command['structure']
            if kind=='structure.load':
                observed=dict(baseline)
                if request.get('observeMariaDBMixedRebuild') or defect=='unsolicited':
                    observed['mariaDBMixedRebuildAvailable']=True
                body=dict(baseline=observed)
            elif kind=='structure.preview':
                prefix='SET STATEMENT lock_wait_timeout=5 FOR\\nALTER TABLE `fixture`.`samples`'
                move=request['draft'].get('columnOrder')
                if move:
                    anchor='`notes`' if defect=='anchor' else '`id`'
                    prefix+=' MODIFY COLUMN `b` varbinary(16) DEFAULT NULL AFTER '+anchor+','
                statement=prefix+' FORCE, ALGORITHM='+('COPY' if defect=='ddl' else 'INPLACE')+', LOCK=NONE;'
                consequence=dict(kind='locking',object='fixture.samples',message='Keep the table and indexes locked.')
                body=dict(plan=dict(id='plan',baselineId='baseline',digest='b'*64,target=target,sql=[statement],risks=[],destructive=True,consequences=[consequence]))
            elif kind=='structure.apply':
                a=request['apply']
                after=dict(baseline,id='after')
                if move:
                    after['fingerprint']='c'*64
                    after['columns']=[next(c for c in columns if c['name']==name) for name in move]
                if defect=='changed':
                    after['columns']=list(reversed(columns))
                applied=dict(executionId=a['executionId'],planId=a['planId'],state='applied',steps=[dict(state='applied')],observed=after)
                body=dict(outcome=applied)
            elif kind=='structure.status':
                body=dict(outcome=dict(applied,executionId='substitute') if defect=='status' else applied)
            else:
                raise RuntimeError('unexpected fixture request')
            connected=kind not in ('structure.apply','structure.status')
            if connected:
                wire['transactionStatus']='idle'
            send(kind+'.result',**wire,connected=connected,structure=body)
        """])
    }

    private func connect(_ client: BackendClient, dedicated: Bool = true) async throws {
        try await client.start()
        var settings = ConnectionSettings(host: "fixture.invalid", port: 3306, database: target.schema, user: "fixture",
                                          password: "", sslMode: "disable", engine: .mariadb)
        settings.sessionPurpose = dedicated ? "structure" : nil
        _ = try await client.request(.connect(settings))
    }

    private func command(_ operation: String, _ request: StructureRequest, authorization: String? = nil) -> BackendCommand {
        .init(type: "structure." + operation, requestId: UUID().uuidString, sessionId: "owner", queryId: UUID().uuidString,
              authorization: authorization, structure: request)
    }

    @Test(arguments: [true, false], [true, false])
    func advertisementAndObservationStayScoped(hello: Bool, owner: Bool) async throws {
        let client = peer(hello: hello, owner: owner)
        try await connect(client)
        let legacy = try await client.request(command("load", .init(target: target)))
        #expect(legacy.structure?.baseline?.mariaDBMixedRebuildAvailable == nil)
        var existing = target
        existing.reconcile = false
        let load = command("load", .init(target: existing, observeMariaDBMixedRebuild: true))
        if hello && owner {
            let reply = try await client.request(load)
            #expect(reply.structure?.baseline?.admitsMariaDBMixedRebuild == true)
        } else {
            await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(load) }
        }
        _ = await client.shutdown()
    }

    @Test func rejectsUnsolicitedAndGenericOwnerObservation() async throws {
        let unsolicited = peer(bad: "unsolicited")
        try await connect(unsolicited)
        await #expect(throws: BackendTransportError.self) { try await unsolicited.request(command("load", .init(target: target))) }
        _ = await unsolicited.shutdown()
        let generic = peer()
        try await connect(generic, dedicated: false)
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await generic.request(command("load", .init(target: target, observeMariaDBMixedRebuild: true)))
        }
        _ = await generic.shutdown()
    }

    @Test(arguments: ["", "ddl", "changed", "status"])
    func exactForceAndOriginalReceipt(bad: String) async throws {
        let client = peer(bad: bad)
        try await connect(client)
        let review = command("preview", .init(baselineId: "baseline", draft: draft))
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(review) }
        _ = try await client.request(command("load", .init(target: target, observeMariaDBMixedRebuild: true)))
        var markerless = draft
        markerless.mariaDBMixedRebuild = false
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await client.request(command("preview", .init(baselineId: "baseline", draft: markerless)))
        }
        if bad == "ddl" {
            await #expect(throws: BackendTransportError.self) { try await client.request(review) }
        } else {
            let reviewed = try await client.request(review)
            let plan = try #require(reviewed.structure?.plan)
            let request = StructureApply(planId: plan.id, digest: plan.digest, executionId: "original")
            let apply = command("apply", .init(apply: request), authorization: "grant")
            if bad == "changed" {
                await #expect(throws: BackendTransportError.self) { try await client.request(apply) }
            } else {
                let terminal = try await client.request(apply)
                #expect(terminal.structure?.outcome?.observed?.columns.map(\.name) == ["id", "label", "notes", "b", "amount"])
                let replay = command("apply", .init(apply: request), authorization: "grant")
                await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(replay) }
                if bad == "status" {
                    await #expect(throws: BackendTransportError.self) { try await client.request(command("status", .init())) }
                } else {
                    let status = try await client.request(command("status", .init()))
                    #expect(status.structure?.outcome == terminal.structure?.outcome)
                }
            }
        }
        _ = await client.shutdown()
    }

    @Test func sharedAndPortableIntentRetainOnlyTheExplicitScope() throws {
        struct Fixture: Decodable { let legacy: BackendCommand; let valid: [BackendCommand]; let invalid: [String] }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: root.appendingPathComponent("protocol/fixtures/mariadb-mixed-rebuild-v1.json")))
        #expect(fixture.legacy.structure?.valid(for: fixture.legacy.type) == true && fixture.legacy.structure?.draft?.mariaDBMixedRebuild == false)
        for request in fixture.valid {
            #expect(request.structure?.valid(for: request.type) == true)
            #expect(try JSONDecoder().decode(BackendCommand.self, from: JSONEncoder().encode(request)) == request)
        }
        for raw in fixture.invalid {
            let command = try? JSONDecoder().decode(BackendCommand.self, from: Data(raw.utf8))
            #expect(command.map { $0.structure?.valid(for: $0.type) == true } != true)
        }
        let document = StructureDraftDocument(engine: .mariadb, target: target, draft: draft)
        let encoded = try StructureDraftStore.text(document)
        #expect(document.formatVersion == StructureDraftDocument.mariaDBMixedRebuildFormatVersion)
        #expect(document.draft.allowDestructive == nil && document.draft.hasMariaDBMixedRebuildIntent)
        #expect(try JSONDecoder().decode(StructureDraftDocument.self, from: Data(encoded.utf8)) == document)
        #expect(!encoded.contains("observeMariaDBMixedRebuild") && !encoded.contains("planId"))
    }

    @Test(arguments: [0, 1, 2], ["", "anchor", "changed"])
    func mixedReorderBindsNegotiatedScopeAndExactColumnOrder(missing: Int, bad: String) async throws {
        let client = peer(reorderCaps: [missing != 1, missing != 2], bad: bad)
        try await connect(client)
        _ = try await client.request(command("load", .init(target: target, observeMariaDBMixedRebuild: true)))
        let order = ["id", "b", "label", "notes", "amount"]
        let reordered = StructureDraft(columns: [], allowDestructive: true, authoringVersion: 5,
                                       columnOrder: order, mariaDBMixedRebuild: true)
        let review = command("preview", .init(baselineId: "baseline", draft: reordered))
        if missing != 0 {
            await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(review) }
        } else if bad == "anchor" {
            await #expect(throws: BackendTransportError.self) { try await client.request(review) }
        } else {
            let result = try await client.request(review)
            let plan = try #require(result.structure?.plan)
            let apply = command("apply", .init(apply: .init(planId: plan.id, digest: plan.digest, executionId: "order")), authorization: "grant")
            if bad == "changed" {
                await #expect(throws: BackendTransportError.self) { try await client.request(apply) }
            } else {
                let terminal = try await client.request(apply)
                #expect(terminal.structure?.outcome?.observed?.columns.map(\.name) == order)
                #expect(try await client.request(command("status", .init())).structure?.outcome == terminal.structure?.outcome)
            }
        }
        _ = await client.shutdown()
    }
}
