import Foundation
import Testing
@testable import DBeer

/// Framed peers with fixed native DDL. No database connection or application UI.
struct MariaDBStorageConversionTransportTests {
    private let target = StructureTarget(schema: "fixture", table: "amounts", create: false)
    private var draft: StructurePhysicalDraft {
        .init(version: 1, target: target, intent: .init(kind: "storageEngine", engine: "MyISAM", algorithm: "COPY", lock: "EXCLUSIVE"))
    }

    private func peer(hello: Bool = true, owner: Bool = true, bad: String = "") -> BackendClient {
        BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        cap='tableStructureMariaDBStorageConversionV1'
        physical='tableStructurePhysicalV1'
        bad='\(bad)'
        target=dict(schema='fixture',table='amounts',create=False)
        base="CREATE TABLE `amounts` (\\n  `n` bigint(20) DEFAULT NULL\\n) ENGINE="
        def obj(engine,fmt,fp):
            return dict(target=target,identity='amounts',kind='table',storageEngine=engine,fingerprint=fp*64,
                definition=base+engine+' DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin ROW_FORMAT='+fmt,
                columns=[dict(name='n',nativeType='bigint(20)',nullable=True,defaultExpression='NULL')],
                partitions=[],indexes=[],limitations=[])
        source=obj('InnoDB','DYNAMIC','a')
        destination=obj('MyISAM','FIXED','b')
        reviewed=dict(version=1,target=target,intent=dict(kind='storageEngine',engine='MyISAM',algorithm='COPY',lock='EXCLUSIVE'))
        consequence=dict(kind='storageEngine',object='MyISAM',message='MyISAM FIXED uses table-level locking. Future MyISAM writes survive SQL rollback.')
        plan=dict(id='plan',digest='a'*64,engine='mariadb',serverVersion=101109,draft=reviewed,
            sql=['SET STATEMENT lock_wait_timeout=5 FOR\\nALTER TABLE `fixture`.`amounts` ENGINE=MyISAM ROW_FORMAT=FIXED, ALGORITHM=COPY, LOCK='+('SHARED' if bad=='sql' else 'EXCLUSIVE')+';'],
            objects=[dict(source,fingerprint='e'*64) if bad=='fingerprint' else source],prerequisites=[],risks=[],consequences=[consequence],
            transactionMode='transaction' if bad=='transaction' else 'implicitCommit',locking='Exclusive native write lock.',destructive=True)
        outcome=None
        for row in sys.stdin:
            c=json.loads(row); kind=c['type']
            def send(name,**fields):
                print(json.dumps(dict(type=name,requestId=c['requestId'],**fields)),flush=True)
            if kind=='hello':
                send('hello.ack',protocolVersion=6,capabilities=[physical]+([cap] if \(hello ? "True" : "False") else [])); continue
            if kind=='connect':
                send('connect.result',sessionId='owner',engine='mariadb',connected=True,transactionStatus='idle',
                    capabilities=[physical]+([cap] if \(owner ? "True" : "False") else [])); continue
            if kind=='shutdown':
                send('shutdown.ack'); break
            frame=dict(sessionId=c['sessionId'],queryId=c['queryId'])
            if kind!='structure.physical.status':
                send('query.started',**frame)
            if kind=='structure.physical.inspect':
                body=dict(inspection=dict(version=1,engine='mariadb',serverVersion=101109,objects=[source],operations=['onlineIndex','storageEngine']))
            elif kind=='structure.physical.preview':
                body=dict(draft=reviewed,plan=plan)
            elif kind=='structure.physical.apply':
                a=c['structure']['physical']['apply']
                outcome=dict(executionId=a['executionId'],planId=a['planId'],state='applied',phase='finished',
                    steps=[dict(state='applied')],observed=[source if bad=='destination' else destination],
                    consequences=[consequence],reconciled=True)
                body=dict(draft=reviewed,outcome=outcome)
            elif kind=='structure.physical.status':
                body=dict(draft=reviewed,outcome=dict(outcome,executionId='foreign') if bad=='status' else outcome)
            else:
                raise RuntimeError('unexpected physical command')
            connected=kind not in ('structure.physical.apply','structure.physical.status')
            if connected:
                frame['transactionStatus']='idle'
            send(kind+'.result',**frame,connected=connected,structure=dict(physical=body))
        """])
    }

    private func connect(_ client: BackendClient, dedicated: Bool = true) async throws {
        try await client.start()
        var settings = ConnectionSettings(host: "fixture.invalid", port: 3306, database: "fixture", user: "fixture",
                                          password: "", sslMode: "disable", engine: .mariadb)
        settings.sessionPurpose = dedicated ? "structure" : nil
        _ = try await client.request(.connect(settings))
    }

    private func command(_ operation: String, _ request: StructurePhysicalRequest = .init(), authorization: String? = nil) -> BackendCommand {
        .init(type: "structure.physical." + operation, requestId: UUID().uuidString, sessionId: "owner", queryId: UUID().uuidString,
              authorization: authorization, structure: .init(physical: request))
    }

    @Test(arguments: [(true, true, true), (false, true, true), (true, false, true), (true, true, false)])
    func storageInspectRequiresBothCapabilitiesAndDedicatedOwner(_ caps: (hello: Bool, owner: Bool, dedicated: Bool)) async throws {
        let client = peer(hello: caps.hello, owner: caps.owner)
        try await connect(client, dedicated: caps.dedicated)
        let inspect = command("inspect", .init(mariaDBStorageConversion: true, target: target))
        if caps.hello && caps.owner && caps.dedicated {
            let result = try await client.request(inspect)
            #expect(result.structure?.physical?.inspection?.mariaDBStorageConversionSource?.storageEngine == "InnoDB")
        } else {
            await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(inspect) }
        }
        _ = await client.shutdown()
    }

    @Test func storageOperationRequiresOptedInspectAndExactCopyOptions() async throws {
        let client = peer()
        try await connect(client)
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(command("preview", .init(draft: draft))) }
        _ = try await client.request(command("inspect", .init(mariaDBStorageConversion: true, target: target)))
        var wrong = draft; wrong.intent.lock = "SHARED"
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(command("preview", .init(draft: wrong))) }
        _ = await client.shutdown()
        let legacy = peer()
        try await connect(legacy)
        await #expect(throws: BackendTransportError.self) { try await legacy.request(command("inspect", .init(target: target))) }
        _ = await legacy.shutdown()
    }

    @Test(arguments: ["sql", "transaction", "fingerprint"])
    func previewRequiresExactNativeReview(bad: String) async throws {
        let client = peer(bad: bad)
        try await connect(client)
        _ = try await client.request(command("inspect", .init(mariaDBStorageConversion: true, target: target)))
        await #expect(throws: BackendTransportError.self) { try await client.request(command("preview", .init(draft: draft))) }
        _ = await client.shutdown()
    }

    @Test(arguments: ["", "destination", "status"])
    func originalOwnerStatusRetainsReviewedDestination(bad: String) async throws {
        let client = peer(bad: bad)
        try await connect(client)
        _ = try await client.request(command("inspect", .init(mariaDBStorageConversion: true, target: target)))
        let preview = try await client.request(command("preview", .init(draft: draft)))
        let plan = try #require(preview.structure?.physical?.plan)
        let apply = StructureApply(planId: plan.id, digest: plan.digest, executionId: "copy")
        let substituted = StructureApply(planId: plan.id, digest: String(repeating: "f", count: 64), executionId: "copy")
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await client.request(command("apply", .init(apply: substituted), authorization: "grant"))
        }
        if bad == "destination" {
            await #expect(throws: BackendTransportError.self) {
                try await client.request(command("apply", .init(apply: apply), authorization: "grant"))
            }
        } else {
            let result = try await client.request(command("apply", .init(apply: apply), authorization: "grant"))
            #expect(result.connected == false)
            #expect(await client.supportsMariaDBStorageConversion(sessionId: "owner", retainedStatus: true))
            if bad == "status" {
                await #expect(throws: BackendTransportError.self) { try await client.request(command("status")) }
            } else {
                let status = try await client.request(command("status"))
                #expect(status.structure?.physical?.outcome == result.structure?.physical?.outcome)
            }
        }
        _ = await client.shutdown()
    }
}
