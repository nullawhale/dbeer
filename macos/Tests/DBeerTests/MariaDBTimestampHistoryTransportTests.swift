import Foundation
import Testing
@testable import DBeer

/// A framed helper fixture for retained receipts and opt-in observations.
struct MariaDBTimestampHistoryTransportTests {
    private let target = StructureTarget(schema: "fixture", table: "samples", create: true)
    private let draft = StructureDraft(
        columns: [.init(name: "id", type: .init(kind: "bigint"), nullable: false, default: .init(kind: "none"))],
        keys: [.init(action: "add", kind: "primary", name: "PRIMARY", columns: ["id"])],
        authoringVersion: 3, mariaDBTimestampHistory: true
    )

    private func peer(hello: Bool = true, owner: Bool = true, wrongSQL: Bool = false,
                      proof: Bool = true, unsolicited: Bool = false, changesReceipt: Bool = false) -> BackendClient {
        BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        cap='tableStructureMariaDBTimestampHistoryCreateV1'
        authoring=['tableStructureAuthoringV2','tableStructureIndexAuthoringV1']
        ops='renameTable renameColumn addColumn dropColumn default nullable type index key foreignKey generation reconstruction hierarchy'.split()
        wanted=dict(schema='fixture',table='samples',create=True)
        existing=dict(wanted,create=False)
        receipt=None
        for line in sys.stdin:
            c=json.loads(line)
            kind=c['type']
            def send(name,**fields):
                print(json.dumps(dict(type=name,requestId=c['requestId'],**fields)),flush=True)
            if kind=='hello':
                send('hello.ack',protocolVersion=6,capabilities=authoring+([cap] if \(hello ? "True" : "False") else []))
                continue
            if kind=='connect':
                send('connect.result',sessionId='owner',engine='mariadb',transactionStatus='idle',connected=True,
                    capabilities=authoring+([cap] if \(owner ? "True" : "False") else []))
                continue
            if kind=='shutdown':
                send('shutdown.ack'); break
            wire=dict(sessionId=c['sessionId'],queryId=c['queryId'])
            send('query.started',**wire)
            payload=c['structure']
            if kind=='structure.load':
                is_actual=payload.get('reconcileMariaDBTimestampHistory') or \(unsolicited ? "True" : "False")
                b=dict(id='baseline',target=existing if is_actual else wanted,engine='mariadb',fingerprint='a'*64,columns=[],limitations=[])
                if is_actual:
                    b['advanced']=dict(kinds=['mariaDBSystemVersioned'],scope='operation',familyCount=1,nontransactional=False,
                        operations=[dict(kind=op,available=False,reason='Read-only history') for op in ops],
                        relations=[dict(target=existing,kind='table',persistence='permanent',partitionMember=False,storageEngine='InnoDB',parents=[],rowSecurity=False,forceRowSecurity=False,policies=[])])
                    b['columns']=[dict(name='id',nativeType='bigint(20)',nullable=False,canModify=False)]
                    if \(proof ? "True" : "False"): b['mariaDBTimestampHistory']=True
                body=dict(baseline=b)
            elif kind=='structure.preview':
                assert payload['draft']['mariaDBTimestampHistory']
                name='other' if \(wrongSQL ? "True" : "False") else 'samples'
                sql='SET STATEMENT lock_wait_timeout=5 FOR\\nCREATE TABLE `fixture`.`'+name+'` (`id` BIGINT NOT NULL, PRIMARY KEY (`id`)) ENGINE=InnoDB WITH SYSTEM VERSIONING;'
                body=dict(plan=dict(id='plan',baselineId='baseline',digest='b'*64,target=wanted,sql=[sql],risks=[],destructive=True,
                    consequences=[dict(kind='timestampHistory',object='samples',message='\(structureMariaDBTimestampHistoryEffect)')]))
            elif kind=='structure.apply':
                a=payload['apply']
                receipt=dict(planId=a['planId'],executionId=a['executionId'],state='outcomeUnknown',steps=[dict(state='unknown')])
                body=dict(outcome=receipt)
            elif kind=='structure.status':
                body=dict(outcome=dict(receipt,state='applied',steps=[dict(state='applied')]) if \(changesReceipt ? "True" : "False") else receipt)
            else:
                raise RuntimeError('unexpected fixture request')
            send(kind+'.result',**wire,transactionStatus='idle',connected=True,structure=body)
        """])
    }

    private func request(_ kind: String, _ payload: StructureRequest, authorization: String? = nil) -> BackendCommand {
        .init(type: "structure." + kind, requestId: UUID().uuidString, sessionId: "owner", queryId: UUID().uuidString,
              authorization: authorization, structure: payload)
    }

    private func load(_ client: BackendClient) async throws -> StructureBaseline {
        try await client.start()
        var settings = ConnectionSettings(host: "fixture.invalid", port: 3306, database: "fixture", user: "fixture",
            password: "", sslMode: "disable", engine: .mariadb)
        settings.sessionPurpose = "structure"
        _ = try await client.request(.connect(settings))
        let reply = try await client.request(request("load", .init(target: target)))
        return try #require(reply.structure?.baseline)
    }

    private var reconcile: BackendCommand {
        var requested = target
        requested.reconcile = true
        return request("load", .init(target: requested, reconcileMariaDBTimestampHistory: true))
    }

    @Test(arguments: [false, true])
    func historyRequiresBothCapabilities(owner: Bool) async throws {
        let client = peer(hello: !owner, owner: owner)
        let b = try await load(client)
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await client.request(request("preview", .init(baselineId: b.id, draft: draft)))
        }
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(reconcile) }
        _ = await client.shutdown()
    }

    @Test func unsolicitedProofMissingProofAndModifiedSQLAreRejected() async throws {
        let unsolicited = peer(unsolicited: true)
        await #expect(throws: BackendTransportError.self) { try await load(unsolicited) }
        _ = await unsolicited.shutdown()

        let missing = peer(proof: false)
        _ = try await load(missing)
        await #expect(throws: BackendTransportError.self) { try await missing.request(reconcile) }
        _ = await missing.shutdown()

        let changed = peer(wrongSQL: true)
        let b = try await load(changed)
        await #expect(throws: BackendTransportError.self) {
            try await changed.request(request("preview", .init(baselineId: b.id, draft: draft)))
        }
        _ = await changed.shutdown()
    }

    @Test(arguments: [false, true])
    func readOnlyReconciliationCannotRecoverLostAcknowledgement(changesReceipt: Bool) async throws {
        let client = peer(changesReceipt: changesReceipt)
        let b = try await load(client)
        let reviewed = try await client.request(request("preview", .init(baselineId: b.id, draft: draft)))
        let plan = try #require(reviewed.structure?.plan)
        let apply = StructureApply(planId: plan.id, digest: plan.digest, executionId: "original")
        let command = request("apply", .init(apply: apply), authorization: "fixture-grant")
        let reply = try await client.request(command)
        let original = try #require(reply.structure?.outcome)
        #expect(original.state == "outcomeUnknown" && original.observed == nil)

        let observed = try await client.request(reconcile)
        #expect(observed.structure?.baseline?.mariaDBTimestampHistory == true)
        #expect(observed.structure?.outcome == nil)
        await #expect(throws: BackendRequestError.invalidCommand) { try await client.request(command) }
        if changesReceipt {
            await #expect(throws: BackendTransportError.self) { try await client.request(request("status", .init())) }
        } else {
            #expect(try await client.request(request("status", .init())).structure?.outcome == original)
        }
        _ = await client.shutdown()
    }
}
