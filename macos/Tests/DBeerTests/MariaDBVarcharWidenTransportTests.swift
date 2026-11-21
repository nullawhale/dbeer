import Foundation
import Testing
@testable import DBeer

@MainActor
struct MariaDBVarcharWidenTransportTests {
    private let target = StructureTarget(schema: "fixture", table: "samples", create: false)
    private let draft = StructureDraft(columns: [], changes: [.init(name: "label", type: .init(kind: "varchar", length: 63))],
                                       authoringVersion: 2, mariaDBVarcharWiden: true)

    private func peer(hello: Bool = true, owner: Bool = true, bad: String = "") -> BackendClient {
        BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        cap='tableStructureMariaDBVarcharWidenV1'
        bad='\(bad)'
        target=dict(schema='fixture',table='samples',create=False)
        baseline=dict(id='baseline',engine='mariadb',target=target,fingerprint='a'*64,limitations=[],keys=[],indexes=[],dependencyProof=True)
        column=dict(name='label',nativeType='varchar(32)',nullable=True,defaultExpression='NULL',editableType=dict(kind='varchar',length=32))
        applied=None
        for line in sys.stdin:
            command=json.loads(line); kind=command['type']
            def send(name,**fields):
                print(json.dumps(dict(type=name,requestId=command['requestId'],**fields)),flush=True)
            if kind=='hello':
                send('hello.ack',protocolVersion=6,capabilities=[cap] if \(hello ? "True" : "False") else []); continue
            if kind=='connect':
                send('connect.result',sessionId='owner',engine='mariadb',connected=True,transactionStatus='idle',capabilities=[cap] if \(owner ? "True" : "False") else []); continue
            if kind=='shutdown':
                send('shutdown.ack'); break
            wire=dict(sessionId=command['sessionId'],queryId=command['queryId'])
            send('query.started',**wire)
            request=command['structure']
            if kind=='structure.load':
                observed=dict(column)
                if request.get('observeMariaDBVarcharWiden') or bad=='unsolicited':
                    observed['mariaDBVarcharWidenCollation']='utf8mb4_bin'
                body=dict(baseline=dict(baseline,columns=[observed]))
            elif kind=='structure.preview':
                statement='SET STATEMENT lock_wait_timeout=5 FOR\\nALTER TABLE `fixture`.`samples` MODIFY COLUMN `label` varchar(63) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT NULL, ALGORITHM='+('COPY' if bad=='ddl' else 'INSTANT')+', LOCK=NONE;'
                body=dict(plan=dict(id='plan',baselineId='baseline',digest='b'*64,target=target,sql=[statement],risks=[]))
            elif kind=='structure.apply':
                a=request['apply']
                result=dict(column,nativeType='varchar(63)',editableType=dict(kind='varchar',length=63))
                after=dict(baseline,fingerprint='d'*64,columns=[result])
                applied=dict(executionId=a['executionId'],planId=a['planId'],state='applied',steps=[dict(state='applied')],observed=after)
                body=dict(outcome=applied)
            elif kind=='structure.status':
                body=dict(outcome=dict(applied,executionId='substitute') if bad=='status' else applied)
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
    func pairedCapabilityControlsObservation(hello: Bool, owner: Bool) async throws {
        let client = peer(hello: hello, owner: owner)
        try await connect(client)
        let legacy = try await client.request(command("load", .init(target: target)))
        #expect(legacy.structure?.baseline?.hasMariaDBVarcharWidenEvidence == false)
        var explicitExisting = target
        explicitExisting.reconcile = false
        let load = command("load", .init(target: explicitExisting, observeMariaDBVarcharWiden: true))
        if hello && owner {
            let reply = try await client.request(load)
            #expect(reply.structure?.baseline?.mariaDBVarcharWidenColumns.map(\.name) == ["label"])
        } else {
            await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(load) }
        }
        _ = await client.shutdown()
    }

    @Test func rejectsGenericOwnerAndUnsolicitedEvidence() async throws {
        let generic = peer()
        try await connect(generic, dedicated: false)
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await generic.request(command("load", .init(target: target, observeMariaDBVarcharWiden: true)))
        }
        _ = await generic.shutdown()

        let unsolicited = peer(bad: "unsolicited")
        try await connect(unsolicited)
        await #expect(throws: BackendTransportError.self) { try await unsolicited.request(command("load", .init(target: target))) }
        _ = await unsolicited.shutdown()
    }

    @Test(arguments: ["", "ddl", "status"])
    func restrictsPlanAdmissionAndRetainedExecution(bad: String) async throws {
        let client = peer(bad: bad)
        try await connect(client)
        let preview = command("preview", .init(baselineId: "baseline", draft: draft))
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(preview) }
        _ = try await client.request(command("load", .init(target: target, observeMariaDBVarcharWiden: true)))
        var crossClass = draft
        crossClass.changes?[0].type?.length = 64
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await client.request(command("preview", .init(baselineId: "baseline", draft: crossClass)))
        }
        if bad == "ddl" {
            await #expect(throws: BackendTransportError.self) { try await client.request(preview) }
        } else {
            let reply = try await client.request(preview)
            let plan = try #require(reply.structure?.plan)
            let request = StructureApply(planId: plan.id, digest: plan.digest, executionId: "original")
            let terminal = try await client.request(command("apply", .init(apply: request), authorization: "grant"))
            #expect(terminal.structure?.outcome?.observed?.columns.first?.nativeType == "varchar(63)")
            await #expect(throws: BackendRequestError.invalidCommand) {
                try await client.request(command("apply", .init(apply: request), authorization: "grant"))
            }
            if bad == "status" {
                await #expect(throws: BackendTransportError.self) { try await client.request(command("status", .init())) }
            } else {
                let status = try await client.request(command("status", .init()))
                #expect(status.structure?.outcome == terminal.structure?.outcome)
            }
        }
        _ = await client.shutdown()
    }

    @Test func sharedScopeRequiresOneChangeAndOlderDraftsRemainReadable() throws {
        struct Fixture: Decodable { let legacy: BackendCommand; let valid: [BackendCommand]; let invalid: [String] }
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: root.appendingPathComponent("protocol/fixtures/mariadb-varchar-widen-v1.json")))
        #expect(fixture.legacy.structure?.valid(for: fixture.legacy.type) == true && fixture.legacy.structure?.observeMariaDBVarcharWiden == nil)
        for request in fixture.valid {
            #expect(request.structure?.valid(for: request.type) == true)
            #expect(try JSONDecoder().decode(BackendCommand.self, from: JSONEncoder().encode(request)) == request)
        }
        for raw in fixture.invalid {
            var accepted = false
            do {
                let data = Data(raw.utf8)
                _ = try GPUIProductBuildIdentity.optionalFromFrame(data, maximumFrameBytes: BackendProtocol.maxFrameBytes)
                let command = try JSONDecoder().decode(BackendCommand.self, from: data)
                accepted = command.structure?.valid(for: command.type) == true
            } catch {}
            #expect(!accepted)
        }
        let document = StructureDraftDocument(engine: .mariadb, target: target, draft: draft)
        #expect(document.formatVersion == StructureDraftDocument.mariaDBVarcharWidenFormatVersion)
        let encoded = try StructureDraftStore.text(document)
        #expect(try JSONDecoder().decode(StructureDraftDocument.self, from: Data(encoded.utf8)) == document)
        #expect(!encoded.contains("observeMariaDBVarcharWiden") && !encoded.contains("planId"))
    }
}
