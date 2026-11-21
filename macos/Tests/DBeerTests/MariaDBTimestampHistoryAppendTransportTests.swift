import Foundation
import Testing
@testable import DBeer

struct MariaDBTimestampHistoryAppendTransportTests {
    private let target = StructureTarget(schema: "fixture", table: "history", create: false)
    private let draft = StructureDraft(columns: [.init(name: "extra", type: .init(kind: "integer"), nullable: true, default: .init(kind: "null"))],
                                       authoringVersion: 2, mariaDBTimestampHistoryAppend: true)

    private struct Fixture: Decodable {
        struct Command: Decodable {
            let type: String
            let structure: StructureRequest
        }
        let valid: [Command]
        let invalid: [String]
    }

    @Test func sharedCodecRejectsLegacyMixedAndUnscopedShapes() throws {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let bytes = try Data(contentsOf: root.appendingPathComponent("protocol/fixtures/mariadb-timestamp-history-append-v1.json"))
        let fixture = try JSONDecoder().decode(Fixture.self, from: bytes)
        for command in fixture.valid { #expect(command.structure.valid(for: command.type)) }
        for raw in fixture.invalid {
            if let command = try? JSONDecoder().decode(Fixture.Command.self, from: Data(raw.utf8)) {
                #expect(!command.structure.valid(for: command.type))
            }
        }
        #expect(draft.valid(for: .mariadb) && !draft.valid(for: .mysql))
    }

    private func peer(hello: Bool = true, owner: Bool = true, defect: String = "", lost: Bool = false) -> BackendClient {
        BackendClient(executableURL: URL(fileURLWithPath: "/usr/bin/python3"), arguments: ["-u", "-c", """
        import json,sys
        cap='tableStructureMariaDBTimestampHistoryAppendV1'
        defect='\(defect)'
        lost=\(lost ? "True" : "False")
        target=dict(schema='fixture',table='history',create=False)
        ops='renameTable renameColumn addColumn dropColumn default nullable type index key foreignKey generation reconstruction hierarchy'.split()
        advanced=dict(kinds=['mariaDBSystemVersioned'],scope='operation',familyCount=1,nontransactional=False,
            operations=[dict(kind=op,available=False,reason='Scoped history') for op in ops],
            relations=[dict(target=target,kind='table',persistence='permanent',partitionMember=False,storageEngine='InnoDB',parents=[],rowSecurity=False,forceRowSecurity=False,policies=[])])
        base_column=dict(name='id',nativeType='int(11)',nullable=False,editableType=dict(kind='integer'),canModify=True)
        source=dict(id='baseline',target=target,engine='mariadb',fingerprint='a'*64,columns=[base_column],
            keys=[dict(name='PRIMARY',kind='primary',columns=['id','row_end'],supported=True)],indexes=[],limitations=[],dependencyProof=True,
            advanced=advanced,mariaDBTimestampHistory=True,mariaDBTimestampHistoryAppendAvailable=True)
        retained=None
        for line in sys.stdin:
            c=json.loads(line); kind=c['type']
            def send(name,**fields):
                print(json.dumps(dict(type=name,requestId=c['requestId'],**fields)),flush=True)
            if kind=='hello':
                send('hello.ack',protocolVersion=6,capabilities=['tableStructureAuthoringV2']+([cap] if \(hello ? "True" : "False") else [])); continue
            if kind=='connect':
                send('connect.result',sessionId='owner',engine=c['connection']['engine'],transactionStatus='idle',connected=True,
                    capabilities=['tableStructureAuthoringV2']+([cap] if \(owner ? "True" : "False") else [])); continue
            if kind=='shutdown':
                send('shutdown.ack'); break
            wire=dict(sessionId=c['sessionId'],queryId=c['queryId'])
            send('query.started',**wire)
            payload=c['structure']
            if kind=='structure.load':
                assert payload.get('observeMariaDBTimestampHistoryAppend') or defect=='unsolicited'
                body=dict(baseline=source)
            elif kind=='structure.preview':
                name='other' if defect=='sql' else 'extra'
                sql='SET STATEMENT lock_wait_timeout=5 FOR\\nALTER TABLE `fixture`.`history` ADD COLUMN `'+name+'` INT DEFAULT NULL, ALGORITHM=INSTANT, LOCK=NONE;'
                effect=dict(kind='timestampHistory',object='history',message='\(mariaDBTimestampHistoryAppendEffect)')
                body=dict(plan=dict(id='plan',baselineId='baseline',digest='b'*64,target=target,sql=[sql],
                    risks=['\(mariaDBTimestampHistoryAppendRisk)'],destructive=True,consequences=[effect]))
            elif kind=='structure.apply':
                a=payload['apply']
                retained=dict(executionId=a['executionId'],planId=a['planId'])
                if lost:
                    retained.update(state='outcomeUnknown',steps=[dict(state='unknown')],refreshError='Unknown retained acknowledgement.')
                else:
                    extra=dict(name='extra',nativeType='int(11)',nullable=True,defaultExpression='NULL',editableType=dict(kind='integer'),canModify=True)
                    first=dict(base_column,nativeType='bigint(20)') if defect=='column' else base_column
                    retained.update(state='applied',steps=[dict(state='applied')],observed=dict(source,id='after',fingerprint='c'*64,columns=[first,extra]))
                body=dict(outcome=retained)
            elif kind=='structure.status':
                body=dict(outcome=dict(retained,executionId='other') if defect=='status' else retained)
            else:
                raise RuntimeError('unexpected versioned append fixture request')
            disconnected=lost and kind in ('structure.apply','structure.status')
            session={} if disconnected else dict(transactionStatus='idle')
            send(kind+'.result',**wire,**session,connected=not disconnected,structure=body)
        """])
    }

    private func connect(_ client: BackendClient, dedicated: Bool = true) async throws {
        try await client.start()
        var settings = ConnectionSettings(host: "fixture.invalid", port: 3306, database: target.schema, user: "fixture",
                                          password: "", sslMode: "disable", engine: .mariadb)
        settings.sessionPurpose = dedicated ? "structure" : nil
        _ = try await client.request(.connect(settings))
    }

    private func command(_ operation: String, _ request: StructureRequest = .init(), authorization: String? = nil) -> BackendCommand {
        .init(type: "structure." + operation, requestId: UUID().uuidString, sessionId: "owner", queryId: UUID().uuidString,
              authorization: authorization, structure: request)
    }

    @Test(arguments: [0, 1, 2])
    func oldOrOrdinaryOwnerCannotOptIn(missing: Int) async throws {
        let client = peer(hello: missing != 0, owner: missing != 1)
        try await connect(client, dedicated: missing != 2)
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await client.request(command("load", .init(target: target, observeMariaDBTimestampHistoryAppend: true)))
        }
        _ = await client.shutdown()
    }

    @Test(arguments: ["unsolicited", "sql", "column", "status", ""], [false, true])
    func exactPlanAndOriginalReceipt(defect: String, lost: Bool) async throws {
        let client = peer(defect: defect, lost: lost && defect != "column")
        try await connect(client)
        if defect == "unsolicited" {
            await #expect(throws: BackendTransportError.self) { try await client.request(command("load", .init(target: target))) }
            _ = await client.shutdown()
            return
        }
        let loaded = try await client.request(command("load", .init(target: target, observeMariaDBTimestampHistoryAppend: true)))
        let baseline = try #require(loaded.structure?.baseline)
        #expect(baseline.admitsMariaDBTimestampHistoryAppend)
        var plain = draft
        plain.mariaDBTimestampHistoryAppend = false
        await #expect(throws: BackendRequestError.invalidCommand) {
            try await client.request(command("preview", .init(baselineId: baseline.id, draft: plain)))
        }
        let preview = command("preview", .init(baselineId: baseline.id, draft: draft))
        if defect == "sql" {
            await #expect(throws: BackendTransportError.self) { try await client.request(preview) }
            _ = await client.shutdown()
            return
        }
        let reviewed = try await client.request(preview)
        let plan = try #require(reviewed.structure?.plan)
        let invocation = StructureApply(planId: plan.id, digest: plan.digest, executionId: "original")
        let write = command("apply", .init(apply: invocation), authorization: "fixture-grant")
        if defect == "column" {
            await #expect(throws: BackendTransportError.self) { try await client.request(write) }
        } else {
            let applied = try await client.request(write)
            let receipt = try #require(applied.structure?.outcome)
            #expect(receipt.state == (lost ? "outcomeUnknown" : "applied"))
            await #expect(throws: BackendRequestError.invalidCommand) {
                try await client.request(command("apply", .init(apply: invocation), authorization: "fixture-grant"))
            }
            if defect == "status" {
                await #expect(throws: BackendTransportError.self) { try await client.request(command("status")) }
            } else {
                #expect(try await client.request(command("status")).structure?.outcome == receipt)
            }
        }
        _ = await client.shutdown()
    }
}
